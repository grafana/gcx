package agent

import (
	"strings"

	"github.com/grafana/gcx/internal/docs"
	"github.com/spf13/cobra"
)

type annotation struct {
	Cost string // "small", "medium", or "large"
	Hint string // LLM scoping hint (required for medium/large)
}

// commandAnnotations maps command paths to their agent-facing metadata.
// This centralized registry ensures every leaf command has token_cost and
// (where appropriate) llm_hint annotations, enforced by consistency tests.
//
// Guidelines:
//   - small:  bounded output, single-resource reads, mutations, local ops
//   - medium: moderate data (status, timeline, schema output, filtered lists)
//   - large:  potentially unbounded output (get all resources, pull, query)
//   - Hint:   required for medium and large; shows how to narrow output
//
//nolint:gochecknoglobals // centralized annotation registry, accessed via ApplyAnnotations
var commandAnnotations = map[string]annotation{
	// -----------------------------------------------------------------------
	// Core CLI commands (cmd/gcx/)
	// -----------------------------------------------------------------------

	// docs — Grafana documentation lookup (read-only, no auth required).
	// search/list-products/outline pay a one-time index download (up to ~10 MiB)
	// on the first call; get fetches a single page (capped at 2 MiB) and only
	// downloads the index for shorthand queries.
	// list-links is served from a built-in registry with no network, so it
	// alone is "small".
	"gcx docs search":        {Cost: "medium", Hint: "search Grafana docs by keyword; first call downloads the docs index. --product <name> --limit 10 -o json. For curated canonical URLs run 'gcx docs list-links'"},
	"gcx docs get":           {Cost: "medium", Hint: "fetch a doc page as bounded markdown; accepts a full URL or a shorthand query resolved via the docs index. --product <name> scopes shorthand resolution. --section <heading> --offset 0 --limit 80 -o json"},
	"gcx docs outline":       {Cost: "medium", Hint: "list headings and direct child pages of a doc page to target sections with 'gcx docs get --section'; first call downloads the docs index; accepts a full URL or a shorthand query resolved via the docs index. --product <name> scopes shorthand resolution"},
	"gcx docs list-products": {Cost: "medium", Hint: "list indexed doc products with entry counts; first call downloads the docs index"},
	"gcx docs list-links":    {Cost: "small", Hint: "list curated canonical doc URLs (no network); pass a URL to 'gcx docs get' to read content"},

	"gcx api": {Cost: "large", Hint: "Run gcx help-tree --depth 1 to discover dedicated commands. Prefer gcx slo, gcx metrics query, gcx logs query, gcx alert, etc. Reserve gcx api for endpoints without a dedicated command. Example: GET /api/health -o json"},

	"gcx annotations list":      {Cost: "medium", Hint: "--since 24h --tags deploy --limit 20 -o json"},
	"gcx annotations get":       {Cost: "small", Hint: "<id> -o json"},
	"gcx annotations create":    {Cost: "small", Hint: "-f annotation.json"},
	"gcx annotations update":    {Cost: "small", Hint: "<id> -f patch.json"},
	"gcx annotations delete":    {Cost: "small", Hint: "<id> or --dashboard-uid <uid> --panel-id <n>"},
	"gcx annotations list-tags": {Cost: "small", Hint: "-o json"},

	// assistant
	"gcx assistant usage get":                      {Cost: "large (many users need attention)", Hint: "Monthly Assistant limits. JSON groups metrics into yourUsage and, for admins, orgUsage. orgUsage.usersNeedingAttention includes only users at or above 80% of their cap. Use --jq \".orgUsage.usersNeedingAttention\" for the attention array. --top limits text rows only."},
	"gcx assistant investigations cancel":          {Cost: "small"},
	"gcx assistant investigations create":          {Cost: "small", Hint: "Starts a multi-agent Grafana Assistant investigation (billing: " + docs.AssistantPricing + "). Use when the user requests a Grafana Assistant investigation or continues an authorized Assistant workflow; handle an ordinary request to investigate or root-cause with direct signal queries. v1 stacks require --title and v2 stacks require --instruction; pass both to cover either. Example: --title=\"Checkout latency\" --instruction=\"Checkout latency spike after deploy\""},
	"gcx assistant investigations get":             {Cost: "medium", Hint: "<id> -o json"},
	"gcx assistant investigations get-narrative":   {Cost: "medium", Hint: "<id>; assistant-authored prose only (no tool plumbing)"},
	"gcx assistant investigations list":            {Cost: "small"},
	"gcx assistant investigations list-evidence":   {Cost: "medium", Hint: "<investigation-id> -o json; canonical panel citation index for the report (panelId -> tool + query)"},
	"gcx assistant investigations list-messages":   {Cost: "large", Hint: "<id> [--role=user|assistant|tool] [--include-hidden] -o json; full v2 chat thread with tool calls and results"},
	"gcx assistant investigations list-tool-calls": {Cost: "medium", Hint: "<id> [--name=<tool>] -o json; tool calls with results"},
	"gcx assistant investigations mode":            {Cost: "small", Hint: "Deprecated: newer investigations reject it with HTTP 410 Gone. Example: <id> low|medium|high"},
	"gcx assistant investigations pause":           {Cost: "small", Hint: "Deprecated: newer investigations reject it with HTTP 410 Gone; to stop an investigation use gcx assistant investigations cancel <id>"},
	"gcx assistant investigations resume":          {Cost: "small", Hint: "Deprecated: newer investigations reject it with HTTP 410 Gone. Restarts a paused v2 Grafana Assistant investigation (billing: " + docs.AssistantPricing + "). Use when the user asks to resume it. Example: <id>"},
	"gcx assistant investigations share":           {Cost: "small", Hint: "<id> --team=<name> (repeatable)"},
	"gcx assistant conversation list":              {Cost: "small", Hint: "Discover conversation IDs. --source assistant,slack,cli (default), --limit, --offset, -o json"},
	"gcx assistant conversation get":               {Cost: "large", Hint: "Pull a conversation transcript by ID or shared URL. AI SDK results cover the main thread; shared snapshots are read-only here. Example: <id-or-url> -o json"},
	"gcx assistant watchers list":                  {Cost: "large", Hint: "Enumerates all visible Watchers. Prefer gcx assistant watchers get WATCHER for one configuration or status WATCHER for runtime observations; use --json spec.title or --jq to select fields."},
	"gcx assistant watchers get":                   {Cost: "medium", Hint: "Read one configuration-only manifest by resource name or server ID. Use status for runtime observations."},
	"gcx assistant watchers status":                {Cost: "large", Hint: "Read one Watcher runtime view including calibrated checks. Use get for reusable configuration and --json lifecycle,calibration or --jq to select observations."},
	"gcx pages catalog list":                       {Cost: "small", Hint: "Published pages you can open. --section mine for your own; --search <text>; --limit 0 for up to 1000; -o json"},
	"gcx pages catalog get":                        {Cost: "medium", Hint: "<page-id-or-url> [--source] [--speaker-notes] -o json; details and named queries (bindings). To change a page, pull it instead"},
	"gcx pages catalog list-versions":              {Cost: "small", Hint: "<page-id-or-url> -o json; published versions newest first, with who, when and a change summary. --limit 0 for up to 1000"},
	"gcx pages drafts create":                      {Cost: "small", Hint: "Start a page as a local React project instead of an HTML artifact: --title \"Checkout health\" --dir ./checkout-health. Then read packages/pages-sdk/README.md in it, write pages.bindings.json and src/App.tsx, push, snapshot"},
	"gcx pages drafts pull":                        {Cost: "small", Hint: "<page-id-or-url> --dir <new-dir> writes a published page's source (read-only; the first push builds a draft); without PAGE refreshes --dir from Grafana"},
	"gcx pages drafts push":                        {Cost: "small", Hint: "--dir <project>; builds on the stack. A failed build returns the compiler errors; fix and push again"},
	"gcx pages drafts serve":                       {Cost: "small", Hint: "--dir <project>; serves the latest build on 127.0.0.1 until stopped, with no live data, and prints the page's errors. Run it in the background and open the URL in a browser to click through the page"},
	"gcx pages drafts snapshot":                    {Cost: "small", Hint: "--dir <project> [--theme light] [--click <selector>]; writes an image of the latest build. Read the image after each meaningful push"},
	"gcx pages drafts publish":                     {Cost: "small", Hint: "Shares the page; only when the user asked. New page: --dir <project> --folder <uid> or --unlisted --link-sharing. Pulled or published before: --dir <project>"},
	"gcx pages drafts speaker-notes get":           {Cost: "small", Hint: "--dir <project> -o json; the draft's presenter notes by slide ID, shared with its published page"},
	"gcx pages drafts speaker-notes update":        {Cost: "small", Hint: "--dir <project> --file notes.json ({slideId: text}); slides left out keep their notes, \"\" clears one, --prune clears the rest. --from-context <stack> instead of --file copies the page's notes from another stack after the first push there. Shows in the published page at once; push and pull don't carry notes"},
	"gcx assistant mcp-servers create":             {Cost: "small"},
	"gcx assistant mcp-servers delete":             {Cost: "small"},
	"gcx assistant mcp-servers get":                {Cost: "small"},
	"gcx assistant mcp-servers list":               {Cost: "small"},
	"gcx assistant mcp-servers update":             {Cost: "small"},

	// assistant investigations callbacks
	"gcx assistant investigations callbacks create":  {Cost: "small", Hint: "--name <name> --source alert,incident,watcher,api --url <https-url> [--signing-secret-file <path>|--signing-secret-env <VAR>] [--bearer-token-file <path>|--bearer-token-env <VAR>]; never pass secrets inline"},
	"gcx assistant investigations callbacks delete":  {Cost: "small", Hint: "CALLBACK --force; CALLBACK is an ID or exact name"},
	"gcx assistant investigations callbacks disable": {Cost: "small", Hint: "CALLBACK; keeps its settings, stops deliveries"},
	"gcx assistant investigations callbacks enable":  {Cost: "small", Hint: "CALLBACK; changes nothing else"},
	"gcx assistant investigations callbacks get":     {Cost: "small", Hint: "CALLBACK -o yaml; URL host and credential presence only, never their values"},
	"gcx assistant investigations callbacks list":    {Cost: "small", Hint: "-o json; at most 10 callbacks per stack"},
	"gcx assistant investigations callbacks preview": {Cost: "small", Hint: "CALLBACK or --source <sources>; count of last-30-day matches plus the newest five"},
	"gcx assistant investigations callbacks test":    {Cost: "small", Hint: "CALLBACK or --url <https-url>; sends one signed test body, exits 1 when the endpoint fails"},
	"gcx assistant investigations callbacks update":  {Cost: "small", Hint: "CALLBACK [--source ...] [--notify everyFinish] [--signing-secret-file <path>|--clear-signing-secret]; only set fields change, use enable/disable to toggle"},

	// assistant change-review
	"gcx assistant change-review checks list":               {Cost: "small", Hint: "Every built-in and custom check with enabled/blocking/paths; use get CHECK for full instructions"},
	"gcx assistant change-review checks get":                {Cost: "small", Hint: "CHECK -o yaml; output round-trips into update -f"},
	"gcx assistant change-review checks create":             {Cost: "small", Hint: "--name <name> --instructions <text> [--path <glob>] [--blocking]; ID is derived from the name"},
	"gcx assistant change-review checks update":             {Cost: "small", Hint: "CHECK [--enabled=false] [--blocking] [--instructions <text>] [--path <glob>] [-f check.yaml]; only set fields change"},
	"gcx assistant change-review checks delete":             {Cost: "small", Hint: "CHECK --force; custom checks only (turn built-ins off with update --enabled=false)"},
	"gcx assistant change-review checks list-pull-requests": {Cost: "medium", Hint: "CHECK [--since 7d] [--repository owner/name] -o json; one row per pull request with findings from the check. Narrow with --since or --repository"},
	"gcx assistant change-review stats":                     {Cost: "small", Hint: "[--since 30d] [--repository owner/name] -o json; per-check counts only, never finding text"},

	// assistant github-account
	"gcx assistant github-account link":   {Cost: "small", Hint: "Opens a browser for the user to approve on GitHub and waits up to 10m; needs gcx login OAuth, not a service account token. No-op when already linked"},
	"gcx assistant github-account status": {Cost: "small", Hint: "-o json; linked=false also covers a revoked GitHub authorization"},
	"gcx assistant github-account unlink": {Cost: "small", Hint: "--force; also clears a revoked link so a different account can be linked"},

	// login
	"gcx login":       {Cost: "small", Hint: "Browser OAuth (recommended for Grafana Cloud): gcx login <ctx> --server <url> --oauth — opens a browser for the user to approve; works in agent mode. Non-interactive token: gcx login <ctx> --yes --server <url> --token <grafana-sa-token> [--cloud-token <cap-token>]. Service-account tokens (--token) are created inside the Grafana instance — see " + docs.ServiceAccounts + ". Cloud access-policy tokens (--cloud-token) are created at grafana.com — see " + docs.AccessPolicies + ". Append .md to any grafana.com/docs URL to fetch markdown. Do not guess token URLs."},
	"gcx signup":      {Cost: "small", Hint: "Creates a Grafana Cloud account and connects gcx to its first stack. A person completes the browser steps (sign-up, email verification, first-stack creation) and approves Connect gcx. A browser already signed in to Grafana Cloud skips sign-up and asks for one of that account's stacks, or goes straight to Connect gcx with one organization and one stack. In agent mode gcx prints the URL for the person and asks no questions. Pass an unused CONTEXT_NAME. If it fails after the browser step started, run the gcx login command the error shows, never signup again. It saves no Cloud credential; for Cloud product APIs add a Cloud Access Policy token afterwards: gcx cloud login --context <ctx> --cloud-token <token>. For an existing account use gcx login instead."},
	"gcx cloud login": {Cost: "small", Hint: "Authenticate to the Grafana Cloud platform API (grafana.com) for managing stacks and access policies, distinct from 'gcx login' which targets a single stack. Browser OAuth by default; non-interactive: gcx cloud login --cloud-token <cap-token>. Cloud access-policy tokens are created at grafana.com, see " + docs.AccessPolicies + "."},

	// commands
	"gcx commands": {Cost: "medium", Hint: "--flat -o json"},

	// config
	"gcx config check":           {Cost: "small"},
	"gcx config current-context": {Cost: "small"},
	"gcx config edit":            {Cost: "small"},
	"gcx config list-contexts":   {Cost: "small"},
	"gcx config path":            {Cost: "small"},
	"gcx config set":             {Cost: "small"},
	"gcx config unset":           {Cost: "small"},
	"gcx config use-context":     {Cost: "small"},
	"gcx config view":            {Cost: "medium", Hint: "--minify -o json"},

	// datasources
	"gcx datasources get":   {Cost: "medium", Hint: "<uid> -o json"},
	"gcx datasources list":  {Cost: "small"},
	"gcx datasources query": {Cost: "large", Hint: "Run gcx help-tree metrics (or logs, traces, profiles) to discover signal commands. Prefer gcx metrics query for PromQL, gcx logs query for LogQL, gcx traces query for TraceQL, gcx profiles query for profiling. Example: <datasource-uid> 'up' --since 1h -o json"},

	// datasources clickhouse
	"gcx datasources clickhouse query":          {Cost: "medium", Hint: "-d UID 'SELECT count() FROM events' -o json"},
	"gcx datasources clickhouse list-tables":    {Cost: "small"},
	"gcx datasources clickhouse describe-table": {Cost: "small", Hint: "TABLE -d UID --database default -o json"},

	// datasources athena
	"gcx datasources athena query":          {Cost: "medium", Hint: "-d UID 'SELECT count(*) FROM events' -o json"},
	"gcx datasources athena list-catalogs":  {Cost: "small", Hint: "-d UID -o json"},
	"gcx datasources athena list-databases": {Cost: "small", Hint: "-d UID --catalog AwsDataCatalog -o json"},
	"gcx datasources athena list-tables":    {Cost: "small", Hint: "-d UID --catalog AwsDataCatalog --database mydb -o json"},
	"gcx datasources athena describe-table": {Cost: "small", Hint: "TABLE -d UID --catalog AwsDataCatalog --database mydb -o json"},

	// datasources cloudwatch
	"gcx datasources cloudwatch query":           {Cost: "large", Hint: "gcx datasources cloudwatch query -d UID --region us-east-1 --namespace AWS/EC2 --metric CPUUtilization --since 1h -o json"},
	"gcx datasources cloudwatch list-namespaces": {Cost: "small", Hint: "gcx datasources cloudwatch list-namespaces -d UID --region us-east-1 -o json"},
	"gcx datasources cloudwatch list-metrics":    {Cost: "small", Hint: "gcx datasources cloudwatch list-metrics -d UID --region us-east-1 --namespace AWS/EC2 -o json"},
	"gcx datasources cloudwatch list-dimensions": {Cost: "small", Hint: "gcx datasources cloudwatch list-dimensions -d UID --region us-east-1 --namespace AWS/EC2 --metric CPUUtilization -o json"},
	"gcx datasources cloudwatch list-regions":    {Cost: "small", Hint: "gcx datasources cloudwatch list-regions -d UID -o json"},
	"gcx datasources cloudwatch list-accounts":   {Cost: "small", Hint: "gcx datasources cloudwatch list-accounts -d UID --region us-east-1 -o json"},

	// dev
	"gcx dev generate":        {Cost: "small"},
	"gcx dev import":          {Cost: "medium", Hint: "dashboards -p ./dashboards"},
	"gcx dev scaffold":        {Cost: "small"},
	"gcx dev serve":           {Cost: "small"},
	"gcx dev lint new":        {Cost: "small"},
	"gcx dev lint list-rules": {Cost: "small"},
	"gcx dev lint run":        {Cost: "medium", Hint: "./dashboards -o compact"},
	"gcx dev lint test":       {Cost: "medium", Hint: "./rules --run TestName"},

	// providers
	"gcx providers list": {Cost: "small"},

	// resources
	"gcx resources delete":        {Cost: "small"},
	"gcx resources edit":          {Cost: "small"},
	"gcx resources list-examples": {Cost: "small", Hint: "Docs: " + docs.DashboardJSONModel},
	"gcx resources get":           {Cost: "large", Hint: "dashboards/my-uid -o json"},
	"gcx resources pull":          {Cost: "large", Hint: "dashboards -p ./dashboards | Docs: " + docs.DashboardJSONModel},
	"gcx resources push":          {Cost: "medium", Hint: "-p ./dashboards --dry-run | Docs: " + docs.DashboardJSONModel},
	"gcx resources list-types":    {Cost: "small"},
	"gcx resources validate":      {Cost: "medium", Hint: "-p ./dashboards | Docs: " + docs.DashboardJSONModel},

	// setup
	"gcx setup status": {Cost: "small"},

	// -----------------------------------------------------------------------
	// Instrumentation provider (action-verb tree — docs/rfcs/2026-05-08-instrumentation-cli-redesign.md)
	// -----------------------------------------------------------------------

	// clusters verb group
	"gcx instrumentation clusters list":      {Cost: "large", Hint: "-o json"},
	"gcx instrumentation clusters get":       {Cost: "medium", Hint: "<cluster> -o json"},
	"gcx instrumentation clusters configure": {Cost: "small"},
	"gcx instrumentation clusters remove":    {Cost: "small"},
	"gcx instrumentation clusters wait":      {Cost: "small"},

	// clusters apps verb group
	"gcx instrumentation clusters apps list":      {Cost: "medium", Hint: "<cluster> -o json"},
	"gcx instrumentation clusters apps get":       {Cost: "medium", Hint: "<cluster> <namespace> -o json"},
	"gcx instrumentation clusters apps configure": {Cost: "small"},
	"gcx instrumentation clusters apps remove":    {Cost: "small"},
	"gcx instrumentation clusters apps wait":      {Cost: "small"},

	// top-level single commands
	"gcx instrumentation setup":             {Cost: "medium", Hint: "<cluster> --use-defaults -o json | Docs: " + docs.KubernetesMonitoring},
	"gcx instrumentation status":            {Cost: "medium", Hint: "-o json | Docs: " + docs.KubernetesMonitoring},
	"gcx instrumentation check":             {Cost: "small", Hint: "validates the LOCAL workstation's OTel setup (env vars, SDK deps, collector/Beyla/Alloy config, Grafana Cloud env creds). Without --fix-plan, no Grafana stack is queried. [components] --language <lang> -o json. Two fix-plan modes: --fix-plan=local aggregates the explain docs deterministically (offline, no billing). --fix-plan=assistant synthesizes a prioritized plan with Grafana Assistant — BILLABLE (see " + docs.AssistantPricing + ", cost medium), requires a Grafana Cloud context; use it only when the user requests Grafana Assistant, otherwise --fix-plan=local. Cost annotation stays 'small' because it reflects the base command; --fix-plan=assistant is the billable path."},
	"gcx instrumentation explain":           {Cost: "small", Hint: "Show a markdown explanation for an otel-checker finding by its explain ID (see the explain_id field in `gcx instrumentation check -o json` output). Use `gcx instrumentation list-explanations` to enumerate every registered ID."},
	"gcx instrumentation list-explanations": {Cost: "medium", Hint: "-o json"},

	// services verb group
	"gcx instrumentation services list":    {Cost: "large", Hint: "K8s workloads discovered fleet-wide by the Beyla survey collector, for setting up instrumentation (distinct from 'gcx appo11y services', which lists telemetry-reporting services). --cluster <name> --namespace <ns> -o json"},
	"gcx instrumentation services get":     {Cost: "medium", Hint: "<cluster> <namespace> <service> -o json"},
	"gcx instrumentation services include": {Cost: "small"},
	"gcx instrumentation services exclude": {Cost: "small"},
	"gcx instrumentation services clear":   {Cost: "small"},

	// skills
	"gcx agent skills install":   {Cost: "small"},
	"gcx agent skills list":      {Cost: "small"},
	"gcx agent skills get":       {Cost: "small (medium for large skills)", Hint: "<name> [references/<file>]"},
	"gcx agent skills update":    {Cost: "small"},
	"gcx agent skills uninstall": {Cost: "small"},

	// ext — extension output belongs to third-party code
	"gcx ext":           {Cost: "large", Hint: "Runs a third-party extension; its output is not gcx's. Run only extensions the user asked for. Example: <name> [args...]"},
	"gcx ext install":   {Cost: "small", Hint: "<git-url> --force | installs third-party code; install only extensions the user asked for"},
	"gcx ext list":      {Cost: "small"},
	"gcx ext uninstall": {Cost: "small"},
	"gcx ext update":    {Cost: "small"},

	// -----------------------------------------------------------------------
	// Dashboards provider
	// -----------------------------------------------------------------------
	"gcx dashboards list":             {Cost: "medium", Hint: "-o json"},
	"gcx dashboards get":              {Cost: "small", Hint: "<name> -o json"},
	"gcx dashboards create":           {Cost: "small", Hint: "-f <manifest.yaml>. Write new manifests as apiVersion dashboard.grafana.app/v2 (TabsLayout and RowsLayout need v2) unless the server has no v2; the manifest's apiVersion is used when the server serves it. Add --draft only when 'gcx resources get lifecyclesettings.dashboardlifecycle.grafana.app/default --jq .spec.draftMode' prints true; --draft fails when draft mode is off or unavailable."},
	"gcx dashboards update":           {Cost: "small", Hint: "<name> -f <manifest.yaml>"},
	"gcx dashboards delete":           {Cost: "small"},
	"gcx dashboards install":          {Cost: "small", Hint: "--grafana-com <id> --datasource <uid> -o json"},
	"gcx dashboards search":           {Cost: "medium", Hint: "Prefer 'gcx resources search' for topics. Use this command for text search when global search is unavailable, or to filter with --tag or --folder."},
	"gcx dashboards list-versions":    {Cost: "small", Hint: "<name> -o json"},
	"gcx dashboards versions restore": {Cost: "small"},

	// -----------------------------------------------------------------------
	// Alert provider
	// -----------------------------------------------------------------------
	"gcx alert groups get":                       {Cost: "small"},
	"gcx alert groups list":                      {Cost: "small"},
	"gcx alert groups status":                    {Cost: "medium", Hint: "<name> -o json"},
	"gcx alert instances list":                   {Cost: "large", Hint: "--state firing --group <name> -o json"},
	"gcx alert rules get":                        {Cost: "small"},
	"gcx alert rules list":                       {Cost: "medium", Hint: "--folder <uid> --group <name> -o json"},
	"gcx alert state-history list":               {Cost: "medium", Hint: "Recorded state transitions from Grafana's alerting history backend (needs Loki or annotations configured). Scope with --rule <uid> --from now-24h --to now --label key=value --limit N -o json. The annotations backend requires --rule."},
	"gcx alert ruler namespaces list":            {Cost: "small", Hint: "--datasource <uid>"},
	"gcx alert ruler namespaces delete":          {Cost: "small", Hint: "<namespace> --datasource <uid> --force"},
	"gcx alert ruler groups list":                {Cost: "medium", Hint: "--datasource <uid> [--namespace <ns>] -o json"},
	"gcx alert ruler groups get":                 {Cost: "medium", Hint: "<namespace> <group> --datasource <uid>"},
	"gcx alert ruler groups upsert":              {Cost: "small", Hint: "<namespace> -f <file> --datasource <uid>"},
	"gcx alert ruler groups delete":              {Cost: "small", Hint: "<namespace> <group> --datasource <uid> --force"},
	"gcx alert contact-points list":              {Cost: "small"},
	"gcx alert contact-points get":               {Cost: "small"},
	"gcx alert contact-points create":            {Cost: "small"},
	"gcx alert contact-points update":            {Cost: "small"},
	"gcx alert contact-points delete":            {Cost: "small"},
	"gcx alert contact-points export":            {Cost: "medium", Hint: "--format yaml"},
	"gcx alert mute-timings list":                {Cost: "small"},
	"gcx alert mute-timings get":                 {Cost: "small"},
	"gcx alert mute-timings create":              {Cost: "small"},
	"gcx alert mute-timings update":              {Cost: "small"},
	"gcx alert mute-timings delete":              {Cost: "small"},
	"gcx alert mute-timings export":              {Cost: "medium", Hint: "--format yaml [--name <mute-timing>]"},
	"gcx alert notification-policies get":        {Cost: "small"},
	"gcx alert notification-policies set":        {Cost: "small"},
	"gcx alert notification-policies reset":      {Cost: "small"},
	"gcx alert notification-policies export":     {Cost: "medium", Hint: "--format yaml"},
	"gcx alert time-intervals list":              {Cost: "medium", Hint: "Use get <title> for one native manifest; --json metadata.name,spec.name narrows the inventory."},
	"gcx alert time-intervals get":               {Cost: "medium", Hint: "<title> -o yaml returns a native manifest; --json spec selects its configuration."},
	"gcx alert time-intervals create":            {Cost: "small", Hint: "-f manifest.yaml creates only; the server derives the API name."},
	"gcx alert time-intervals update":            {Cost: "small", Hint: "<current-title> -f manifest.yaml selects the current title; retain the fetched resourceVersion."},
	"gcx alert time-intervals delete":            {Cost: "small", Hint: "<title> --force"},
	"gcx alert template-groups list":             {Cost: "medium", Hint: "Use get <title> for one native manifest; --json metadata.name,spec.title,spec.kind narrows the inventory."},
	"gcx alert template-groups get":              {Cost: "medium", Hint: "<title> -o yaml returns a native manifest; --json spec selects its configuration."},
	"gcx alert template-groups create":           {Cost: "small", Hint: "-f manifest.yaml creates only; the server derives the API name."},
	"gcx alert template-groups update":           {Cost: "small", Hint: "<current-title> -f manifest.yaml selects the current title; retain the fetched resourceVersion."},
	"gcx alert template-groups delete":           {Cost: "small", Hint: "<title> --force"},
	"gcx scim settings get":                      {Cost: "small"},
	"gcx scim settings update":                   {Cost: "small"},
	"gcx scim users list":                        {Cost: "large", Hint: "Use --filter to select matching users. All matching pages are fetched."},
	"gcx scim users get":                         {Cost: "small"},
	"gcx scim users create":                      {Cost: "small"},
	"gcx scim users update":                      {Cost: "small"},
	"gcx scim users deactivate":                  {Cost: "small", Hint: "<id> --force --token-file <path>"},
	"gcx scim endpoint get":                      {Cost: "small"},
	"gcx alert routing-trees list":               {Cost: "small"},
	"gcx alert routing-trees get":                {Cost: "small", Hint: "<name> -o yaml"},
	"gcx alert routing-trees create":             {Cost: "small", Hint: "-f tree.yaml"},
	"gcx alert routing-trees update":             {Cost: "small", Hint: "<name> -f tree.yaml"},
	"gcx alert routing-trees delete":             {Cost: "small", Hint: "<name> --force"},
	"gcx alert templates list":                   {Cost: "small"},
	"gcx alert templates get":                    {Cost: "small"},
	"gcx alert templates upsert":                 {Cost: "small"},
	"gcx alert templates delete":                 {Cost: "small"},
	"gcx alert notification-history list":        {Cost: "large", Hint: "--since 1h --status firing --outcome error --receiver <cp> -o json"},
	"gcx alert notification-history list-alerts": {Cost: "medium", Hint: "--uuid <uuid> --since 1h -o json"},
	"gcx alert alertmanager-imports upsert":      {Cost: "small", Hint: "[<identifier>] (-f alertmanager.yaml [--template <file>]... | --from-datasource <uid>); run with --dry-run first to see renames; --promote needs --force"},
	"gcx alert alertmanager-imports get":         {Cost: "medium", Hint: "[<identifier>] -o json; secrets are masked and global is dropped, so do not re-import the output"},
	"gcx alert alertmanager-imports promote":     {Cost: "small", Hint: "<identifier> --force; merges the staged configuration permanently"},
	"gcx alert alertmanager-imports delete":      {Cost: "small", Hint: "<identifier> --force"},

	// -----------------------------------------------------------------------
	// App Observability provider
	// -----------------------------------------------------------------------
	"gcx appo11y overrides get":    {Cost: "small"},
	"gcx appo11y overrides update": {Cost: "small"},
	"gcx appo11y settings get":     {Cost: "small"},
	"gcx appo11y settings update":  {Cost: "small"},

	// -----------------------------------------------------------------------
	// Frontend Observability provider
	// -----------------------------------------------------------------------
	"gcx frontend apps apply-sourcemap":     {Cost: "small", Hint: "<app-name> -f <sourcemap-file>"},
	"gcx frontend apps create":              {Cost: "small"},
	"gcx frontend apps delete":              {Cost: "small"},
	"gcx frontend apps get":                 {Cost: "small"},
	"gcx frontend apps list":                {Cost: "small"},
	"gcx frontend apps delete-sourcemap":    {Cost: "small"},
	"gcx frontend apps list-sourcemaps":     {Cost: "small"},
	"gcx frontend apps update":              {Cost: "small"},
	"gcx frontend sessions get":             {Cost: "large", Hint: "<session-id> --app <app-id> -d <datasource-uid> --since 7d --save /tmp/session-<id>.txt"},
	"gcx frontend sessions list-recordings": {Cost: "small", Hint: "<session-id> --app <app-id>"},
	"gcx frontend sessions get-replay":      {Cost: "large", Hint: "<session-id> <recording-id> --app <app-id> --save /tmp/replay.json"},

	// -----------------------------------------------------------------------
	// Fleet provider
	// -----------------------------------------------------------------------
	"gcx fleet collectors create": {Cost: "small", Hint: "-f <manifest.yaml>"},
	"gcx fleet collectors delete": {Cost: "small"},
	"gcx fleet collectors get":    {Cost: "medium", Hint: "<id|name> --json spec.local_attributes,spec.remote_attributes,spec.updated_at"},
	"gcx fleet collectors list":   {Cost: "large", Hint: "--limit 50 --json spec.id,spec.local_attributes,spec.updated_at; use --limit 0 only for a complete fleet audit"},
	"gcx fleet collectors update": {Cost: "small"},
	"gcx fleet pipelines create":  {Cost: "small", Hint: "-f <manifest.yaml>"},
	"gcx fleet pipelines delete":  {Cost: "small"},
	"gcx fleet pipelines get":     {Cost: "small"},
	"gcx fleet pipelines list":    {Cost: "small"},
	"gcx fleet pipelines update":  {Cost: "small"},
	"gcx fleet tenant get-limits": {Cost: "small"},

	// -----------------------------------------------------------------------
	// IRM Incidents
	// -----------------------------------------------------------------------
	"gcx irm incidents activity add":    {Cost: "small"},
	"gcx irm incidents close":           {Cost: "small"},
	"gcx irm incidents create":          {Cost: "small"},
	"gcx irm incidents get":             {Cost: "small"},
	"gcx irm incidents get-pir":         {Cost: "small"},
	"gcx irm incidents list":            {Cost: "small"},
	"gcx irm incidents list-activity":   {Cost: "small"},
	"gcx irm incidents list-contexts":   {Cost: "small"},
	"gcx irm incidents open":            {Cost: "small"},
	"gcx irm incidents severities list": {Cost: "small"},
	"gcx irm incidents update":          {Cost: "small", Hint: "<id> --severity <label> --title <text>; the severity is the label, run `gcx irm incidents severities list` for the valid values"},

	// -----------------------------------------------------------------------
	// k6 provider
	// -----------------------------------------------------------------------
	"gcx k6 auth validate":                      {Cost: "small"},
	"gcx k6 auth token":                         {Cost: "small"},
	"gcx k6 env-vars create":                    {Cost: "small", Hint: "-f <manifest.yaml>"},
	"gcx k6 env-vars delete":                    {Cost: "small"},
	"gcx k6 env-vars list":                      {Cost: "small"},
	"gcx k6 env-vars update":                    {Cost: "small"},
	"gcx k6 load-tests create":                  {Cost: "small", Hint: "-f <manifest.yaml>. Running the created test consumes billable VU hours (" + docs.PerformanceTestingInvoice + ")."},
	"gcx k6 load-tests delete":                  {Cost: "small"},
	"gcx k6 load-tests delete-schedule":         {Cost: "small"},
	"gcx k6 load-tests get":                     {Cost: "small", Hint: "<id-or-name> [--project-id <id>]"},
	"gcx k6 load-tests get-schedule":            {Cost: "small"},
	"gcx k6 load-tests get-script":              {Cost: "large", Hint: "<load-test-id> --type javascript > script.js"},
	"gcx k6 load-tests list":                    {Cost: "small"},
	"gcx k6 load-tests list-metrics":            {Cost: "medium", Hint: "<load-test-id> [--run-count <count> | --run-id <id>] -o json"},
	"gcx k6 load-tests move":                    {Cost: "small"},
	"gcx k6 load-tests query":                   {Cost: "medium", Hint: "<load-test-id> 'increase' --metric http_reqs --run-count 5 -o json"},
	"gcx k6 load-tests start":                   {Cost: "small", Hint: "<load-test-id> [--idempotency-key <key>]. Starting a test consumes billable VU hours (" + docs.PerformanceTestingInvoice + ")."},
	"gcx k6 load-tests update":                  {Cost: "small"},
	"gcx k6 load-tests update-script":           {Cost: "small"},
	"gcx k6 label-keys create":                  {Cost: "small", Hint: "-f <request.yaml>"},
	"gcx k6 label-keys delete":                  {Cost: "small"},
	"gcx k6 label-keys list":                    {Cost: "small"},
	"gcx k6 label-keys update":                  {Cost: "small", Hint: "<id> -f <patch.yaml>"},
	"gcx k6 load-zones create":                  {Cost: "small"},
	"gcx k6 load-zones delete":                  {Cost: "small"},
	"gcx k6 load-zones list":                    {Cost: "small"},
	"gcx k6 load-zones list-allowed-projects":   {Cost: "small"},
	"gcx k6 load-zones update-allowed-projects": {Cost: "small"},
	"gcx k6 projects create":                    {Cost: "small", Hint: "-f <manifest.yaml>"},
	"gcx k6 projects delete":                    {Cost: "small"},
	"gcx k6 projects get":                       {Cost: "small"},
	"gcx k6 projects get-limits":                {Cost: "small"},
	"gcx k6 projects list":                      {Cost: "small"},
	"gcx k6 projects list-allowed-load-zones":   {Cost: "small"},
	"gcx k6 projects list-labels":               {Cost: "small"},
	"gcx k6 projects update":                    {Cost: "small"},
	"gcx k6 projects update-allowed-load-zones": {Cost: "small"},
	"gcx k6 projects update-labels":             {Cost: "small", Hint: "<project-id> -f <replacement.yaml> --force"},
	"gcx k6 projects update-limits":             {Cost: "small", Hint: "<project-id> -f <patch.yaml>"},
	"gcx k6 project-limits list":                {Cost: "small"},
	"gcx k6 options validate":                   {Cost: "small", Hint: "-f <request.yaml>"},
	"gcx k6 runs abort":                         {Cost: "small"},
	"gcx k6 runs artifacts download":            {Cost: "small", Hint: "<run-id> [artifact-path...] --output-dir <dir>"},
	"gcx k6 runs artifacts list":                {Cost: "medium", Hint: "<run-id> -o json; use artifacts download to write screenshots without returning their contents"},
	"gcx k6 runs delete":                        {Cost: "small"},
	"gcx k6 runs get":                           {Cost: "small"},
	"gcx k6 runs get-distribution":              {Cost: "small"},
	"gcx k6 runs get-insights":                  {Cost: "medium", Hint: "<run-id> -o json"},
	"gcx k6 runs get-script":                    {Cost: "large", Hint: "<run-id> --type javascript > script.js"},
	"gcx k6 runs list":                          {Cost: "medium", Hint: "--id <load-test-id> --json id,options.thresholds to inspect configured thresholds without the complete run configuration"},
	"gcx k6 runs list-labels":                   {Cost: "small"},
	"gcx k6 runs list-logs":                     {Cost: "large", Hint: "<run-id> [PIPELINE] --limit 50 -o json"},
	"gcx k6 runs list-metrics":                  {Cost: "medium", Hint: "<run-id> -o json"},
	"gcx k6 runs list-series":                   {Cost: "medium", Hint: "<run-id> '<metric>{<label>=<value>}' -o json"},
	"gcx k6 runs query":                         {Cost: "large", Hint: "<run-id> 'increase' --metric http_reqs --aggregate -o json"},
	"gcx k6 runs star":                          {Cost: "small"},
	"gcx k6 runs traces get":                    {Cost: "large", Hint: "<run-id> <trace-id> --json batches"},
	"gcx k6 runs traces list":                   {Cost: "large", Hint: "<run-id> --query '<TraceQL>' --limit 50 -o json"},
	"gcx k6 runs unstar":                        {Cost: "small"},
	"gcx k6 runs update":                        {Cost: "small", Hint: "<run-id> --note <text>"},
	"gcx k6 runs wait":                          {Cost: "small", Hint: "<run-id> --timeout 15m"},
	"gcx k6 schedules activate":                 {Cost: "small"},
	"gcx k6 schedules create":                   {Cost: "small", Hint: "-f <manifest.yaml>"},
	"gcx k6 schedules deactivate":               {Cost: "small"},
	"gcx k6 schedules delete":                   {Cost: "small"},
	"gcx k6 schedules get":                      {Cost: "small"},
	"gcx k6 schedules list":                     {Cost: "small"},
	"gcx k6 schedules update":                   {Cost: "small"},
	"gcx k6 test-run emit":                      {Cost: "small", Hint: "[test-name] --project-id <id> [--apply]. --apply starts a run that consumes billable VU hours (" + docs.PerformanceTestingInvoice + ")."},
	"gcx k6 test-run runs list":                 {Cost: "medium", Hint: "--id <load-test-id> --json id,options.thresholds to inspect configured thresholds without the complete run configuration"},
	"gcx k6 test-run status":                    {Cost: "medium", Hint: "--id <load-test-id> --json id,options.thresholds to inspect configured thresholds without the complete run configuration"},

	// -----------------------------------------------------------------------
	// Knowledge Graph provider
	// -----------------------------------------------------------------------
	"gcx kg entities query":       {Cost: "medium", Hint: "deprecated legacy Cypher search (entities, edges, pageNum, lastPage); retained through v1.x | prefer gcx kg graph query for new workflows and update output parsing | narrow MATCH and include LIMIT for targeted lookups"},
	"gcx kg kpi list":             {Cost: "small", Hint: "[--type Service] | KPI names, units, entity types and descriptions from the Knowledge Graph datasource; pass a name to 'gcx kg kpi query'"},
	"gcx kg kpi query":            {Cost: "medium", Hint: "<kpi> --cypher \"MATCH (n:<Type> {name: '<name>'}) RETURN n LIMIT 10\" [--since 1h | --from/--to] -o json | computes the KPI as Grafana's KPI panels do; Cypher must RETURN entity nodes; narrow with name/env/namespace and LIMIT; entities without data are left out, not always with a notice; each series has avg, max and last of ~300 samples over the window (prefer avg/max: last can be a partial bucket); --points adds every sample"},
	"gcx kg graph query":          {Cost: "medium", Hint: "<cypher-query> [--since 1h | --from/--to] -o json | read-only Cypher returning columns, rows and stats for projections, aggregates and bounded paths; output is table, json or yaml (no -o text) | needs a literal LIMIT even for a single count() row, capped per tenant (300 by default); rowCount equal to LIMIT can mean more rows | matches what existed at any point in the window (default last 1h; --from must be before --to, equal values are rejected) | discover env/site/namespace values with 'gcx kg meta scopes' instead of guessing them; before writing queries, read the schema once per window with 'gcx kg meta schema --from <start> --to <end> -o text' (each type with its properties, then every 'A --TYPE--> B') and use only the labels, properties, relationship types and directions it lists | a label, property, relationship type, direction or scope value that does not exist matches nothing or returns null, not an error | rows carry no insights: kg entities list --type <type> --property name=<name> [--insight any] and kg entities inspect return them, scoped by --env/--site/--namespace, the node's properties of the same names. Example: \"MATCH (n:Node {env: '<env>'}) RETURN n.name AS name ORDER BY name LIMIT 100\" --from <start> --to <end>"},
	"gcx kg entities correlate":   {Cost: "medium", Hint: "--alert-labels 'alertname=<name>,job=<job>' [--since 1h] | resolve the affected entities for a firing alert from its labels (the \"I have an alert, which entity?\" entry point) | provide alerts inline (repeatable), from an Alertmanager webhook via -f/stdin, or both | empty result exits 0 with a notice | use this instead of list/inspect when you have an alert rather than a known entity name"},
	"gcx kg diagnose":             {Cost: "medium", Hint: "[--env <env>] | run diagnostic checks on the Knowledge Graph pipeline: stack status, sanity checks, entity counts, scopes, telemetry configs, recording rule metrics, and an aggregate instrumentation-quality summary"},
	"gcx kg diagnose service":     {Cost: "medium", Hint: "<service-name> [--env <env>] | deep diagnosis for a specific service: entity lookup, relationships, per-service metrics, interpreted diagnosis with next steps"},
	"gcx kg diagnose labels":      {Cost: "medium", Hint: "validate the deployment_environment → asserts_env label mapping pipeline | identifies unmapped environments and orphaned asserts_env values"},
	"gcx kg entities list":        {Cost: "medium", Hint: "--type <type> [--env <env>] [--namespace <ns>] --since 1h -o json | use --property name=<value> to fetch a single entity by name | use --insight severity=critical|warning|info or --insight name=<assertion> to filter to entities with active insights (repeatable; matchers AND on the same assertion) | use --json type,name,scope when only entity identity is needed to reduce output size | run gcx kg meta scopes first to discover valid env/namespace/site values | 'gcx appo11y services list' provides a telemetry-based App Observability service inventory (instrumentation coverage) that does not require the Knowledge Graph"},
	"gcx kg stats":                {Cost: "medium", Hint: "--type <type> --since 1h -o json"},
	"gcx kg insights chart":       {Cost: "medium", Hint: "<Type--Name> --insight <name> [--label k=v ...] | returns time series + thresholds backing the insight chart"},
	"gcx kg insights sources":     {Cost: "medium", Hint: "<Type--Name> --insight <name> [--label k=v ...] --since 1h | returns the underlying PromQL metric names and label matchers sourcing the insight"},
	"gcx kg entities inspect":     {Cost: "medium", Hint: "--type <EntityType> --name <name> [--env <env>] [--namespace <ns>] | --type is required (run 'gcx kg meta schema' to list valid entity types); scope is auto-discovered if omitted; run 'gcx kg entities list --type <type> --property name=~<name>' first to confirm type and exact name"},
	"gcx kg meta all":             {Cost: "medium", Hint: "load all sections at once [--since 1h]"},
	"gcx kg meta logs":            {Cost: "small", Hint: "Loki label mappings for log drilldown"},
	"gcx kg meta metrics":         {Cost: "small", Hint: "asserts:* KPI catalog — Knowledge Graph recording rules (rate/error/latency, cpu/memory) + entity-property→Prometheus-label mapping for building selectors"},
	"gcx kg meta profiles":        {Cost: "small", Hint: "Pyroscope label mappings for profile drilldown"},
	"gcx kg meta schema":          {Cost: "medium", Hint: "entity types + relationships [--since 1h | --from/--to] | -o text prints each type with its properties, then every 'A --TYPE--> B' | JSON nests under .schema: --jq '.schema.entityTypes[] | select(.type == \"Pod\") | .properties' for one type's properties, --jq '.schema.relationships[]' for 'A --TYPE--> B' strings"},
	"gcx kg meta scopes":          {Cost: "small", Hint: "all valid env/namespace/site filter values — run before filtering entities"},
	"gcx kg meta traces":          {Cost: "small", Hint: "Tempo label mappings for trace drilldown"},
	"gcx kg derivations list":     {Cost: "small", Hint: "the stack's KgRelationDerivations; -o json for the manifests"},
	"gcx kg derivations get":      {Cost: "small", Hint: "<name> -o yaml returns the manifest to edit and push"},
	"gcx kg derivations push":     {Cost: "small", Hint: "-f derivation.yaml checks imports, types and properties against loaded schemas, then publishes; --dry-run to check only"},
	"gcx kg derivations delete":   {Cost: "small", Hint: "<name> --force"},
	"gcx kg model-rules upsert":   {Cost: "small"},
	"gcx kg model-rules delete":   {Cost: "small"},
	"gcx kg model-rules get":      {Cost: "small"},
	"gcx kg model-rules list":     {Cost: "small"},
	"gcx kg model-rules schema":   {Cost: "small", Hint: "live JSON Schema for ModelRules from backend — pipe to file for editor autocomplete"},
	"gcx kg open":                 {Cost: "small"},
	"gcx kg relabel-rules get":    {Cost: "small", Hint: "fetch prologue, epilogue, or generated Mimir relabel rules [--type generated]"},
	"gcx kg prom-rules upsert":    {Cost: "small"},
	"gcx kg prom-rules delete":    {Cost: "small"},
	"gcx kg prom-rules get":       {Cost: "small"},
	"gcx kg prom-rules list":      {Cost: "small"},
	"gcx kg prom-rules schema":    {Cost: "small", Hint: "live JSON Schema for Custom Prometheus rules from backend — pipe to file for editor autocomplete, or validate prom-rules YAML before upsert"},
	"gcx kg quality list":         {Cost: "medium", Hint: "--env <env> [--namespace <ns>] [--sort asc|desc] [--failed-check <id> ...] -o json | rank entities by instrumentation quality percent; --sort asc surfaces the worst-instrumented services first; filter to specific gaps with --failed-check (e.g. span-metrics, service-graph-metrics)"},
	"gcx kg quality get":          {Cost: "small", Hint: "<entity-name> --env <env> [--namespace <ns>] -o json | full quality report for one entity: per-check state/impact, remediation doc links, and resolved query templates"},
	"gcx kg status":               {Cost: "small"},
	"gcx kg thresholds get":       {Cost: "small", Hint: "summarize the whole v1 threshold config; use -o yaml for the full kind: Thresholds resource envelope"},
	"gcx kg thresholds list":      {Cost: "small", Hint: "--category request|resource | per-category thresholds as items with scope=custom|global (v1 has no health category)"},
	"gcx kg thresholds upsert":    {Cost: "small", Hint: "--record R --expr E [--label k=v ...] | create or update ONE threshold; gcx sends the full {record, expr, labels} triple and the backend matches on record+labels (plus expr unless it is a plain number), so a changed numeric expr updates in place while a changed label creates a new threshold"},
	"gcx kg thresholds delete":    {Cost: "small", Hint: "--record R --expr E [--label k=v ...] | delete ONE threshold; copy record, expr and labels from thresholds list; needs --force in agent mode; a declined prompt exits 5"},
	"gcx kg thresholds update":    {Cost: "small", Hint: "-f thresholds.yaml | DESTRUCTIVE: replaces the WHOLE threshold config, removing anything absent from the file; accepts the kind: Thresholds document from get -o yaml; strict decoding rejects unknown keys, extra YAML documents and unquoted numeric strings; needs --force in agent mode; a declined prompt exits 5"},
	"gcx kg suppressions upsert":  {Cost: "small", Hint: "-f suppressions.yaml (or pipe YAML via stdin; accepts piped suppressions list output, exact field names required) | upsert (create or update) one or more alert suppressions; never deletes remote entries absent from the file; add --dry-run to validate against the backend and preview the remote->local diff without uploading"},
	"gcx kg suppressions delete":  {Cost: "small"},
	"gcx kg suppressions list":    {Cost: "small"},
	"gcx kg notifications list":   {Cost: "small", Hint: "[--category request|resource|health|slo] | list alert notification configs (AlertConfig); distinct from suppressions (disabled-alert configs)"},
	"gcx kg notifications get":    {Cost: "small", Hint: "<name> | get one alert notification config by name (list-then-filter; no by-name GET on the backend)"},
	"gcx kg notifications upsert": {Cost: "small", Hint: "-f notifications.yaml (or pipe YAML from notifications get/list) | accepts an alertConfigs wrapper, one config, or a config list; exact field names required; never deletes absent remote entries"},
	"gcx kg notifications delete": {Cost: "small"},
	"gcx kg dashboards list":      {Cost: "small", Hint: "list entity KPI-drawer dashboard configs for every entity type, one row per config"},
	"gcx kg dashboards get":       {Cost: "small", Hint: "<EntityType> | dashboard configs for one entity type; -o yaml output can be edited and passed back to upsert"},
	"gcx kg dashboards upsert":    {Cost: "small", Hint: "<EntityType> -f dashboards.yaml (or pipe YAML) | link dashboards to an entity type; dashboardUri is required and is the identity (same URI replaces); accepts one config, a list, or the get wrapper; property matcher ops accept EQUALS, NOT_EQUALS, STARTS_WITH, ENDS_WITH, CONTAINS, IN, IS_NULL, IS_NOT_NULL or the wire symbols"},
	"gcx kg dashboards delete":    {Cost: "small", Hint: "<EntityType> -f dashboards.yaml | unlink dashboards; matches on dashboardUri only and an unknown URI is a silent no-op; needs --force in agent mode; a declined prompt exits 5"},
	"gcx kg entities upsert":      {Cost: "small", Hint: "--domain <d|tenant/<name>> --type <Type> --name <n> [--scope k=v] [--property k=v] [--ttl 1h] | upsert a custom (API-origin) entity; experimental (KG write API, gated server-side)"},
	"gcx kg entities delete":      {Cost: "small", Hint: "<Type--Name> --domain <d|tenant/<name>> [--scope k=v] [--force] | delete a custom entity; --scope must match the value used at upsert; experimental (KG write API, gated server-side)"},
	"gcx kg relationships upsert": {Cost: "small", Hint: "--type <REL> --domain <d|tenant/<name>> --from <domain/Type/name> --to <domain/Type/name> [--from-scope k=v] [--to-scope k=v] [--ttl 1h] | upsert a custom edge; both endpoints must already exist; a tenant-domain ref is tenant/<name>/Type/name; experimental (KG write API, gated server-side)"},
	"gcx kg relationships delete": {Cost: "small", Hint: "--type <REL> --from <domain/Type/name> --to <domain/Type/name> [--force] | delete a custom edge; a tenant-domain ref is tenant/<name>/Type/name; --from/--to must match the values used at upsert; experimental (KG write API, gated server-side)"},

	// -----------------------------------------------------------------------
	// Logs provider
	// -----------------------------------------------------------------------
	"gcx logs labels":  {Cost: "small"},
	"gcx logs metrics": {Cost: "large", Hint: "'rate({job=\"myapp\"}[5m])' --since 1h -o json"},
	"gcx logs query":   {Cost: "large", Hint: "'{job=\"myapp\"}' --since 1h --limit 100 -o json | add --dropped-logs to fetch lines Adaptive Logs dropped | Docs: " + docs.LogQL},
	"gcx logs series":  {Cost: "medium", Hint: "--match '{job=\"myapp\"}' -o json"},

	// Logs adaptive
	"gcx logs adaptive drop-rules create": {Cost: "small"},
	"gcx logs adaptive drop-rules delete": {Cost: "small"},
	"gcx logs adaptive drop-rules get":    {Cost: "small"},
	"gcx logs adaptive drop-rules list":   {Cost: "small", Hint: "Docs: " + docs.AdaptiveLogs},
	"gcx logs adaptive drop-rules update": {Cost: "small"},
	"gcx logs adaptive exemptions create": {Cost: "small"},
	"gcx logs adaptive exemptions delete": {Cost: "small"},
	"gcx logs adaptive exemptions list":   {Cost: "small"},
	"gcx logs adaptive exemptions update": {Cost: "small"},
	"gcx logs adaptive patterns list":     {Cost: "small"},
	"gcx logs adaptive patterns stats":    {Cost: "small"},
	"gcx logs adaptive segments create":   {Cost: "small"},
	"gcx logs adaptive segments delete":   {Cost: "small"},
	"gcx logs adaptive segments list":     {Cost: "small"},
	"gcx logs adaptive segments update":   {Cost: "small"},

	// Logs archive
	"gcx logs archive destinations create": {Cost: "small"},
	"gcx logs archive destinations delete": {Cost: "small"},
	"gcx logs archive destinations get":    {Cost: "small"},
	"gcx logs archive destinations list":   {Cost: "small", Hint: "Docs: " + docs.AdaptiveLogsArchive},
	"gcx logs archive principal get":       {Cost: "small"},
	"gcx logs archive streams create":      {Cost: "small"},
	"gcx logs archive streams delete":      {Cost: "small"},
	"gcx logs archive streams get":         {Cost: "small"},
	"gcx logs archive streams list":        {Cost: "small"},
	"gcx logs archive streams update":      {Cost: "small"},

	// -----------------------------------------------------------------------
	// Metrics provider
	// -----------------------------------------------------------------------
	"gcx metrics labels":   {Cost: "small"},
	"gcx metrics metadata": {Cost: "medium", Hint: "--metric <name> -o json"},
	"gcx metrics query":    {Cost: "large", Hint: "'up' --since 1h -o json | Docs: " + docs.PromQL},

	// Metrics adaptive
	"gcx metrics adaptive metrics get":           {Cost: "small", Hint: "<metric> -o json"},
	"gcx metrics adaptive metrics list":          {Cost: "small", Hint: "Docs: " + docs.AdaptiveMetrics},
	"gcx metrics adaptive recommendations apply": {Cost: "small"},
	"gcx metrics adaptive recommendations diff":  {Cost: "medium", Hint: "<metric> -o json"},
	"gcx metrics adaptive recommendations list":  {Cost: "small", Hint: "Docs: " + docs.AdaptiveMetrics},
	"gcx metrics adaptive rules create":          {Cost: "small"},
	"gcx metrics adaptive rules delete":          {Cost: "small"},
	"gcx metrics adaptive rules get":             {Cost: "small"},
	"gcx metrics adaptive rules list":            {Cost: "small"},
	"gcx metrics adaptive rules update":          {Cost: "small"},
	"gcx metrics adaptive segments create":       {Cost: "small"},
	"gcx metrics adaptive segments delete":       {Cost: "small"},
	"gcx metrics adaptive segments get":          {Cost: "small"},
	"gcx metrics adaptive segments list":         {Cost: "small"},
	"gcx metrics adaptive segments update":       {Cost: "small"},
	"gcx metrics adaptive exemptions create":     {Cost: "small"},
	"gcx metrics adaptive exemptions delete":     {Cost: "small"},
	"gcx metrics adaptive exemptions get":        {Cost: "small"},
	"gcx metrics adaptive exemptions list":       {Cost: "small"},
	"gcx metrics adaptive exemptions update":     {Cost: "small"},

	// -----------------------------------------------------------------------
	// IRM OnCall
	// -----------------------------------------------------------------------
	// alert-groups discovery: cost annotations
	// reflect the cap/filter shape; hints surface the rich-shape pivots and
	// the opt-out flags so the agent picks the right verb on the first try.
	"gcx irm oncall alert-groups list": {
		Cost: "small (large with --all)",
		Hint: "Defaults to firing+acknowledged+silenced root groups (matches OnCall UI). Use --all to include resolved + child groups (much larger). Filter with --state, --team, --integration, --max-age, --mine. Example: --state firing --team prod-sre.",
	},
	"gcx irm oncall alert-groups get": {
		Cost: "small",
		Hint: "Returns the rich K8s envelope with status.links.alert.rule.uid (pivot to `gcx alert instances list --rule <uid>`), status.links.dashboard.uid (pivot to `gcx resources get dashboards/<uid>`), and status.subject.labels (denylist-filtered commonLabels). list-alerts is unnecessary for typical drilldowns — get already carries the cross-provider pivots.",
	},
	"gcx irm oncall alert-groups list-alerts": {
		Cost: "medium (small with --slim)",
		Hint: "Rich-by-default: N+1 per-alert retrieves under bounded concurrency populate status.links.alert.rule.uid and status.links.dashboard.uid for each alert. Pass --slim to skip the N+1 and return slim envelopes (no links, no dimensions). Pass --history to opt out of collapse-by-label-set. 100-alert cap; --limit 0 removes it.",
	},
	// alert-groups action verbs: bulk-by-filter composes with the
	// same flag set as `list`; agent mode requires --yes when count > 1.
	"gcx irm oncall alert-groups acknowledge": {
		Cost: "small (medium with broad filter)",
		Hint: "Single-target: pass <id>. Bulk-by-filter: pass --team / --state / --integration / --max-age / --mine (same names as `alert-groups list`). Agent mode requires --yes when the matched count > 1 (no auto-confirm of destructive bulk operations). Idempotent: re-running on an already-acked group reports changed:false.",
	},
	"gcx irm oncall alert-groups unacknowledge": {
		Cost: "small (medium with broad filter)",
		Hint: "Reverts acknowledge → firing. Filters mirror `alert-groups list`. Agent mode requires --yes when count > 1. Idempotent: already-firing groups report changed:false.",
	},
	"gcx irm oncall alert-groups resolve": {
		Cost: "small (medium with broad filter)",
		Hint: "Closes the alert group (firing → resolved). Filters mirror `alert-groups list`. Agent mode requires --yes when count > 1. Idempotent: already-resolved groups report changed:false.",
	},
	"gcx irm oncall alert-groups unresolve": {
		Cost: "small (medium with broad filter)",
		Hint: "Reverts resolve → firing. Filters mirror `alert-groups list`. Agent mode requires --yes when count > 1. Idempotent: already-firing groups report changed:false.",
	},
	"gcx irm oncall alert-groups silence": {
		Cost: "small (medium with broad filter)",
		Hint: "Mutes the group for --duration seconds (default 3600). Filters mirror `alert-groups list`. Agent mode requires --yes when count > 1. Idempotent: already-silenced groups report changed:false.",
	},
	"gcx irm oncall alert-groups unsilence": {
		Cost: "small (medium with broad filter)",
		Hint: "Reverts silence → firing. Filters mirror `alert-groups list`. Agent mode requires --yes when count > 1. Idempotent: already-firing groups report changed:false.",
	},
	"gcx irm oncall alert-groups delete": {
		Cost: "small (medium with broad filter)",
		Hint: "Destructive: removes the alert group entirely (no idempotent skip). Filters mirror `alert-groups list`. Agent mode requires --yes when count > 1.",
	},
	"gcx irm oncall escalate":                            {Cost: "small", Hint: "--title \"title\" --user-ids id1,id2"},
	"gcx irm oncall escalation-chains create":            {Cost: "small", Hint: "-f chain.yaml"},
	"gcx irm oncall escalation-chains delete":            {Cost: "small"},
	"gcx irm oncall escalation-chains get":               {Cost: "small"},
	"gcx irm oncall escalation-chains list":              {Cost: "small"},
	"gcx irm oncall escalation-chains update":            {Cost: "small", Hint: "<id> -f chain.yaml"},
	"gcx irm oncall escalation-policies create":          {Cost: "small", Hint: "-f policy.yaml (run `escalation-policies list-step-types` for allowed step values)"},
	"gcx irm oncall escalation-policies delete":          {Cost: "small"},
	"gcx irm oncall escalation-policies get":             {Cost: "small"},
	"gcx irm oncall escalation-policies list":            {Cost: "small"},
	"gcx irm oncall escalation-policies list-step-types": {Cost: "small"},
	"gcx irm oncall escalation-policies steps list":      {Cost: "small", Hint: "Older spelling. Use `escalation-policies list-step-types`."},
	"gcx irm oncall escalation-policies update-position": {Cost: "small", Hint: "<id> --position <n>; zero-based. The only way to set the order. The backend never reports a position, so the current order is not readable."},
	"gcx irm oncall escalation-policies update":          {Cost: "small", Hint: "<id> -f policy.yaml"},
	"gcx irm oncall integrations create":                 {Cost: "small", Hint: "-f integration.yaml"},
	"gcx irm oncall integrations delete":                 {Cost: "small"},
	"gcx irm oncall integrations get":                    {Cost: "small"},
	"gcx irm oncall integrations list":                   {Cost: "small"},
	"gcx irm oncall integrations update":                 {Cost: "small", Hint: "<id> -f integration.yaml"},
	"gcx irm oncall integrations get-templates":          {Cost: "medium", Hint: "<id> --json <field,...> or --jq <expression> to select only the required template fields"},
	"gcx irm oncall integrations update-templates":       {Cost: "medium", Hint: "<id> --json <field,...> or --jq <expression> to select only the required template fields"},
	"gcx irm oncall integrations start-maintenance":      {Cost: "small", Hint: "<id> [--mode maintenance|debug] [--duration 3600|10800|21600|43200|86400]"},
	"gcx irm oncall integrations stop-maintenance":       {Cost: "small"},
	"gcx irm oncall organizations get":                   {Cost: "small"},
	"gcx irm oncall personal-notification-rules create":  {Cost: "small", Hint: "-f rule.yaml"},
	"gcx irm oncall personal-notification-rules delete":  {Cost: "small"},
	"gcx irm oncall personal-notification-rules get":     {Cost: "small"},
	"gcx irm oncall personal-notification-rules list":    {Cost: "medium", Hint: "Use --json spec.user,spec.important or --jq to select rules after the full fetch"},
	"gcx irm oncall personal-notification-rules update":  {Cost: "small", Hint: "<id> -f rule.yaml"},
	"gcx irm oncall resolution-notes create":             {Cost: "small", Hint: "-f note.yaml"},
	"gcx irm oncall resolution-notes delete":             {Cost: "small"},
	"gcx irm oncall resolution-notes get":                {Cost: "small"},
	"gcx irm oncall resolution-notes list": {
		Cost: "small (large with --limit 0)",
		Hint: "Filter to one alert group with --alert-group <id>. Defaults to --limit 50; --limit 0 reads every resolution note in the org.",
	},
	"gcx irm oncall resolution-notes update":     {Cost: "small", Hint: "<id> -f note.yaml"},
	"gcx irm oncall routes create":               {Cost: "small", Hint: "-f route.yaml (run `routes list-filter-types` for filtering_term_type values)"},
	"gcx irm oncall routes delete":               {Cost: "small"},
	"gcx irm oncall routes filter-types list":    {Cost: "small", Hint: "Older spelling. Use `routes list-filter-types`."},
	"gcx irm oncall routes get":                  {Cost: "small"},
	"gcx irm oncall routes list":                 {Cost: "small"},
	"gcx irm oncall routes list-filter-types":    {Cost: "small"},
	"gcx irm oncall routes update-position":      {Cost: "small", Hint: "<id> --position <n>; zero-based, routes match top down. The only way to set the order. The backend never reports a position, so the current order is not readable."},
	"gcx irm oncall routes update":               {Cost: "small", Hint: "<id> -f route.yaml"},
	"gcx irm oncall schedules create":            {Cost: "small", Hint: "-f schedule.yaml"},
	"gcx irm oncall schedules delete":            {Cost: "small"},
	"gcx irm oncall schedules get":               {Cost: "small"},
	"gcx irm oncall schedules list":              {Cost: "small"},
	"gcx irm oncall schedules list-final-shifts": {Cost: "medium", Hint: "<schedule-id> --start 2024-01-01 --end 2024-01-31 -o json"},
	"gcx irm oncall schedules update":            {Cost: "small", Hint: "<id> -f schedule.yaml"},
	"gcx irm oncall shift-swaps create":          {Cost: "small", Hint: "-f swap.yaml"},
	"gcx irm oncall shift-swaps delete":          {Cost: "small"},
	"gcx irm oncall shift-swaps get":             {Cost: "small"},
	"gcx irm oncall shift-swaps list":            {Cost: "small"},
	"gcx irm oncall shift-swaps update":          {Cost: "small", Hint: "<id> -f swap.yaml"},
	"gcx irm oncall shifts create":               {Cost: "small", Hint: "-f shift.yaml"},
	"gcx irm oncall shifts delete":               {Cost: "small"},
	"gcx irm oncall shifts get":                  {Cost: "small"},
	"gcx irm oncall shifts list":                 {Cost: "small"},
	"gcx irm oncall shifts update":               {Cost: "small", Hint: "<id> -f shift.yaml"},
	"gcx irm oncall slack-channels list":         {Cost: "small"},
	"gcx irm oncall teams get":                   {Cost: "small"},
	"gcx irm oncall teams get-team-hours":        {Cost: "small"},
	"gcx irm oncall teams list":                  {Cost: "small"},
	"gcx irm oncall teams update-team-hours":     {Cost: "small", Hint: "<id> -f hours.yaml"},
	"gcx irm oncall user-groups list":            {Cost: "small"},
	"gcx irm oncall users current":               {Cost: "small"},
	"gcx irm oncall users get":                   {Cost: "small"},
	"gcx irm oncall users list":                  {Cost: "small"},
	"gcx irm oncall webhooks create":             {Cost: "small", Hint: "-f webhook.yaml (run `webhooks list-triggers` and `webhooks list-presets` for allowed values)"},
	"gcx irm oncall webhooks delete":             {Cost: "small"},
	"gcx irm oncall webhooks get":                {Cost: "small"},
	"gcx irm oncall webhooks list":               {Cost: "small"},
	"gcx irm oncall webhooks list-presets":       {Cost: "small"},
	"gcx irm oncall webhooks list-triggers":      {Cost: "small"},
	"gcx irm oncall webhooks presets list":       {Cost: "small", Hint: "Older spelling. Use `webhooks list-presets`."},
	"gcx irm oncall webhooks triggers list":      {Cost: "small", Hint: "Older spelling. Use `webhooks list-triggers`."},
	"gcx irm oncall webhooks update":             {Cost: "small", Hint: "<id> -f webhook.yaml"},

	// Experimental plugin operations
	"gcx irm plugin sync": {Cost: "small", Hint: "Run after you create a Grafana team or user, before you create the IRM objects that reference it. A successful request can leave the IRM copy out of date. If the IRM create returns \"Object does not exist\", wait before you retry the create."},

	// -----------------------------------------------------------------------
	// Profiles provider
	// -----------------------------------------------------------------------
	"gcx profiles adaptive":           {Cost: "small"},
	"gcx profiles labels":             {Cost: "small"},
	"gcx profiles list-profile-types": {Cost: "small"},
	"gcx profiles metrics":            {Cost: "large", Hint: "'{service_name=\"frontend\"}' --profile-type cpu --since 1h -o json"},
	"gcx profiles query":              {Cost: "large", Hint: "'{service_name=\"frontend\"}' --profile-type cpu --since 1h -o json | Docs: " + docs.PyroscopeQueries},
	"gcx profiles series":             {Cost: "large", Hint: `--match '{service_name="frontend"}' --label-name namespace --label-name pod --since 1h -o json`},

	// -----------------------------------------------------------------------
	// Agent Observability provider
	// -----------------------------------------------------------------------
	"gcx agento11y agents get":           {Cost: "small"},
	"gcx agento11y agents list":          {Cost: "small"},
	"gcx agento11y agents list-versions": {Cost: "small"},

	"gcx agento11y conversations annotate":         {Cost: "small"},
	"gcx agento11y conversations get":              {Cost: "medium", Hint: "<conversation-id> -o json"},
	"gcx agento11y conversations list":             {Cost: "small"},
	"gcx agento11y conversations list-annotations": {Cost: "small"},
	"gcx agento11y conversations search":           {Cost: "medium", Hint: "--from 2024-01-01 --to 2024-01-31 -o json"},

	"gcx agento11y evaluators delete": {Cost: "small"},
	"gcx agento11y evaluators get":    {Cost: "small"},
	"gcx agento11y evaluators list":   {Cost: "small"},
	"gcx agento11y evaluators test":   {Cost: "medium", Hint: "<evaluator-id> -o json"},
	"gcx agento11y evaluators upsert": {Cost: "small"},

	"gcx agento11y generations get":         {Cost: "medium", Hint: "<generation-id> -o json"},
	"gcx agento11y generations list-scores": {Cost: "small"},

	"gcx agento11y guards create": {Cost: "small"},
	"gcx agento11y guards delete": {Cost: "small"},
	"gcx agento11y guards get":    {Cost: "small"},
	"gcx agento11y guards list":   {Cost: "small"},
	"gcx agento11y guards update": {Cost: "small"},

	"gcx agento11y judge list-models":    {Cost: "small"},
	"gcx agento11y judge list-providers": {Cost: "small"},

	"gcx agento11y rules create":         {Cost: "small"},
	"gcx agento11y rules delete":         {Cost: "small"},
	"gcx agento11y rules get":            {Cost: "small"},
	"gcx agento11y rules list":           {Cost: "small"},
	"gcx agento11y rules list-scores":    {Cost: "medium", Hint: "<rule-id> --passed=false --limit 100 -o json"},
	"gcx agento11y rules update":         {Cost: "small"},
	"gcx agento11y rules actions create": {Cost: "small"},
	"gcx agento11y rules actions delete": {Cost: "small"},
	"gcx agento11y rules actions get":    {Cost: "small"},
	"gcx agento11y rules actions list":   {Cost: "small"},
	"gcx agento11y rules actions update": {Cost: "small"},

	"gcx agento11y templates get":           {Cost: "small"},
	"gcx agento11y templates list":          {Cost: "small"},
	"gcx agento11y templates list-versions": {Cost: "small"},

	"gcx agento11y model-rates list":    {Cost: "small"},
	"gcx agento11y model-rates create":  {Cost: "small", Hint: "--provider openai --model gpt-5.5 --price-input 2.00 --price-output 8.00"},
	"gcx agento11y model-rates delete":  {Cost: "small", Hint: "--provider openai --model gpt-5.5 --effective-from <ts>"},
	"gcx agento11y model-cards get":     {Cost: "small", Hint: "openai/gpt-4o-mini -o json"},
	"gcx agento11y model-cards list":    {Cost: "small", Hint: "--provider openai --min-context-length 100000 -o json"},
	"gcx agento11y model-rates resolve": {Cost: "small", Hint: "--provider openai --model gpt-5.5 -o json"},

	"gcx agento11y saved-conversations list":        {Cost: "small"},
	"gcx agento11y saved-conversations get":         {Cost: "medium", Hint: "<saved-id> -o json"},
	"gcx agento11y saved-conversations save":        {Cost: "small"},
	"gcx agento11y saved-conversations delete":      {Cost: "small"},
	"gcx agento11y saved-conversations create":      {Cost: "small", Hint: "-f fixture.json -o json"},
	"gcx agento11y saved-conversations collections": {Cost: "small"},

	"gcx agento11y collections list":                {Cost: "small"},
	"gcx agento11y collections get":                 {Cost: "small"},
	"gcx agento11y collections create":              {Cost: "small"},
	"gcx agento11y collections update":              {Cost: "small"},
	"gcx agento11y collections delete":              {Cost: "small"},
	"gcx agento11y collections list-conversations":  {Cost: "small"},
	"gcx agento11y collections add-conversations":   {Cost: "small"},
	"gcx agento11y collections remove-conversation": {Cost: "small"},

	"gcx agento11y human-evaluators list": {Cost: "small", Hint: "-o json"},

	"gcx agento11y review-queues list":        {Cost: "small"},
	"gcx agento11y review-queues get":         {Cost: "medium", Hint: "<collection-id> [--conversation <conversation-id>] -o json"},
	"gcx agento11y review-queues update":      {Cost: "small", Hint: "<collection-id> --rubric <human-evaluator-id> -o json"},
	"gcx agento11y review-queues create":      {Cost: "small", Hint: "-f review-queue.yaml -o json"},
	"gcx agento11y review-queues list-scores": {Cost: "medium", Hint: "<collection-id> --limit 100 -o json"},

	"gcx agento11y reviews create": {Cost: "small", Hint: "-f review.yaml -o json"},

	"gcx agento11y experiments list":               {Cost: "small"},
	"gcx agento11y experiments get":                {Cost: "small"},
	"gcx agento11y experiments create":             {Cost: "small"},
	"gcx agento11y experiments update":             {Cost: "small"},
	"gcx agento11y experiments cancel":             {Cost: "small"},
	"gcx agento11y experiments list-scores":        {Cost: "medium", Hint: "<run-id> --limit 50 -o json"},
	"gcx agento11y experiments get-report":         {Cost: "medium", Hint: "<run-id> -o json"},
	"gcx agento11y experiments list-filter-values": {Cost: "small", Hint: "--source external -o json"},
	"gcx agento11y experiments list-trials": {
		Cost: "small",
		Hint: "<run-id> -o json",
	},
	"gcx agento11y experiments pull": {
		Cost: "large",
		Hint: "<run-id> --output-dir ./exports/<run-id>",
	},

	"gcx agento11y experiments test-suites list":             {Cost: "small"},
	"gcx agento11y experiments test-suites get":              {Cost: "small", Hint: "<suite-id> -o yaml"},
	"gcx agento11y experiments test-suites create":           {Cost: "small"},
	"gcx agento11y experiments test-suites update":           {Cost: "small"},
	"gcx agento11y experiments test-suites versions create":  {Cost: "small"},
	"gcx agento11y experiments test-suites versions publish": {Cost: "small"},
	"gcx agento11y experiments test-suites cases list":       {Cost: "small", Hint: "<suite-id> <version> -o json"},
	"gcx agento11y experiments test-suites cases get":        {Cost: "small", Hint: "<suite-id> <version> <test-case-id> -o yaml"},
	"gcx agento11y experiments test-suites cases upsert":     {Cost: "small"},
	"gcx agento11y experiments test-suites cases update":     {Cost: "small"},
	"gcx agento11y experiments test-suites cases delete":     {Cost: "small"},
	"gcx agento11y experiments trials get":                   {Cost: "small", Hint: "<trial-id> -o yaml"},
	"gcx agento11y experiments trials create":                {Cost: "small"},
	"gcx agento11y experiments trials update":                {Cost: "small"},
	"gcx agento11y experiments trials list-scores":           {Cost: "medium", Hint: "<trial-id> -o json"},
	"gcx agento11y experiments trials list-artifacts":        {Cost: "small", Hint: "<trial-id> -o json"},

	// -----------------------------------------------------------------------
	// SLO provider
	// -----------------------------------------------------------------------
	"gcx slo definitions delete":   {Cost: "small"},
	"gcx slo definitions get":      {Cost: "small"},
	"gcx slo definitions list":     {Cost: "medium", Hint: "--limit 50 -o json"},
	"gcx slo definitions pull":     {Cost: "medium", Hint: "-d ./slo-definitions"},
	"gcx slo definitions push":     {Cost: "medium", Hint: "./definitions.yaml --dry-run"},
	"gcx slo definitions status":   {Cost: "medium", Hint: "<uuid> -o json"},
	"gcx slo definitions timeline": {Cost: "medium", Hint: "<uuid> --since 7d -o json"},
	"gcx slo reports delete":       {Cost: "small"},
	"gcx slo reports get":          {Cost: "small"},
	"gcx slo reports list":         {Cost: "small"},
	"gcx slo reports pull":         {Cost: "medium", Hint: "-d ./slo-reports"},
	"gcx slo reports push":         {Cost: "medium", Hint: "./reports.yaml --dry-run"},
	"gcx slo reports status":       {Cost: "medium", Hint: "<uuid> -o json"},
	"gcx slo reports timeline":     {Cost: "medium", Hint: "<uuid> --since 7d -o json"},

	// -----------------------------------------------------------------------
	// Synthetic Monitoring provider
	// -----------------------------------------------------------------------
	"gcx synthetic-monitoring checks create":      {Cost: "small", Hint: "-f <check.yaml>. Creates a billable check: each test execution and its resulting metrics/logs count toward Grafana Cloud usage (" + docs.SyntheticMonitoringInvoice + ")."},
	"gcx synthetic-monitoring checks delete":      {Cost: "small"},
	"gcx synthetic-monitoring checks get":         {Cost: "small"},
	"gcx synthetic-monitoring checks list":        {Cost: "small"},
	"gcx synthetic-monitoring checks status":      {Cost: "medium", Hint: "--job <name> -o json"},
	"gcx synthetic-monitoring checks test":        {Cost: "medium", Hint: "-f <check.yaml>. Runs the check once without saving it, then polls Loki for per-probe results. Billed the same as a scheduled execution (" + docs.SyntheticMonitoringInvoice + ")."},
	"gcx synthetic-monitoring checks timeline":    {Cost: "medium", Hint: "<id> --since 1h -o json"},
	"gcx synthetic-monitoring checks update":      {Cost: "small", Hint: "<name> -f <check.yaml>. Frequency and probe changes affect billable execution volume (" + docs.SyntheticMonitoringInvoice + ")."},
	"gcx synthetic-monitoring query":              {Cost: "small", Hint: "<name> -p job=<job> -p instance=<target> -p frequency=<ms>"},
	"gcx synthetic-monitoring queries get":        {Cost: "small", Hint: "<name>. Full parameter schema plus a ready-to-run 'query' invocation. Requires SM app v1.62.0+."},
	"gcx synthetic-monitoring queries list":       {Cost: "small", Hint: "Requires SM app v1.62.0+."},
	"gcx synthetic-monitoring probes create":      {Cost: "small"},
	"gcx synthetic-monitoring probes delete":      {Cost: "small"},
	"gcx synthetic-monitoring probes deploy":      {Cost: "small"},
	"gcx synthetic-monitoring probes list":        {Cost: "small"},
	"gcx synthetic-monitoring probes reset-token": {Cost: "small"},

	// -----------------------------------------------------------------------
	// Traces provider
	// -----------------------------------------------------------------------
	"gcx traces get":     {Cost: "large", Hint: "<trace-id> --llm -o json"},
	"gcx traces labels":  {Cost: "small"},
	"gcx traces metrics": {Cost: "large", Hint: "'rate({ span.http.status_code >= 500 }[5m])' --since 1h -o json"},
	"gcx traces query":   {Cost: "large", Hint: "'{ span.http.status_code >= 500 }' --since 1h --limit 20 -o json | Docs: " + docs.TraceQL},

	// Traces adaptive
	"gcx traces adaptive config get":              {Cost: "small"},
	"gcx traces adaptive config update":           {Cost: "small", Hint: "Run `gcx traces adaptive config get -o yaml > config.yaml`, edit the file, then pass the complete document back with `-f config.yaml`. The update replaces the whole configuration; fields missing from the file are reset to their defaults."},
	"gcx traces adaptive policies create":         {Cost: "small"},
	"gcx traces adaptive policies delete":         {Cost: "small"},
	"gcx traces adaptive policies get":            {Cost: "small"},
	"gcx traces adaptive policies list":           {Cost: "small"},
	"gcx traces adaptive policies update":         {Cost: "small"},
	"gcx traces adaptive recommendations apply":   {Cost: "small"},
	"gcx traces adaptive recommendations dismiss": {Cost: "small"},
	"gcx traces adaptive recommendations list":    {Cost: "small", Hint: "Docs: " + docs.AdaptiveTraces},
}

// ApplyAnnotations walks the command tree and applies agent annotations from
// the centralized registry. Existing annotations on a command are preserved;
// registry entries only fill in missing keys. Call this after the full command
// tree is assembled.
func ApplyAnnotations(root *cobra.Command) {
	applyAnnotations(root, root.CommandPath(), false)
}

// applyAnnotations annotates cmd, whose CommandPath is path, and its subtree.
// It builds each child's path from its parent's rather than calling
// CommandPath, which walks back to the root for every command. cloudOnly says
// whether the parent is cloud-only, which makes its whole subtree cloud-only.
func applyAnnotations(cmd *cobra.Command, path string, cloudOnly bool) {
	set := func(key, value string) {
		if cmd.Annotations == nil {
			cmd.Annotations = make(map[string]string)
		}
		if _, exists := cmd.Annotations[key]; !exists {
			cmd.Annotations[key] = value
		}
	}

	if a, ok := commandAnnotations[path]; ok {
		if a.Cost != "" {
			set(AnnotationTokenCost, a.Cost)
		}
		if a.Hint != "" {
			set(AnnotationLLMHint, a.Hint)
		}
	}

	// Set the related-skill annotation on each mapped area node.
	if skills := commandSkills[path]; len(skills) > 0 {
		set(AnnotationSkill, strings.Join(skills, ","))
	}

	// Mark Grafana Cloud-only commands. Derived from the command path so the
	// whole subtree of each cloud-only product group is covered at once.
	cloudOnly = cloudOnly || IsCloudOnlyPath(path)
	if cloudOnly {
		set(AnnotationAvailability, AvailabilityCloudOnly)
	}

	for _, sub := range cmd.Commands() {
		applyAnnotations(sub, path+" "+sub.Name(), cloudOnly)
	}
}

// WalkCommands recursively calls fn on cmd and all its subcommands.
func WalkCommands(cmd *cobra.Command, fn func(*cobra.Command)) {
	fn(cmd)
	for _, sub := range cmd.Commands() {
		WalkCommands(sub, fn)
	}
}

// AnnotationRegistryPaths returns all command paths in the centralized
// annotation registry. Used by consistency tests to detect orphaned entries.
func AnnotationRegistryPaths() []string {
	paths := make([]string, 0, len(commandAnnotations))
	for p := range commandAnnotations {
		paths = append(paths, p)
	}
	return paths
}
