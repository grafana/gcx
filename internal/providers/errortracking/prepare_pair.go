package errortracking

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

// V1 hashes the exact bytes in bundle/map order. Each length is an unsigned
// 64-bit big-endian byte count. UUIDv8 reserves its payload for custom hashes.
func pairID(js, sm []byte) string {
	h := sha256.New()
	h.Write([]byte("gcx:browser-debug-id:v1\x00"))
	for _, b := range [][]byte{js, sm} {
		h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(b))))
		h.Write(b)
	}
	id := uuid.UUID(h.Sum(nil)[:16])
	id[6] = 0x80 | (id[6] & 0xf)
	id[8] = 0x80 | (id[8] & 0x3f)
	return id.String()
}

func mapStamp(id string) []byte { return []byte(`,"debug_id":"` + id + `"`) }

// The SDK parses this stack to associate the generated file URL with its ID.
// A footer preserves directive prologues and every executable coordinate.
func registration(id string) []byte {
	// A module can have a local variable named window. Prefer the standard
	// globalThis, then the browser's self. Check for the actual Window proxy.
	const browserGlobal = `typeof globalThis==="object"&&globalThis&&globalThis.window===globalThis?globalThis:typeof self==="object"&&self&&self.window===self?self:window`
	return []byte(fmt.Sprintf("\n;try{(function(g){var s=new g.Error().stack;if(s)(g._sentryDebugIds||(g._sentryDebugIds={}))[s]=\"%s\"})(%s)}catch(_){}\n//# debugId=%s\n", id, browserGlobal, id))
}

var (
	mapDirective = regexp.MustCompile(`(?:/\*|//)[#@][\t ]*(?:sourceMappingURL|sourceURL)\s*=`)
	idDirective  = regexp.MustCompile(`(?:/\*|//)[#@][\t ]*(?:debugId|debug_id)\s*=|_sentryDebugIdIdentifier\s*=|_sentryDebugIds\s*=(?:[^=]|$)`)
)

// Only accept a hidden map (no directive), or one final line naming the
// sibling. Do not resolve URLs or guess which of several references to edit.
func splitBundle(name string, js []byte) ([]byte, []byte, error) {
	if !utf8.Valid(js) || bytes.IndexByte(js, 0) >= 0 || len(bytes.TrimSpace(js)) == 0 {
		return nil, nil, errors.New("expected nonempty UTF-8 browser JavaScript")
	}
	refs := mapDirective.FindAllIndex(js, 2)
	if len(refs) == 0 {
		return js, nil, nil
	}
	if len(refs) == 1 {
		line := bytes.LastIndexByte(js[:refs[0][0]], '\n') + 1
		left := strings.Trim(string(js[line:refs[0][0]]), " \t")
		prefix := string(js[refs[0][0]:refs[0][1]])
		ref := strings.TrimSpace(string(js[refs[0][1]:]))
		if left == "" && strings.HasPrefix(prefix, "//") && strings.Contains(prefix, "sourceMappingURL") && strings.TrimPrefix(ref, "./") == name+".map" {
			return js[:line], js[line:], nil
		}
	}
	return nil, nil, fmt.Errorf("expected one final sourceMappingURL line naming %q, or no source URL directive", name+".map")
}

// Reject duplicate top-level keys before inspecting stamps. Unmarshalling into
// a Go map directly would silently select the last of two conflicting IDs.
func mapFields(sm []byte) (map[string]json.RawMessage, error) {
	if !utf8.Valid(sm) || !json.Valid(sm) {
		return nil, errors.New("expected a UTF-8 JSON source map")
	}
	d := json.NewDecoder(bytes.NewReader(sm))
	t, err := d.Token()
	if err != nil || t != json.Delim('{') {
		return nil, errors.New("expected a source map object")
	}
	fields := map[string]json.RawMessage{}
	for d.More() {
		t, err := d.Token()
		if err != nil {
			return nil, err
		}
		key, ok := t.(string)
		if !ok {
			return nil, errors.New("expected a source map property name")
		}
		if _, ok := fields[key]; ok {
			return nil, fmt.Errorf("duplicate map property %q", key)
		}
		var v json.RawMessage
		if err := d.Decode(&v); err != nil {
			return nil, err
		}
		fields[key] = v
	}
	return fields, nil
}

// Check element types without decoding and retaining all original sources in
// sourcesContent. mapFields already checked that the complete JSON is valid.
type mapString struct{ null bool }

func (v *mapString) UnmarshalJSON(b []byte) error {
	v.null = bytes.Equal(b, []byte("null"))
	if v.null || b[0] == '"' {
		return nil
	}
	return errors.New("expected a string or null")
}

func validStringList(raw json.RawMessage, nullable bool) bool {
	var values []mapString
	return json.Unmarshal(raw, &values) == nil && values != nil && (nullable || !slices.Contains(values, mapString{null: true}))
}

func checkMapLayout(fields map[string]json.RawMessage) error {
	if fields["x_hermes_function_offsets"] != nil {
		return errors.New("cannot prepare Hermes source maps")
	}
	if string(fields["version"]) != "3" || fields["sections"] != nil || !validStringList(fields["sources"], true) || !bytes.HasPrefix(fields["mappings"], []byte(`"`)) {
		return errors.New("expected a regular version 3 map with sources and string mappings, not an indexed map")
	}
	if v := fields["names"]; v != nil && !validStringList(v, false) {
		return errors.New("map names must be an array of strings")
	}
	if v := fields["sourcesContent"]; v != nil && !validStringList(v, true) {
		return errors.New("map sourcesContent must be an array of strings or null entries")
	}
	if v := fields["sourceRoot"]; v != nil && v[0] != '"' && !bytes.Equal(v, []byte("null")) {
		return errors.New("map sourceRoot must be a string or null")
	}
	if v := fields["ignoreList"]; v != nil {
		var indices []*uint32
		if json.Unmarshal(v, &indices) != nil || indices == nil || slices.Contains(indices, nil) {
			return errors.New("map ignoreList must be an array of source indices")
		}
	}
	return nil
}

// stampPair returns nil outputs for an already prepared pair. Keep every
// original byte (including JSON whitespace) so verification needs no sidecar.
func stampPair(path string, js, sm []byte) ([]byte, []byte, error) {
	name := filepath.Base(path)
	body, tail, err := splitBundle(name, js)
	if err != nil {
		return nil, nil, err
	}
	fields, err := mapFields(sm)
	if err != nil {
		return nil, nil, err
	}
	if err := checkMapLayout(fields); err != nil {
		return nil, nil, err
	}
	if v := fields["file"]; v != nil {
		var file string
		if json.Unmarshal(v, &file) != nil || strings.TrimPrefix(file, "./") != name {
			return nil, nil, fmt.Errorf("map file property does not name %q", name)
		}
	}
	if fields["debugId"] != nil {
		return nil, nil, errors.New("foreign map debugId; rebuild the unstamped pair")
	}
	end := bytes.LastIndexByte(sm, '}')
	if v, ok := fields["debug_id"]; ok {
		var id string
		if json.Unmarshal(v, &id) != nil || len(id) != 36 {
			return nil, nil, errors.New("invalid map debug_id; rebuild the unstamped pair")
		}
		origBody, okJS := bytes.CutSuffix(body, registration(id))
		before, okMap := bytes.CutSuffix(sm[:end], mapStamp(id))
		if !okJS || !okMap || idDirective.Match(origBody) || pairID(slices.Concat(origBody, tail), slices.Concat(before, sm[end:])) != id {
			return nil, nil, errors.New("inconsistent or foreign Debug ID; rebuild both files from the same unstamped build")
		}
		return nil, nil, nil
	}
	if idDirective.Match(body) {
		return nil, nil, errors.New("JavaScript already has a Debug ID; rebuild the unstamped pair")
	}
	id := pairID(js, sm)
	return slices.Concat(body, registration(id), tail), slices.Concat(sm[:end], mapStamp(id), sm[end:]), nil
}
