package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/winterfx/batonboard/backend-go/internal/daemonws"
	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// TestIsSessionNotFound covers the narrow gate that decides whether an archive
// failure is a genuine "session not found" locate-miss (tolerable for a
// non-claude task) versus a transport failure that must stay fatal for every
// harness (I2).
func TestIsSessionNotFound(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"session_not_found", errors.New("session_not_found"), true},
		// Daemon-side codes other than session_not_found are NOT tolerated.
		{"file_too_large", errors.New("file_too_large"), false},
		{"read_failed", errors.New("read_failed"), false},
		{"archive_dir_not_configured", errors.New("archive_dir_not_configured"), false},
		// Transport sentinels stay fatal even though a naive string compare
		// would never match — assert the sentinels explicitly.
		{"runtime_offline", daemonws.ErrRuntimeOffline, false},
		{"rpc_timeout", daemonws.ErrRPCTimeout, false},
		// A wrapped session_not_found is not the plain daemon code and stays fatal.
		{"wrapped_not_found", fmt.Errorf("rpc: %w", errors.New("session_not_found")), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isSessionNotFound(tc.err); got != tc.want {
				t.Fatalf("isSessionNotFound(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// TestTaskAgentHarness verifies the harness lookup used to decide archive
// tolerance: a codex agent reports codex; a claude agent, a deleted/missing
// agent, and an empty assigned_agent_id all resolve to claude so tolerance
// stays strict (claude behaviour) unless the agent is explicitly non-claude.
func TestTaskAgentHarness(t *testing.T) {
	s, _ := setupHarnessServer(t)
	ctx := context.Background()

	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.db.Exec(q, args...); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}
	mustExec(`INSERT INTO agents (id, user_id, name, visibility, harness) VALUES ('ag-codex','u1','c','private','codex')`)
	mustExec(`INSERT INTO agents (id, user_id, name, visibility, harness) VALUES ('ag-claude','u1','k','private','claude')`)

	tests := []struct {
		name    string
		agentID string
		want    string
	}{
		{"codex agent", "ag-codex", protocol.HarnessCodex},
		{"claude agent", "ag-claude", protocol.HarnessClaude},
		{"empty agent id → claude", "", protocol.HarnessClaude},
		{"missing agent → claude", "does-not-exist", protocol.HarnessClaude},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := s.taskAgentHarness(ctx, loadedTask{AssignedAgentID: tc.agentID})
			if got != tc.want {
				t.Fatalf("taskAgentHarness(%q) = %q, want %q", tc.agentID, got, tc.want)
			}
		})
	}
}

// TestCacheMessagesReport covers the messages-snapshot fallback written at
// archive time for tasks with no rich session transcript (codex threads,
// claude runs that died pre-session): rows dump to normalized JSONL, meta
// embeds as an object, and the no-ArchiveDir / no-messages cases are no-ops.
func TestCacheMessagesReport(t *testing.T) {
	s, _ := setupHarnessServer(t)
	ctx := context.Background()

	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.db.Exec(q, args...); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}
	mustExec(`INSERT INTO tasks (id, user_id, title, status) VALUES ('tsk1','u1','snap me','done')`)
	mustExec(`INSERT INTO messages (id, task_id, role, kind, content, created_at)
	          VALUES ('m1','tsk1','user','text','do the thing','2026-07-14T00:00:01Z')`)
	mustExec(`INSERT INTO messages (id, task_id, role, kind, name, meta, created_at)
	          VALUES ('m2','tsk1','agent','tool_use','command','{"command":"ls -la"}','2026-07-14T00:00:02Z')`)
	mustExec(`INSERT INTO messages (id, task_id, role, kind, content, meta, created_at)
	          VALUES ('m3','tsk1','agent','text','done','not-json','2026-07-14T00:00:03Z')`)

	// No ArchiveDir configured → silent no-op, matches pre-fallback behaviour.
	if err := s.cacheMessagesReport(ctx, "tsk1"); err != nil {
		t.Fatalf("no archive dir should be a no-op, got %v", err)
	}

	s.cfg.ArchiveDir = t.TempDir()
	if err := s.cacheMessagesReport(ctx, "tsk1"); err != nil {
		t.Fatalf("cacheMessagesReport: %v", err)
	}
	data, err := os.ReadFile(s.archiveJSONLPath("tsk1"))
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 3 {
		t.Fatalf("want 3 lines, got %d: %q", len(lines), string(data))
	}
	var first struct {
		Role, Kind, Content, CreatedAt string
	}
	if err := json.Unmarshal([]byte(lines[0]), &struct {
		Role      *string `json:"role"`
		Kind      *string `json:"kind"`
		Content   *string `json:"content"`
		CreatedAt *string `json:"created_at"`
	}{&first.Role, &first.Kind, &first.Content, &first.CreatedAt}); err != nil {
		t.Fatalf("line 1 not JSON: %v", err)
	}
	if first.Role != "user" || first.Kind != "text" || first.Content != "do the thing" || first.CreatedAt == "" {
		t.Fatalf("line 1 mismatch: %+v", first)
	}
	// meta must embed as an object so the renderer can read meta.command.
	var second struct {
		Name string         `json:"name"`
		Meta map[string]any `json:"meta"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatalf("line 2 not JSON: %v", err)
	}
	if second.Name != "command" || second.Meta["command"] != "ls -la" {
		t.Fatalf("line 2 meta not embedded: %+v", second)
	}
	// Unparseable meta is dropped, not fatal, and the line still renders.
	var third map[string]any
	if err := json.Unmarshal([]byte(lines[2]), &third); err != nil {
		t.Fatalf("line 3 not JSON: %v", err)
	}
	if _, hasMeta := third["meta"]; hasMeta {
		t.Fatalf("line 3 should drop invalid meta: %v", third)
	}

	// A task with zero messages writes no file.
	mustExec(`INSERT INTO tasks (id, user_id, title, status) VALUES ('tsk2','u1','empty','done')`)
	if err := s.cacheMessagesReport(ctx, "tsk2"); err != nil {
		t.Fatalf("empty task: %v", err)
	}
	if _, err := os.Stat(s.archiveJSONLPath("tsk2")); !os.IsNotExist(err) {
		t.Fatalf("empty task should not write a snapshot, stat err=%v", err)
	}
}
