package pages

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"unicode/utf8"

	"github.com/google/uuid"
)

// maxWriteOperationBytes matches the sandbox's limit on an encoded operation.
const maxWriteOperationBytes = 128 << 10

// writeGroups splits changes into write operations. Images go first, in
// groups of their own up to maxImageOperationBytes, so the code that imports
// them builds once they exist; text follows in order. Consecutive files that
// fit one operation whole go together, so the sandbox builds once for them; a
// text file too large for that is a group of its own, which writeFile sends in
// chunks. Groups leave room for page.json's own identity.
func writeGroups(project string, changes []Change) [][]Change {
	const slack = 1 << 10
	envelope := encodedLen(map[string]any{"file": map[string]any{"tool": "sandbox_write", "files": []any{}}, "timeout": sandboxTimeout})
	ordered := slices.Clone(changes)
	slices.SortStableFunc(ordered, func(a, b Change) int {
		return compareBool(isImage(b.Path), isImage(a.Path))
	})
	var groups [][]Change
	size, open, images := 0, false, false
	for _, change := range ordered {
		image := isImage(change.Path)
		limit := maxWriteOperationBytes - slack
		if image {
			limit = maxImageOperationBytes - slack
		}
		// The file's object and the comma before it.
		cost := encodedLen(writeEntry(project, WriteRequest(change))) + 1
		if envelope+cost > limit {
			groups = append(groups, []Change{change})
			open = false
			continue
		}
		if !open || image != images || size+cost > limit {
			groups = append(groups, nil)
			size, open, images = envelope, true, image
		}
		groups[len(groups)-1] = append(groups[len(groups)-1], change)
		size += cost
	}
	return groups
}

// writeEntry is one file of a multi-file write: text as it is, an image in
// base64.
func writeEntry(project string, file WriteRequest) map[string]any {
	entry := map[string]any{"path": "/workspace/pages/" + project + "/" + file.Path}
	if isImage(file.Path) {
		entry["content"] = base64.StdEncoding.EncodeToString(file.Content)
		entry["encoding"] = "base64"
	} else {
		entry["content"] = string(file.Content)
	}
	return entry
}

// compareBool orders false before true.
func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

func encodedLen(v any) int {
	data, err := json.Marshal(v)
	if err != nil {
		return maxWriteOperationBytes
	}
	return len(data)
}

// writeFile uses a single write when it fits. Larger files are written with a
// unique trailing marker, then extended by replacing that marker. Only the
// final edit removes it and returns the build for Push to accept. Failed
// uploads keep the file's digest invalidated, so the next push replaces the
// partial file from the beginning or deletes it if it was removed locally.
func (c *Client) writeFile(ctx context.Context, chatID, path, name string, content []byte) (*WorkspaceResult, error) {
	marker := "gcx-upload-" + uuid.NewString()
	for bytes.Contains(content, []byte(marker)) {
		marker = "gcx-upload-" + uuid.NewString()
	}
	previous := ""
	for chunk := 0; ; chunk++ {
		next := fmt.Sprintf("%s:%d;", marker, chunk)
		op, size, err := writeChunk(path, content, previous, next)
		if err != nil {
			return nil, fmt.Errorf("write %s: %w", name, err)
		}
		result, err := c.workspaceStarted(ctx, chatID, op, "write "+name)
		if err != nil || result.ExitCode != 0 {
			return result, err
		}
		content = content[size:]
		if len(content) == 0 {
			return result, nil
		}
		// Rotate the marker so replaying an edit cannot append its chunk twice.
		previous = next
	}
}

// writeChunk measures JSON, including escaped content and the path, rather
// than assuming a raw byte count fits. Split only at UTF-8 boundaries, even
// for minified source with no newlines. Reserve the envelope and marker first;
// halving is only a fallback for content that expands when JSON-escaped.
func writeChunk(path string, content []byte, previous, next string) (map[string]any, int, error) {
	field := "content"
	file := map[string]any{"tool": "sandbox_write", "path": path}
	if previous != "" {
		file["tool"], file["old_text"] = "sandbox_edit", previous
		field = "new_text"
	}
	file[field] = ""
	op := map[string]any{"file": file, "timeout": sandboxTimeout}
	encoded, err := json.Marshal(op)
	if err != nil {
		return nil, 0, err
	}
	budget := maxWriteOperationBytes - len(encoded)
	if len(content) > budget {
		// Generated markers are ASCII and need no JSON escaping.
		budget -= len(next)
	}
	if budget < 0 {
		return nil, 0, errors.New("file path is too long for a sandbox write; shorten the project or file path")
	}
	size := min(len(content), budget)
	for {
		for size > 0 && size < len(content) && !utf8.RuneStart(content[size]) {
			size--
		}
		text := string(content[:size])
		if size < len(content) {
			text += next
		}
		file[field] = text
		encoded, err := json.Marshal(op)
		if err != nil {
			return nil, 0, err
		}
		if len(encoded) <= maxWriteOperationBytes && (size > 0 || len(content) == 0) {
			return op, size, nil
		}
		if size == 0 {
			return nil, 0, errors.New("file path is too long for a sandbox write; shorten the project or file path")
		}
		size /= 2
	}
}
