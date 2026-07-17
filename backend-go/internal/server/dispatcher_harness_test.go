package server

import (
	"context"
	"testing"
	"time"

	"github.com/winterfx/batonboard/backend-go/internal/db"
	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// TestPickOnlineRuntimeHarnessFilter proves the harness-aware runtime selection
// behaviour specified in Task 2:
//
//   - harness="" or harness="claude" (with any hasHarness fn) uses the
//     most-recently-seen runtime (legacy behaviour preserved).
//   - harness="codex" with a hasHarness that returns true only for the OLDER
//     runtime selects the older one, not the newer one.
//   - harness="codex" with hasHarness=nil falls back to the newest (safety net).
func TestPickOnlineRuntimeHarnessFilter(t *testing.T) {
	conn, err := db.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}

	mustExec(`INSERT INTO users (id, email, oauth_sub) VALUES ('u','u@x','local:u@x')`)

	// Two online runtimes: "new" was seen most recently, "old" was seen earlier.
	tNew := time.Now().UTC().Format(time.RFC3339)
	tOld := time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)

	mustExec(`INSERT INTO runtimes (id, user_id, status, last_seen_at, name)
		VALUES ('new','u','online',?,'new')`, tNew)
	mustExec(`INSERT INTO runtimes (id, user_id, status, last_seen_at, name)
		VALUES ('old','u','online',?,'old')`, tOld)

	ctx := context.Background()

	// hasHarness returns true only for "old" runtime (it has codex installed).
	onlyOldHasCodex := func(runtimeID string) bool {
		return runtimeID == "old"
	}

	t.Run("claude_harness_picks_newest_ignores_filter", func(t *testing.T) {
		// When harness is claude, the fn is irrelevant — legacy behaviour: newest wins.
		got := pickOnlineRuntime(ctx, conn, "u", "", "", protocol.HarnessClaude, onlyOldHasCodex)
		if got != "new" {
			t.Fatalf("claude harness: want 'new', got %q", got)
		}
	})

	t.Run("empty_harness_picks_newest_like_legacy", func(t *testing.T) {
		// Empty string normalises to claude; same legacy behaviour.
		got := pickOnlineRuntime(ctx, conn, "u", "", "", "", onlyOldHasCodex)
		if got != "new" {
			t.Fatalf("empty harness: want 'new', got %q", got)
		}
	})

	t.Run("codex_harness_with_filter_picks_old", func(t *testing.T) {
		// When harness=codex and hasHarness filters, the eligible runtime is "old".
		got := pickOnlineRuntime(ctx, conn, "u", "", "", protocol.HarnessCodex, onlyOldHasCodex)
		if got != "old" {
			t.Fatalf("codex harness with filter: want 'old', got %q", got)
		}
	})

	t.Run("codex_harness_nil_fn_picks_newest_fallback", func(t *testing.T) {
		// When hasHarness is nil, no filtering — newest wins (safety net for
		// old daemons that predate multi-kind probing).
		got := pickOnlineRuntime(ctx, conn, "u", "", "", protocol.HarnessCodex, nil)
		if got != "new" {
			t.Fatalf("codex harness nil fn: want 'new', got %q", got)
		}
	})

	t.Run("preferred_runtime_with_harness_wins", func(t *testing.T) {
		// Preferred runtime "old" has the harness (codex), so it wins.
		got := pickOnlineRuntime(ctx, conn, "u", "old", "", protocol.HarnessCodex, onlyOldHasCodex)
		if got != "old" {
			t.Fatalf("preferred=old codex: want 'old', got %q", got)
		}
	})

	t.Run("preferred_runtime_falls_through_when_missing_harness", func(t *testing.T) {
		// Preferred is "new" but it does NOT have codex.  Should fall through
		// to the ordered scan where "old" (codex-capable) is picked.
		got := pickOnlineRuntime(ctx, conn, "u", "new", "", protocol.HarnessCodex, onlyOldHasCodex)
		if got != "old" {
			t.Fatalf("preferred=new codex (new lacks codex): want 'old', got %q", got)
		}
	})
}

// TestPlannerTargets pins the planner's candidate order: explicit team-global
// setting first, then each @-mentioned agent's (harness, model) in @-order,
// then plain claude as the last resort. Duplicates collapse into their first
// occurrence and invalid harnesses are skipped — so a claude-only runtime
// never receives a codex-harness RPC (its backend registry lookup would fail),
// and a team with no claude agent can still plan on its own harness.
func TestPlannerTargets(t *testing.T) {
	briefs := []agentBrief{
		{id: "a", harness: protocol.HarnessCodex, model: "o3"},
		{id: "b", harness: protocol.HarnessClaude, model: ""},
		{id: "c", harness: protocol.HarnessCodex, model: "o3"}, // dup of a
		{id: "d", harness: "made-up", model: "x"},              // invalid: skipped
	}

	t.Run("no setting: agents in @-order, claude last resort deduped", func(t *testing.T) {
		got := plannerTargets("", "ignored-when-unset", briefs)
		want := []plannerTarget{
			{harness: protocol.HarnessCodex, model: "o3"},
			{harness: protocol.HarnessClaude, model: ""},
		}
		if len(got) != len(want) {
			t.Fatalf("targets = %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("targets[%d] = %v, want %v", i, got[i], want[i])
			}
		}
	})

	t.Run("explicit setting comes first", func(t *testing.T) {
		got := plannerTargets(protocol.HarnessClaude, "haiku", briefs)
		if len(got) == 0 || got[0] != (plannerTarget{harness: protocol.HarnessClaude, model: "haiku"}) {
			t.Fatalf("first target = %v, want claude/haiku", got)
		}
		last := got[len(got)-1]
		if last != (plannerTarget{harness: protocol.HarnessClaude, model: ""}) {
			t.Fatalf("last target = %v, want plain claude last resort", last)
		}
	})

	t.Run("no agents: plain claude only", func(t *testing.T) {
		got := plannerTargets("", "", nil)
		if len(got) != 1 || got[0] != (plannerTarget{harness: protocol.HarnessClaude, model: ""}) {
			t.Fatalf("targets = %v, want [claude/default]", got)
		}
	})
}
