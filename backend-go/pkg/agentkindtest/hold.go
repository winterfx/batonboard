// Package agentkindtest provides test helpers for packages that need to
// interact with the agentkind coordinator without spawning real agent processes.
package agentkindtest

import (
	"testing"

	"github.com/winterfx/batonboard/backend-go/pkg/agentkind"
)

// HoldCodexRun opens a beginRun window on the given codexHome (no MCP, no
// gates, no seed) and returns a release func that closes it. Test-only helper
// for packages that need CodexHomeActive to read true without spawning a real
// codex process.
func HoldCodexRun(t *testing.T, codexHome string) (release func()) {
	t.Helper()
	end, err := agentkind.BeginRunForTest(codexHome)
	if err != nil {
		t.Fatalf("HoldCodexRun: BeginRunForTest: %v", err)
	}
	return end
}
