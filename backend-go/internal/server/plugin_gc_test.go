package server

import (
	"context"
	"testing"
)

// TestAgentCapabilitiesUnion seeds three agents with overlapping and empty
// capability sets, then asserts the union is sorted, deduped, and complete.
func TestAgentCapabilitiesUnion(t *testing.T) {
	s, _ := setupHarnessServer(t)
	ctx := context.Background()

	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.db.Exec(q, args...); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}

	// Three agents: two with overlapping plugins, one with no plugins.
	mustExec(`INSERT INTO agents (id, user_id, name, visibility, capabilities)
		VALUES ('gc-ag1','u1','agent-one','private','["a@m","b@m"]')`)
	mustExec(`INSERT INTO agents (id, user_id, name, visibility, capabilities)
		VALUES ('gc-ag2','u1','agent-two','private','["b@m","c@n"]')`)
	mustExec(`INSERT INTO agents (id, user_id, name, visibility, capabilities)
		VALUES ('gc-ag3','u1','agent-three','private','[]')`)

	union, err := agentCapabilitiesUnion(ctx, s.db)
	if err != nil {
		t.Fatalf("agentCapabilitiesUnion: %v", err)
	}

	want := []string{"a@m", "b@m", "c@n"}
	if len(union) != len(want) {
		t.Fatalf("union = %v, want %v", union, want)
	}
	for i, v := range want {
		if union[i] != v {
			t.Fatalf("union[%d] = %q, want %q (full: %v)", i, union[i], v, union)
		}
	}
}

// TestAgentCapabilitiesUnionEmpty verifies that an empty DB (no agents) returns
// an empty slice without error.
func TestAgentCapabilitiesUnionEmpty(t *testing.T) {
	s, _ := setupHarnessServer(t)
	ctx := context.Background()

	union, err := agentCapabilitiesUnion(ctx, s.db)
	if err != nil {
		t.Fatalf("agentCapabilitiesUnion on empty DB: %v", err)
	}
	if len(union) != 0 {
		t.Fatalf("expected empty union, got %v", union)
	}
}
