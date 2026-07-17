package agentkind

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

type parsedSandbox struct {
	Enabled                  bool
	FailIfUnavailable        bool
	AllowUnsandboxedCommands bool
	AllowWrite               []string
}

func parseSandbox(t *testing.T, raw string) parsedSandbox {
	t.Helper()
	var got struct {
		Sandbox struct {
			Enabled                  bool `json:"enabled"`
			FailIfUnavailable        bool `json:"failIfUnavailable"`
			AllowUnsandboxedCommands bool `json:"allowUnsandboxedCommands"`
			Filesystem               struct {
				AllowWrite []string `json:"allowWrite"`
			} `json:"filesystem"`
		} `json:"sandbox"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("overlay is not valid JSON: %v\n%s", err, raw)
	}
	return parsedSandbox{
		Enabled:                  got.Sandbox.Enabled,
		FailIfUnavailable:        got.Sandbox.FailIfUnavailable,
		AllowUnsandboxedCommands: got.Sandbox.AllowUnsandboxedCommands,
		AllowWrite:               got.Sandbox.Filesystem.AllowWrite,
	}
}

func TestBuildSandboxSettings(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "/tmp/cfg")
	work := t.TempDir()

	raw, err := buildSandboxSettings(work, "")
	if err != nil {
		t.Fatalf("buildSandboxSettings: %v", err)
	}
	got := parseSandbox(t, raw)

	if !got.Enabled {
		t.Error("sandbox.enabled should be true")
	}
	if got.AllowUnsandboxedCommands {
		t.Error("allowUnsandboxedCommands should be false (no escape hatch)")
	}
	if got.FailIfUnavailable {
		t.Error("failIfUnavailable should be false (graceful on unsupported platforms)")
	}

	absWork, _ := filepath.Abs(work)
	want := map[string]bool{absWork: false, "/tmp/cfg": false}
	for _, p := range got.AllowWrite {
		if _, ok := want[p]; ok {
			want[p] = true
		}
	}
	for p, seen := range want {
		if !seen {
			t.Errorf("allowWrite missing %q; got %v", p, got.AllowWrite)
		}
	}
	if len(got.AllowWrite) != 2 {
		t.Errorf("expected [workingDir, configDir] in allowWrite, got %v", got.AllowWrite)
	}
}

func TestBuildSandboxSettings_WithConfigDir(t *testing.T) {
	pocket := t.TempDir()
	work := t.TempDir()

	raw, err := buildSandboxSettings(work, pocket)
	if err != nil {
		t.Fatalf("buildSandboxSettings: %v", err)
	}
	got := parseSandbox(t, raw)

	absWork, _ := filepath.Abs(work)

	// pocket and work dir must both appear
	want := map[string]bool{absWork: false, pocket: false}
	for _, p := range got.AllowWrite {
		if _, ok := want[p]; ok {
			want[p] = true
		}
	}
	for p, seen := range want {
		if !seen {
			t.Errorf("allowWrite missing %q; got %v", p, got.AllowWrite)
		}
	}
	if len(got.AllowWrite) != 2 {
		t.Errorf("expected exactly [workingDir, pocket] in allowWrite, got %v", got.AllowWrite)
	}

	// real ~/.claude must NOT appear
	home, _ := os.UserHomeDir()
	realClaude := filepath.Join(home, ".claude")
	for _, p := range got.AllowWrite {
		if p == realClaude {
			t.Errorf("real ~/.claude must not appear in allowWrite when pocket is set; got %v", got.AllowWrite)
		}
	}
}

func TestEnvDisabled(t *testing.T) {
	for _, v := range []string{"0", "false", "off", "no", "FALSE", " off "} {
		if !envDisabled(v) {
			t.Errorf("envDisabled(%q) = false, want true", v)
		}
	}
	for _, v := range []string{"", "1", "true", "on", "yes"} {
		if envDisabled(v) {
			t.Errorf("envDisabled(%q) = true, want false", v)
		}
	}
}

func TestReadOnlyArgs(t *testing.T) {
	cb := &ClaudeBackend{
		Binary:                     "claude",
		DangerouslySkipPermissions: true,
	}
	emptyStr := ""
	run := Run{
		Prompt:         "hi",
		ReadOnly:       true,
		SettingSources: &emptyStr,
	}
	args, _ := cb.buildArgs(run)

	if !slices.Contains(args, "--permission-mode") {
		t.Error("ReadOnly run missing --permission-mode flag")
	}
	idx := slices.Index(args, "--permission-mode")
	if idx < 0 || idx+1 >= len(args) || args[idx+1] != "plan" {
		t.Errorf("--permission-mode value should be 'plan', got args: %v", args)
	}
	if slices.Contains(args, "--dangerously-skip-permissions") {
		t.Error("ReadOnly run must NOT contain --dangerously-skip-permissions")
	}
}

func TestNonReadOnlyArgsUnchanged(t *testing.T) {
	cb := &ClaudeBackend{
		Binary:                     "claude",
		DangerouslySkipPermissions: true,
	}
	emptyStr := ""
	run := Run{
		Prompt:         "hi",
		ReadOnly:       false,
		SettingSources: &emptyStr,
	}
	args, _ := cb.buildArgs(run)

	if slices.Contains(args, "--permission-mode") {
		t.Error("non-ReadOnly run must NOT contain --permission-mode")
	}
	if !slices.Contains(args, "--dangerously-skip-permissions") {
		t.Error("non-ReadOnly run should still have --dangerously-skip-permissions")
	}
}

func TestTeamMCPArgs(t *testing.T) {
	cb := &ClaudeBackend{
		Binary:                     "claude",
		DangerouslySkipPermissions: true,
	}
	emptyStr := ""
	run := Run{
		Prompt:         "hi",
		SettingSources: &emptyStr,
		TeamMCP: &TeamMCP{
			Addr:  "addr",
			Token: "tok",
		},
	}
	args, _ := cb.buildArgs(run)

	if !slices.Contains(args, "--mcp-config") {
		t.Fatal("TeamMCP set but --mcp-config missing from args")
	}
	idx := slices.Index(args, "--mcp-config")
	gotJSON := args[idx+1]

	wantJSON := claudeTeamMCPConfig("addr", "tok")
	if gotJSON != wantJSON {
		t.Errorf("--mcp-config value mismatch\ngot:  %s\nwant: %s", gotJSON, wantJSON)
	}
	// Also assert the exact JSON shape (alphabetical map key order via encoding/json).
	const expectedJSON = `{"mcpServers":{"team":{"headers":{"Authorization":"Bearer tok"},"type":"http","url":"http://addr/mcp"}}}`
	if gotJSON != expectedJSON {
		t.Errorf("--mcp-config exact JSON mismatch\ngot:  %s\nwant: %s", gotJSON, expectedJSON)
	}

	// Team runs must hide the built-in agent-team SendMessage tool: teammates
	// are separate processes, so only the team MCP's delegate tool can reach
	// them.
	dIdx := slices.Index(args, "--disallowedTools")
	if dIdx == -1 || dIdx+1 >= len(args) || args[dIdx+1] != "SendMessage" {
		t.Errorf("TeamMCP set but --disallowedTools SendMessage missing from args: %v", args)
	}
}

func TestNoTeamMCPArgs(t *testing.T) {
	cb := &ClaudeBackend{
		Binary:                     "claude",
		DangerouslySkipPermissions: true,
	}
	emptyStr := ""
	run := Run{
		Prompt:         "hi",
		SettingSources: &emptyStr,
		TeamMCP:        nil,
	}
	args, _ := cb.buildArgs(run)

	if slices.Contains(args, "--mcp-config") {
		t.Error("TeamMCP nil but --mcp-config appeared in args")
	}
	if slices.Contains(args, "--disallowedTools") {
		t.Error("TeamMCP nil but --disallowedTools appeared in args")
	}
}

func TestRedactArgs(t *testing.T) {
	const token = "super-secret-turn-token"
	mcpConfig := `{"mcpServers":{"team":{"type":"http","url":"http://127.0.0.1:1234/mcp","headers":{"Authorization":"Bearer ` + token + `"}}}}`

	withMCP := []string{"claude", "-p", "--mcp-config", mcpConfig, "--verbose"}
	joined := strings.Join(redactArgs(withMCP), " ")
	if strings.Contains(joined, token) {
		t.Errorf("redactArgs leaked the turn token: %q", joined)
	}
	if !strings.Contains(joined, "--mcp-config") {
		t.Errorf("redactArgs dropped the --mcp-config flag: %q", joined)
	}
	if !strings.Contains(joined, "[redacted]") {
		t.Errorf("redactArgs did not mask the mcp-config value: %q", joined)
	}

	withoutMCP := []string{"claude", "-p", "--verbose", "--dangerously-skip-permissions"}
	got := redactArgs(withoutMCP)
	if strings.Join(got, " ") != strings.Join(withoutMCP, " ") {
		t.Errorf("redactArgs modified args without --mcp-config: got %v, want %v", got, withoutMCP)
	}
}

// TestDispatchToolUseMeta verifies that dispatch() enriches file-editing tools
// (Write/Edit/MultiEdit/NotebookEdit) with tool_kind and locations keys, while
// leaving non-file tools (e.g. Bash) byte-identical to the raw input.
func TestDispatchToolUseMeta(t *testing.T) {
	taskID := "task-test-1"

	makeAssistantEvent := func(toolName string, inputJSON string) rawEvent {
		return rawEvent{
			Type: "assistant",
			Message: &rawMessage{
				Content: []rawBlock{
					{
						Type:  "tool_use",
						Name:  toolName,
						Input: json.RawMessage(inputJSON),
					},
				},
			},
		}
	}

	t.Run("Write merges tool_kind and locations", func(t *testing.T) {
		const inputJSON = `{"file_path":"/workspace/src/main.go","content":"package main"}`
		var got protocol.TaskEvent
		dispatch(taskID, makeAssistantEvent("Write", inputJSON), func(ev protocol.TaskEvent) {
			got = ev
		})

		var m map[string]any
		if err := json.Unmarshal(got.Meta, &m); err != nil {
			t.Fatalf("Meta is not valid JSON: %v — got: %s", err, got.Meta)
		}

		// Original input must be preserved under "input".
		inp, _ := m["input"].(map[string]any)
		if inp == nil {
			t.Fatalf("Meta missing 'input' key; got %v", m)
		}
		if inp["file_path"] != "/workspace/src/main.go" {
			t.Errorf("input.file_path wrong: %v", inp["file_path"])
		}
		if inp["content"] != "package main" {
			t.Errorf("input.content wrong: %v", inp["content"])
		}

		// New keys must be present.
		if m["tool_kind"] != "edit" {
			t.Errorf("tool_kind wrong: %v", m["tool_kind"])
		}
		locs, _ := m["locations"].([]any)
		if len(locs) == 0 {
			t.Fatalf("locations missing or empty: %v", m["locations"])
		}
		if locs[0] != "/workspace/src/main.go" {
			t.Errorf("locations[0] wrong: %v", locs[0])
		}
	})

	t.Run("Edit merges tool_kind and locations", func(t *testing.T) {
		const inputJSON = `{"file_path":"/workspace/pkg/foo.go","old_string":"x","new_string":"y"}`
		var got protocol.TaskEvent
		dispatch(taskID, makeAssistantEvent("Edit", inputJSON), func(ev protocol.TaskEvent) {
			got = ev
		})

		var m map[string]any
		if err := json.Unmarshal(got.Meta, &m); err != nil {
			t.Fatalf("Meta is not valid JSON: %v", err)
		}
		if m["tool_kind"] != "edit" {
			t.Errorf("Edit: tool_kind wrong: %v", m["tool_kind"])
		}
		locs, _ := m["locations"].([]any)
		if len(locs) == 0 || locs[0] != "/workspace/pkg/foo.go" {
			t.Errorf("Edit: locations wrong: %v", m["locations"])
		}
	})

	t.Run("NotebookEdit uses notebook_path", func(t *testing.T) {
		const inputJSON = `{"notebook_path":"/ws/notebook.ipynb","cell_id":"c1","new_source":"x"}`
		var got protocol.TaskEvent
		dispatch(taskID, makeAssistantEvent("NotebookEdit", inputJSON), func(ev protocol.TaskEvent) {
			got = ev
		})

		var m map[string]any
		if err := json.Unmarshal(got.Meta, &m); err != nil {
			t.Fatalf("Meta is not valid JSON: %v", err)
		}
		if m["tool_kind"] != "edit" {
			t.Errorf("NotebookEdit: tool_kind wrong: %v", m["tool_kind"])
		}
		locs, _ := m["locations"].([]any)
		if len(locs) == 0 || locs[0] != "/ws/notebook.ipynb" {
			t.Errorf("NotebookEdit: locations wrong: %v", m["locations"])
		}
	})

	t.Run("Bash meta is byte-identical to input", func(t *testing.T) {
		const inputJSON = `{"command":"go test ./..."}`
		wantMeta, _ := json.Marshal(map[string]any{"input": json.RawMessage(inputJSON)})

		var got protocol.TaskEvent
		dispatch(taskID, makeAssistantEvent("Bash", inputJSON), func(ev protocol.TaskEvent) {
			got = ev
		})

		if string(got.Meta) != string(wantMeta) {
			t.Errorf("Bash: Meta not byte-identical\ngot:  %s\nwant: %s", got.Meta, wantMeta)
		}
	})

	t.Run("Read meta is byte-identical to input", func(t *testing.T) {
		const inputJSON = `{"file_path":"/ws/go.mod"}`
		wantMeta, _ := json.Marshal(map[string]any{"input": json.RawMessage(inputJSON)})

		var got protocol.TaskEvent
		dispatch(taskID, makeAssistantEvent("Read", inputJSON), func(ev protocol.TaskEvent) {
			got = ev
		})

		if string(got.Meta) != string(wantMeta) {
			t.Errorf("Read: Meta not byte-identical\ngot:  %s\nwant: %s", got.Meta, wantMeta)
		}
	})
}

// TestExecuteCancelKillsProcessGroup is the regression test for "Stop doesn't
// stop" at the process level: cancelling the run context must kill claude's
// whole process group, not just the direct child. The fake claude backgrounds
// a child (standing in for an in-flight Bash tool command — a build, a dev
// server) and records its PID; with the old single-process kill that child
// survived the cancel and kept running after Stop.
func TestExecuteCancelKillsProcessGroup(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "claude")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 60 &\necho $! > child.pid\nwait\n"), 0o755); err != nil {
		t.Fatalf("write fake claude: %v", err)
	}

	b := &ClaudeBackend{Binary: script}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan struct{})
	go func() {
		_ = b.Execute(ctx, Run{TaskID: "t1", WorkingDir: dir, Prompt: "hi"}, func(protocol.TaskEvent) {})
		close(done)
	}()

	// Wait until the fake claude has spawned its child and reported the PID.
	pidFile := filepath.Join(dir, "child.pid")
	var childPID int
	waitFor(t, 5*time.Second, func() bool {
		raw, err := os.ReadFile(pidFile)
		if err != nil {
			return false
		}
		_, serr := fmt.Sscanf(string(raw), "%d", &childPID)
		return serr == nil && childPID > 0
	}, "fake claude never reported its child PID")

	cancel()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Execute did not return after cancel")
	}

	// The grandchild must die with the group. signal 0 probes liveness; ESRCH
	// means it's gone (a zombie counts as dead for our purposes — it holds no
	// resources and runs no code, but sh reaps its own children anyway).
	waitFor(t, 5*time.Second, func() bool {
		return processGoneOrZombie(childPID)
	}, "child process survived the cancel — process group was not killed")
}

// processGoneOrZombie treats a Linux zombie as stopped. A killed grandchild
// is reparented when its shell is killed at the same instant; minimal CI
// containers sometimes have a PID 1 that does not reap it promptly. kill(0)
// still succeeds for that zombie even though it can no longer execute.
func processGoneOrZombie(pid int) bool {
	if err := syscall.Kill(pid, 0); err != nil {
		return true
	}
	if runtime.GOOS != "linux" {
		return false
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return os.IsNotExist(err)
	}
	// comm may contain spaces or parentheses, so use the final ") " delimiter.
	end := strings.LastIndex(string(raw), ") ")
	return end >= 0 && len(raw) > end+2 && raw[end+2] == 'Z'
}

// waitFor polls cond until it's true or the timeout elapses.
func waitFor(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal(msg)
}

// TestExecuteCancelEmitsNoErrorFrame pins the UX contract for a user-initiated
// cancel: the SIGKILLed claude exits with "signal: killed", but that must NOT
// surface as a red error message — the run ends with a single terminal done
// carrying "cancelled" (mirroring the codex backend's cancellation path).
func TestExecuteCancelEmitsNoErrorFrame(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "claude")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch started\nsleep 60\n"), 0o755); err != nil {
		t.Fatalf("write fake claude: %v", err)
	}

	b := &ClaudeBackend{Binary: script}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	var events []protocol.TaskEvent
	done := make(chan struct{})
	go func() {
		_ = b.Execute(ctx, Run{TaskID: "t1", WorkingDir: dir, Prompt: "hi"}, func(ev protocol.TaskEvent) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		})
		close(done)
	}()

	waitFor(t, 5*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(dir, "started"))
		return err == nil
	}, "fake claude never started")

	cancel()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Execute did not return after cancel")
	}

	mu.Lock()
	defer mu.Unlock()
	var dones []protocol.TaskEvent
	for _, ev := range events {
		if ev.Kind == protocol.TaskEventError {
			t.Fatalf("cancel must not emit an error frame, got %q", ev.Content)
		}
		if ev.Kind == protocol.TaskEventDone {
			dones = append(dones, ev)
		}
	}
	if len(dones) != 1 {
		t.Fatalf("want exactly one done frame, got %d", len(dones))
	}
	if dones[0].Status != "failed" || dones[0].Content != "cancelled" {
		t.Fatalf("want done(failed, cancelled), got (%s, %q)", dones[0].Status, dones[0].Content)
	}
}

// TestRunMaxTurnsOverridesBackend verifies the run-level turn cap wins over
// the backend-level (env-configured) default, and that neither being set
// omits the flag entirely.
func TestRunMaxTurnsOverridesBackend(t *testing.T) {
	cb := &ClaudeBackend{Binary: "claude", MaxTurns: "7"}

	args, _ := cb.buildArgs(Run{Prompt: "hi", MaxTurns: "1"})
	idx := slices.Index(args, "--max-turns")
	if idx == -1 || args[idx+1] != "1" {
		t.Errorf("run-level MaxTurns should win: %v", args)
	}

	args, _ = cb.buildArgs(Run{Prompt: "hi"})
	idx = slices.Index(args, "--max-turns")
	if idx == -1 || args[idx+1] != "7" {
		t.Errorf("backend MaxTurns should apply when run leaves it empty: %v", args)
	}

	cb.MaxTurns = ""
	args, _ = cb.buildArgs(Run{Prompt: "hi"})
	if slices.Contains(args, "--max-turns") {
		t.Errorf("no MaxTurns anywhere but --max-turns emitted: %v", args)
	}
}

// TestDisallowedToolsMergeWithTeamMCP verifies run-level disallowed tools and
// the TeamMCP SendMessage hide share ONE --disallowedTools occurrence — the
// flag is variadic, so a second occurrence would override the first.
func TestDisallowedToolsMergeWithTeamMCP(t *testing.T) {
	cb := &ClaudeBackend{Binary: "claude", DangerouslySkipPermissions: true}
	run := Run{
		Prompt:          "hi",
		DisallowedTools: []string{"Bash", "WebSearch"},
		TeamMCP:         &TeamMCP{Addr: "addr", Token: "tok"},
	}
	args, _ := cb.buildArgs(run)

	first := slices.Index(args, "--disallowedTools")
	if first == -1 {
		t.Fatalf("--disallowedTools missing: %v", args)
	}
	if last := slices.Index(args[first+1:], "--disallowedTools"); last != -1 {
		t.Errorf("--disallowedTools must appear exactly once: %v", args)
	}
	want := []string{"Bash", "WebSearch", "SendMessage"}
	if first+len(want) >= len(args) || !slices.Equal(args[first+1:first+1+len(want)], want) {
		t.Errorf("disallowed tool values = %v, want %v", args[first+1:], want)
	}
}
