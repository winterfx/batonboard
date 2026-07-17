package daemonrt

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/winterfx/batonboard/backend-go/internal/capabilities"
	"github.com/winterfx/batonboard/backend-go/pkg/agentkind"
	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

func TestRunAgentPlanWithMockBackend(t *testing.T) {
	reg := agentkind.NewRegistry(&agentkind.MockBackend{})
	req := protocol.ReqAgentPlan{
		Harness: "mock",
		Prompt:  "hi",
	}
	resp := runAgentPlan(context.Background(), reg, nil, req)
	if resp.Error != "" {
		t.Fatalf("unexpected error: %s", resp.Error)
	}
	if !strings.Contains(resp.Output, "mock reply") {
		t.Errorf("expected output to contain 'mock reply', got: %q", resp.Output)
	}
}

func TestRunAgentPlanUnknownHarness(t *testing.T) {
	reg := agentkind.NewRegistry(&agentkind.MockBackend{})
	req := protocol.ReqAgentPlan{
		Harness: "unknown-harness-xyz",
		Prompt:  "hi",
	}
	resp := runAgentPlan(context.Background(), reg, nil, req)
	if resp.Error == "" {
		t.Fatal("expected an error for unknown harness, got none")
	}
	if !strings.Contains(resp.Error, "unknown") {
		t.Errorf("error should mention 'unknown', got: %q", resp.Error)
	}
}

// capturingBackend is a local test backend that records the last Run passed to
// Execute so tests can inspect fields like PluginGates.
type capturingBackend struct {
	kind    string
	LastRun agentkind.Run
}

func (c *capturingBackend) Kind() string { return c.kind }

func (c *capturingBackend) Execute(_ context.Context, run agentkind.Run, emit agentkind.EmitFunc) error {
	c.LastRun = run
	emit(protocol.TaskEvent{Kind: protocol.TaskEventText, Content: "captured reply"})
	emit(protocol.TaskEvent{Kind: protocol.TaskEventDone, Status: "review"})
	return nil
}

// TestPlannerPluginGatesFromInstalled unit-tests the pure helper.
func TestPlannerPluginGatesFromInstalled(t *testing.T) {
	t.Run("nil slice returns nil", func(t *testing.T) {
		if got := plannerPluginGatesFromInstalled(nil); got != nil {
			t.Errorf("expected nil, got %v", got)
		}
	})
	t.Run("empty slice returns nil", func(t *testing.T) {
		if got := plannerPluginGatesFromInstalled([]string{}); got != nil {
			t.Errorf("expected nil, got %v", got)
		}
	})
	t.Run("non-empty returns all-false map", func(t *testing.T) {
		got := plannerPluginGatesFromInstalled([]string{"plugin-a", "plugin-b"})
		if got == nil {
			t.Fatal("expected non-nil map")
		}
		if len(got) != 2 {
			t.Fatalf("expected 2 entries, got %d", len(got))
		}
		for _, key := range []string{"plugin-a", "plugin-b"} {
			v, ok := got[key]
			if !ok {
				t.Errorf("key %q missing from gates map", key)
			}
			if v {
				t.Errorf("key %q should be false, got true", key)
			}
		}
	})
}

// TestPlannerPluginGates tests the nil/kind guards without needing real caps.
func TestPlannerPluginGates(t *testing.T) {
	t.Run("nil caps returns nil", func(t *testing.T) {
		if got := plannerPluginGates(nil, protocol.HarnessCodex); got != nil {
			t.Errorf("expected nil for nil caps, got %v", got)
		}
	})
	t.Run("non-codex kind returns nil", func(t *testing.T) {
		caps := capabilities.NewService("", "")
		if got := plannerPluginGates(caps, "claude"); got != nil {
			t.Errorf("expected nil for claude kind, got %v", got)
		}
	})
	t.Run("codex kind with empty codex home returns nil", func(t *testing.T) {
		// NewService with empty codexConfigDir → InstalledCodexPlugins returns []
		caps := capabilities.NewService("", "")
		if got := plannerPluginGates(caps, protocol.HarnessCodex); got != nil {
			t.Errorf("expected nil for empty installed set, got %v", got)
		}
	})
}

// TestRunAgentPlanCodexGetsAllFalseGates verifies that a codex plan run
// passes an all-false PluginGates map when there are installed plugins.
func TestRunAgentPlanCodexGetsAllFalseGates(t *testing.T) {
	// Create a temp codex config dir with a fake config.toml containing a plugin.
	dir := t.TempDir()
	configTOML := "[plugins.\"my-plugin\"]\nenabled = true\n"
	if err := os.WriteFile(dir+"/config.toml", []byte(configTOML), 0o644); err != nil {
		t.Fatalf("write config.toml: %v", err)
	}

	caps := capabilities.NewService("", "").WithCodexConfigDir(dir)

	cb := &capturingBackend{kind: protocol.HarnessCodex}
	reg := agentkind.NewRegistry(cb)

	req := protocol.ReqAgentPlan{
		Harness: protocol.HarnessCodex,
		Prompt:  "plan something",
	}
	resp := runAgentPlan(context.Background(), reg, caps, req)
	if resp.Error != "" {
		t.Fatalf("unexpected error: %s", resp.Error)
	}

	gates := cb.LastRun.PluginGates
	if gates == nil {
		t.Fatal("expected non-nil PluginGates for codex planner run with installed plugins")
	}
	v, ok := gates["my-plugin"]
	if !ok {
		t.Errorf("expected 'my-plugin' in PluginGates, keys: %v", gates)
	}
	if v {
		t.Errorf("expected 'my-plugin' gate to be false, got true")
	}
}

// TestRunAgentPlanClaudeGetsNilGates verifies that a claude plan run always
// gets nil PluginGates (unchanged behavior).
func TestRunAgentPlanClaudeGetsNilGates(t *testing.T) {
	cb := &capturingBackend{kind: protocol.HarnessClaude}
	reg := agentkind.NewRegistry(cb)

	caps := capabilities.NewService("", "")

	req := protocol.ReqAgentPlan{
		Harness: protocol.HarnessClaude,
		Prompt:  "plan something",
	}
	resp := runAgentPlan(context.Background(), reg, caps, req)
	if resp.Error != "" {
		t.Fatalf("unexpected error: %s", resp.Error)
	}
	if cb.LastRun.PluginGates != nil {
		t.Errorf("expected nil PluginGates for claude planner run, got %v", cb.LastRun.PluginGates)
	}
}

// TestRunAgentPlanContainment verifies the planner run carries its containment
// settings: read-only, a single-turn cap, and the agentic tools disallowed —
// so a planner that mistakes the embedded user request for work to do can't
// spawn subagents or spend extra turns investigating.
func TestRunAgentPlanContainment(t *testing.T) {
	cb := &capturingBackend{kind: protocol.HarnessClaude}
	reg := agentkind.NewRegistry(cb)

	req := protocol.ReqAgentPlan{
		Harness: protocol.HarnessClaude,
		Prompt:  "plan something",
	}
	resp := runAgentPlan(context.Background(), reg, nil, req)
	if resp.Error != "" {
		t.Fatalf("unexpected error: %s", resp.Error)
	}
	if !cb.LastRun.ReadOnly {
		t.Error("planner run must be ReadOnly")
	}
	if cb.LastRun.MaxTurns != "1" {
		t.Errorf("planner MaxTurns = %q, want \"1\"", cb.LastRun.MaxTurns)
	}
	for _, tool := range []string{"Agent", "Task", "Bash", "WebSearch"} {
		if !slices.Contains(cb.LastRun.DisallowedTools, tool) {
			t.Errorf("planner DisallowedTools missing %q: %v", tool, cb.LastRun.DisallowedTools)
		}
	}
}
