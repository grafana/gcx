package investigations

import "time"

// --- completion callbacks ---
//
// Completion callbacks send a signed JSON result to an HTTPS endpoint when an
// investigation finishes. Stack-wide callbacks live under the Assistant
// settings API; a per-request callback rides on POST /api/v2/investigations.
// Request types carry the write-only URL and credentials; response types never
// do, so encoding a response cannot print a secret.

// Launch sources a stack-wide callback can match.
const (
	CallbackSourceAlert    = "alert"
	CallbackSourceIncident = "incident"
	CallbackSourceWatcher  = "watcher"
	CallbackSourceAgent    = "agent" // team Grots
	CallbackSourceAPI      = "api"   // other service accounts
)

// Delivery modes.
const (
	CallbackNotifyFirstCompletion = "firstCompletion"
	CallbackNotifyEveryFinish     = "everyFinish"
)

// InvestigationCallback is a saved stack-wide callback. The server returns
// only the URL's scheme and host and whether credentials are saved.
//
// SourceLabels are the callback's source label rules: one of an
// investigation's sources (what started it, or an alert group that joined
// later) must have every label, with one of the listed values. The API
// returns {} when there are none, so nil means an Assistant from before
// source label rules (grafana-assistant-app#20875), which ignores them.
type InvestigationCallback struct {
	ID             string                `json:"id"`
	Name           string                `json:"name"`
	Enabled        bool                  `json:"enabled"`
	Sources        []string              `json:"sources"`
	SourceLabels   map[string][]string   `json:"sourceLabels"`
	Notify         string                `json:"notify"`
	IncludeSummary bool                  `json:"includeSummary"`
	URLDisplay     string                `json:"urlDisplay"`
	SecureFields   CallbackSecureFields  `json:"secureFields"`
	CreatedAt      time.Time             `json:"createdAt"`
	UpdatedAt      time.Time             `json:"updatedAt"`
	LastDelivery   *CallbackLastDelivery `json:"lastDelivery,omitempty"`
}

// CallbackSecureFields reports which write-only values are saved.
type CallbackSecureFields struct {
	URL           bool `json:"url"`
	SigningSecret bool `json:"signingSecret"`
	Authorization bool `json:"authorization"`
}

// CallbackLastDelivery is the outcome of a callback's last delivery attempt.
type CallbackLastDelivery struct {
	At         time.Time `json:"at"`
	Status     string    `json:"status"`
	StatusCode int       `json:"statusCode,omitempty"`
	Error      string    `json:"error,omitempty"`
}

// CallbackList is the response from GET /settings/investigations/callbacks.
// Limit is how many stack-wide callbacks the stack can have.
type CallbackList struct {
	Callbacks []InvestigationCallback `json:"callbacks"`
	Limit     int                     `json:"limit"`
}

// ListItemsKey makes --json field selection descend into the callbacks.
func (CallbackList) ListItemsKey() string { return "callbacks" }

// CallbackBody is the create and update body. The server treats an update as
// a full replacement of name, enabled, sources, notify and includeSummary:
// an omitted enabled or includeSummary reads as true. Nil endpoint fields keep
// the saved value; an empty string removes a saved secret or token. Nil
// SourceLabels keep the saved rules; an empty map removes them.
type CallbackBody struct {
	Name           string               `json:"name"`
	Enabled        *bool                `json:"enabled,omitempty"`
	Sources        []string             `json:"sources"`
	SourceLabels   *map[string][]string `json:"sourceLabels,omitempty"`
	Notify         string               `json:"notify,omitempty"`
	IncludeSummary *bool                `json:"includeSummary,omitempty"`
	URL            *string              `json:"url,omitempty"`
	SigningSecret  *string              `json:"signingSecret,omitempty"`
	Authorization  *string              `json:"authorization,omitempty"`
}

// CallbackEnabledRequest is the body for PUT .../callbacks/{id}/enabled.
type CallbackEnabledRequest struct {
	Enabled bool `json:"enabled"`
}

// CallbackTestRequest is the body for POST .../callbacks/test. Endpoint
// fields override a saved callback's values without saving them.
type CallbackTestRequest struct {
	CallbackID    *string `json:"callbackId,omitempty"`
	URL           *string `json:"url,omitempty"`
	SigningSecret *string `json:"signingSecret,omitempty"`
	Authorization *string `json:"authorization,omitempty"`
}

// CallbackTestResult is the outcome of a test delivery. A failed delivery is
// a successful response with Success false.
type CallbackTestResult struct {
	Success    bool   `json:"success"`
	StatusCode int    `json:"statusCode,omitempty"`
	Error      string `json:"error,omitempty"`
}

// CallbackPreviewRequest is the body for POST .../callbacks/preview.
type CallbackPreviewRequest struct {
	Sources      []string            `json:"sources"`
	SourceLabels map[string][]string `json:"sourceLabels,omitempty"`
}

// CallbackPreview counts the investigations created in the last 30 days that
// the sources and source label rules match. Incomplete means Count is a lower bound.
type CallbackPreview struct {
	Count      int                    `json:"count"`
	Incomplete bool                   `json:"incomplete"`
	Recent     []CallbackPreviewMatch `json:"recent"`
}

// CallbackPreviewMatch is one of the newest matching investigations.
type CallbackPreviewMatch struct {
	ID        string    `json:"id"`
	ChatID    string    `json:"chatId"`
	Title     string    `json:"title"`
	CreatedAt time.Time `json:"createdAt"`
}

// RequestCallback is the optional callback on POST /api/v2/investigations.
// It receives only the investigation it is created with.
type RequestCallback struct {
	URL            string `json:"url"`
	SigningSecret  string `json:"signingSecret,omitempty"`
	Authorization  string `json:"authorization,omitempty"`
	Notify         string `json:"notify,omitempty"`
	IncludeSummary *bool  `json:"includeSummary,omitempty"`
}
