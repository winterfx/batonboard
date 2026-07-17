package agentkind

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

func TestRegistryLookup(t *testing.T) {
	r := NewRegistry(&MockBackend{})
	b, err := r.Lookup("mock")
	if err != nil || b.Kind() != "mock" {
		t.Fatalf("lookup mock: %v %v", b, err)
	}
	if _, err := r.Lookup("nope"); !errors.Is(err, ErrUnknownKind) {
		t.Fatalf("expected ErrUnknownKind, got %v", err)
	}
}

func TestMockBackendEmits(t *testing.T) {
	var got []protocol.TaskEvent
	emit := func(e protocol.TaskEvent) { got = append(got, e) }
	if err := (&MockBackend{}).Execute(context.Background(), Run{TaskID: "t1", Prompt: "hi"}, emit); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d events, want 3: %+v", len(got), got)
	}
	if got[0].Kind != protocol.TaskEventStatus {
		t.Fatalf("first not status: %+v", got[0])
	}
	if got[1].Kind != protocol.TaskEventText || !strings.Contains(got[1].Content, "hi") {
		t.Fatalf("text frame: %+v", got[1])
	}
	if got[2].Kind != protocol.TaskEventDone || got[2].Status != "review" {
		t.Fatalf("done frame: %+v", got[2])
	}
}

func TestParseClaudeStream(t *testing.T) {
	const ndjson = `{"type":"system","session_id":"sess-1","subtype":"init"}
{"type":"assistant","session_id":"sess-1","message":{"content":[{"type":"text","text":"Hello"}]}}
{"type":"assistant","session_id":"sess-1","message":{"content":[{"type":"tool_use","name":"Read","input":{"path":"a.txt"}}]}}
{"type":"user","session_id":"sess-1","message":{"content":[{"type":"tool_result","content":"contents of a"}]}}
{"type":"result","session_id":"sess-1","subtype":"success","duration_ms":1234,"total_cost_usd":0.0123,"usage":{"input_tokens":42,"output_tokens":7,"cache_read_input_tokens":100}}
`
	var got []protocol.TaskEvent
	emit := func(e protocol.TaskEvent) { got = append(got, e) }
	sid, durationMs, usage := parseStream(strings.NewReader(ndjson), "t1", emit, make(chan struct{}))
	if sid != "sess-1" {
		t.Fatalf("session id = %q", sid)
	}
	if durationMs != 1234 {
		t.Fatalf("duration_ms = %d, want 1234", durationMs)
	}
	if usage.InputTokens != 42 || usage.OutputTokens != 7 || usage.CacheReadInputTokens != 100 {
		t.Fatalf("usage tokens = %+v", usage)
	}
	if usage.CostUSD != 0.0123 {
		t.Fatalf("usage cost = %v, want 0.0123", usage.CostUSD)
	}
	wantKinds := []string{
		protocol.TaskEventStatus, // system frame
		protocol.TaskEventText,
		protocol.TaskEventToolUse,
		protocol.TaskEventToolResult,
		protocol.TaskEventStatus, // result frame with usage
	}
	if len(got) != len(wantKinds) {
		t.Fatalf("got %d events, want %d: %+v", len(got), len(wantKinds), got)
	}
	for i, k := range wantKinds {
		if got[i].Kind != k {
			t.Fatalf("event %d: kind=%s want=%s", i, got[i].Kind, k)
		}
	}
	if got[1].Content != "Hello" {
		t.Fatalf("text content: %q", got[1].Content)
	}
	if got[2].Name != "Read" {
		t.Fatalf("tool name: %q", got[2].Name)
	}
	if got[3].Content != "contents of a" {
		t.Fatalf("tool_result content: %q", got[3].Content)
	}
}
