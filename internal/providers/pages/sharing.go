package pages

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/assistant/assistanthttp"
	clientpages "github.com/grafana/gcx/internal/assistant/pages"
	"github.com/grafana/gcx/internal/httputils"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"k8s.io/client-go/rest"
)

// neverExpires is the --link-expires value for a link that stays open.
const neverExpires = "never"

func newSharingCommand(loader *providers.ConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "sharing",
		Short: "Read and change who can open an unlisted Grafana Page.",
		Long: `An unlisted page opens for its author, the people it is shared with, and,
with link sharing, anyone in the organization who has its link, until the
link expires. A page in a folder is shared by the folder's permissions
instead. Only the page's author can change its sharing.`,
		Example: `  gcx pages catalog sharing get q3-review-0a1b2c3d4e5f
  gcx pages catalog sharing update q3-review-0a1b2c3d4e5f --add-user ana --link-sharing --link-expires 2027-01-31`,
	}
	agent.MarkExperimental(cmd)
	cmd.AddCommand(newSharingGetCommand(loader), newSharingUpdateCommand(loader))
	return cmd
}

// sharingResult is who can open a published page.
type sharingResult struct {
	PageID string `json:"pageId"`
	Title  string `json:"title"`
	// Audience is folder or unlisted.
	Audience      string     `json:"audience"`
	FolderUID     string     `json:"folderUid,omitempty"`
	LinkSharing   bool       `json:"linkSharing"`
	LinkExpiresAt *time.Time `json:"linkExpiresAt,omitempty"`
	// SharedWith is left out for anyone but the page's author, who alone
	// can see it; SharedRole is then the caller's own role, if the page is
	// shared with them.
	SharedWith []clientpages.Share `json:"sharedWith,omitzero"`
	SharedRole string              `json:"sharedRole,omitempty"`
	URL        string              `json:"url"`
	// author is whether the caller wrote the page and so sees SharedWith.
	author bool
}

func newSharingResult(e *clientpages.Entry) sharingResult {
	// The catalog tells the author apart only by sending them the page's
	// source: to anyone else an empty list means hidden, not shared with
	// no one.
	r := sharingResult{PageID: e.ID, Title: e.Title, Audience: "folder", FolderUID: e.FolderUID, URL: e.URL, author: e.SourcePageID != ""}
	if e.Unlisted {
		r.Audience, r.FolderUID = "unlisted", ""
		r.LinkSharing = e.LinkSharing
		// An expired link reads as off with its old expiry, which no longer
		// applies: turning the link back on starts with no expiry.
		if e.LinkSharing {
			r.LinkExpiresAt = e.LinkExpiresAt
		}
	}
	if !r.author {
		r.SharedRole = e.SharedRole
		return r
	}
	r.SharedWith = e.SharedWith
	if r.SharedWith == nil {
		r.SharedWith = []clientpages.Share{}
	}
	return r
}

// hidden says who an unlisted page is shared with to anyone but its author.
func (r sharingResult) hidden() string {
	if r.SharedRole == "" {
		return "only the page's author can see who"
	}
	return "only the page's author can see who; it's shared with you as " + r.SharedRole
}

// authorOnly is the refusal for anyone but the page's author.
func (r sharingResult) authorOnly() error {
	msg := fmt.Sprintf("only the author of %s can see or change who it's shared with", r.Title)
	if r.SharedRole != "" {
		msg += "; it's shared with you as " + r.SharedRole
	}
	return errors.New(msg)
}

func writeSharing(w io.Writer, r sharingResult) {
	if r.Audience == "folder" {
		fmt.Fprintf(w, "%s is in folder %s; the folder's permissions share it.\n", r.Title, r.FolderUID)
		return
	}
	fmt.Fprintf(w, "%s is unlisted.\n", r.Title)
	switch {
	case !r.LinkSharing:
		fmt.Fprintln(w, "Link sharing: off")
	case r.LinkExpiresAt != nil:
		fmt.Fprintf(w, "Link sharing: on, until %s\n", r.LinkExpiresAt.UTC().Format(time.RFC3339))
	default:
		fmt.Fprintln(w, "Link sharing: on, no expiry")
	}
	if !r.author {
		fmt.Fprintf(w, "Shared with: %s\n", r.hidden())
		return
	}
	if len(r.SharedWith) == 0 {
		fmt.Fprintln(w, "Shared with: no one")
		return
	}
	fmt.Fprintf(w, "Shared with (%d):\n", len(r.SharedWith))
	for _, s := range r.SharedWith {
		fmt.Fprintf(w, "  %s (%s)\n", s.Login, effectiveRole(s))
	}
}

func renderSharing(w io.Writer, value any) error {
	r, ok := value.(sharingResult)
	if !ok {
		return errors.New("invalid data type for page sharing")
	}
	writeSharing(w, r)
	return nil
}

type sharingGetOpts struct {
	IO cmdio.Options
}

func (o *sharingGetOpts) setup(flags *pflag.FlagSet) { bindIO(&o.IO, flags, renderSharing) }

func (o *sharingGetOpts) Validate() error { return o.IO.Validate() }

func newSharingGetCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &sharingGetOpts{}
	cmd := &cobra.Command{
		Use:   "get PAGE",
		Short: "Show who can open a published Grafana Page.",
		Long:  "Show a published page's audience by ID or link: its folder, or for an unlisted page, whether its link opens it and until when, and the people it is shared with and their roles. Only the page's author sees who it's shared with; someone it's shared with sees their own role, and anyone else sees neither.",
		Args:  cobra.ExactArgs(1),
		Example: `  gcx pages catalog sharing get q3-review-0a1b2c3d4e5f
  gcx pages catalog sharing get q3-review-0a1b2c3d4e5f -o json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return usageError(cmd, err)
			}
			client, err := newClient(cmd, loader)
			if err != nil {
				return err
			}
			entry, err := client.Get(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), newSharingResult(entry))
		},
	}
	agent.MarkExperimental(cmd)
	opts.setup(cmd.Flags())
	return cmd
}

type sharingUpdateOpts struct {
	IO cmdio.Options

	LinkSharing    bool
	LinkSharingSet bool
	LinkExpires    string
	AddUsers       []string
	RemoveUsers    []string
	Role           string
	DryRun         bool

	// expires is --link-expires parsed; nil with never.
	expires *time.Time
	// clock is the time expiries are checked against; nil is time.Now.
	clock func() time.Time
	// flags tells a flag given an empty value from one left out.
	flags *pflag.FlagSet
}

func (o *sharingUpdateOpts) setup(flags *pflag.FlagSet) {
	o.flags = flags
	bindIO(&o.IO, flags, renderSharingUpdate)
	flags.BoolVar(&o.LinkSharing, "link-sharing", false, "Turn link sharing on (--link-sharing) or off (--link-sharing=false): whether anyone in the organization who has the link can open the page")
	flags.StringVar(&o.LinkExpires, "link-expires", "", "When the link stops opening the page: a date (2027-01-31, the start of that day in UTC) or RFC 3339 time within 365 days, or never")
	flags.StringSliceVar(&o.AddUsers, "add-user", nil, "Share the page with this Grafana login; repeat or separate with commas")
	flags.StringSliceVar(&o.RemoveUsers, "remove-user", nil, "Stop sharing the page with this Grafana login; repeat or separate with commas")
	flags.StringVar(&o.Role, "role", "", "With --add-user: viewer opens the page, editor can also update its content. Default: viewer for someone new, and their current role for someone already shared")
	flags.BoolVar(&o.DryRun, "dry-run", false, "Show the sharing the update would set, without changing it")
}

// Validate checks the flags on their own; plan checks them against the page.
func (o *sharingUpdateOpts) Validate() error {
	now := time.Now()
	if o.clock != nil {
		now = o.clock()
	}
	if err := o.refuseEmptyValues(); err != nil {
		return err
	}
	if !o.LinkSharingSet && o.LinkExpires == "" && len(o.AddUsers) == 0 && len(o.RemoveUsers) == 0 {
		return errors.New("nothing to change; pass --link-sharing, --link-expires, --add-user or --remove-user")
	}
	if o.Role != "" && o.Role != clientpages.RoleViewer && o.Role != clientpages.RoleEditor {
		return fmt.Errorf("--role must be %s or %s", clientpages.RoleViewer, clientpages.RoleEditor)
	}
	if o.Role != "" && len(o.AddUsers) == 0 {
		return errors.New("--role applies to --add-user; name the people to give it")
	}
	for _, login := range o.AddUsers {
		if containsFold(o.RemoveUsers, login) {
			return fmt.Errorf("%s is in both --add-user and --remove-user", login)
		}
	}
	if o.LinkExpires != "" {
		if o.LinkSharingSet && !o.LinkSharing && o.LinkExpires != neverExpires {
			return errors.New("--link-expires needs link sharing; drop --link-sharing=false")
		}
		expires, err := parseExpiry(o.LinkExpires, now)
		if err != nil {
			return err
		}
		o.expires = expires
	}
	return o.IO.Validate()
}

// refuseEmptyValues refuses flags given an empty value, such as an unset
// shell variable, which would otherwise read as flags left out, and trims
// the logins.
func (o *sharingUpdateOpts) refuseEmptyValues() error {
	given := func(name string) bool { return o.flags != nil && o.flags.Changed(name) }
	if given("link-expires") && strings.TrimSpace(o.LinkExpires) == "" {
		return errors.New("--link-expires needs a value: a date such as 2027-01-31, an RFC 3339 time, or never")
	}
	if given("role") && strings.TrimSpace(o.Role) == "" {
		return fmt.Errorf("--role needs a value: %s or %s", clientpages.RoleViewer, clientpages.RoleEditor)
	}
	for _, list := range []struct {
		flag   string
		logins []string
	}{{"add-user", o.AddUsers}, {"remove-user", o.RemoveUsers}} {
		if given(list.flag) && len(list.logins) == 0 {
			return fmt.Errorf("--%s needs a Grafana login", list.flag)
		}
		for i, login := range list.logins {
			if list.logins[i] = strings.TrimSpace(login); list.logins[i] == "" {
				return fmt.Errorf("--%s has an empty login; separate logins with single commas", list.flag)
			}
		}
	}
	return nil
}

// parseExpiry reads --link-expires: never, a date, or an RFC 3339 time,
// later than now and within the link's longest lifetime.
func parseExpiry(value string, now time.Time) (*time.Time, error) {
	if value == neverExpires {
		return nil, nil //nolint:nilnil // nil is "never expires", not a missing value.
	}
	at, err := time.Parse(time.RFC3339, value)
	if err != nil {
		if at, err = time.Parse(time.DateOnly, value); err != nil {
			return nil, fmt.Errorf("--link-expires must be never, a date such as 2027-01-31, or an RFC 3339 time such as 2027-01-31T17:00:00Z; got %q", value)
		}
	}
	at = at.UTC()
	if !at.After(now) {
		return nil, fmt.Errorf("--link-expires %s has passed; choose a later time, or never", value)
	}
	if at.Sub(now) > clientpages.MaxLinkLifetime {
		return nil, fmt.Errorf("--link-expires %s is more than 365 days away; choose an earlier time, or never", value)
	}
	return &at, nil
}

func containsFold(list []string, s string) bool {
	return slices.ContainsFunc(list, func(item string) bool { return strings.EqualFold(item, s) })
}

// userFinder resolves a Grafana login to the user the Pages API shares with.
type userFinder interface {
	FindUser(ctx context.Context, login string) (clientpages.Share, error)
}

// orgUsers finds users in the context's organization, as Grafana's page
// sharing dialog does.
type orgUsers struct {
	http *http.Client
	host string
}

// lookupLimit bounds a user lookup. The lookup matches login, email and name
// as substrings, so a short login can match many people besides its own user.
const lookupLimit = 1000

func (o orgUsers) FindUser(ctx context.Context, login string) (clientpages.Share, error) {
	q := url.Values{"query": {login}, "limit": {strconv.Itoa(lookupLimit)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(o.host, "/")+"/api/org/users/lookup?"+q.Encode(), nil)
	if err != nil {
		return clientpages.Share{}, err
	}
	resp, err := o.http.Do(req)
	if err != nil {
		return clientpages.Share{}, fmt.Errorf("find user %s: %w", login, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return clientpages.Share{}, fmt.Errorf("find user %s: %w", login, providers.HandleErrorResponse(resp))
	}
	data, err := httputils.ReadResponseBody(resp.Body, httputils.DefaultResponseLimit)
	if err != nil {
		return clientpages.Share{}, err
	}
	var users []struct {
		UserID int64  `json:"userId"`
		Login  string `json:"login"`
	}
	if err := json.Unmarshal(data, &users); err != nil {
		return clientpages.Share{}, fmt.Errorf("decode user lookup: %w", err)
	}
	for _, u := range users {
		if strings.EqualFold(u.Login, login) {
			return clientpages.Share{UserID: u.UserID, Login: u.Login}, nil
		}
	}
	if len(users) >= lookupLimit {
		return clientpages.Share{}, fmt.Errorf("the login %s matches more than %d people in this organization and none of them has exactly that login; check it with gcx org users list", login, lookupLimit)
	}
	return clientpages.Share{}, fmt.Errorf("no user with the login %s in this organization; check it with gcx org users list", login)
}

// effectiveRole is a share's role; a share with none stored is a viewer.
func effectiveRole(s clientpages.Share) string {
	if s.Role == "" {
		return clientpages.RoleViewer
	}
	return s.Role
}

// sharingChange is what an update does to a page's sharing.
type sharingChange struct {
	Before  sharingResult `json:"before"`
	After   sharingResult `json:"after"`
	Added   []string      `json:"added"`
	Removed []string      `json:"removed"`
	// RoleChanged lists people already shared with whose role --role changes.
	RoleChanged []string `json:"roleChanged"`
	// send is the sharing to set: the whole list of people and the link.
	send clientpages.Sharing
}

// plan applies the flags to the page's current sharing. It refuses a page
// in a folder, a caller who isn't the page's author and logins to remove
// that the page isn't shared with, and looks up only the people to add who
// aren't shared yet.
func (o *sharingUpdateOpts) plan(ctx context.Context, current *clientpages.Entry, users userFinder) (sharingChange, error) {
	before := newSharingResult(current)
	change := sharingChange{Before: before, Added: []string{}, Removed: []string{}, RoleChanged: []string{}}
	if before.Audience != "unlisted" {
		return change, fmt.Errorf("%s is in folder %s; change who can open it with the folder's permissions in Grafana", current.Title, current.FolderUID)
	}
	if !before.author {
		return change, before.authorOnly()
	}
	shares := slices.Clone(before.SharedWith)
	for _, login := range o.RemoveUsers {
		if containsFold(change.Removed, login) {
			continue
		}
		i := slices.IndexFunc(shares, func(s clientpages.Share) bool { return strings.EqualFold(s.Login, login) })
		if i < 0 {
			return change, fmt.Errorf("%s isn't shared with %s; see who it is shared with in gcx pages catalog sharing get %s", current.Title, login, current.ID)
		}
		change.Removed = append(change.Removed, shares[i].Login)
		shares = slices.Delete(shares, i, i+1)
	}
	for _, login := range o.AddUsers {
		i := slices.IndexFunc(shares, func(s clientpages.Share) bool { return strings.EqualFold(s.Login, login) })
		if i >= 0 {
			if o.Role != "" && effectiveRole(shares[i]) != o.Role {
				shares[i].Role = o.Role
				change.RoleChanged = append(change.RoleChanged, shares[i].Login)
			}
			continue
		}
		share, err := users.FindUser(ctx, login)
		if err != nil {
			return change, err
		}
		share.Role = o.Role
		if share.Role == "" {
			share.Role = clientpages.RoleViewer
		}
		shares = append(shares, share)
		change.Added = append(change.Added, share.Login)
	}
	if len(shares) > clientpages.MaxShares {
		return change, fmt.Errorf("a page can be shared with at most %d people; this update would share it with %d", clientpages.MaxShares, len(shares))
	}
	send := clientpages.Sharing{Users: shares, LinkSharing: before.LinkSharing, LinkExpiresAt: before.LinkExpiresAt}
	if o.LinkSharingSet {
		send.LinkSharing = o.LinkSharing
	}
	if o.LinkExpires != "" {
		if !send.LinkSharing && o.LinkExpires != neverExpires {
			return change, errors.New("--link-expires needs link sharing, which is off for this page; add --link-sharing")
		}
		send.LinkExpiresAt = o.expires
	}
	if !send.LinkSharing {
		send.LinkExpiresAt = nil
	}
	change.send = send
	change.After = before
	change.After.SharedWith, change.After.LinkSharing, change.After.LinkExpiresAt = shares, send.LinkSharing, send.LinkExpiresAt
	return change, nil
}

// changed reports whether the update changes the page's sharing.
func (c sharingChange) changed() bool {
	b, a := c.Before, c.After
	// An expired link reads as off with its old expiry, which the update
	// drops; that alone changes nothing while the link stays off.
	return len(c.Added) > 0 || len(c.Removed) > 0 || len(c.RoleChanged) > 0 || b.LinkSharing != a.LinkSharing ||
		(a.LinkSharing && !sameTime(b.LinkExpiresAt, a.LinkExpiresAt))
}

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// sharingUpdateResult is an update in the shared mutation shape.
type sharingUpdateResult struct {
	cmdio.SingleMutation
	sharingChange
}

func newSharingUpdateResult(change sharingChange, dryRun bool) sharingUpdateResult {
	result := sharingUpdateResult{
		SingleMutation: mutation("updated", cmdio.MutationTarget{Kind: pageKind, Name: change.Before.PageID}, change.changed() && !dryRun),
		sharingChange:  change,
	}
	result.DryRun = dryRun
	return result
}

func renderSharingUpdate(w io.Writer, value any) error {
	r, ok := value.(sharingUpdateResult)
	if !ok {
		return errors.New("invalid data type for page sharing update")
	}
	switch {
	case !r.changed():
		fmt.Fprint(w, "Nothing to change. ")
	case r.DryRun:
		fmt.Fprint(w, "Dry run, nothing changed. The update would set: ")
	default:
		fmt.Fprint(w, "Updated. ")
	}
	writeSharing(w, r.After)
	return nil
}

func newSharingUpdateCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &sharingUpdateOpts{}
	cmd := &cobra.Command{
		Use:   "update PAGE",
		Short: "Change who can open an unlisted Grafana Page.",
		Long: `Change an unlisted published page's sharing by ID or link: add or remove
people by their Grafana login, turn link sharing on or off, and set when the
link expires. People and settings the flags leave out keep their sharing. The
page's content and version don't change, and it doesn't need a publish.

Sharing more widely lets more people open the page and run its queries as
themselves. Use --dry-run to check the result first. Only the page's author
can share it, with a user identity (gcx login). At most 50 people, and a link
expires within 365 days, or never.`,
		Args: cobra.ExactArgs(1),
		Example: `  gcx pages catalog sharing update q3-review-0a1b2c3d4e5f --add-user ana,ben
  gcx pages catalog sharing update q3-review-0a1b2c3d4e5f --add-user ana --role editor
  gcx pages catalog sharing update q3-review-0a1b2c3d4e5f --link-sharing --link-expires 2027-01-31 --dry-run
  gcx pages catalog sharing update q3-review-0a1b2c3d4e5f --link-sharing=false --remove-user ben`,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.LinkSharingSet = cmd.Flags().Changed("link-sharing")
			if err := opts.Validate(); err != nil {
				return usageError(cmd, err)
			}
			cfg, err := loader.LoadGrafanaConfig(cmd.Context())
			if err != nil {
				return err
			}
			base, err := assistanthttp.NewClient(cfg)
			if err != nil {
				return err
			}
			client := clientpages.NewClient(base, cfg.GrafanaURL)
			httpClient, err := rest.HTTPClientFor(&cfg.Config)
			if err != nil {
				return err
			}
			current, err := client.Get(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			change, err := opts.plan(cmd.Context(), current, orgUsers{http: httpClient, host: cfg.Host})
			if err != nil {
				return err
			}
			if !opts.DryRun && change.changed() {
				shared, err := client.Share(cmd.Context(), current.ID, change.send)
				if err != nil {
					return err
				}
				// Only the author can share a page, so the page read back is
				// the author's to see even without its source.
				shared.SourcePageID = cmp.Or(shared.SourcePageID, current.SourcePageID)
				change.After = newSharingResult(shared)
			}
			return opts.IO.Encode(cmd.OutOrStdout(), newSharingUpdateResult(change, opts.DryRun))
		},
	}
	agent.MarkExperimental(cmd)
	opts.setup(cmd.Flags())
	return cmd
}
