package pages

import (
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
and pull do not carry them: use these commands.`,
		Example: `  gcx pages drafts speaker-notes get --dir ./q3-review
  gcx pages drafts speaker-notes update --dir ./q3-review --file notes.json`,
	}
	agent.MarkExperimental(cmd)
	cmd.AddCommand(newNotesGetCommand(loader), newNotesUpdateCommand(loader))
	return cmd
}

// draftLink reads the directory's link and requires a draft: notes live
// with the draft, which a pulled page gets at its first push.
func draftLink(dir string) (*clientpages.Link, error) {
	link, err := clientpages.ReadLink(dir)
	if err != nil {
		return nil, err
	}
	if link.ChatID == "" || link.PageID == "" {
		return nil, fmt.Errorf("%s has no draft yet; run gcx pages drafts push --dir %s first, which builds one from the page", dir, dir)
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
			link, err := draftLink(opts.Dir)
			if err != nil {
				return err
			}
			client, err := newClient(cmd, loader)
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

	File  string
	Prune bool
}

func (o *notesUpdateOpts) setup(flags *pflag.FlagSet) {
	o.dirOpts.setup(flags, renderNotesUpdate)
	flags.StringVar(&o.File, "file", "", "JSON file mapping slide IDs to notes, such as {\"intro\": \"Welcome\"}; \"-\" reads standard input (required)")
	flags.BoolVar(&o.Prune, "prune", false, "Also clear the notes of slides the file leaves out. Default: slides left out keep their notes")
}

func (o *notesUpdateOpts) Validate() error {
	if o.File == "" {
		return errors.New("--file is required; try --file notes.json")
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
	notes := map[string]string{}
	if err := json.Unmarshal(data, &notes); err != nil {
		return nil, fmt.Errorf("%s must be a JSON object of slide ID to note text, such as {\"intro\": \"Welcome\"}: %w", name, err)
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
		switch {
		case text == current[id]:
			change.Unchanged = append(change.Unchanged, id)
		case text == "":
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

Limits: 200 slides with notes, 4,000 characters per slide, and slide IDs of 1
to 64 letters, digits, underscores, dots or hyphens.`,
		Args: cobra.NoArgs,
		Example: `  gcx pages drafts speaker-notes update --dir ./q3-review --file notes.json
  gcx pages drafts speaker-notes update --dir ./q3-review --file notes.json --prune`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return usageError(cmd, err)
			}
			file, err := readNotesFile(opts.File, cmd.InOrStdin())
			if err != nil {
				return usageError(cmd, err)
			}
			link, err := draftLink(opts.Dir)
			if err != nil {
				return err
			}
			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			current, err := client.SpeakerNotes(cmd.Context(), link.ChatID, link.PageID)
			if err != nil {
				return err
			}
			change := planNotes(current, file, opts.Prune)
			if err := sendNotes(cmd, client, link, change.send); err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), newNotesUpdateResult(link.PageID, change))
		},
	}
	agent.MarkExperimental(cmd)
	opts.setup(cmd.Flags())
	return cmd
}

// sendNotes writes the changed slides, at most a request's worth at a time;
// it sends nothing when no note changes.
func sendNotes(cmd *cobra.Command, client *clientpages.Client, link *clientpages.Link, send map[string]string) error {
	ids := make([]string, 0, len(send))
	for id := range send {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for batch := range slices.Chunk(ids, clientpages.MaxNoteSlides) {
		part := make(map[string]string, len(batch))
		for _, id := range batch {
			part[id] = send[id]
		}
		if err := client.SetSpeakerNotes(cmd.Context(), link.ChatID, link.PageID, part); err != nil {
			return err
		}
	}
	return nil
}
