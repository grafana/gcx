package prometheus

import (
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

	"github.com/grafana/gcx/internal/httputils"
	"github.com/grafana/gcx/internal/queryerror"
)

// SearchOptions holds the parameters shared by the experimental search
// endpoints (/api/v1/search/metric_names, label_names, label_values),
// available on both Prometheus and Mimir. All fields are optional except
// where the field doc says otherwise.
//
// Search, Algorithm and Threshold are each sent under two parameter names:
// the names before the Prometheus and Mimir search parameter rename
// (search[], fuzz_alg, fuzz_threshold) and the names after it (search,
// algorithm, threshold). No server reports which names it reads, and a
// server ignores the names it does not know, so one request works on
// releases from before and after the rename.
type SearchOptions struct {
	// Search holds fuzzy search terms (both servers accept at most 32);
	// repeated terms combine as OR. They are sent as search[] values and as
	// one search expression that joins the quoted terms with OR.
	Search []string
	// Match holds PromQL series selectors restricting candidates.
	Match []string
	// Start and End bound the time range; a zero value omits that bound.
	Start, End time.Time
	// CaseSensitive controls Search matching. Always sent, since its zero
	// value differs from the server default (true).
	CaseSensitive bool
	// Algorithm is "subsequence" (server default), "jarowinkler",
	// "substring" or "substring_left". Servers from before the rename that
	// do not know substring or substring_left reject them.
	Algorithm string
	// Threshold is the minimum match score, 0-100 (server default: 0).
	// With "jarowinkler", it applies only to fuzzy matches: substring matches
	// are always kept, and 0 disables fuzzy matching.
	Threshold int
	// SortBy is "alpha" (server default) or "score".
	SortBy string
	// SortDir is "asc" (server default) or "dsc"; only valid with SortBy "alpha".
	SortDir string
	// Limit caps the number of results. 0 omits the parameter, so the
	// server default applies: Prometheus and newer Mimir releases reject an
	// explicit 0.
	Limit int
	// IncludeScore adds a relevance score to each result.
	IncludeScore bool
	// IncludeMetadata attaches metric type/help/unit; metric_names only.
	IncludeMetadata bool
	// Cursor is a SearchResponse.NextCursor from an earlier page. When set,
	// the request carries only the cursor: it stands for every other search
	// parameter, and servers reject a cursor request that also carries one.
	// The other fields are then not sent.
	Cursor string
	// Expression is a search expression, sent unquoted as search: terms
	// combined with AND, OR, NOT and parentheses. When set, Search is
	// ignored. search[] cannot carry an operator, so the expression goes
	// under the new name only, and gcx fails the request when the server
	// reports search as an unknown parameter (see searchIgnoredError).
	Expression string
}

// MetricNameResult is one result from SearchMetricNames.
type MetricNameResult struct {
	Name  string  `json:"name"`
	Score float64 `json:"score,omitempty"`
	Type  string  `json:"type,omitempty"`
	Help  string  `json:"help,omitempty"`
	Unit  string  `json:"unit,omitempty"`
}

// LabelNameResult is one result from SearchLabelNames.
type LabelNameResult struct {
	Name  string  `json:"name"`
	Score float64 `json:"score,omitempty"`
}

// LabelValueResult is one result from SearchLabelValues.
type LabelValueResult struct {
	Value string  `json:"value"`
	Score float64 `json:"score,omitempty"`
}

// SearchResponse is the response from a search endpoint. Results is never
// nil.
type SearchResponse[T any] struct {
	Results  []T
	HasMore  bool
	Warnings []string
	// Incomplete is true when the stream ended without a completion trailer
	// (cut by decodeSearchStream's size cap, or by an interrupted upstream
	// connection) rather than because the server's own trailer said
	// has_more=true. Callers need this distinction: an incomplete stream is
	// never continuable by raising --limit — regardless of what --limit the
	// caller already used — while a real has_more=true page may be.
	Incomplete bool
	// SizeLimited is true when the stream is Incomplete because it reached
	// the response size limit, and not because the connection ended. A
	// request for the same page reaches the limit again.
	SizeLimited bool
	// NextCursor resumes the search after this page: pass it as
	// SearchOptions.Cursor. Empty when the server sent none, which includes
	// every server release without cursor pagination.
	NextCursor string
}

// SearchMetricNames searches metric names (and, with IncludeMetadata, their
// type/help/unit) via the experimental search API.
func (c *Client) SearchMetricNames(ctx context.Context, datasourceUID string, opts SearchOptions) (*SearchResponse[MetricNameResult], error) {
	return search[MetricNameResult](ctx, c, c.buildSearchMetricNamesPath(datasourceUID), nil, opts, "search metric names")
}

// SearchLabelNames searches label names via the experimental search API.
func (c *Client) SearchLabelNames(ctx context.Context, datasourceUID string, opts SearchOptions) (*SearchResponse[LabelNameResult], error) {
	return search[LabelNameResult](ctx, c, c.buildSearchLabelNamesPath(datasourceUID), nil, opts, "search label names")
}

// SearchLabelValues searches the values of a single label via the
// experimental search API.
func (c *Client) SearchLabelValues(ctx context.Context, datasourceUID, label string, opts SearchOptions) (*SearchResponse[LabelValueResult], error) {
	extra := url.Values{"label": []string{label}}
	return search[LabelValueResult](ctx, c, c.buildSearchLabelValuesPath(datasourceUID), extra, opts, "search label values")
}

// SearchMetadataOptions holds the parameters of /api/v1/search/metadata.
// That endpoint is Mimir-only, exists only on releases from after the search
// parameter rename, and has its own parameters: they are sent under the new
// names only.
type SearchMetadataOptions struct {
	// CaseSensitive controls Expression matching. Always sent, since its zero
	// value differs from the server default (true).
	CaseSensitive bool
	// SortDir is "asc" (server default) or "dsc". Results sort by name.
	SortDir string
	// Limit caps the number of results. 0 omits the parameter, so the
	// server default applies.
	Limit int
	// Cursor is a SearchResponse.NextCursor from an earlier page. When set,
	// the request carries only the cursor, and every other field is ignored.
	Cursor string
	// Expression is the search expression, sent unquoted as search. Each
	// term matches as a substring of the metric family name or of its help
	// text.
	Expression string
}

// SearchMetadata searches metric family names and help text via the
// experimental search API. Each result has the Name, Type, Help and Unit of
// a metric family; Score is always 0.
func (c *Client) SearchMetadata(ctx context.Context, datasourceUID string, opts SearchMetadataOptions) (*SearchResponse[MetricNameResult], error) {
	q := url.Values{}
	if opts.Cursor != "" {
		q.Set("cursor", opts.Cursor)
	} else {
		expression, err := checkedSearchExpression(nil, opts.Expression)
		if err != nil {
			return nil, err
		}
		q.Set("search", expression)
		q.Set("case_sensitive", strconv.FormatBool(opts.CaseSensitive))
		if opts.SortDir != "" {
			q.Set("sort_dir", opts.SortDir)
		}
		if opts.Limit > 0 {
			q.Set("limit", strconv.Itoa(opts.Limit))
		}
	}
	return doSearch[MetricNameResult](ctx, c, searchRequest{
		path:      c.buildSearchMetadataPath(datasourceUID),
		query:     q,
		operation: "search metadata",
	})
}

// search performs a request against one of the three endpoints that share
// SearchOptions. extra carries endpoint-specific query parameters (e.g.
// "label" for search/label_values); a cursor request sends neither extra nor
// the common parameters (see SearchOptions.Cursor). It is a function rather
// than a method because methods cannot take type parameters.
func search[T any](ctx context.Context, c *Client, apiPath string, extra url.Values, opts SearchOptions, operation string) (*SearchResponse[T], error) {
	q := url.Values{}
	if opts.Cursor != "" {
		q.Set("cursor", opts.Cursor)
	} else {
		expression, err := checkedSearchExpression(opts.Search, opts.Expression)
		if err != nil {
			return nil, err
		}
		for k, vs := range extra {
			for _, v := range vs {
				q.Add(k, v)
			}
		}
		addSearchParams(q, opts, expression)
	}
	return doSearch[T](ctx, c, searchRequest{
		path:      apiPath,
		query:     q,
		operation: operation,
		algorithm: opts.Algorithm,
	})
}

type searchRequest struct {
	path      string
	query     url.Values
	operation string
	// algorithm selects the substring hint in searchError.
	algorithm string
}

// sentRenamed lists the parameters sent under both names, which are dropped
// from unknown parameter warnings. A request that sends one name only leaves
// it out, so a server that does not know that name still reports it.
func (r searchRequest) sentRenamed() []string {
	return sentRenamedParams(r.query)
}

// searchOneName reports whether search was sent without search[]. A server
// that does not know search would then search without any term, so a report
// that it ignored search fails the request.
func (r searchRequest) searchOneName() bool {
	_, expression := r.query["search"]
	_, terms := r.query["search[]"]
	return expression && !terms
}

// cursorRequest reports whether the request sends a cursor. A server that
// does not know cursor would then search without the terms and filters of
// the first page, so a report that it ignored cursor fails the request.
func (r searchRequest) cursorRequest() bool {
	_, ok := r.query["cursor"]
	return ok
}

// doSearch performs a GET against a search endpoint and streams the NDJSON
// response.
func doSearch[T any](ctx context.Context, c *Client, r searchRequest) (*SearchResponse[T], error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.restConfig.Host+r.path, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	httpReq.URL.RawQuery = r.query.Encode()

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, readErr := httputils.ReadResponseBody(resp.Body, httputils.DefaultResponseLimit)
		if readErr != nil {
			// The status code is still known even though the body isn't; keep
			// it — and the auth/availability handling it drives — instead of
			// discarding it in a generic wrapped error.
			return nil, queryerror.New("prometheus", r.operation, resp.StatusCode, readErr.Error(), "").WithAvailability(false, true)
		}
		return nil, searchError(r, resp.StatusCode, body)
	}

	out, err := decodeSearchStream[T](ctx, resp.Body, httputils.DefaultResponseLimit, r.operation)
	if err != nil {
		return nil, err
	}
	if r.searchOneName() {
		if slices.ContainsFunc(out.Warnings, warnsUnknownParam("search")) {
			return nil, searchIgnoredError(r.operation)
		}
		// Mimir sends its warnings on the trailer only, so a cut stream can
		// hide the report that the server ignored search.
		if out.Incomplete {
			out.Warnings = append(out.Warnings, "gcx could not check that the server applied the search expression, because the stream ended before its trailer; a server release that does not know the search parameter returns unfiltered results")
		}
	}
	if r.cursorRequest() {
		// A server that knows cursor sends next_cursor with has_more, or a
		// warning that says why it did not. A server release that does not
		// know cursor can report nothing. A page of such a server without
		// has_more cannot be told from a last page.
		if slices.ContainsFunc(out.Warnings, warnsUnknownParam("cursor")) ||
			(out.HasMore && !out.Incomplete && out.NextCursor == "" && !slices.ContainsFunc(out.Warnings, omitsNextCursor)) {
			return nil, cursorIgnoredError(r.operation)
		}
		if out.Incomplete {
			out.Warnings = append(out.Warnings, "gcx could not check that the server applied the cursor, because the stream ended before its trailer; a server release that does not know the cursor parameter returns results that are not the next page")
		}
	}
	out.Warnings = dropRenamedParamsFromWarnings(out.Warnings, r.sentRenamed())
	return out, nil
}

// ErrSearchIgnored is wrapped by the error for a server that reported
// search as an unknown parameter. Its results are not filtered by the
// search, so they are not returned.
var ErrSearchIgnored = errors.New("this server release does not know the search parameter, so it ignored the search expression")

// ErrSearchPathRefused is wrapped by the error for a 403 from the Grafana
// Prometheus datasource that does not allow a search API path.
var ErrSearchPathRefused = errors.New("the Prometheus datasource of this Grafana does not allow this search API path, so the request did not reach Prometheus or Mimir")

// ErrSearchNotEnabled is wrapped by the error for a server that has the
// search API turned off.
var ErrSearchNotEnabled = errors.New("the experimental search API is not enabled on this server; enable it with --enable-feature=search-api on Prometheus or -querier.experimental-search-api-enabled on Mimir")

func searchIgnoredError(operation string) error {
	return fmt.Errorf("%s: %w", operation, ErrSearchIgnored)
}

// ErrCursorIgnored is wrapped by the error for a server that does not know
// cursor: it rejected cursor as an unknown parameter, reported it as one, or
// sent a page with more results and no next_cursor. Such a server searches
// without the terms and filters of the first page, so its results are not
// returned.
var ErrCursorIgnored = errors.New("this server release does not know the cursor parameter, so it cannot continue the search")

// nextCursorOmittedPrefix starts the trailer warning of a server that knows
// cursor and sends has_more without next_cursor, for example for a cursor
// that would be too long.
const nextCursorOmittedPrefix = "next_cursor omitted: "

func omitsNextCursor(w string) bool {
	return strings.HasPrefix(w, nextCursorOmittedPrefix)
}

func cursorIgnoredError(operation string) error {
	return fmt.Errorf("%s: %w", operation, ErrCursorIgnored)
}

// warnsUnknownParam returns a func that reports whether a warning is an
// unknown parameters warning that names name.
func warnsUnknownParam(name string) func(string) bool {
	return func(w string) bool {
		list, ok := strings.CutPrefix(w, unknownParamsPrefix)
		if !ok {
			return false
		}
		names, ok := parseQuotedNames(list)
		return ok && slices.Contains(names, name)
	}
}

// Validate returns the error that the search methods return, before any
// request, for options that the servers reject.
func (o SearchOptions) Validate() error {
	_, err := checkedSearchExpression(o.Search, o.Expression)
	return err
}

// Validate returns the error that SearchMetadata returns, before any
// request, for options that the servers reject.
func (o SearchMetadataOptions) Validate() error {
	_, err := checkedSearchExpression(nil, o.Expression)
	return err
}

// checkedSearchExpression returns the search expression to send: expression
// when it is set, else searchExpression(terms). It returns an error when the
// servers would reject the expression as too long.
func checkedSearchExpression(terms []string, expression string) (string, error) {
	if expression != "" {
		if len(expression) > maxSearchExpressionBytes {
			return "", fmt.Errorf("search expression too long: it takes %d bytes, and servers accept at most %d", len(expression), maxSearchExpressionBytes)
		}
		return expression, nil
	}
	expression = searchExpression(terms)
	if len(expression) > maxSearchExpressionBytes {
		return "", fmt.Errorf("search terms too long: joined as one search expression they take %d bytes, and servers accept at most %d", len(expression), maxSearchExpressionBytes)
	}
	return expression, nil
}

// renamedSearchParams pairs the parameter names from before and after the
// search parameter rename. Some server releases report the name of a pair
// that they do not know as an unknown parameter. Other releases report
// nothing.
var renamedSearchParams = [][2]string{{"search[]", "search"}, {"fuzz_alg", "algorithm"}, {"fuzz_threshold", "threshold"}} //nolint:gochecknoglobals // constant-like lookup table

// unknownParamsPrefix starts the warning Mimir sends for unknown parameters:
// `ignored unknown parameters: "a", "b"`, names sorted and Go-quoted. On a
// 400, Mimir appends the same text to the error message after "; ".
const unknownParamsPrefix = "ignored unknown parameters: "

// sentRenamedParams returns both names of each renamedSearchParams pair that
// q holds under both names. A name sent alone is not returned, so a server
// that does not know it still reports it.
func sentRenamedParams(q url.Values) []string {
	var sent []string
	for _, pair := range renamedSearchParams {
		_, oldSent := q[pair[0]]
		_, newSent := q[pair[1]]
		if oldSent && newSent {
			sent = append(sent, pair[0], pair[1])
		}
	}
	return sent
}

// dropRenamedParamsFromWarnings removes the names in sent from each unknown
// parameters warning, and drops a warning that names nothing else. The
// server does not know those names, and it read each value under the other
// name, so they say nothing to the user. A warning that names both
// names of a pair keeps them: the server then read neither. Other names,
// such as datasource custom query parameters, stay.
func dropRenamedParamsFromWarnings(warnings, sent []string) []string {
	if len(sent) == 0 {
		return warnings
	}
	var kept []string
	for _, w := range warnings {
		list, ok := strings.CutPrefix(w, unknownParamsPrefix)
		if !ok {
			kept = append(kept, w)
			continue
		}
		rest, ok := dropNames(list, sent)
		switch {
		case !ok:
			kept = append(kept, w)
		case rest != "":
			kept = append(kept, unknownParamsPrefix+rest)
		}
	}
	return kept
}

// dropRenamedParamsFromErrorMessage applies dropRenamedParamsFromWarnings to
// the unknown parameters suffix of a 400 error message.
func dropRenamedParamsFromErrorMessage(message string, sent []string) string {
	const sep = "; " + unknownParamsPrefix
	head, list, found := strings.CutLast(message, sep)
	if !found || len(sent) == 0 {
		return message
	}
	rest, ok := dropNames(list, sent)
	switch {
	case !ok:
		return message
	case rest == "":
		return head
	default:
		return head + sep + rest
	}
}

// dropNames parses list, a `"a", "b"` sequence of Go-quoted names, and
// returns it without the names in sent, except the pairs that list names
// under both names. ok is false when list does not parse, for example when a
// message was truncated.
func dropNames(list string, sent []string) (string, bool) {
	names, ok := parseQuotedNames(list)
	if !ok {
		return "", false
	}
	var drop []string
	for _, pair := range renamedSearchParams {
		if !slices.Contains(sent, pair[0]) || !slices.Contains(sent, pair[1]) {
			continue
		}
		if !slices.Contains(names, pair[0]) || !slices.Contains(names, pair[1]) {
			drop = append(drop, pair[0], pair[1])
		}
	}
	var kept []byte
	for _, name := range names {
		if slices.Contains(drop, name) {
			continue
		}
		if len(kept) > 0 {
			kept = append(kept, ", "...)
		}
		kept = strconv.AppendQuote(kept, name)
	}
	return string(kept), true
}

// parseQuotedNames parses list, a `"a", "b"` sequence of Go-quoted names.
// ok is false when list is empty or does not parse.
func parseQuotedNames(list string) ([]string, bool) {
	if list == "" {
		return nil, false
	}
	var names []string
	for list != "" {
		quoted, err := strconv.QuotedPrefix(list)
		if err != nil {
			return nil, false
		}
		name, err := strconv.Unquote(quoted)
		if err != nil {
			return nil, false
		}
		names = append(names, name)
		list = list[len(quoted):]
		if list != "" {
			var ok bool
			if list, ok = strings.CutPrefix(list, ", "); !ok || list == "" {
				return nil, false
			}
		}
	}
	return names, true
}

// maxSearchExpressionBytes is the longest search expression the servers
// parse (maxExpressionBytes in Prometheus util/searchexpr).
const maxSearchExpressionBytes = 4096

// searchExpression joins terms into one search expression that matches the
// same values as the terms sent as search[]: each term quoted, joined with
// OR. Inside quotes, \" and \\ are the only escapes the parser accepts.
// Returns "" for no terms.
func searchExpression(terms []string) string {
	if len(terms) == 0 {
		return ""
	}
	var b strings.Builder
	for i, term := range terms {
		if i > 0 {
			b.WriteString(" OR ")
		}
		b.WriteByte('"')
		for j := range len(term) {
			if term[j] == '"' || term[j] == '\\' {
				b.WriteByte('\\')
			}
			b.WriteByte(term[j])
		}
		b.WriteByte('"')
	}
	return b.String()
}

// addSearchParams appends the parameters of the three search endpoints that
// share SearchOptions. Optional parameters are omitted when unset so the server's own
// default applies; CaseSensitive is always sent (see SearchOptions).
// expression is the checkedSearchExpression result.
func addSearchParams(q url.Values, opts SearchOptions, expression string) {
	if opts.Expression == "" {
		for _, s := range opts.Search {
			q.Add("search[]", s)
		}
	}
	if expression != "" {
		q.Set("search", expression)
	}
	for _, m := range opts.Match {
		q.Add("match[]", m)
	}
	if !opts.Start.IsZero() {
		q.Set("start", strconv.FormatInt(opts.Start.Unix(), 10))
	}
	if !opts.End.IsZero() {
		q.Set("end", strconv.FormatInt(opts.End.Unix(), 10))
	}
	q.Set("case_sensitive", strconv.FormatBool(opts.CaseSensitive))
	if opts.Algorithm != "" {
		q.Set("fuzz_alg", opts.Algorithm)
		q.Set("algorithm", opts.Algorithm)
	}
	if opts.Threshold != 0 {
		threshold := strconv.Itoa(opts.Threshold)
		q.Set("fuzz_threshold", threshold)
		q.Set("threshold", threshold)
	}
	if opts.SortBy != "" {
		q.Set("sort_by", opts.SortBy)
	}
	if opts.SortDir != "" {
		q.Set("sort_dir", opts.SortDir)
	}
	if opts.Limit > 0 {
		q.Set("limit", strconv.Itoa(opts.Limit))
	}
	if opts.IncludeScore {
		q.Set("include_score", "true")
	}
	if opts.IncludeMetadata {
		q.Set("include_metadata", "true")
	}
}

// searchStreamFrame decodes one line of the NDJSON response. A batch frame
// carries Results; the final trailer frame carries a non-empty Status
// instead, so that field distinguishes the two — Results is absent from
// every trailer the API sends. Either kind may carry Warnings: Prometheus
// sends them on the first batch (the trailer only repeats a changed set),
// Mimir on the trailer.
type searchStreamFrame[T any] struct {
	Results    []T      `json:"results"`
	Status     string   `json:"status"`
	HasMore    bool     `json:"has_more"`
	NextCursor string   `json:"next_cursor"`
	Warnings   []string `json:"warnings"`
	ErrorType  string   `json:"errorType"`
	Error      string   `json:"error"`
}

// decodeSearchStream reads an NDJSON search response: zero or more batch
// frames, then exactly one trailer frame. Results are decoded incrementally,
// since the response is not a single JSON document, and the body is capped
// at limit bytes so a huge or misbehaving stream cannot exhaust memory.
//
// A stream without a trailer — cut by the cap, or by an interrupted upstream
// connection, which Grafana's datasource proxy forwards as a clean end of
// stream — is not an error: the API's client contract requires tolerating an
// abrupt EOF without a trailer, so the results read so far are returned,
// flagged as truncated (HasMore forced true, Incomplete true) with a warning
// explaining why, rather than discarded. Incomplete distinguishes this case
// from a real trailer reporting has_more=true: callers must never treat an
// incomplete stream as continuable by raising --limit, no matter what
// --limit was already used, whereas a real has_more=true page may be. ctx
// cancellation is checked first and reported as such, rather than folding
// into the same "no trailer" handling: it is the caller aborting, not the
// server or proxy ending the stream.
func decodeSearchStream[T any](ctx context.Context, body io.Reader, limit int64, operation string) (*SearchResponse[T], error) {
	// Read one byte past the cap so hitting it is distinguishable from a
	// stream that ends exactly at the cap.
	counter := &countingReader{r: io.LimitReader(body, limit+1)}
	dec := json.NewDecoder(counter)

	// Start non-nil so an empty result encodes as [] rather than null.
	results := []T{}
	var warnings []string
	for {
		var frame searchStreamFrame[T]
		if err := dec.Decode(&frame); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, fmt.Errorf("search cancelled: %w", ctxErr)
			}
			var syntaxErr *json.SyntaxError
			var typeErr *json.UnmarshalTypeError
			switch {
			case errors.As(err, &syntaxErr), errors.As(err, &typeErr):
				return nil, fmt.Errorf("failed to parse response: %w", err)
			case !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF):
				return nil, fmt.Errorf("read search stream after %d results: %w", len(results), err)
			}
			warning := "search stream ended after " + strconv.Itoa(len(results)) + " results without a completion trailer (connection interrupted?); results may be incomplete"
			sizeLimited := counter.n > limit
			if sizeLimited {
				warning = fmt.Sprintf("search response exceeded the %d MiB limit after %d results; results may be incomplete — request a smaller limit or narrow the match selectors", limit>>20, len(results))
			}
			return &SearchResponse[T]{Results: results, HasMore: true, Warnings: appendNewWarnings(warnings, []string{warning}), Incomplete: true, SizeLimited: sizeLimited}, nil
		}

		warnings = appendNewWarnings(warnings, frame.Warnings)

		if frame.Status != "" {
			if frame.Status == "error" {
				message := frame.Error
				switch {
				case frame.ErrorType != "" && frame.Error != "":
					message = frame.ErrorType + ": " + frame.Error
				case frame.ErrorType != "":
					message = frame.ErrorType
				}
				apiErr := queryerror.New("prometheus", operation, searchTrailerStatusCode(frame.ErrorType), message, "").WithAvailability(false, true)
				apiErr.TransportStatus = http.StatusOK
				return nil, apiErr
			}
			return &SearchResponse[T]{Results: results, HasMore: frame.HasMore, Warnings: warnings, NextCursor: frame.NextCursor}, nil
		}

		results = append(results, frame.Results...)
	}
}

// searchTrailerStatusCode maps an in-band error trailer's errorType to the
// HTTP status Prometheus's own getDefaultErrorCode (web/api/v1/api.go)
// would assign the same failure had it occurred before the first batch was
// sent (as a normal 4xx/5xx response instead of an in-band trailer) — so a
// timeout, cancellation, or bad-data error mid-stream gets the same
// status-driven handling as one that isn't. Mimir's Prometheus-compatible
// API uses the same errorType strings.
func searchTrailerStatusCode(errorType string) int {
	switch errorType {
	case "bad_data":
		return http.StatusBadRequest
	case "execution":
		return http.StatusUnprocessableEntity
	case "canceled":
		return 499 // Prometheus's statusClientClosedConnection; net/http has no named constant for it.
	case "timeout":
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

// countingReader counts the bytes read through it.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// appendNewWarnings appends each warning in src not already in dst,
// preserving order. Prometheus re-sends the full warning set on the trailer
// when it changes after the first batch, so plain appending would duplicate.
func appendNewWarnings(dst, src []string) []string {
	for _, w := range src {
		if !slices.Contains(dst, w) {
			dst = append(dst, w)
		}
	}
	return dst
}

// searchErrorBody is the Prometheus-style JSON error both servers send for
// a non-200 search response. Message is set instead when the Grafana
// Prometheus datasource refuses the request itself.
type searchErrorBody struct {
	ErrorType string `json:"errorType"`
	Error     string `json:"error"`
	Message   string `json:"message"`
}

// datasourcePathRefused is the message of the 403 that the Grafana Prometheus
// datasource sends for a resource path that it does not allow.
const datasourcePathRefused = "the requested resource path is not supported by this datasource"

// messageNamesUnknownParam reports whether a 400 error message ends with an
// unknown parameters list that names name.
func messageNamesUnknownParam(message, name string) bool {
	_, list, found := strings.CutLast(message, "; "+unknownParamsPrefix)
	if !found {
		return false
	}
	names, ok := parseQuotedNames(list)
	return ok && slices.Contains(names, name)
}

// messageRequiresSearch reports whether a 400 error message says that
// sort_by=score needs a search. Server releases that do not know search send
// it, and some of them do not report unknown parameters.
func messageRequiresSearch(message string) bool {
	return strings.Contains(message, "sort_by=score requires search")
}

// searchError builds an error for a non-200 search response. It keeps the
// upstream error as the wrapped cause and adds a hint for failures whose
// raw messages don't say what to do:
//
//   - The Grafana Prometheus datasource does not allow the search path, so
//     the request did not reach the server.
//   - The search API is disabled (the default on both servers): Mimir
//     answers 404 feature_not_enabled, Prometheus unavailable "search API
//     disabled". Prometheus's status is not checked: it is 500 by default
//     and operators can override it.
//   - A server release without the substring algorithms rejected one: the
//     message names the value as fuzz_alg "<value>" on both servers.
//   - A server that does not know search rejected a request that sent it
//     without search[], for example a search expression. The server reports
//     search as an unknown parameter, or says that sort_by=score requires a
//     search.
//   - A server that does not know cursor rejected a cursor request and
//     reported cursor as an unknown parameter.
//
// The error is flagged experimental so a bare 404 from a server that lacks
// the endpoint gets the CLI's generic route-absent handling rather than a
// claim that the feature is disabled.
func searchError(r searchRequest, statusCode int, body []byte) error {
	apiErr := queryerror.FromBody("prometheus", r.operation, statusCode, body).WithAvailability(false, true)
	apiErr.Message = dropRenamedParamsFromErrorMessage(apiErr.Message, r.sentRenamed())
	algorithm := r.algorithm

	var parsed searchErrorBody
	_ = json.Unmarshal(body, &parsed)

	switch {
	case r.searchOneName() && statusCode == http.StatusBadRequest &&
		(messageNamesUnknownParam(parsed.Error, "search") || messageRequiresSearch(parsed.Error)):
		return fmt.Errorf("%w: %w", searchIgnoredError(r.operation), apiErr)
	case r.cursorRequest() && statusCode == http.StatusBadRequest && messageNamesUnknownParam(parsed.Error, "cursor"):
		return fmt.Errorf("%w: %w", cursorIgnoredError(r.operation), apiErr)
	case statusCode == http.StatusForbidden && parsed.Message == datasourcePathRefused:
		return fmt.Errorf("%w: %w", ErrSearchPathRefused, apiErr)
	case statusCode == http.StatusNotFound && parsed.ErrorType == "feature_not_enabled",
		parsed.ErrorType == "unavailable" && strings.Contains(parsed.Error, "search API disabled"):
		return fmt.Errorf("%w: %w", ErrSearchNotEnabled, apiErr)
	case statusCode == http.StatusBadRequest && (algorithm == "substring" || algorithm == "substring_left") &&
		strings.Contains(parsed.Error, "fuzz_alg "+strconv.Quote(algorithm)):
		return fmt.Errorf("this server release does not support the %s algorithm; use jarowinkler or subsequence: %w", algorithm, apiErr)
	default:
		return apiErr
	}
}

func (c *Client) buildSearchMetricNamesPath(datasourceUID string) string {
	return fmt.Sprintf("/api/datasources/uid/%s/resources/api/v1/search/metric_names", url.PathEscape(datasourceUID))
}

func (c *Client) buildSearchLabelNamesPath(datasourceUID string) string {
	return fmt.Sprintf("/api/datasources/uid/%s/resources/api/v1/search/label_names", url.PathEscape(datasourceUID))
}

func (c *Client) buildSearchLabelValuesPath(datasourceUID string) string {
	return fmt.Sprintf("/api/datasources/uid/%s/resources/api/v1/search/label_values", url.PathEscape(datasourceUID))
}

func (c *Client) buildSearchMetadataPath(datasourceUID string) string {
	return fmt.Sprintf("/api/datasources/uid/%s/resources/api/v1/search/metadata", url.PathEscape(datasourceUID))
}
