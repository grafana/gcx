// Package modelcards reads the model catalog (provider, limits and catalog
// pricing) behind Agent Observability.
package modelcards

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/providers/agento11y/agento11yhttp"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const staleWarning = "The model catalog is stale; prices and limits may be out of date."

func newClient(cmd *cobra.Command, loader *providers.ConfigLoader) (*Client, error) {
	base, err := agento11yhttp.NewClientFromCommand(cmd, loader)
	if err != nil {
		return nil, err
	}
	return NewClient(base), nil
}

// Commands returns the model-cards command group: read-only catalog lookup,
// separate from tenant pricing in model-rates.
func Commands(loader *providers.ConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "model-cards",
		Short: "Read model catalog metadata, not tenant-negotiated prices.",
		Long: `Read the public model catalog: provider, context limits, modalities and catalog pricing.

Catalog prices are not your negotiated rates. Use 'gcx agento11y model-rates resolve' for the price that applies to your tenant.`,
	}
	cmd.AddCommand(
		newGetCommand(loader),
		newListCommand(loader),
	)
	return cmd
}

// --- get ---

type getOpts struct {
	IO            cmdio.Options
	Source        string
	SourceModelID string
}

func (o *getOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("json")
	o.IO.BindFlags(flags)
	flags.StringVar(&o.Source, "source", "", "Catalog source, used with --source-model-id instead of a model key")
	flags.StringVar(&o.SourceModelID, "source-model-id", "", "The source's own model ID, used with --source instead of a model key")
}

// Validate checks the flags and argument. A model key and a source pair are
// alternatives, so exactly one is required.
func (o *getOpts) Validate(cmd *cobra.Command, args []string) error {
	if err := o.IO.Validate(); err != nil {
		return err
	}
	hasKey := len(args) > 0 && strings.TrimSpace(args[0]) != ""
	source := strings.TrimSpace(o.Source)
	sourceModelID := strings.TrimSpace(o.SourceModelID)

	switch {
	case hasKey && (source != "" || sourceModelID != ""):
		return gcxerrors.NewCommandUsageError(cmd, "give either a model key or --source with --source-model-id, not both", nil)
	case hasKey:
		return nil
	case source != "" && sourceModelID != "":
		return nil
	case source != "" || sourceModelID != "":
		return gcxerrors.NewCommandUsageError(cmd, "--source and --source-model-id must be given together", nil)
	default:
		return gcxerrors.NewCommandUsageError(cmd, "a model key, or --source with --source-model-id, is required", nil)
	}
}

// query builds the lookup for validated flags and arguments.
func (o *getOpts) query(args []string) LookupQuery {
	if len(args) > 0 && strings.TrimSpace(args[0]) != "" {
		return LookupQuery{ModelKey: strings.TrimSpace(args[0])}
	}
	return LookupQuery{Source: strings.TrimSpace(o.Source), SourceModelID: strings.TrimSpace(o.SourceModelID)}
}

func newGetCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &getOpts{}
	cmd := &cobra.Command{
		Use:   "get [model-key]",
		Args:  cobra.MaximumNArgs(1),
		Short: "Look up a canonical model key, including provider and available limits.",
		Long: `Read the model card for a canonical model key such as openai/gpt-4o-mini, or for a catalog source and that source's own model ID.

The result is the card itself. When the catalog reports itself stale, a warning is written to stderr. Missing limits mean unknown, not zero. A failed lookup does not prove the model does not exist.`,
		Example: `  # Look up a model card by canonical key.
  gcx agento11y model-cards get openai/gpt-4o-mini -o json

  # Look up by a catalog source's own model ID.
  gcx agento11y model-cards get --source openrouter --source-model-id openai/gpt-4o-mini`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(cmd, args); err != nil {
				return err
			}

			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}

			result, err := client.Lookup(cmd.Context(), opts.query(args))
			if err != nil {
				return err
			}
			if result.Freshness.Stale {
				cmdio.EmitWarn(cmd.ErrOrStderr(), staleWarning)
			}
			return opts.IO.Encode(cmd.OutOrStdout(), result.Data)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// --- list ---

type listOpts struct {
	IO               cmdio.Options
	Query            string
	Source           string
	Provider         string
	Regex            string
	Sort             string
	Order            string
	FreeOnly         bool
	MinContextLength int
	Limit            int64
}

func (o *listOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterTable(&o.IO, Table())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
	flags.StringVar(&o.Query, "query", "", "Case-insensitive free-text filter on model name, provider and source model ID")
	flags.StringVar(&o.Source, "source", "", "Only cards from this catalog source")
	flags.StringVar(&o.Provider, "provider", "", "Only cards for this provider")
	flags.StringVar(&o.Regex, "regex", "", "Only cards whose model key, name or provider matches this regular expression (case-sensitive; start with (?i) to ignore case)")
	flags.BoolVar(&o.FreeOnly, "free-only", false, "Only free models; --free-only=false is the same as omitting the flag (it does not select paid models)")
	flags.IntVar(&o.MinContextLength, "min-context-length", 0, "Only models with at least this many context tokens")
	flags.StringVar(&o.Sort, "sort", "", "Sort by name (default), provider, prompt_price, context_length or last_seen_at")
	flags.StringVar(&o.Order, "order", "", "Sort order: asc (default) or desc")
	flags.Int64Var(&o.Limit, "limit", 50, "Maximum number of cards to return (0 for no limit)")
}

func (o *listOpts) Validate(cmd *cobra.Command) error {
	if err := o.IO.Validate(); err != nil {
		return err
	}
	for _, f := range []struct{ name, value string }{
		{"query", o.Query}, {"source", o.Source}, {"provider", o.Provider}, {"regex", o.Regex},
	} {
		if cmd.Flags().Changed(f.name) && strings.TrimSpace(f.value) == "" {
			return gcxerrors.NewCommandUsageError(cmd, fmt.Sprintf("--%s cannot be empty", f.name), nil)
		}
	}
	if o.Limit < 0 {
		return gcxerrors.NewCommandUsageError(cmd, "--limit cannot be negative", nil)
	}
	if o.MinContextLength < 0 {
		return gcxerrors.NewCommandUsageError(cmd, "--min-context-length cannot be negative", nil)
	}
	switch strings.ToLower(o.Sort) {
	case "", "name", "provider", "prompt_price", "context_length", "last_seen_at":
	default:
		return gcxerrors.NewCommandUsageError(cmd, fmt.Sprintf("--sort must be one of name, provider, prompt_price, context_length or last_seen_at, got %q", o.Sort), nil)
	}
	switch strings.ToLower(o.Order) {
	case "", "asc", "desc":
	default:
		return gcxerrors.NewCommandUsageError(cmd, fmt.Sprintf("--order must be asc or desc, got %q", o.Order), nil)
	}
	return nil
}

func (o *listOpts) listQuery(flags *pflag.FlagSet) ListQuery {
	q := ListQuery{
		Q:        strings.TrimSpace(o.Query),
		Source:   strings.TrimSpace(o.Source),
		Provider: strings.TrimSpace(o.Provider),
		Regex:    o.Regex,
		Sort:     strings.ToLower(o.Sort),
		Order:    strings.ToLower(o.Order),
		FreeOnly: o.FreeOnly,
	}
	if flags.Changed("min-context-length") {
		q.MinContextLength = &o.MinContextLength
	}
	return q
}

func newListCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &listOpts{}
	cmd := &cobra.Command{
		Use:   "list",
		Args:  cobra.NoArgs,
		Short: "Search the model catalog.",
		Long: `Search the model catalog by text, provider, source, context length or price.

Prices in the table are catalog prices in USD per million tokens, shown as given by the catalog and not as your negotiated rates. A dash means the catalog has no price for that dimension, which is not the same as free.`,
		Example: `  # The first 50 cards.
  gcx agento11y model-cards list

  # OpenAI models with at least a 100k context window, cheapest prompt first.
  gcx agento11y model-cards list --provider openai --min-context-length 100000 --sort prompt_price

  # Every card matching a pattern, with all columns.
  gcx agento11y model-cards list --regex '^openai/gpt-5' --limit 0 -o wide`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(cmd); err != nil {
				return err
			}

			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}

			result, err := client.List(cmd.Context(), opts.listQuery(cmd.Flags()), int(opts.Limit))
			if err != nil {
				return err
			}
			if result.Freshness.Stale {
				cmdio.EmitWarn(cmd.ErrOrStderr(), staleWarning)
			}
			if err := opts.IO.Encode(cmd.OutOrStdout(), result.Cards); err != nil {
				return err
			}
			if result.HasMore {
				// Typed diagnostic, like conversations search: it keeps stderr
				// machine-parseable in agent mode.
				cmdio.EmitWarn(cmd.ErrOrStderr(),
					fmt.Sprintf("Results truncated. %d shown, more available. Raise --limit (0 for no limit) or narrow with --query, --provider, --source or --regex.", len(result.Cards)))
			}
			return nil
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// --- table codec ---

// Table renders catalog cards. Prices are converted from the catalog's USD per
// token to USD per million tokens, the unit model-rates uses.
func Table() cmdio.Table[Card] {
	return cmdio.Table[Card]{Columns: []cmdio.Column[Card]{
		{Header: "MODEL KEY", Content: func(c Card) string { return cmdio.OrDash(c.str("model_key")) }},
		{Header: "PROVIDER", Content: func(c Card) string { return cmdio.OrDash(c.str("provider")) }},
		{Header: "NAME", Content: func(c Card) string { return cmdio.OrDash(c.str("name")) }},
		{Header: "CONTEXT", Content: func(c Card) string { return c.number("context_length") }},
		{Header: "INPUT /1M", Content: func(c Card) string { return c.price("prompt_usd_per_token") }},
		{Header: "OUTPUT /1M", Content: func(c Card) string { return c.price("completion_usd_per_token") }},
		{Header: "SOURCE", Visible: cmdio.WideOnly, Content: func(c Card) string { return cmdio.OrDash(c.str("source")) }},
		{Header: "FREE", Visible: cmdio.WideOnly, Content: func(c Card) string {
			free, ok := c["is_free"].(bool)
			switch {
			case !ok:
				return "-"
			case free:
				return "yes"
			default:
				return "no"
			}
		}},
		{Header: "MODALITY", Visible: cmdio.WideOnly, Content: func(c Card) string { return cmdio.OrDash(c.str("modality")) }},
		{Header: "CACHE READ /1M", Visible: cmdio.WideOnly, Content: func(c Card) string { return c.price("input_cache_read_usd_per_token") }},
		{Header: "CACHE WRITE /1M", Visible: cmdio.WideOnly, Content: func(c Card) string { return c.price("input_cache_write_usd_per_token") }},
	}}
}

func (c Card) str(key string) string {
	s, _ := c[key].(string)
	return s
}

// rawNumber extracts a JSON number from a decoded document.
func rawNumber(v any) (float64, bool) {
	n, ok := v.(float64)
	return n, ok
}

// number renders a numeric top-level field, or a dash when the field is absent.
func (c Card) number(key string) string {
	n, ok := rawNumber(c[key])
	if !ok {
		return "-"
	}
	return strconv.FormatFloat(n, 'g', 10, 64)
}

// price renders a catalog per-token price as USD per million tokens. An absent
// price is a dash, and a catalog zero prints as zero.
func (c Card) price(key string) string {
	pricing, _ := c["pricing"].(map[string]any)
	n, ok := rawNumber(pricing[key])
	if !ok {
		return "-"
	}
	return strconv.FormatFloat(n*1e6, 'g', 10, 64)
}
