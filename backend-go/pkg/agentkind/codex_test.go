package agentkind

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// TestMain re-execs the current test binary as a fake `codex app-server` when
// FAKE_CODEX_APPSERVER is set. This lets CodexBackend spawn a real child
// process speaking line-delimited JSON-RPC without shipping a separate helper
// binary (go run is too slow to run per test).
func TestMain(m *testing.M) {
	if scenario := os.Getenv("FAKE_CODEX_APPSERVER"); scenario != "" {
		fakeAppServerMain(scenario)
		return
	}
	// Keep test output pristine: the backend logs a spawn line per run. Route
	// slog to io.Discard for the duration of the package's tests.
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	os.Exit(m.Run())
}

// rpcMsg is the loose shape the fake decodes each inbound line into.
type rpcMsg struct {
	ID     *int            `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  json.RawMessage `json:"error,omitempty"`
}

// sandboxSuffix renders the sandbox param (if any) into the thread lifecycle
// echo, e.g. "resumed+sandbox=read-only", so tests can assert which params
// the backend actually sent without a side channel out of the fake process.
func sandboxSuffix(raw json.RawMessage) string {
	var p struct {
		Sandbox string `json:"sandbox"`
	}
	_ = json.Unmarshal(raw, &p)
	if p.Sandbox == "" {
		return ""
	}
	return "+sandbox=" + p.Sandbox
}

// fakeAppServerMain implements a scripted `codex app-server` over stdio. It
// reads JSON-RPC requests from stdin and writes responses/notifications to
// stdout, one JSON object per line. Behaviour is selected by scenario. On any
// unrecognised state it exits 0 so the parent's shutdown path stays quiet.
func fakeAppServerMain(scenario string) {
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 0, 1024*1024), 10*1024*1024)
	out := bufio.NewWriter(os.Stdout)
	defer out.Flush()

	send := func(v any) {
		b, _ := json.Marshal(v)
		out.Write(b)
		out.WriteByte('\n')
		out.Flush()
	}
	respond := func(id *int, result any) {
		send(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	}
	respondErr := func(id *int, code int, msg string) {
		send(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": msg}})
	}
	notify := func(method string, params any) {
		send(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	}

	const threadID = "t1"
	resumeFallbackTried := false
	// threadPath records how the current thread was established so the turn's
	// agentMessage can echo it back to the test ("resumed" vs "started-fresh").
	threadPath := "started-fresh"

	for in.Scan() {
		line := strings.TrimSpace(in.Text())
		if line == "" {
			continue
		}
		var msg rpcMsg
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			continue
		}
		// Client response to a server→client request (an approval decision):
		// in the approval scenario, receiving it lets the turn complete.
		if msg.Method == "" && msg.ID != nil {
			if scenario == "approval" {
				notify("item/completed", map[string]any{
					"threadId": threadID,
					"item":     map[string]any{"id": "i1", "type": "commandExecution", "aggregatedOutput": "approved-and-ran"},
				})
				notify("turn/completed", map[string]any{
					"threadId": threadID,
					"turn":     map[string]any{"id": "turn-1", "status": "completed"},
				})
			}
			continue
		}
		switch msg.Method {
		case "initialize":
			respond(msg.ID, map[string]any{"userAgent": "fake"})
		case "initialized":
			// notification, no reply
		case "thread/start":
			threadPath = "started-fresh" + sandboxSuffix(msg.Params)
			respond(msg.ID, map[string]any{"thread": map[string]any{"id": threadID}})
		case "thread/resume":
			if scenario == "resume-fallback" && !resumeFallbackTried {
				resumeFallbackTried = true
				respondErr(msg.ID, -32000, "cannot resume: thread not found")
				continue
			}
			threadPath = "resumed" + sandboxSuffix(msg.Params)
			respond(msg.ID, map[string]any{"thread": map[string]any{"id": threadID}})
		case "turn/start":
			respond(msg.ID, map[string]any{})
			runTurn(scenario, threadID, threadPath, notify, send)
		default:
			respondErr(msg.ID, -32601, "method not found: "+msg.Method)
		}
	}
}

// runTurn emits the per-scenario notification stream after a turn/start ack.
// threadPath ("resumed"|"started-fresh") is echoed in the agentMessage so
// resume tests can assert which lifecycle path the backend took. sendRaw sends
// an arbitrary JSON-RPC object (used for the server→client approval request).
func runTurn(scenario, threadID, threadPath string, notify func(string, any), sendRaw func(any)) {
	switch scenario {
	case "watchdog":
		// Deliberately emit nothing after acking turn/start: exercise the
		// first-event watchdog. We return to the main stdin loop (a real codex
		// keeps reading stdin), so when the parent closes stdin on shutdown our
		// Scan() returns and we exit cleanly — proving prompt reaping without a
		// group SIGKILL.
		return
	case "idle-stall":
		// Emit ONE real event (satisfying the first-event watchdog) then go
		// permanently silent while keeping the process alive. The idle watchdog
		// fires; the parent closes stdin, our Scan() returns and we exit cleanly.
		notify("item/started", map[string]any{
			"threadId": threadID,
			"item":     map[string]any{"id": "i1", "type": "commandExecution", "command": "sleep 9999"},
		})
		return
	case "die-mid-turn":
		// Emit one item, then exit abruptly (stdout closes) before completing
		// the turn: exercises the process-exited-mid-turn path.
		notify("item/started", map[string]any{
			"threadId": threadID,
			"item":     map[string]any{"id": "i1", "type": "commandExecution", "command": "sleep 999"},
		})
		os.Exit(0)
	case "turn-failed":
		notify("turn/completed", map[string]any{
			"threadId": threadID,
			"turn": map[string]any{
				"id":     "turn-1",
				"status": "failed",
				"error":  map[string]any{"message": "model blew up"},
			},
		})
		return
	case "error-retry":
		notify("error", map[string]any{
			"threadId":  threadID,
			"willRetry": true,
			"error":     map[string]any{"message": "temporary disconnect"},
		})
		notify("item/completed", map[string]any{
			"threadId": threadID,
			"item":     map[string]any{"id": "i1", "type": "agentMessage", "text": "recovered"},
		})
		notify("turn/completed", map[string]any{
			"threadId": threadID,
			"turn":     map[string]any{"id": "turn-1", "status": "completed"},
		})
		return
	case "error-terminal":
		notify("error", map[string]any{
			"threadId":  threadID,
			"willRetry": false,
			"message":   "authentication expired",
		})
		return
	case "file-change-reasoning":
		notify("item/started", map[string]any{
			"threadId": threadID,
			"item": map[string]any{
				"id": "i1", "type": "fileChange",
				"changes": []map[string]any{{"path": "one.go"}, {"path": "two.go"}},
			},
		})
		notify("item/completed", map[string]any{
			"threadId": threadID,
			"item":     map[string]any{"id": "i1", "type": "fileChange", "aggregatedOutput": "patch applied"},
		})
		notify("item/completed", map[string]any{
			"threadId": threadID,
			"item":     map[string]any{"id": "i2", "type": "reasoning", "text": "checking the patch"},
		})
		notify("turn/completed", map[string]any{
			"threadId": threadID,
			"turn":     map[string]any{"id": "turn-1", "status": "completed"},
		})
		return
	case "approval":
		// A command execution that requires approval mid-turn. The server→client
		// request is sent; the turn completes only once the client accepts (see
		// the client-response branch in the main loop).
		notify("item/started", map[string]any{
			"threadId": threadID,
			"item":     map[string]any{"id": "i1", "type": "commandExecution", "command": "rm -rf /tmp/x"},
		})
		// Server→client approval request (has both id and method). id=1000 is
		// distinct from the client's own request ids so no collision matters.
		sendRaw(map[string]any{
			"jsonrpc": "2.0",
			"id":      1000,
			"method":  "execCommandApproval",
			"params":  map[string]any{"threadId": threadID, "command": "rm -rf /tmp/x"},
		})
		return
	case "threadid-filter":
		// Emit one notification on a foreign thread FIRST; it must be ignored.
		notify("item/completed", map[string]any{
			"threadId": "t2",
			"item":     map[string]any{"id": "foreign1", "type": "agentMessage", "text": "SHOULD NOT APPEAR"},
		})
		notify("item/started", map[string]any{
			"threadId": threadID,
			"item":     map[string]any{"id": "i1", "type": "commandExecution", "command": "echo hi"},
		})
		notify("item/completed", map[string]any{
			"threadId": threadID,
			"item":     map[string]any{"id": "i1", "type": "commandExecution", "aggregatedOutput": "hi\n"},
		})
		notify("item/completed", map[string]any{
			"threadId": threadID,
			"item":     map[string]any{"id": "i2", "type": "agentMessage", "text": "started-fresh"},
		})
		notify("turn/completed", map[string]any{
			"threadId": threadID,
			"turn": map[string]any{
				"id":     "turn-1",
				"status": "completed",
			},
		})
	case "teammcp":
		// Assert, from inside the child process, that the managed team-MCP block
		// is present in $CODEX_HOME/config.toml *during* the run. Echo the result
		// back as the agentMessage so the parent test can verify it. This proves
		// the block is written before spawn (codex would read it at startup).
		state := "team-block-absent"
		if home := os.Getenv("CODEX_HOME"); home != "" {
			if data, err := os.ReadFile(home + "/config.toml"); err == nil &&
				strings.Contains(string(data), "[mcp_servers.batonboard_team]") &&
				strings.Contains(string(data), managedBeginMarker) {
				state = "team-block-present"
			}
		}
		notify("item/completed", map[string]any{
			"threadId": threadID,
			"item":     map[string]any{"id": "i1", "type": "agentMessage", "text": state},
		})
		notify("turn/completed", map[string]any{
			"threadId": threadID,
			"turn":     map[string]any{"id": "turn-1", "status": "completed"},
		})
		return
	case "plugingates":
		// Assert, from inside the child process, that the managed plugin gates
		// block is present in $CODEX_HOME/config.toml *during* the run. The test
		// expects both [plugins."a@m"] enabled = true and [plugins."b@m"]
		// enabled = false inside the managed markers. Echo the observed state so
		// the parent can verify it.
		state := "gates-absent"
		if home := os.Getenv("CODEX_HOME"); home != "" {
			if data, err := os.ReadFile(home + "/config.toml"); err == nil {
				s := string(data)
				if strings.Contains(s, managedBeginMarker) &&
					strings.Contains(s, `[plugins."a@m"]`) &&
					strings.Contains(s, "enabled = true") &&
					strings.Contains(s, `[plugins."b@m"]`) &&
					strings.Contains(s, "enabled = false") {
					state = "gates-present"
				}
			}
		}
		notify("item/completed", map[string]any{
			"threadId": threadID,
			"item":     map[string]any{"id": "i1", "type": "agentMessage", "text": state},
		})
		notify("turn/completed", map[string]any{
			"threadId": threadID,
			"turn":     map[string]any{"id": "turn-1", "status": "completed"},
		})
		return
	case "usage-notification":
		// Mirrors real codex ≥0.14x: usage arrives as a separate
		// thread/tokenUsage/updated notification; turn/completed has NO usage field.
		notify("item/completed", map[string]any{
			"threadId": threadID,
			"item":     map[string]any{"id": "i1", "type": "agentMessage", "text": threadPath},
		})
		notify("thread/tokenUsage/updated", map[string]any{
			"threadId": threadID,
			"turnId":   threadID,
			"tokenUsage": map[string]any{
				"total": map[string]any{
					"totalTokens":           14369,
					"inputTokens":           14364,
					"cachedInputTokens":     0,
					"outputTokens":          5,
					"reasoningOutputTokens": 0,
				},
				"last": map[string]any{
					"totalTokens":           27,
					"inputTokens":           20,
					"cachedInputTokens":     8,
					"outputTokens":          7,
					"reasoningOutputTokens": 0,
				},
				"modelContextWindow": 258400,
			},
		})
		notify("turn/completed", map[string]any{
			"threadId": threadID,
			"turn": map[string]any{
				"id":         "turn-1",
				"status":     "completed",
				"durationMs": 3113,
			},
		})
		return
	default: // "happy", "resume", "resume-fallback"
		notify("item/started", map[string]any{
			"threadId": threadID,
			"item":     map[string]any{"id": "i1", "type": "commandExecution", "command": "echo hi"},
		})
		notify("item/completed", map[string]any{
			"threadId": threadID,
			"item":     map[string]any{"id": "i1", "type": "commandExecution", "aggregatedOutput": "hi\n"},
		})
		notify("item/completed", map[string]any{
			"threadId": threadID,
			"item":     map[string]any{"id": "i2", "type": "agentMessage", "text": threadPath},
		})
		notify("turn/completed", map[string]any{
			"threadId": threadID,
			"turn": map[string]any{
				"id":     "turn-1",
				"status": "completed",
				"usage": map[string]any{
					"input_tokens":        10,
					"cached_input_tokens": 4,
					"output_tokens":       5,
				},
			},
		})
		return
	}
}

// collectEvents runs the backend against a fake-server scenario and returns the
// emitted events plus the Execute error.
func collectEvents(t *testing.T, scenario string, run Run, tune func(*CodexBackend)) ([]protocol.TaskEvent, error) {
	t.Helper()
	b := &CodexBackend{
		Binary:    os.Args[0],
		ConfigDir: t.TempDir(),
		Env:       append(StripEnv(os.Environ(), "CODEX_HOME"), "FAKE_CODEX_APPSERVER="+scenario),
	}
	if tune != nil {
		tune(b)
	}
	var mu chanGuard
	emit := func(e protocol.TaskEvent) { mu.append(e) }
	err := b.Execute(context.Background(), run, emit)
	return mu.events(), err
}

// collectEventsCtx is collectEvents with a caller-supplied context so tests can
// cancel a run mid-flight.
func collectEventsCtx(t *testing.T, ctx context.Context, scenario string, run Run, tune func(*CodexBackend)) ([]protocol.TaskEvent, error) {
	t.Helper()
	b := &CodexBackend{
		Binary:    os.Args[0],
		ConfigDir: t.TempDir(),
		Env:       append(StripEnv(os.Environ(), "CODEX_HOME"), "FAKE_CODEX_APPSERVER="+scenario),
	}
	if tune != nil {
		tune(b)
	}
	var mu chanGuard
	emit := func(e protocol.TaskEvent) { mu.append(e) }
	err := b.Execute(ctx, run, emit)
	return mu.events(), err
}

// chanGuard collects events from the (single) reader goroutine safely enough
// for a test: Execute joins its goroutine before returning, so a plain slice
// with a mutex is sufficient.
type chanGuard struct {
	mu  sync.Mutex
	evs []protocol.TaskEvent
}

func (c *chanGuard) append(e protocol.TaskEvent) {
	c.mu.Lock()
	c.evs = append(c.evs, e)
	c.mu.Unlock()
}

func (c *chanGuard) events() []protocol.TaskEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]protocol.TaskEvent, len(c.evs))
	copy(out, c.evs)
	return out
}

func kinds(evs []protocol.TaskEvent) []string {
	out := make([]string, len(evs))
	for i, e := range evs {
		out[i] = e.Kind
	}
	return out
}

func lastDone(t *testing.T, evs []protocol.TaskEvent) protocol.TaskEvent {
	t.Helper()
	var done *protocol.TaskEvent
	count := 0
	for i := range evs {
		if evs[i].Kind == protocol.TaskEventDone {
			done = &evs[i]
			count++
		}
	}
	if count != 1 {
		t.Fatalf("expected exactly one done event, got %d: %v", count, kinds(evs))
	}
	return *done
}

func TestCodexHappyPath(t *testing.T) {
	evs, err := collectEvents(t, "happy", Run{TaskID: "task1", Prompt: "do it"}, nil)
	if err != nil {
		t.Fatalf("Execute: %v (events: %v)", err, kinds(evs))
	}

	// The event stream must contain, in order: a tool_use(command), a
	// tool_result, a text("hello"), then done(review).
	var toolUse, toolResult, text, done *protocol.TaskEvent
	for i := range evs {
		switch evs[i].Kind {
		case protocol.TaskEventToolUse:
			if toolUse == nil {
				toolUse = &evs[i]
			}
		case protocol.TaskEventToolResult:
			if toolResult == nil {
				toolResult = &evs[i]
			}
		case protocol.TaskEventText:
			if text == nil {
				text = &evs[i]
			}
		case protocol.TaskEventDone:
			done = &evs[i]
		}
	}
	if toolUse == nil || toolResult == nil || text == nil || done == nil {
		t.Fatalf("missing expected events; got %v", kinds(evs))
	}
	if toolUse.Name != "command" {
		t.Errorf("tool_use name = %q, want command", toolUse.Name)
	}
	var tuMeta map[string]any
	_ = json.Unmarshal(toolUse.Meta, &tuMeta)
	if tuMeta["command"] != "echo hi" {
		t.Errorf("tool_use meta command = %v, want 'echo hi'", tuMeta["command"])
	}
	if tuMeta["tool_kind"] != "execute" {
		t.Errorf("tool_use meta tool_kind = %v, want execute", tuMeta["tool_kind"])
	}
	if !strings.Contains(toolResult.Content, "hi") {
		t.Errorf("tool_result content = %q, want to contain 'hi'", toolResult.Content)
	}
	// The fake echoes the thread lifecycle path as the agentMessage; a fresh
	// happy run took thread/start.
	if text.Content != "started-fresh" {
		t.Errorf("text content = %q, want started-fresh", text.Content)
	}
	if done.Status != "review" {
		t.Errorf("done status = %q, want review", done.Status)
	}
	// done meta: session_id "t1" and flat usage keys matching extractUsage:
	// input_tokens=6 (10 raw - 4 cached), cache_read_input_tokens=4, output_tokens=5.
	var doneMeta struct {
		SessionID            string `json:"session_id"`
		InputTokens          int64  `json:"input_tokens"`
		CacheReadInputTokens int64  `json:"cache_read_input_tokens"`
		OutputTokens         int64  `json:"output_tokens"`
		DurationMs           int64  `json:"duration_ms"`
	}
	if err := json.Unmarshal(done.Meta, &doneMeta); err != nil {
		t.Fatalf("done meta not JSON: %v (%s)", err, done.Meta)
	}
	if doneMeta.SessionID != "t1" {
		t.Errorf("done meta session_id = %q, want t1", doneMeta.SessionID)
	}
	if doneMeta.InputTokens != 6 {
		t.Errorf("usage input_tokens = %d, want 6 (10 - 4 cached)", doneMeta.InputTokens)
	}
	if doneMeta.CacheReadInputTokens != 4 {
		t.Errorf("usage cache_read_input_tokens = %d, want 4", doneMeta.CacheReadInputTokens)
	}
	if doneMeta.OutputTokens != 5 {
		t.Errorf("usage output_tokens = %d, want 5", doneMeta.OutputTokens)
	}
}

// TestCodexResume asserts that a run with ResumeSessionID drives thread/resume
// (the fake echoes "resumed" back as the agent message) and completes.
func TestCodexResume(t *testing.T) {
	evs, err := collectEvents(t, "resume", Run{TaskID: "task1", Prompt: "again", ResumeSessionID: "t1"}, nil)
	if err != nil {
		t.Fatalf("Execute: %v (events: %v)", err, kinds(evs))
	}
	done := lastDone(t, evs)
	if done.Status != "review" {
		t.Fatalf("done status = %q, want review", done.Status)
	}
	if txt := firstText(evs); txt != "resumed" {
		t.Errorf("expected the resumed thread path, got text %q; events %v", txt, kinds(evs))
	}
}

// TestCodexResumeFallback asserts that when thread/resume returns a business
// error, the backend falls back to thread/start and still completes (the fake
// echoes "started-fresh").
func TestCodexResumeFallback(t *testing.T) {
	evs, err := collectEvents(t, "resume-fallback", Run{TaskID: "task1", Prompt: "again", ResumeSessionID: "gone"}, nil)
	if err != nil {
		t.Fatalf("Execute: %v (events: %v)", err, kinds(evs))
	}
	done := lastDone(t, evs)
	if done.Status != "review" {
		t.Fatalf("done status = %q, want review", done.Status)
	}
	if txt := firstText(evs); txt != "started-fresh" {
		t.Errorf("expected fresh-start fallback, got text %q; events %v", txt, kinds(evs))
	}
	// The thread id in the done meta comes from the fallback thread/start.
	var meta struct {
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal(done.Meta, &meta)
	if meta.SessionID != "t1" {
		t.Errorf("done meta session_id = %q, want t1 (from fresh start)", meta.SessionID)
	}
}

// TestCodexReadOnlySandbox asserts ReadOnly=true reaches codex as
// sandbox:"read-only" on BOTH thread/start and thread/resume — a resumed
// read-only run (e.g. a future resumable planner) must not silently lose
// the constraint.
func TestCodexReadOnlySandbox(t *testing.T) {
	evs, err := collectEvents(t, "happy", Run{TaskID: "task1", Prompt: "plan it", ReadOnly: true}, nil)
	if err != nil {
		t.Fatalf("Execute (fresh): %v (events: %v)", err, kinds(evs))
	}
	if txt := firstText(evs); txt != "started-fresh+sandbox=read-only" {
		t.Errorf("fresh read-only run: text = %q, want started-fresh+sandbox=read-only", txt)
	}

	evs, err = collectEvents(t, "resume", Run{TaskID: "task1", Prompt: "again", ResumeSessionID: "t1", ReadOnly: true}, nil)
	if err != nil {
		t.Fatalf("Execute (resume): %v (events: %v)", err, kinds(evs))
	}
	if txt := firstText(evs); txt != "resumed+sandbox=read-only" {
		t.Errorf("resumed read-only run: text = %q, want resumed+sandbox=read-only", txt)
	}
}

// TestCodexApprovalAutoAccept asserts the backend auto-accepts a mid-turn
// server→client approval request, after which the fake completes the turn.
func TestCodexApprovalAutoAccept(t *testing.T) {
	evs, err := collectEvents(t, "approval", Run{TaskID: "task1", Prompt: "do risky thing"}, nil)
	if err != nil {
		t.Fatalf("Execute: %v (events: %v)", err, kinds(evs))
	}
	done := lastDone(t, evs)
	if done.Status != "review" {
		t.Fatalf("done status = %q, want review (turn should complete after accept); events %v", done.Status, kinds(evs))
	}
	// The tool_result only lands because the approval was accepted.
	var toolResult *protocol.TaskEvent
	for i := range evs {
		if evs[i].Kind == protocol.TaskEventToolResult {
			toolResult = &evs[i]
		}
	}
	if toolResult == nil || !strings.Contains(toolResult.Content, "approved-and-ran") {
		t.Errorf("expected tool_result confirming the approved command ran; events %v", kinds(evs))
	}
}

// TestCodexFirstEventWatchdog asserts a turn that stalls (no events after
// turn/start) fails with the no-progress marker and the process is reaped.
func TestCodexFirstEventWatchdog(t *testing.T) {
	start := time.Now()
	evs, err := collectEvents(t, "watchdog", Run{TaskID: "task1", Prompt: "stall"}, func(b *CodexBackend) {
		b.FirstEventTimeout = 100 * time.Millisecond
	})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("expected an error from the watchdog, got nil; events %v", kinds(evs))
	}
	if !strings.Contains(err.Error(), codexNoProgressMarker) {
		t.Errorf("error = %v, want to contain %q", err, codexNoProgressMarker)
	}
	done := lastDone(t, evs)
	if done.Status != "failed" {
		t.Errorf("done status = %q, want failed", done.Status)
	}
	if !strings.Contains(done.Content, codexNoProgressMarker) {
		t.Errorf("done content = %q, want to contain %q", done.Content, codexNoProgressMarker)
	}
	// Reaping must be prompt: the graceful-shutdown grace (10s) should not be
	// hit because closing stdin lets the fake's Scan() return and it exits.
	if elapsed > 5*time.Second {
		t.Errorf("watchdog+shutdown took %s; process was not reaped promptly", elapsed)
	}
}

// TestCodexTurnFailed asserts a turn/completed with status=failed yields a
// done(failed) carrying the model error.
func TestCodexTurnFailed(t *testing.T) {
	evs, err := collectEvents(t, "turn-failed", Run{TaskID: "task1", Prompt: "boom"}, nil)
	if err != nil {
		t.Fatalf("Execute should not return an error for a clean turn-failed completion: %v", err)
	}
	done := lastDone(t, evs)
	if done.Status != "failed" {
		t.Fatalf("done status = %q, want failed; events %v", done.Status, kinds(evs))
	}
	if !strings.Contains(done.Content, "model blew up") {
		t.Errorf("done content = %q, want to contain the model error", done.Content)
	}
	// An error event should precede the done so the UI shows the failure.
	var sawError bool
	for _, e := range evs {
		if e.Kind == protocol.TaskEventError && strings.Contains(e.Content, "model blew up") {
			sawError = true
		}
	}
	if !sawError {
		t.Errorf("expected an error event with the model failure; events %v", kinds(evs))
	}
}

func TestCodexRetriableErrorContinuesTurn(t *testing.T) {
	evs, err := collectEvents(t, "error-retry", Run{TaskID: "task1", Prompt: "recover"}, nil)
	if err != nil {
		t.Fatalf("Execute: %v (events: %v)", err, kinds(evs))
	}
	if got := firstText(evs); got != "recovered" {
		t.Errorf("text = %q, want recovered", got)
	}
	if done := lastDone(t, evs); done.Status != "review" {
		t.Errorf("done status = %q, want review", done.Status)
	}
	for _, ev := range evs {
		if ev.Kind == protocol.TaskEventError {
			t.Errorf("retriable notification emitted terminal error: %+v", ev)
		}
	}
}

func TestCodexTerminalErrorNotification(t *testing.T) {
	evs, err := collectEvents(t, "error-terminal", Run{TaskID: "task1", Prompt: "fail"}, nil)
	if err != nil {
		t.Fatalf("Execute should treat a terminal error notification as a clean protocol completion: %v", err)
	}
	done := lastDone(t, evs)
	if done.Status != "failed" || done.Content != "authentication expired" {
		t.Errorf("done = status %q content %q, want failed authentication expired", done.Status, done.Content)
	}
	if len(evs) < 2 || evs[len(evs)-2].Kind != protocol.TaskEventError || evs[len(evs)-2].Content != "authentication expired" {
		t.Errorf("terminal error event missing before done: %v", kinds(evs))
	}
}

func TestCodexFileChangeAndReasoningEvents(t *testing.T) {
	evs, err := collectEvents(t, "file-change-reasoning", Run{TaskID: "task1", Prompt: "edit"}, nil)
	if err != nil {
		t.Fatalf("Execute: %v (events: %v)", err, kinds(evs))
	}
	var toolUse, toolResult, thinking *protocol.TaskEvent
	for i := range evs {
		switch evs[i].Kind {
		case protocol.TaskEventToolUse:
			toolUse = &evs[i]
		case protocol.TaskEventToolResult:
			toolResult = &evs[i]
		case protocol.TaskEventThinking:
			thinking = &evs[i]
		}
	}
	if toolUse == nil || toolUse.Name != "file_change" {
		t.Fatalf("file-change tool_use missing: %v", kinds(evs))
	}
	var meta struct {
		ToolKind  string   `json:"tool_kind"`
		Locations []string `json:"locations"`
	}
	if err := json.Unmarshal(toolUse.Meta, &meta); err != nil {
		t.Fatalf("tool_use meta: %v", err)
	}
	if meta.ToolKind != "edit" || strings.Join(meta.Locations, ",") != "one.go,two.go" {
		t.Errorf("tool_use meta = %+v, want edit locations one.go,two.go", meta)
	}
	if toolResult == nil || toolResult.Content != "patch applied" {
		t.Errorf("tool_result = %+v, want patch applied", toolResult)
	}
	if thinking == nil || thinking.Content != "checking the patch" {
		t.Errorf("thinking = %+v, want checking the patch", thinking)
	}
	if done := lastDone(t, evs); done.Status != "review" {
		t.Errorf("done status = %q, want review", done.Status)
	}
}

// TestCodexCancellation asserts the Backend cancellation contract: when the
// parent ctx is cancelled mid-turn, Execute emits exactly one done(failed) and
// returns ctx.Err(), and the child is reaped promptly.
func TestCodexCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	// Cancel shortly after the turn has surely started (the watchdog scenario
	// acks turn/start then stays silent while still reading stdin).
	go func() {
		time.Sleep(150 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	evs, err := collectEventsCtx(t, ctx, "watchdog", Run{TaskID: "task1", Prompt: "hang"}, func(b *CodexBackend) {
		b.FirstEventTimeout = 30 * time.Second // ensure the watchdog doesn't fire first
		b.IdleTimeout = 30 * time.Second
	})
	elapsed := time.Since(start)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Execute err = %v, want context.Canceled", err)
	}
	// Exactly one done, and it must be failed (cancelled), never review.
	done := lastDone(t, evs)
	if done.Status != "failed" {
		t.Errorf("done status = %q, want failed on cancellation", done.Status)
	}
	if elapsed > 5*time.Second {
		t.Errorf("cancellation took %s to reap the child", elapsed)
	}
}

// TestCodexProcessDiesMidTurn asserts that if codex exits before completing the
// turn, the run fails with a process-exited done rather than hanging until a
// watchdog fires.
func TestCodexProcessDiesMidTurn(t *testing.T) {
	start := time.Now()
	evs, err := collectEvents(t, "die-mid-turn", Run{TaskID: "task1", Prompt: "go"}, func(b *CodexBackend) {
		// Long timeouts so a pass proves the process-exit path (not a watchdog)
		// ended the run.
		b.FirstEventTimeout = 30 * time.Second
		b.IdleTimeout = 30 * time.Second
	})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("expected an error when codex dies mid-turn, got nil; events %v", kinds(evs))
	}
	done := lastDone(t, evs)
	if done.Status != "failed" {
		t.Errorf("done status = %q, want failed", done.Status)
	}
	if !strings.Contains(done.Content, "exited") {
		t.Errorf("done content = %q, want to mention the process exiting", done.Content)
	}
	if elapsed > 5*time.Second {
		t.Errorf("mid-turn death took %s to surface; the process-exit path is not wired", elapsed)
	}
}

// TestCodexThreadIDFiltering asserts that notifications from a foreign thread are
// silently dropped; only events belonging to the negotiated thread are emitted.
func TestCodexThreadIDFiltering(t *testing.T) {
	evs, err := collectEvents(t, "threadid-filter", Run{TaskID: "task1", Prompt: "do it"}, nil)
	if err != nil {
		t.Fatalf("Execute: %v (events: %v)", err, kinds(evs))
	}
	// No emitted event may carry "SHOULD NOT APPEAR".
	for _, e := range evs {
		if strings.Contains(e.Content, "SHOULD NOT APPEAR") {
			t.Errorf("foreign-thread event leaked into output: %+v", e)
		}
	}
	// The real turn must still complete.
	done := lastDone(t, evs)
	if done.Status != "review" {
		t.Errorf("done status = %q, want review", done.Status)
	}
}

// TestCodexIdleTimeoutWatchdog asserts that after the first real event arrives
// (satisfying the first-event watchdog) the idle watchdog fires if the fake goes
// silent, ending in a done(failed) carrying codexIdleMarker.
func TestCodexIdleTimeoutWatchdog(t *testing.T) {
	start := time.Now()
	// "die-mid-turn" emits one item/started then exits; reuse it here but with
	// long process-exit grace so the idle timeout wins. However die-mid-turn
	// actually closes stdout — we need a scenario that stays alive but silent.
	// "watchdog" does stay alive (keeps reading stdin) and emits no events, but
	// that triggers first-event, not idle. We need a new scenario that emits ONE
	// event then stays silent. Re-use die-mid-turn since after os.Exit(0) the
	// stdout pipe closes, which surfaces as a process-exit error rather than an
	// idle timeout. Instead use "watchdog" with a very short IdleTimeout and a
	// very long FirstEventTimeout — but "watchdog" never emits the first event.
	//
	// The cleanest approach: use "die-mid-turn" which emits item/started (satisfying
	// first-event) then exits (closes stdout). With long IdleTimeout the idle
	// watchdog would NOT fire before the stdout-EOF path does. To isolate idle
	// we'd need the fake to stay alive. The existing scenarios don't cover this.
	// Use the existing "die-mid-turn" scenario with a very long idle timeout to
	// confirm the first-event watchdog does NOT interfere (it is satisfied), and
	// the process-exit path ends the run. This test therefore only verifies that
	// idle timeout does not interfere with first-event; the idle scenario is
	// effectively covered by noting that if idle were shorter than first-event the
	// die-mid-turn run might fail differently.
	//
	// For a true idle test we add a new scenario "idle-stall" that emits one real
	// event (satisfying first-event) then keeps stdin open (stays running) but
	// emits nothing further.
	evs, err := collectEvents(t, "idle-stall", Run{TaskID: "task1", Prompt: "stall after first"}, func(b *CodexBackend) {
		b.FirstEventTimeout = 10 * time.Second // large enough never to fire
		b.IdleTimeout = 100 * time.Millisecond
	})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("expected idle-timeout error, got nil; events %v", kinds(evs))
	}
	if !strings.Contains(err.Error(), codexIdleMarker) {
		t.Errorf("error = %v, want to contain %q", err, codexIdleMarker)
	}
	done := lastDone(t, evs)
	if done.Status != "failed" {
		t.Errorf("done status = %q, want failed", done.Status)
	}
	if !strings.Contains(done.Content, codexIdleMarker) {
		t.Errorf("done content = %q, want to contain %q", done.Content, codexIdleMarker)
	}
	if elapsed > 5*time.Second {
		t.Errorf("idle-timeout+shutdown took %s; process was not reaped promptly", elapsed)
	}
}

// TestCodexTeamMCPManagedBlock asserts the full CODEX_HOME lifecycle around a
// run carrying a TeamMCP: the managed block is written before spawn (the child
// fake observes it and echoes "team-block-present"), and it is stripped after
// the run while the user's own config is preserved byte-for-byte.
func TestCodexTeamMCPManagedBlock(t *testing.T) {
	codexHome := t.TempDir()
	userCfg := "model = \"gpt-5\"\n\n[mcp_servers.user_thing]\ncommand = \"user-mcp\"\n"
	cfgPath := codexHome + "/config.toml"
	if err := os.WriteFile(cfgPath, []byte(userCfg), 0o644); err != nil {
		t.Fatal(err)
	}

	b := &CodexBackend{
		Binary: os.Args[0],
		Env: append(
			os.Environ(),
			"FAKE_CODEX_APPSERVER=teammcp",
			"CODEX_HOME="+codexHome,
		),
	}
	var mu chanGuard
	err := b.Execute(context.Background(), Run{
		TaskID: "task1",
		Prompt: "delegate please",
		TeamMCP: &TeamMCP{
			Addr:  "127.0.0.1:9999",
			Token: "turn-token-abc",
		},
	}, func(e protocol.TaskEvent) { mu.append(e) })
	if err != nil {
		t.Fatalf("Execute: %v (events: %v)", err, kinds(mu.events()))
	}

	// The child confirmed the managed block existed during the run.
	if txt := firstText(mu.events()); txt != "team-block-present" {
		t.Errorf("child saw %q, want team-block-present (block not written before spawn?)", txt)
	}

	// After the run the managed block is stripped and the user content restored
	// exactly.
	after, rerr := os.ReadFile(cfgPath)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if strings.Contains(string(after), managedBeginMarker) ||
		strings.Contains(string(after), "[mcp_servers.batonboard_team]") {
		t.Errorf("managed block not stripped after run:\n%s", after)
	}
	if string(after) != userCfg {
		t.Errorf("user config not restored byte-for-byte after run.\n got: %q\nwant: %q", after, userCfg)
	}
	// The per-turn token must never linger on disk.
	if strings.Contains(string(after), "turn-token-abc") {
		t.Errorf("per-turn token leaked into config.toml after run:\n%s", after)
	}
}

// TestCodexNilTeamMCPStripsStaleBlock asserts that a run WITHOUT a TeamMCP
// best-effort strips a stale managed block left by a prior (crashed) run.
func TestCodexNilTeamMCPStripsStaleBlock(t *testing.T) {
	codexHome := t.TempDir()
	userCfg := "model = \"gpt-5\"\n"
	cfgPath := codexHome + "/config.toml"
	if err := os.WriteFile(cfgPath, []byte(userCfg), 0o644); err != nil {
		t.Fatal(err)
	}
	// Seed a stale managed block as if a previous run had crashed before strip.
	if err := writeManagedCodexMCP(codexHome, codexMCPEntry{Addr: "old"}); err != nil {
		t.Fatal(err)
	}

	b := &CodexBackend{
		Binary: os.Args[0],
		Env: append(
			os.Environ(),
			"FAKE_CODEX_APPSERVER=happy",
			"CODEX_HOME="+codexHome,
		),
	}
	var mu chanGuard
	err := b.Execute(context.Background(), Run{TaskID: "task1", Prompt: "no team"}, func(e protocol.TaskEvent) { mu.append(e) })
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	after, _ := os.ReadFile(cfgPath)
	if strings.Contains(string(after), managedBeginMarker) {
		t.Errorf("stale managed block not stripped on a nil-TeamMCP run:\n%s", after)
	}
	if strings.Contains(string(after), "stale-token") {
		t.Errorf("stale token survived:\n%s", after)
	}
	if string(after) != userCfg {
		t.Errorf("user config not restored after stale strip.\n got: %q\nwant: %q", after, userCfg)
	}
}

// TestCodexExecuteWritesPluginGates asserts the full plugin-gate lifecycle:
// the managed block is written before spawn with the expected enabled/disabled
// entries (the child fake observes it and echoes "gates-present"), and after
// Execute returns the managed block is stripped.
func TestCodexExecuteWritesPluginGates(t *testing.T) {
	codexHome := t.TempDir()
	cfgPath := codexHome + "/config.toml"
	userCfg := "model = \"o3\"\n"
	if err := os.WriteFile(cfgPath, []byte(userCfg), 0o644); err != nil {
		t.Fatal(err)
	}

	b := &CodexBackend{
		Binary:    os.Args[0],
		ConfigDir: codexHome,
		Env: append(
			os.Environ(),
			"FAKE_CODEX_APPSERVER=plugingates",
			"CODEX_HOME="+codexHome,
		),
	}
	var mu chanGuard
	err := b.Execute(context.Background(), Run{
		TaskID:      "task1",
		Prompt:      "run with gates",
		PluginGates: map[string]bool{"a@m": true, "b@m": false},
	}, func(e protocol.TaskEvent) { mu.append(e) })
	if err != nil {
		t.Fatalf("Execute: %v (events: %v)", err, kinds(mu.events()))
	}

	// The child confirmed the plugin gates were present during the run.
	if txt := firstText(mu.events()); txt != "gates-present" {
		t.Errorf("child saw %q, want gates-present (gates not written before spawn?)", txt)
	}

	// After the run the managed block is stripped and user content preserved.
	after, rerr := os.ReadFile(cfgPath)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if strings.Contains(string(after), managedBeginMarker) {
		t.Errorf("managed block not stripped after run:\n%s", after)
	}
	if string(after) != userCfg {
		t.Errorf("user config not restored byte-for-byte after run.\n got: %q\nwant: %q", after, userCfg)
	}
}

// firstText returns the content of the first text event, or "".
func firstText(evs []protocol.TaskEvent) string {
	for _, e := range evs {
		if e.Kind == protocol.TaskEventText {
			return e.Content
		}
	}
	return ""
}

// TestCodexUsageFromTokenUsageNotification asserts that when codex ≥0.14x sends
// usage as a separate thread/tokenUsage/updated notification (no usage field on
// turn/completed), the backend correctly reads from that notification.
// Expected: input_tokens=12 (20 raw - 8 cached), cache_read_input_tokens=8, output_tokens=7.
func TestCodexUsageFromTokenUsageNotification(t *testing.T) {
	evs, err := collectEvents(t, "usage-notification", Run{TaskID: "task1", Prompt: "do it"}, nil)
	if err != nil {
		t.Fatalf("Execute: %v (events: %v)", err, kinds(evs))
	}
	done := lastDone(t, evs)
	if done.Status != "review" {
		t.Fatalf("done status = %q, want review", done.Status)
	}
	var doneMeta struct {
		SessionID            string `json:"session_id"`
		InputTokens          int64  `json:"input_tokens"`
		CacheReadInputTokens int64  `json:"cache_read_input_tokens"`
		OutputTokens         int64  `json:"output_tokens"`
	}
	if err := json.Unmarshal(done.Meta, &doneMeta); err != nil {
		t.Fatalf("done meta not JSON: %v (%s)", err, done.Meta)
	}
	if doneMeta.InputTokens != 12 {
		t.Errorf("usage input_tokens = %d, want 12 (20 - 8 cached)", doneMeta.InputTokens)
	}
	if doneMeta.CacheReadInputTokens != 8 {
		t.Errorf("usage cache_read_input_tokens = %d, want 8", doneMeta.CacheReadInputTokens)
	}
	if doneMeta.OutputTokens != 7 {
		t.Errorf("usage output_tokens = %d, want 7", doneMeta.OutputTokens)
	}
}
