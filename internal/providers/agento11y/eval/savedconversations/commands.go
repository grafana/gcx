package savedconversations

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/providers/agento11y/agento11yhttp"
	"github.com/grafana/gcx/internal/providers/agento11y/commandutil"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func newClient(cmd *cobra.Command, loader *providers.ConfigLoader) (*Client, error) {
	base, err := agento11yhttp.NewClientFromCommand(cmd, loader)
	if err != nil {
		return nil, err
	}
	return NewClient(base), nil
}

// Commands returns the saved-conversations command group.
func Commands(loader *providers.ConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "saved-conversations",
		Short: "Bookmark live conversations as fixed inputs for evaluation runs.",
	}
	cmd.AddCommand(
		newListCommand(loader),
		newGetCommand(loader),
		newSaveCommand(loader),
		newCreateCommand(loader),
		newDeleteCommand(loader),
		newCollectionsCommand(loader),
	)
	return cmd
}

// --- list ---

type listOpts struct {
	IO     cmdio.Options
	Source string
	Limit  int64
}

func (o *listOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterTable(&o.IO, Table())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
	flags.StringVar(&o.Source, "source", "", "Filter by source (telemetry or manual)")
	flags.Int64Var(&o.Limit, "limit", 50, "Maximum number of saved conversations to return (0 for no limit)")
}

func newListCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &listOpts{}
	cmd := &cobra.Command{
		Use: "list",
		Example: `  # List saved conversations.
  gcx agento11y saved-conversations list

  # Only manually created ones, at most 20.
  gcx agento11y saved-conversations list --source manual --limit 20`,
		Short: "List saved conversations.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			if err := agento11yhttp.ValidateLimit(cmd, opts.Limit); err != nil {
				return err
			}
			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			items, err := client.List(cmd.Context(), opts.Source, int(opts.Limit))
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), items)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// --- get ---

type getOpts struct {
	IO cmdio.Options
}

func (o *getOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("yaml")
	o.IO.BindFlags(flags)
}

func newGetCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &getOpts{}
	cmd := &cobra.Command{
		Use:   "get <saved-id>",
		Short: "Get a single saved conversation.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			sc, err := client.Get(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), sc)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// --- save ---

type saveOpts struct {
	IO      cmdio.Options
	SavedID string
	Name    string
	Tags    []string
}

func (o *saveOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("json")
	o.IO.BindFlags(flags)
	flags.StringVar(&o.SavedID, "saved-id", "", "Bookmark ID; defaults to saved-<conversation-id>")
	flags.StringVar(&o.Name, "name", "", "Human-readable name for the bookmark (required)")
	flags.StringArrayVar(&o.Tags, "tag", nil, "Tag in key=value form (repeatable)")
}

func (o *saveOpts) Validate() error {
	if strings.TrimSpace(o.Name) == "" {
		return errors.New("--name is required")
	}
	return o.IO.Validate()
}

func parseTags(raw []string) (map[string]string, error) {
	tags := make(map[string]string, len(raw))
	for _, t := range raw {
		k, v, ok := strings.Cut(t, "=")
		if !ok {
			return nil, fmt.Errorf("invalid --tag %q: expected key=value", t)
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if k == "" {
			return nil, fmt.Errorf("invalid --tag %q: empty key", t)
		}
		tags[k] = v
	}
	return tags, nil
}

func newSaveCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &saveOpts{}
	cmd := &cobra.Command{
		Use:   "save <conversation-id>",
		Short: "Bookmark an existing live conversation as a saved conversation.",
		Long: `Bookmark a live conversation surfaced by gcx agento11y conversations.
By default the bookmark ID is derived as saved-<conversation-id>, matching the
plugin UI; pass --saved-id to override.`,
		Example: `  # Bookmark with the default saved ID.
  gcx agento11y saved-conversations save conv-123 --name "Regression seed"

  # Bookmark with tags.
  gcx agento11y saved-conversations save conv-123 --name "Regression seed" --tag suite=checkout --tag priority=high`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}
			tags, err := parseTags(opts.Tags)
			if err != nil {
				return err
			}
			conversationID := args[0]
			savedID := opts.SavedID
			if savedID == "" {
				savedID = "saved-" + conversationID
			}

			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			sc, err := client.Save(cmd.Context(), &SaveRequest{
				SavedID:        savedID,
				ConversationID: conversationID,
				Name:           opts.Name,
				Tags:           tags,
			})
			if err != nil {
				return err
			}
			cmdio.Success(cmd.ErrOrStderr(), "Saved conversation %s", sc.SavedID)
			return opts.IO.Encode(cmd.OutOrStdout(), sc)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// --- delete ---

type deleteOpts struct {
	IO    cmdio.Options
	Force bool
}

func (o *deleteOpts) setup(flags *pflag.FlagSet) {
	flags.BoolVar(&o.Force, "force", false, "Skip confirmation prompt")
	// The delete result is a BatchMutation document through the codec
	// system: the human text default stays silent (per-id receipts go to
	// stderr, as they always have); agent mode and explicit -o json/yaml
	// get the structured document.
	o.IO.RegisterCustomCodec("text", commandutil.SilentTextCodec{})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
}

func newDeleteCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &deleteOpts{}
	cmd := &cobra.Command{
		Use:   "delete SAVED-ID...",
		Short: "Delete saved conversations.",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			proceed, err := providers.ConfirmDestructive(cmd.InOrStdin(), cmd.ErrOrStderr(), opts.Force,
				fmt.Sprintf("Delete %d saved conversation(s)?", len(args)))
			if err != nil {
				return err
			}
			if !proceed {
				return nil
			}

			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			return runDelete(cmd.OutOrStdout(), cmd.ErrOrStderr(), opts, args, func(id string) error {
				return client.Delete(cmd.Context(), id)
			})
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// runDelete performs the delete loop and writes the result document. Split
// from RunE so the output contract is testable without a live plugin API.
func runDelete(stdout, stderr io.Writer, opts *deleteOpts, ids []string, del func(id string) error) error {
	return commandutil.RunBatchDelete(stdout, stderr, &opts.IO,
		"saved-conversation", "Deleted saved conversation %s", "deleting saved conversation %s", ids, del)
}

// --- collections (reverse lookup) ---

type collectionsOpts struct {
	IO cmdio.Options
}

func (o *collectionsOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterTable(&o.IO, CollectionsTable())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
}

func newCollectionsCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &collectionsOpts{}
	cmd := &cobra.Command{
		Use:   "collections <saved-id>",
		Short: "List collections that contain a saved conversation.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			items, err := client.ListCollections(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), items)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// --- table codecs ---

func Table() cmdio.Table[SavedConversation] {
	return cmdio.Table[SavedConversation]{Columns: []cmdio.Column[SavedConversation]{
		{Header: "SAVED ID", Content: func(r SavedConversation) string { return r.SavedID }},
		{Header: "NAME", Content: func(r SavedConversation) string { return agento11yhttp.Truncate(r.Name, 40) }},
		{Header: "CONVERSATION", Content: func(r SavedConversation) string { return r.ConversationID }},
		{Header: "SOURCE", Content: func(r SavedConversation) string { return cmdio.OrDash(r.Source) }},
		{Header: "GENS", Content: func(r SavedConversation) string { return strconv.Itoa(r.GenerationCount) }},
		{Header: "SAVED BY", Visible: cmdio.WideOnly, Content: func(r SavedConversation) string { return cmdio.OrDash(r.SavedBy) }},
		{Header: "CREATED AT", Visible: cmdio.WideOnly, Content: func(r SavedConversation) string { return agento11yhttp.FormatTime(r.CreatedAt) }},
	}}
}

func CollectionsTable() cmdio.Table[CollectionRef] {
	return cmdio.Table[CollectionRef]{Columns: []cmdio.Column[CollectionRef]{
		{Header: "COLLECTION ID", Content: func(r CollectionRef) string { return r.CollectionID }},
		{Header: "NAME", Content: func(r CollectionRef) string { return r.Name }},
		{Header: "MEMBERS", Content: func(r CollectionRef) string { return strconv.Itoa(r.MemberCount) }},
		{Header: "DESCRIPTION", Visible: cmdio.WideOnly, Content: func(r CollectionRef) string { return agento11yhttp.Truncate(r.Description, 40) }},
		{Header: "CREATED BY", Visible: cmdio.WideOnly, Content: func(r CollectionRef) string { return cmdio.OrDash(r.CreatedBy) }},
		{Header: "CREATED AT", Visible: cmdio.WideOnly, Content: func(r CollectionRef) string { return agento11yhttp.FormatTime(r.CreatedAt) }},
	}}
}
