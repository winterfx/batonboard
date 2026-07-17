package agentkind

import (
	"context"
	"encoding/json"
	"time"

	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// MockBackend is a deterministic backend used by smoke tests. It emits
// one status, one text, one done frame and returns.
type MockBackend struct {
	// Reply is the text content sent back. Defaults to "mock reply: " + prompt.
	Reply string
	// Delay is sleep before the text frame (default 0).
	Delay time.Duration
}

// Kind implements Backend.
func (m *MockBackend) Kind() string { return "mock" }

// Execute implements Backend. ResumeSessionID is acknowledged in the
// emitted text so tests can assert chat continuation works through the
// resume plumbing.
func (m *MockBackend) Execute(ctx context.Context, run Run, emit EmitFunc) error {
	// Emit a stable session id so the hub can persist it and pass it
	// back as ResumeSessionID on a follow-up chat turn.
	meta, _ := json.Marshal(map[string]string{"session_id": "mock-sess"})
	emit(protocol.TaskEvent{TaskID: run.TaskID, Kind: protocol.TaskEventStatus, Meta: meta})

	if m.Delay > 0 {
		select {
		case <-ctx.Done():
			emitDone(emit, run.TaskID, "failed", "cancelled")
			return ctx.Err()
		case <-time.After(m.Delay):
		}
	}
	reply := m.Reply
	if reply == "" {
		reply = "mock reply: " + run.Prompt
	}
	if run.ResumeSessionID != "" {
		reply = "[resumed " + run.ResumeSessionID + "] " + reply
	}
	emit(protocol.TaskEvent{TaskID: run.TaskID, Kind: protocol.TaskEventText, Content: reply})

	doneMeta, _ := json.Marshal(map[string]string{"session_id": "mock-sess"})
	emit(protocol.TaskEvent{TaskID: run.TaskID, Kind: protocol.TaskEventDone, Status: "review", Meta: doneMeta})
	return nil
}
