package faro

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/resources/adapter"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/sync/errgroup"
)

const replayFetchConcurrency = 10

func parseReplayAppID(name string) (string, error) {
	appID, valid := adapter.ExtractIDFromSlug(name)
	if !valid {
		return "", fmt.Errorf("invalid app id %q: expected a numeric ID or slug-id, e.g. my-web-app-42 or 42 (find it with: gcx frontend apps list)", name)
	}
	return appID, nil
}

func fetchReplayManifest(ctx context.Context, client *Client, appID, sessionID, recordingID string) (*RecordingManifestResponse, error) {
	manifest, err := client.GetManifest(ctx, appID, sessionID, recordingID)
	if err != nil {
		return nil, fmt.Errorf("fetching replay manifest %s: %w", recordingID, err)
	}
	if manifest.ID != recordingID || manifest.SessionID != sessionID {
		return nil, fmt.Errorf("replay manifest identity does not match session %s recording %s", sessionID, recordingID)
	}
	return manifest, nil
}

func fetchReplaySegmentBatch(ctx context.Context, client *Client, appID, sessionID, recordingID string, metadata []ManifestSegment) ([]*RecordingSegmentResponse, error) {
	segments := make([]*RecordingSegmentResponse, len(metadata))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(replayFetchConcurrency)
	for i, segmentMeta := range metadata {
		g.Go(func() error {
			segment, err := client.GetSegment(gctx, appID, sessionID, recordingID, strconv.FormatInt(segmentMeta.ID, 10))
			if err != nil {
				return fmt.Errorf("fetching replay segment %d of recording %s: %w", segmentMeta.ID, recordingID, err)
			}
			if segment.RecordingID != recordingID {
				return fmt.Errorf("replay segment %d belongs to a different recording", segmentMeta.ID)
			}
			segments[i] = segment
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return segments, nil
}

type sessionsGetReplayOpts struct {
	IO   cmdio.Options
	App  string
	Save string
}

type sessionsListRecordingsOpts struct {
	IO  cmdio.Options
	App string
}

func (o *sessionsListRecordingsOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterTable(&o.IO, cmdio.Table[RecordingListItem]{
		Columns: []cmdio.Column[RecordingListItem]{
			{Header: "RECORDING ID", Content: func(recording RecordingListItem) string { return recording.ID }},
		},
	})
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
	flags.StringVar(&o.App, "app", "", "Frontend Observability app slug-id or numeric id (required)")
}

func (o *sessionsListRecordingsOpts) Validate() error {
	o.App = strings.TrimSpace(o.App)
	if o.App == "" {
		return errors.New("--app is required")
	}
	return o.IO.Validate()
}

func newSessionReplayListRecordingsCommand(loader RESTConfigLoader) *cobra.Command {
	opts := &sessionsListRecordingsOpts{}
	cmd := &cobra.Command{
		Use:   "list-recordings <session-id>",
		Short: "List recordings in a Frontend Observability session.",
		Long: `List the recording IDs available for a session. A session can contain
multiple recordings; pass one of these IDs to sessions get-replay to export its
rrweb event stream.`,
		Example: `  gcx frontend sessions list-recordings abc-session-123 --app my-web-app-42`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
				return gcxerrors.NewCommandUsageError(cmd, "expected a non-empty session ID", nil)
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, err.Error(), err)
			}
			appID, err := parseReplayAppID(opts.App)
			if err != nil {
				return gcxerrors.NewCommandUsageError(cmd, err.Error(), err)
			}
			ctx := cmd.Context()
			cfg, err := loader.LoadGrafanaConfig(ctx)
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			recordings, err := client.ListRecordings(ctx, appID, strings.TrimSpace(args[0]))
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), recordings)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

func (o *sessionsGetReplayOpts) setup(flags *pflag.FlagSet) {
	o.IO.PinDefaultFormat("json")
	o.IO.HideFormat("agents")
	o.IO.HideFormat("yaml")
	o.IO.BindFlags(flags)
	_ = flags.MarkHidden("json")
	_ = flags.MarkHidden("jq")
	flags.StringVar(&o.App, "app", "", "Frontend Observability app slug-id or numeric id (required)")
	flags.StringVar(&o.Save, "save", "", "Path for the selected recording's rrweb JSON file (required)")
}

func (o *sessionsGetReplayOpts) Validate() error {
	o.App = strings.TrimSpace(o.App)
	o.Save = strings.TrimSpace(o.Save)
	if o.App == "" {
		return errors.New("--app is required")
	}
	if o.Save == "" {
		return errors.New("--save is required")
	}
	saveDir := filepath.Dir(o.Save)
	info, err := os.Stat(saveDir)
	if err != nil {
		return fmt.Errorf("replay output directory %q: %w", saveDir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("replay output directory %q is not a directory", saveDir)
	}
	if info, err := os.Stat(o.Save); err == nil {
		if info.IsDir() {
			return fmt.Errorf("replay output path %q is a directory", o.Save)
		}
	} else {
		var pathErr *os.PathError
		if errors.As(err, &pathErr) && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("replay output path %q: %w", o.Save, err)
		}
	}
	if o.IO.OutputFormat != "json" {
		return fmt.Errorf("output format %q cannot be used with sessions get-replay: use -o json", o.IO.OutputFormat)
	}
	if err := o.IO.Validate(); err != nil {
		return err
	}
	if len(o.IO.JSONFields) > 0 || o.IO.JSONDiscovery {
		return errors.New("--json cannot be used with sessions get-replay: use -o json")
	}
	if o.IO.JQActive() {
		return errors.New("--jq cannot be used with sessions get-replay: use -o json")
	}
	return nil
}

type replayArtifactReceipt struct {
	cmdio.ArtifactReceipt

	EventCount int    `json:"event_count"`
	ReplayURL  string `json:"replay_url,omitempty"`
}

func newSessionReplayGetCommand(loader RESTConfigLoader) *cobra.Command {
	opts := &sessionsGetReplayOpts{}
	cmd := &cobra.Command{
		Use:   "get-replay <session-id> <recording-id>",
		Short: "Save one session recording as an rrweb JSON file.",
		Long: `Save one recording from a session to a JSON file. The recording contains
its complete rrweb event stream, assembled from its segments in order. Use
sessions list-recordings to find the recording ID.`,
		Example: `  # Save one recording to a private JSON file.
  gcx frontend sessions get-replay abc-session-123 recording-456 --app my-web-app-42 --save replay.json`,

		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) != 2 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
				err := errors.New("expected a non-empty session ID and recording ID")
				return gcxerrors.NewCommandUsageError(cmd, err.Error(), err)
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				if _, ok := errors.AsType[*os.PathError](err); ok {
					return err
				}
				return gcxerrors.NewCommandUsageError(cmd, err.Error(), err)
			}
			appID, err := parseReplayAppID(opts.App)
			if err != nil {
				return gcxerrors.NewCommandUsageError(cmd, err.Error(), err)
			}
			ctx := cmd.Context()
			cfg, err := loader.LoadGrafanaConfig(ctx)
			if err != nil {
				return err
			}
			client, err := NewClient(cfg)
			if err != nil {
				return err
			}
			sessionID := strings.TrimSpace(args[0])
			recordingID := strings.TrimSpace(args[1])
			count, err := saveSessionReplayRecording(ctx, client, appID, sessionID, recordingID, opts.Save)
			if err != nil {
				return err
			}
			replayURL := sessionReplayURL(cfg.GrafanaURL, appID, sessionID)
			receipt := replayArtifactReceipt{
				ArtifactReceipt: cmdio.NewArtifactReceipt("get", opts.IO.OutputFormat),
				EventCount:      count,
				ReplayURL:       replayURL,
			}
			receipt.Files = append(receipt.Files, cmdio.ArtifactFile{Path: opts.Save, Kind: "session-replay", Count: 1})
			receipt.Summary = cmdio.MutationSummary{Succeeded: 1}
			return cmdio.EmitArtifactResult(cmd.OutOrStdout(), receipt, func(w io.Writer) error {
				if _, err := fmt.Fprintf(w, "Wrote %d events from recording %s to %s\n", count, recordingID, opts.Save); err != nil {
					return err
				}
				if replayURL == "" {
					return nil
				}
				_, err := fmt.Fprintf(w, "Replay: %s\n", replayURL)
				return err
			})
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

func sessionReplayURL(host, appID, sessionID string) string {
	host = strings.TrimRight(host, "/")
	if host == "" {
		return ""
	}
	return host + "/a/grafana-sessionreplay-app/app/" +
		url.PathEscape(appID) + "/session/" + url.PathEscape(sessionID)
}

func writeReplayBundleHeader(out io.Writer, appID, sessionID string) error {
	appJSON, err := json.Marshal(appID)
	if err != nil {
		return err
	}
	sessionJSON, err := json.Marshal(sessionID)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "{\"app_id\":%s,\"session_id\":%s,\"recordings\":[\n", appJSON, sessionJSON)
	return err
}

func writeReplayRecordingHeader(out io.Writer, recordingID string, first bool) error {
	idJSON, err := json.Marshal(recordingID)
	if err != nil {
		return err
	}
	if !first {
		if _, err := io.WriteString(out, ",\n"); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(out, "{\"id\":%s,\"events\":[\n", idJSON)
	return err
}

func writeReplayEvent(out io.Writer, encoder *json.Encoder, event RRWebEvent, first bool) error {
	if !first {
		if _, err := io.WriteString(out, ",\n"); err != nil {
			return err
		}
	}
	if err := encoder.Encode(event); err != nil {
		return fmt.Errorf("encoding replay event: %w", err)
	}
	return nil
}

func writeReplayRecordingFooter(out io.Writer) error {
	_, err := io.WriteString(out, "]}")
	return err
}

func writeReplayBundleFooter(out io.Writer) error {
	_, err := io.WriteString(out, "]}\n")
	return err
}

// saveSessionReplayRecording saves one recording, preserving manifest segment
// order. The destination stays intact if any read fails.
func saveSessionReplayRecording(ctx context.Context, client *Client, appID, sessionID, recordingID, path string) (int, error) {
	manifest, err := fetchReplayManifest(ctx, client, appID, sessionID, recordingID)
	if err != nil {
		return 0, err
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), ".gcx-replay-*.tmp")
	if err != nil {
		return 0, fmt.Errorf("creating replay file: %w", err)
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	out := bufio.NewWriterSize(tmp, 64*1024)
	if err := writeReplayBundleHeader(out, appID, sessionID); err != nil {
		return 0, err
	}
	encoder := json.NewEncoder(out)
	encoder.SetEscapeHTML(false)
	count := 0
	if err := writeReplayRecordingHeader(out, recordingID, true); err != nil {
		return 0, err
	}
	// Keep each batch bounded so only ten segment payloads are held in memory
	// at once, even when a recording manifest is very large.
	for start := 0; start < len(manifest.Segments); start += replayFetchConcurrency {
		end := min(start+replayFetchConcurrency, len(manifest.Segments))
		segments, err := fetchReplaySegmentBatch(ctx, client, appID, sessionID, recordingID, manifest.Segments[start:end])
		if err != nil {
			return 0, err
		}
		for _, segment := range segments {
			for _, event := range segment.Events {
				if err := writeReplayEvent(out, encoder, event, count == 0); err != nil {
					return 0, err
				}
				count++
			}
		}
	}
	if err := writeReplayRecordingFooter(out); err != nil {
		return 0, err
	}
	if err := writeReplayBundleFooter(out); err != nil {
		return 0, err
	}
	if err := out.Flush(); err != nil {
		return 0, fmt.Errorf("flushing replay file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return 0, err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return 0, fmt.Errorf("installing replay file: %w", err)
	}
	return count, nil
}
