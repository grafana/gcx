package pages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/grafana/gcx/internal/agent"
	clientpages "github.com/grafana/gcx/internal/assistant/pages"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func newSpeakerNotesCommand(loader *providers.ConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "speaker-notes",
		Short: "Read and write a Grafana Page deck's presenter notes.",
		Long: `Presenter notes belong to a slide deck page, by slide ID. They are stored
with the draft and shared with its published page, so notes written here show
in the published page's presenter view straight away, without a publish. push
and pull do not carry them: use these commands. With another stack's
context, they read and write the notes of the page's copy there, and update
--from-context brings the page's notes to that copy.`,
		Example: `  gcx pages drafts speaker-notes get --dir ./q3-review
  gcx pages drafts speaker-notes update --dir ./q3-review --file notes.json
  gcx pages drafts speaker-notes update --dir ./q3-review --from-context production --context staging`,
	}
	agent.MarkExperimental(cmd)
	cmd.AddCommand(newNotesGetCommand(loader), newNotesUpdateCommand(loader))
	return cmd
}

// draftLink reads the directory's link and returns its draft on the
// client's stack: notes live with the draft, which a pulled page gets at its
// first push, and a copy on another stack at the first push with its context.
func draftLink(client *clientpages.Client, dir string) (*clientpages.Link, error) {
	root, err := clientpages.ReadLink(dir)
	if err != nil {
		return nil, err
	}
	link, err := client.Draft(root)
	if err != nil {
		return nil, fmt.Errorf("%w (gcx pages drafts push --dir %s)", err, dir)
	}
	return link, nil
}

// notesResult is a draft's notes by slide ID.
type notesResult struct {
	PageID string            `json:"pageId"`
	Notes  map[string]string `json:"notes"`
}

func writeNotes(w io.Writer, notes map[string]string) {
	ids := make([]string, 0, len(notes))
	for id := range notes {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		fmt.Fprintf(w, "\n[%s]\n%s\n", id, strings.TrimRight(notes[id], "\n"))
	}
}

func renderNotes(w io.Writer, value any) error {
	r, ok := value.(notesResult)
	if !ok {
		return errors.New("invalid data type for speaker notes")
	}
	if len(r.Notes) == 0 {
		_, err := fmt.Fprintln(w, "No speaker notes.")
		return err
	}
	fmt.Fprintf(w, "Speaker notes for %d slide(s):\n", len(r.Notes))
	writeNotes(w, r.Notes)
	return nil
}

func newNotesGetCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &dirOpts{}
	cmd := &cobra.Command{
		Use:   "get",
		Short: "Read a draft's speaker notes.",
		Long:  "Read the presenter notes of the draft in --dir, by slide ID. The published page shares them. A slide without notes is left out.",
		Args:  cobra.NoArgs,
		Example: `  gcx pages drafts speaker-notes get --dir ./q3-review
  gcx pages drafts speaker-notes get --dir ./q3-review -o json > notes.json`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return usageError(cmd, err)
			}
			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			link, err := draftLink(client, opts.Dir)
			if err != nil {
				return err
			}
			notes, err := client.SpeakerNotes(cmd.Context(), link.ChatID, link.PageID)
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), notesResult{PageID: link.PageID, Notes: notes})
		},
	}
	agent.MarkExperimental(cmd)
	opts.setup(cmd.Flags(), renderNotes)
	return cmd
}

type notesUpdateOpts struct {
	dirOpts

	File        string
	FromContext string
	Prune       bool
}

func (o *notesUpdateOpts) setup(flags *pflag.FlagSet) {
	o.dirOpts.setup(flags, renderNotesUpdate)
	flags.StringVar(&o.File, "file", "", "JSON file mapping slide IDs to notes, such as {\"intro\": \"Welcome\"}; \"-\" reads standard input")
	flags.StringVar(&o.FromContext, "from-context", "", "Instead of --file, the notes of the directory's page on this context's stack, such as the stack it was pulled from")
	flags.BoolVar(&o.Prune, "prune", false, "Also clear the notes of slides the file, or the other stack, leaves out. Default: slides left out keep their notes")
}

func (o *notesUpdateOpts) Validate() error {
	switch {
	case o.File == "" && o.FromContext == "":
		return errors.New("--file or --from-context is required; try --file notes.json")
	case o.File != "" && o.FromContext != "":
		return errors.New("--file and --from-context are mutually exclusive")
	}
	return o.dirOpts.Validate()
}

// readNotesFile reads a {slideId: text} map and checks it against the Pages
// API's limits.
func readNotesFile(name string, stdin io.Reader) (map[string]string, error) {
	var data []byte
	var err error
	if name == "-" {
		data, err = io.ReadAll(stdin)
	} else {
		data, err = os.ReadFile(name)
	}
	if err != nil {
		return nil, err
	}
	// A null decodes to an empty map or a nil entry, which would read as a
	// request to change nothing or to clear a slide; refuse both.
	var raw map[string]*string
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("%s must be a JSON object of slide ID to note text, such as {\"intro\": \"Welcome\"}: %w", name, err)
	}
	if raw == nil {
		return nil, fmt.Errorf("%s is null; it must be a JSON object of slide ID to note text, such as {\"intro\": \"Welcome\"}", name)
	}
	notes := make(map[string]string, len(raw))
	for id, text := range raw {
		if text == nil {
			return nil, fmt.Errorf("%s: the note for slide %q is null; use a string, or \"\" to clear the slide's notes", name, id)
		}
		notes[id] = *text
	}
	if err := clientpages.ValidateSpeakerNotes(notes); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return notes, nil
}

// notesChange is what an update does to a draft's notes.
type notesChange struct {
	Set       []string `json:"set"`
	Cleared   []string `json:"cleared"`
	Unchanged []string `json:"unchanged"`
	// send is what goes to the stack: only the slides that change.
	send map[string]string
}

// planNotes compares the file's notes with the draft's current ones. A
// slide's note is set when it differs, cleared when "" replaces one, and
// unchanged otherwise; with prune, slides the file leaves out are cleared.
func planNotes(current, file map[string]string, prune bool) notesChange {
	change := notesChange{Set: []string{}, Cleared: []string{}, Unchanged: []string{}, send: map[string]string{}}
	for id, text := range file {
		switch text {
		case current[id]:
			change.Unchanged = append(change.Unchanged, id)
		case "":
			change.Cleared = append(change.Cleared, id)
			change.send[id] = ""
		default:
			change.Set = append(change.Set, id)
			change.send[id] = text
		}
	}
	if prune {
		for id, text := range current {
			if _, listed := file[id]; !listed && text != "" {
				change.Cleared = append(change.Cleared, id)
				change.send[id] = ""
			}
		}
	}
	slices.Sort(change.Set)
	slices.Sort(change.Cleared)
	slices.Sort(change.Unchanged)
	return change
}

// notesUpdateResult is an update in the shared mutation shape.
type notesUpdateResult struct {
	cmdio.SingleMutation
	notesChange
}

func newNotesUpdateResult(pageID string, change notesChange) notesUpdateResult {
	return notesUpdateResult{
		SingleMutation: mutation("updated", cmdio.MutationTarget{Kind: pageKind, ID: pageID}, len(change.send) > 0),
		notesChange:    change,
	}
}

func renderNotesUpdate(w io.Writer, value any) error {
	r, ok := value.(notesUpdateResult)
	if !ok {
		return errors.New("invalid data type for speaker notes update")
	}
	if !*r.Changed {
		_, err := fmt.Fprintf(w, "Nothing to change: the notes of %d slide(s) already match.\n", len(r.Unchanged))
		return err
	}
	_, err := fmt.Fprintf(w, "Speaker notes: %d set, %d cleared, %d unchanged.\n", len(r.Set), len(r.Cleared), len(r.Unchanged))
	return err
}

func newNotesUpdateCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &notesUpdateOpts{}
	cmd := &cobra.Command{
		Use:   "update",
		Short: "Write a draft's speaker notes.",
		Long: `Write presenter notes for the slides a JSON file names, such as
{"intro": "Welcome everyone", "demo": ""}. Slides the file leaves out keep
their notes, and "" clears a slide's notes; --prune clears the slides the file
leaves out too. The published page shares the draft's notes, so a change shows
in its presenter view without a publish. Whoever saves last wins: update does
not merge with notes someone else changes meanwhile.

With --from-context instead of --file, the notes come from the directory's
page on that context's stack: its draft, or for a page pulled but not pushed
there, its published page. Push copies a page to another stack without its
notes; run update --from-context with the page's own stack after that first
push, and again when the notes change.

Limits: 200 slides with notes, 4,000 characters per slide, and slide IDs of 1
to 64 letters, digits, underscores, dots or hyphens.`,
		Args: cobra.NoArgs,
		Example: `  gcx pages drafts speaker-notes update --dir ./q3-review --file notes.json
  gcx pages drafts speaker-notes update --dir ./q3-review --file notes.json --prune
  gcx pages drafts speaker-notes update --dir ./q3-review --from-context production --context staging`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return usageError(cmd, err)
			}
			if opts.FromContext != "" {
				return updateNotesFromContext(cmd, loader, opts)
			}
			file, err := readNotesFile(opts.File, cmd.InOrStdin())
			if err != nil {
				return usageError(cmd, err)
			}
			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			link, err := draftLink(client, opts.Dir)
			if err != nil {
				return err
			}
			change, err := writeDraftNotes(cmd.Context(), client, link, file, opts.Prune)
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), newNotesUpdateResult(link.PageID, change))
		},
	}
	agent.MarkExperimental(cmd)
	opts.setup(cmd.Flags())
	return cmd
}

// sendNotes writes the changed slides in requests of at most a request's
// worth, clearing slides before setting any, so a page never holds more than
// its cap of slides with notes in between (a prune that swaps 200 old slides
// for 200 new ones). It sends nothing when no note changes. When a request
// fails after earlier ones landed, the error names the slides already written.
func sendNotes(ctx context.Context, write func(context.Context, map[string]string) error, send map[string]string) error {
	var clears, sets []string
	for id, text := range send {
		if text == "" {
			clears = append(clears, id)
		} else {
			sets = append(sets, id)
		}
	}
	slices.Sort(clears)
	slices.Sort(sets)
	ids := slices.Concat(clears, sets)
	var landed []string
	for batch := range slices.Chunk(ids, clientpages.MaxNoteSlides) {
		part := make(map[string]string, len(batch))
		for _, id := range batch {
			part[id] = send[id]
		}
		if err := write(ctx, part); err != nil {
			if len(landed) == 0 {
				return err
			}
			return fmt.Errorf("partial write: %d of %d slides were written before this request failed (written: %s; the rest are not): %w", len(landed), len(ids), strings.Join(landed, ", "), err)
		}
		landed = append(landed, batch...)
	}
	return nil
}

// writeDraftNotes makes the draft's notes match notes: the slides it names,
// and with prune, no others.
func writeDraftNotes(ctx context.Context, client *clientpages.Client, link *clientpages.Link, notes map[string]string, prune bool) (notesChange, error) {
	current, err := client.SpeakerNotes(ctx, link.ChatID, link.PageID)
	if err != nil {
		return notesChange{}, err
	}
	change := planNotes(current, notes, prune)
	write := func(ctx context.Context, part map[string]string) error {
		return client.SetSpeakerNotes(ctx, link.ChatID, link.PageID, part)
	}
	return change, sendNotes(ctx, write, change.send)
}

// copyNotes reads the directory's notes from one stack and writes them to
// its draft on another.
func copyNotes(ctx context.Context, from, to *clientpages.Client, dir string, prune bool) (*clientpages.Link, notesChange, error) {
	root, err := clientpages.ReadLink(dir)
	if err != nil {
		return nil, notesChange{}, err
	}
	sameStack := errors.New("--from-context names this context's stack; name the stack to copy the notes from")
	if from.SameStack(to) {
		return nil, notesChange{}, sameStack
	}
	source, err := from.Stack(root)
	if err != nil {
		// Stack's message tells you to push with the active context; here
		// it is --from-context that names a stack without the page.
		return nil, notesChange{}, fmt.Errorf("--from-context's stack %s has neither this directory's page, which is on %s, nor a copy of it; name the context of a stack the page is on", from.Host(), root.Grafana)
	}
	target, err := to.Draft(root)
	if err != nil {
		return nil, notesChange{}, fmt.Errorf("%w (gcx pages drafts push --dir %s)", err, dir)
	}
	// A link that names no stack is on every stack, so both resolve to it.
	if source == target {
		return nil, notesChange{}, sameStack
	}
	notes, err := from.PageNotes(ctx, root)
	if err != nil {
		return nil, notesChange{}, err
	}
	change, err := writeDraftNotes(ctx, to, target, notes, prune)
	return target, change, err
}

// updateNotesFromContext writes the directory's notes on the stack of
// --from-context to its draft on this context's stack.
func updateNotesFromContext(cmd *cobra.Command, loader *providers.ConfigLoader, opts *notesUpdateOpts) error {
	to, err := newClient(cmd, loader)
	if err != nil {
		return err
	}
	fromLoader := providers.ConfigLoader{}
	if loader != nil {
		fromLoader = *loader
	}
	fromLoader.SetContextName(opts.FromContext)
	// GRAFANA_* variables describe the active context, so --from-context
	// loads as stored: GRAFANA_TOKEN must not reach the other stack.
	fromCfg, err := fromLoader.LoadStoredGrafanaConfig(cmd.Context())
	if err != nil {
		return err
	}
	from, err := clientFor(fromCfg)
	if err != nil {
		return err
	}
	target, change, err := copyNotes(cmd.Context(), from, to, opts.Dir, opts.Prune)
	if err != nil {
		return err
	}
	return opts.IO.Encode(cmd.OutOrStdout(), newNotesUpdateResult(target.PageID, change))
}
