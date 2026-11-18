package alert

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/grafana/gcx/internal/gcxerrors"
)

const ruleImportPath = "/api/convert/prometheus/config/v1/rules"

const (
	ruleImportDatasourceUIDHeader        = "X-Grafana-Alerting-Datasource-Uid"
	ruleImportTargetDatasourceUIDHeader  = "X-Grafana-Alerting-Target-Datasource-Uid"
	ruleImportFolderUIDHeader            = "X-Grafana-Alerting-Folder-Uid"
	ruleImportAlertRulesPausedHeader     = "X-Grafana-Alerting-Alert-Rules-Paused"
	ruleImportRecordingRulesPausedHeader = "X-Grafana-Alerting-Recording-Rules-Paused"
	ruleImportNotificationSettingsHeader = "X-Grafana-Alerting-Notification-Settings"
	ruleImportExtraLabelsHeader          = "X-Grafana-Alerting-Extra-Labels"
	ruleImportExecErrStateHeader         = "X-Grafana-Alerting-Exec-Err-State"
	ruleImportVersionMessageHeader       = "X-Grafana-Alerting-Version-Message"
)

// ErrRuleImportNotFound is returned when a requested imported namespace or
// rule group does not exist.
var ErrRuleImportNotFound = errors.New("rule import namespace or group not found")

// RuleImportOptions configures the headers of a rule conversion request.
type RuleImportOptions struct {
	Datasource           string
	TargetDatasource     string
	FolderUID            string
	PauseAlertRules      bool
	PauseRecordingRules  bool
	ExtraLabels          string
	NotificationSettings string
	ExecErrState         string
	VersionMessage       string
}

func (o RuleImportOptions) headers() http.Header {
	headers := make(http.Header)
	setHeader := func(name, value string) {
		if value != "" {
			headers.Set(name, value)
		}
	}
	setHeader(ruleImportDatasourceUIDHeader, o.Datasource)
	setHeader(ruleImportTargetDatasourceUIDHeader, o.TargetDatasource)
	setHeader(ruleImportFolderUIDHeader, o.FolderUID)
	if o.PauseAlertRules {
		headers.Set(ruleImportAlertRulesPausedHeader, "true")
	}
	if o.PauseRecordingRules {
		headers.Set(ruleImportRecordingRulesPausedHeader, "true")
	}
	setHeader(ruleImportExtraLabelsHeader, o.ExtraLabels)
	setHeader(ruleImportNotificationSettingsHeader, o.NotificationSettings)
	setHeader(ruleImportExecErrStateHeader, o.ExecErrState)
	setHeader(ruleImportVersionMessageHeader, o.VersionMessage)
	return headers
}

func ruleImportRequestPath(segments ...string) string {
	var path strings.Builder
	path.WriteString(ruleImportPath)
	for _, segment := range segments {
		path.WriteString("/")
		path.WriteString(url.PathEscape(segment))
	}
	return path.String()
}

// ImportRuleNamespace converts all groups in one namespace atomically.
func (c *Client) ImportRuleNamespace(ctx context.Context, namespace string, groups []RulerRuleGroup, opts RuleImportOptions) error {
	body := map[string][]RulerRuleGroup{namespace: groups}
	err := doBody(ctx, c.httpClient, http.MethodPost, c.host+ruleImportPath, ruleImportPath,
		jsonBodyCodec(), ErrRuleImportNotFound, body, nil, opts.headers())
	return ruleImportError(err)
}

// GetImportedRules returns imported rule groups. With namespace and group empty
// it returns all namespaces; with group set it returns a single group.
func (c *Client) GetImportedRules(ctx context.Context, namespace, group, folderUID string) (any, error) {
	segments := make([]string, 0, 2)
	if namespace != "" {
		segments = append(segments, namespace)
	}
	if group != "" {
		segments = append(segments, group)
	}
	path := ruleImportRequestPath(segments...)
	headers := make(http.Header)
	if folderUID != "" {
		headers.Set(ruleImportFolderUIDHeader, folderUID)
	}
	if group != "" {
		var out RulerRuleGroup
		if err := doBody(ctx, c.httpClient, http.MethodGet, c.host+path, path,
			jsonBodyCodec(), ErrRuleImportNotFound, nil, &out, headers); err != nil {
			return nil, ruleImportError(err)
		}
		return &out, nil
	}
	out := map[string][]RulerRuleGroup{}
	if err := doBody(ctx, c.httpClient, http.MethodGet, c.host+path, path,
		jsonBodyCodec(), ErrRuleImportNotFound, nil, &out, headers); err != nil {
		return nil, ruleImportError(err)
	}
	return out, nil
}

// DeleteImportedRules removes one imported namespace or one imported rule group.
func (c *Client) DeleteImportedRules(ctx context.Context, namespace, group, folderUID string) error {
	segments := []string{namespace}
	if group != "" {
		segments = append(segments, group)
	}
	path := ruleImportRequestPath(segments...)
	headers := make(http.Header)
	if folderUID != "" {
		headers.Set(ruleImportFolderUIDHeader, folderUID)
	}
	err := doBody(ctx, c.httpClient, http.MethodDelete, c.host+path, path,
		jsonBodyCodec(), ErrRuleImportNotFound, nil, nil, headers)
	return ruleImportError(err)
}

func ruleImportError(err error) error {
	if errors.Is(err, ErrRuleImportNotFound) {
		return fmt.Errorf("namespace or group not found: %w", err)
	}
	statusErr, ok := errors.AsType[*gcxerrors.HTTPStatusError](err)
	if !ok || statusErr.Status != http.StatusConflict ||
		!strings.Contains(strings.ToLower(statusErr.ServerMessage), "external ruler sync is configured") {
		return err
	}
	return &gcxerrors.DetailedError{
		Summary: gcxerrors.SummaryResourceConflict,
		Details: statusErr.ServerMessage + ". Use another --folder-uid or disable ruler sync.",
		Parent:  err,
	}
}
