package watcher

import "testing"

// TestNullPriority: only the three CHECK-valid values survive; everything
// else (empty, an unmapped Jira P-level, mixed case, junk) falls back to
// NULL so the task still imports instead of being silently dropped.
func TestNullPriority(t *testing.T) {
	cases := map[string]any{
		"high":   "high",
		"medium": "medium",
		"low":    "low",
		"High":   "high", // normalized to lower
		" LOW ":  "low",  // trimmed + lowered
		"":       nil,
		"p3":     nil, // unmapped scheme — must not reach the DB
		"urgent": nil,
	}
	for in, want := range cases {
		if got := nullPriority(in); got != want {
			t.Errorf("nullPriority(%q) = %v, want %v", in, got, want)
		}
	}
}
