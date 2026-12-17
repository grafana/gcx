package assistant

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/grafana/gcx/internal/retry"
)

var errTurnStopped = errors.New("turn stopped")
var errFollowInterrupted = errors.New("stream ended unexpectedly")

type promptTurn struct {
	client  *Client
	handler ApprovalHandler
	onEvent func(StreamEvent)
	result  StreamResult
}

func (t *promptTurn) emit(event StreamEvent) {
	if t.onEvent != nil {
		event.ContextID = t.result.ContextID
		event.TaskID = t.result.TaskID
		t.onEvent(event)
	}
}

func (t *promptTurn) endpoint() string {
	return GetChatEndpoints(t.client.baseURL).Chat(t.result.ContextID) + "/execution"
}

func (t *promptTurn) stop(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	resp, err := t.client.promptRequest(ctx, t.endpoint()+"/"+t.result.TaskID+"/cancel?stoppedByUser=true", map[string]any{})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return promptHTTPError("cancel", resp)
	}
	return nil
}

func localTimeZone() string {
	name := time.Now().Location().String()
	if name == "Local" {
		// On Unix, Local often points to the system zoneinfo file.
		path, _ := filepath.EvalSymlinks("/etc/localtime")
		_, name, _ = strings.Cut(path, "/zoneinfo/")
	}
	if name != "" && name != "Local" {
		if _, err := time.LoadLocation(name); err == nil {
			return name
		}
	}
	return "UTC"
}

func (t *promptTurn) run(ctx context.Context, text string) error {
	body := map[string]any{
		"type": "user", "message": map[string]any{"id": newUUID(), "role": "user", "parts": []map[string]string{{"type": "text", "text": text}}},
	}
	zone := localTimeZone()
	requestID := newUUID()
	t.emit(StreamEvent{Type: "status", State: "working"})
	for {
		if body != nil {
			body["id"] = t.result.ContextID
			body["streamId"] = t.result.TaskID
			body["execution"] = map[string]string{"requestId": requestID}
			body["action"] = "continue"
			body["mode"] = "assistant"
			body["thread"] = "main"
			body["browserExecutionContext"] = map[string]any{"browserless": true, "timeZone": zone, "language": "en"}
		}
		seg := segment{tools: make(map[string]ApprovalRequest)}
		err := t.follow(ctx, requestID, body, &seg)
		for err == nil && seg.next == "" && len(seg.approvals) == 0 && len(seg.tools) > 0 {
			if err = t.confirmTools(ctx, requestID, &seg); err != nil {
				break
			}
			err = t.follow(ctx, requestID, nil, &seg)
		}
		seg.flush(t)
		if err != nil {
			return err
		}
		if seg.next != "" {
			id, err := uuid.Parse(seg.next)
			if err != nil || id == uuid.Nil || id.String() == requestID {
				return errors.New("invalid execution continuation")
			}
			requestID, body = id.String(), nil
			continue
		}
		if len(seg.approvals) > 0 {
			if seg.messageID == "" {
				return errors.New("approval missing a message ID")
			}
			// [DONE] means the request has parked. Answer the entire step together.
			decisions := make([]map[string]any, 0, len(seg.approvals))
			for _, req := range seg.approvals {
				approved, err := t.approve(ctx, req)
				if err != nil {
					return err
				}
				decisions = append(decisions, map[string]any{"approvalId": req.ID, "approved": approved})
			}
			body = map[string]any{"type": "approval-response", "assistantMessageId": seg.messageID, "approvalResponses": decisions}
			requestID = newUUID()
			continue
		}
		if !seg.finished {
			return fmt.Errorf("turn needs attention in conversation %s", t.result.ContextID)
		}
		return nil
	}
}

func (t *promptTurn) approve(ctx context.Context, req ApprovalRequest) (bool, error) {
	t.emit(StreamEvent{Type: "approval", ToolName: req.ToolName})
	if t.handler == nil {
		t.client.logger.Warning("Declining tool request without an interactive prompt")
		return false, nil
	}
	// Never ask someone to approve an unseen or truncated action.
	if req.ToolName == "" || len(req.ToolInput) == 0 || string(req.ToolInput) == "null" {
		t.client.logger.Warning("Declining tool request with missing input")
		return false, nil
	}
	return approvalDecision(ctx, t.handler, req)
}

// A server tool may pause for confirmation without a tool-approval-request.
// Only decide calls the server can finish without browser state.
func (t *promptTurn) confirmTools(ctx context.Context, requestID string, s *segment) error {
	endpoint := t.endpoint() + "/" + requestID + "/browser-tool/v2"
	for callID, req := range s.tools {
		query := url.Values{"messageId": {s.messageID}, "toolCallId": {callID}}
		var response struct {
			Data struct {
				Status            string           `json:"status"`
				BackendAvailable  bool             `json:"backendAvailable"`
				PrepareInput      bool             `json:"prepareInput"`
				ConfirmationCheck bool             `json:"confirmationCheck"`
				Approved          *bool            `json:"approved"`
				Approval          *ApprovalRequest `json:"approval"`
			} `json:"data"`
		}
		if err := t.client.doTranscriptRequest(ctx, "tool confirmation", endpoint+"?"+query.Encode(), &response); err != nil {
			return err
		}
		state := response.Data
		if state.Status != "available" || state.Approved != nil || !state.BackendAvailable || state.PrepareInput || state.ConfirmationCheck || state.Approval != nil {
			return errors.New("tool request requires a browser")
		}
		req.ID = callID
		approved, err := t.approve(ctx, req)
		if err != nil {
			return err
		}
		resp, err := t.client.promptRequest(ctx, endpoint+"/decision", map[string]any{"messageId": s.messageID, "toolCallId": callID, "approved": approved, "backendExecution": true})
		if err != nil {
			return err
		}
		err = readDecision(resp, approved)
		_ = resp.Body.Close()
		if err != nil {
			return err
		}
		delete(s.tools, callID)
	}
	s.finished = false
	return nil
}

func readDecision(resp *http.Response, approved bool) error {
	if resp.StatusCode != http.StatusOK {
		return promptHTTPError("confirm tool", resp)
	}
	var saved struct {
		Data struct {
			Approved *bool `json:"approved"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&saved); err != nil {
		return err
	}
	if saved.Data.Approved == nil || *saved.Data.Approved != approved {
		return errors.New("server did not confirm the tool decision")
	}
	return nil
}

type segment struct {
	sequence        uint64
	messageID, next string
	text            strings.Builder
	messages        []string
	tools           map[string]ApprovalRequest
	approvals       []ApprovalRequest
	finished        bool
}

type executionChunk struct {
	Type         string          `json:"type"`
	MessageID    string          `json:"messageId"`
	ToolCallID   string          `json:"toolCallId"`
	ToolName     string          `json:"toolName"`
	ApprovalID   string          `json:"approvalId"`
	Delta        string          `json:"delta"`
	ErrorText    string          `json:"errorText"`
	FinishReason string          `json:"finishReason"`
	Input        json.RawMessage `json:"input"`
	Data         json.RawMessage `json:"data"`
	Preliminary  bool            `json:"preliminary"`
}

// A dropped subscriber only reads the existing request again. Never post a second prompt.
func (t *promptTurn) follow(ctx context.Context, requestID string, body map[string]any, seg *segment) error {
	const maxRetries = 3
	var sendErr error
	for retries := 0; ; retries++ {
		url := t.endpoint()
		reqCtx := ctx
		if body == nil {
			// This loop owns the reconnect budget.
			reqCtx = retry.WithoutRetries(ctx)
			url += fmt.Sprintf("/%s/events?after=%d", requestID, seg.sequence)
		}
		before := seg.sequence
		resp, err := t.client.promptRequest(reqCtx, url, body)
		switch {
		case err == nil:
			err = t.readEvents(resp, seg)
			_ = resp.Body.Close()
			if sendErr != nil && seg.sequence == 0 && resp.StatusCode == http.StatusNotFound {
				return fmt.Errorf("%w (could not confirm delivery: %w)", sendErr, err)
			}
			retryRead := body == nil && resp.StatusCode >= 500
			if !retryRead && !errors.Is(err, io.ErrUnexpectedEOF) {
				return err
			}
		case !errors.Is(err, errPromptTransport):
			return err
		case body != nil:
			sendErr = err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if seg.sequence > before {
			retries = 0
		}
		if retries >= maxRetries {
			if errors.Is(err, io.ErrUnexpectedEOF) {
				return errFollowInterrupted
			}
			return err
		}
		body = nil
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond << retries):
		}
	}
}

func (t *promptTurn) readEvents(resp *http.Response, seg *segment) error {
	if resp.StatusCode != http.StatusOK {
		return promptHTTPError("chat execution", resp)
	}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 16<<20)
	for scanner.Scan() {
		line, ok := strings.CutPrefix(scanner.Text(), "data:")
		if !ok {
			continue
		}
		line = strings.TrimSpace(line)
		if line == "[DONE]" {
			return nil
		}
		var batch struct {
			Sequence uint64           `json:"sequence"`
			Chunks   []executionChunk `json:"chunks"`
		}
		if err := json.Unmarshal([]byte(line), &batch); err != nil {
			// A broken connection can leave an incomplete final data line.
			if !scanner.Scan() {
				return io.ErrUnexpectedEOF
			}
			return fmt.Errorf("decode execution event: %w", err)
		}
		if batch.Sequence == 0 || batch.Chunks == nil {
			return errors.New("invalid execution event")
		}
		if batch.Sequence <= seg.sequence {
			continue
		}
		if batch.Sequence != seg.sequence+1 {
			// Resume from the last complete batch before accepting any actions.
			return io.ErrUnexpectedEOF
		}
		for _, chunk := range batch.Chunks {
			if err := seg.apply(t, chunk); err != nil {
				return err
			}
		}
		seg.sequence = batch.Sequence
	}
	if errors.Is(scanner.Err(), bufio.ErrTooLong) {
		return errors.New("execution event exceeds the 16 MiB limit")
	}
	return io.ErrUnexpectedEOF
}

func (s *segment) endText() {
	if s.text.Len() > 0 {
		s.messages = append(s.messages, s.text.String())
		s.text.Reset()
	}
}

func (s *segment) flush(t *promptTurn) {
	s.endText()
	for _, text := range s.messages {
		if t.result.Response != "" {
			t.result.Response += "\n"
		}
		t.result.Response += text
		t.emit(StreamEvent{Type: "message", Text: text})
	}
}

func (s *segment) apply(t *promptTurn, c executionChunk) error {
	switch c.Type {
	case "start":
		// A retry replaces this request, including text parts that already ended.
		*s = segment{sequence: s.sequence, messageID: c.MessageID, tools: make(map[string]ApprovalRequest)}
	case "text-delta":
		s.text.WriteString(c.Delta)
	case "text-end":
		s.endText()
	case "tool-input-available":
		s.tools[c.ToolCallID] = ApprovalRequest{ChatID: t.result.ContextID, ToolName: c.ToolName, ToolInput: c.Input}
		t.emit(StreamEvent{Type: "tool_call", ToolName: c.ToolName})
		t.client.logger.Info("Using tool: " + c.ToolName)
	case "tool-output-available", "tool-output-denied", "tool-output-error", "tool-input-error":
		if !c.Preliminary {
			delete(s.tools, c.ToolCallID)
		}
	case "tool-approval-request":
		req, ok := s.tools[c.ToolCallID]
		if !ok || req.ToolName == "" || c.ApprovalID == "" {
			return errors.New("missing tool details for approval")
		}
		req.ID = c.ApprovalID
		s.approvals = append(s.approvals, req)
	case "data-execution-continuation":
		var next struct {
			RequestID string `json:"requestId"`
		}
		if err := json.Unmarshal(c.Data, &next); err != nil || next.RequestID == "" {
			return errors.New("invalid continuation")
		}
		s.next = next.RequestID
	case "abort":
		return errTurnStopped
	case "error":
		return fmt.Errorf("chat execution failed: %s", c.ErrorText)
	case "finish":
		if c.FinishReason == "error" || c.FinishReason == "content-filter" {
			return fmt.Errorf("turn ended: %s", c.FinishReason)
		}
		s.finished = true
	}
	return nil
}
