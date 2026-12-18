package assistant

import (
	"errors"
	"fmt"

	"github.com/grafana/gcx/internal/assistant"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func conversationCommand(configOpts *providers.ConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "conversation",
		Short: "Read Grafana Assistant conversations",
		Long:  "Fetch conversation metadata and message history without sending a new prompt.",
	}

	cmd.AddCommand(conversationListCommand(configOpts))
	cmd.AddCommand(conversationGetCommand(configOpts))
	return cmd
}

type conversationListOpts struct {
	IO              cmdio.Options
	source          string
	limit           int
	offset          int
	includeArchived bool
	archivedOnly    bool
	timeout         int
}

func (o *conversationListOpts) Validate() error {
	if err := o.IO.Validate(); err != nil {
		return err
	}
	if o.timeout <= 0 {
		return errors.New("--timeout must be positive")
	}
	if o.limit < 0 {
		return errors.New("--limit must not be negative")
	}
	if o.offset < 0 {
		return errors.New("--offset must not be negative")
	}
	if o.includeArchived && o.archivedOnly {
		return errors.New("cannot use both --include-archived and --archived-only flags")
	}
	return nil
}

func (o *conversationListOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec("table", &assistant.ConversationListCodec{})
	o.IO.RegisterCustomCodec("wide", &assistant.ConversationListCodec{Wide: true})
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
	flags.StringVar(&o.source, "source", assistant.DefaultConversationSources, `Filter by conversation source. Use "all" for every source, or a comma-separated list (e.g. "assistant,cli").`)
	flags.IntVar(&o.limit, "limit", 15, "Maximum number of conversations to return")
	flags.IntVar(&o.offset, "offset", 0, "Number of conversations to skip (for pagination)")
	flags.BoolVar(&o.includeArchived, "include-archived", false, "Include archived conversations")
	flags.BoolVar(&o.archivedOnly, "archived-only", false, "Show only archived conversations")
	flags.IntVar(&o.timeout, "timeout", 60, "HTTP timeout in seconds")
}

func conversationListCommand(configOpts *providers.ConfigLoader) *cobra.Command {
	opts := &conversationListOpts{}

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List Grafana Assistant conversations",
		Long: `List the conversations you can access, most recently updated first.

Use this to discover conversation IDs, then pull a transcript with
'gcx assistant conversation get' or continue one with
'gcx assistant prompt --context-id'. Continuing an AI SDK conversation requires
a supported server and an OAuth connection with the default agent. Open
shared or unsupported conversations in Grafana.`,
		Args: cobra.NoArgs,
		Example: `  gcx assistant conversation list
  gcx assistant conversation list --source assistant --limit 25
  gcx assistant conversation list -o json`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}

			clientOpts, err := ResolveClientOptions(cmd.Context(), configOpts, opts.timeout, assistant.DefaultAgentID)
			if err != nil {
				return err
			}
			client := assistant.New(clientOpts)

			chats, err := client.ListChats(cmd.Context(), assistant.ListChatsOptions{
				Source:          opts.source,
				Limit:           opts.limit,
				Offset:          opts.offset,
				IncludeArchived: opts.includeArchived,
				ArchivedOnly:    opts.archivedOnly,
			})
			if err != nil {
				return fmt.Errorf("failed to list conversations: %w", err)
			}

			return opts.IO.Encode(cmd.OutOrStdout(), chats)
		},
	}

	opts.setup(cmd.Flags())
	return cmd
}

type conversationGetOpts struct {
	IO      cmdio.Options
	timeout int
}

func (o *conversationGetOpts) Validate() error {
	if err := o.IO.Validate(); err != nil {
		return err
	}
	if o.timeout <= 0 {
		return errors.New("--timeout must be positive")
	}
	return nil
}

func (o *conversationGetOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec("text", &assistant.ConversationTextCodec{})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
	flags.IntVar(&o.timeout, "timeout", 60, "HTTP timeout in seconds")
}

func conversationGetCommand(configOpts *providers.ConfigLoader) *cobra.Command {
	opts := &conversationGetOpts{}

	cmd := &cobra.Command{
		Use:   "get <id-or-url>",
		Short: "Get a conversation transcript",
		Long: `Fetch conversation metadata and message history by conversation ID or shared URL.

AI SDK conversations include the server-visible main thread. Shared conversations
are read-only snapshots in this workflow; transcript retrieval does not establish
that a conversation can be continued with 'gcx assistant prompt --context-id'.`,
		Args: func(cmd *cobra.Command, args []string) error {
			if err := cobra.ExactArgs(1)(cmd, args); err != nil {
				return err
			}
			_, err := assistant.ParseConversationReference(args[0])
			return err
		},
		Example: `  gcx assistant conversation get 295a674f-3a3d-44e8-9166-3f8054409f65
  gcx assistant conversation get 295a674f-3a3d-44e8-9166-3f8054409f65 -o json
  gcx assistant conversation get 'https://example.grafana.net/a/grafana-assistant-app/chats/shared/295a674f-3a3d-44e8-9166-3f8054409f65'`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}
			ref, err := assistant.ParseConversationReference(args[0])
			if err != nil {
				return err
			}

			clientOpts, err := ResolveClientOptions(cmd.Context(), configOpts, opts.timeout, assistant.DefaultAgentID)
			if err != nil {
				return err
			}
			if err := ref.ValidateGrafanaURL(clientOpts.GrafanaURL); err != nil {
				return err
			}
			client := assistant.New(clientOpts)

			transcript, err := client.GetConversation(cmd.Context(), ref)
			if err != nil {
				return fmt.Errorf("failed to fetch conversation: %w", err)
			}
			return opts.IO.Encode(cmd.OutOrStdout(), *transcript)
		},
	}

	opts.setup(cmd.Flags())
	return cmd
}
