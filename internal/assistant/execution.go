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
	"strings"
	"time"

	"github.com/google/uuid"
)

var errTurnStopped = errors.New("turn stopped")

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

func (t *promptTurn) stop(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	resp, err := t.client.promptRequest(ctx, t.endpoint()+"/"+t.result.TaskID+"/cancel?stoppedByUser=true", map[string]any{})
	if err == nil {
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode/100 != 2 {
			err = promptHTTPError("cancel", resp)
		}
	}
	if err != nil {
		t.client.logger.Warning(fmt.Sprintf("Could not confirm cancellation for conversation %s: %v", t.result.ContextID, err))
	}
}

func (t *promptTurn) run(ctx context.Context, text string) error {
	body := map[string]any{
		"type": "user", "message": map[string]any{"id": newUUID(), "role": "user", "parts": []map[string]string{{"type": "text", "text": text}}},
	}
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
			body["browserExecutionContext"] = map[string]any{"browserless": true, "timeZone": "UTC", "language": "en"}
		}
		seg := segment{tools: make(map[string]ApprovalRequest)}
		for {
			if err := t.follow(ctx, requestID, body, &seg); err != nil {
				return err
			}
			if seg.next != "" || len(seg.approvals) > 0 || len(seg.tools) == 0 {
				break
			}
			if err := t.confirmTools(ctx, requestID, &seg); err != nil {
				return err
			}
			body = nil
		}
		if seg.next != "" {
			if id, err := uuid.Parse(seg.next); err != nil || id == uuid.Nil || seg.next == requestID {
				return errors.New("invalid execution continuation")
			}
			requestID, body = seg.next, nil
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
	if req.ToolName == "" || len(req.ToolInput) == 0 || string(req.ToolInput) == "null" || len(req.ToolInput) > 4096 {
		t.client.logger.Warning("Declining tool request with missing or oversized input")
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
	for range 3 {
		url := t.endpoint()
		if body == nil {
			url += fmt.Sprintf("/%s/events?after=%d", requestID, seg.sequence)
		}
		resp, err := t.client.promptRequest(ctx, url, body)
		if err == nil {
			err = t.readEvents(resp, seg)
			_ = resp.Body.Close()
			if !errors.Is(err, io.ErrUnexpectedEOF) {
				return err
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		body = nil
	}
	return io.ErrUnexpectedEOF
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
			seg.flush(t)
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
	return io.ErrUnexpectedEOF
}

func (s *segment) flush(t *promptTurn) {
	if s.text.Len() == 0 {
		return
	}
	text := s.text.String()
	if t.result.Response != "" {
		t.result.Response += "\n"
	}
	t.result.Response += text
	t.emit(StreamEvent{Type: "message", Text: text})
	s.text.Reset()
}

func (s *segment) apply(t *promptTurn, c executionChunk) error {
	switch c.Type {
	case "start":
		if s.messageID != "" {
			s.text.Reset()
			clear(s.tools)
			s.approvals = nil
			s.finished = false
		}
		s.messageID = c.MessageID
	case "text-delta":
		s.text.WriteString(c.Delta)
	case "text-end":
		s.flush(t)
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
