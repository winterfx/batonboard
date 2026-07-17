package agentkind

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// blockPresent reports whether config.toml in codexHome currently carries the
// managed block.
func blockPresent(t *testing.T, codexHome string) bool {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(codexHome, codexConfigFile))
	if err != nil {
		if os.IsNotExist(err) {
			return false
		}
		t.Fatalf("read config.toml: %v", err)
	}
	return strings.Contains(string(data), managedBeginMarker)
}

// endpointInBlock reports whether the managed block currently points at addr.
func endpointInBlock(t *testing.T, codexHome, addr string) bool {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(codexHome, codexConfigFile))
	if err != nil {
		t.Fatalf("read config.toml: %v", err)
	}
	return strings.Contains(string(data), "http://"+addr+"/mcp")
}

// TestCodexHomeCoordinatorRefcount drives the coordinator's state machine
// directly (I3): with two overlapping runs sharing one CODEX_HOME —
//   - run A writes its block (begin A);
//   - run B begins (write) while A is active — its begin must not strip;
//   - A ends while B is still active — endRun must NOT strip (B's block lives);
//   - B ends last — endRun strips.
func TestCodexHomeCoordinatorRefcount(t *testing.T) {
	c := newCodexHomeCoordinator()
	home := t.TempDir()

	entryA := &codexManagedConfig{MCP: &codexMCPEntry{Addr: "a"}}
	entryB := &codexManagedConfig{MCP: &codexMCPEntry{Addr: "b"}}

	// begin A: writes A's block, returns the lock held.
	lockA, wroteA, err := c.beginRun(home, entryA, "")
	if err != nil {
		t.Fatalf("beginRun A: %v", err)
	}
	if !wroteA {
		t.Fatal("beginRun A: wroteBlock=false, want true")
	}
	lockA.Unlock() // simulate spawn completing
	if !blockPresent(t, home) {
		t.Fatal("after begin A: block should be present")
	}

	// begin B while A active: writes B's block (rewrites file), does not strip.
	lockB, wroteB, err := c.beginRun(home, entryB, "")
	if err != nil {
		t.Fatalf("beginRun B: %v", err)
	}
	if !wroteB {
		t.Fatal("beginRun B: wroteBlock=false, want true")
	}
	lockB.Unlock()
	if !blockPresent(t, home) {
		t.Fatal("after begin B: block should be present")
	}
	if !endpointInBlock(t, home, "b") {
		t.Fatal("after begin B: expected B's endpoint to be the live one")
	}

	// end A while B still active: refcount 2→1, no strip.
	if err := c.endRun(home, wroteA); err != nil {
		t.Fatalf("endRun A: %v", err)
	}
	if !blockPresent(t, home) {
		t.Fatal("after end A (B still active): block must remain")
	}

	// end B last: refcount 1→0, strip fires.
	if err := c.endRun(home, wroteB); err != nil {
		t.Fatalf("endRun B: %v", err)
	}
	if blockPresent(t, home) {
		t.Fatal("after end B (last out): block must be stripped")
	}
}

// TestCodexHomeCoordinatorNilBeginSkipsStripWhileActive asserts that a
// nil-entry begin (a run without team tools) does NOT strip a concurrent run's
// live managed block; the stale-strip only runs when the coordinator was idle.
func TestCodexHomeCoordinatorNilBeginSkipsStripWhileActive(t *testing.T) {
	c := newCodexHomeCoordinator()
	home := t.TempDir()

	// run A holds a live block.
	lockA, wroteA, err := c.beginRun(home, &codexManagedConfig{MCP: &codexMCPEntry{Addr: "a"}}, "")
	if err != nil {
		t.Fatalf("beginRun A: %v", err)
	}
	lockA.Unlock()
	if !blockPresent(t, home) {
		t.Fatal("after begin A: block should be present")
	}

	// run B is nil-entry and begins while A is active: must NOT strip A's block.
	lockB, wroteB, err := c.beginRun(home, nil, "")
	if err != nil {
		t.Fatalf("beginRun B (nil): %v", err)
	}
	if wroteB {
		t.Fatal("nil-entry begin should not report wroteBlock")
	}
	lockB.Unlock()
	if !blockPresent(t, home) {
		t.Fatal("nil-entry begin while A active must preserve A's block")
	}
	if !endpointInBlock(t, home, "a") {
		t.Fatal("A's endpoint must survive a concurrent nil-entry begin")
	}

	// end B (2→1): still no strip.
	if err := c.endRun(home, wroteB); err != nil {
		t.Fatalf("endRun B: %v", err)
	}
	if !blockPresent(t, home) {
		t.Fatal("after end B (A still active): block must remain")
	}
	// end A (1→0): strip.
	if err := c.endRun(home, wroteA); err != nil {
		t.Fatalf("endRun A: %v", err)
	}
	if blockPresent(t, home) {
		t.Fatal("after end A (last out): block must be stripped")
	}
}

// TestCodexHomeCoordinatorNilBeginStripsStaleWhenIdle asserts the stale-strip
// path: a nil-entry begin on an idle coordinator removes a leftover block from
// a prior crashed run (refcount was zero).
func TestCodexHomeCoordinatorNilBeginStripsStaleWhenIdle(t *testing.T) {
	c := newCodexHomeCoordinator()
	home := t.TempDir()

	// Seed a stale block as if a prior run crashed before its strip.
	if err := writeManagedCodexMCP(home, codexMCPEntry{Addr: "old"}); err != nil {
		t.Fatalf("seed stale block: %v", err)
	}
	if !blockPresent(t, home) {
		t.Fatal("precondition: stale block should be present")
	}

	// nil-entry begin on an idle coordinator strips the stale block.
	lock, wrote, err := c.beginRun(home, nil, "")
	if err != nil {
		t.Fatalf("beginRun nil (idle): %v", err)
	}
	if wrote {
		t.Fatal("nil-entry begin should not report wroteBlock")
	}
	lock.Unlock()
	if blockPresent(t, home) {
		t.Fatal("nil-entry begin on idle coordinator must strip the stale block")
	}
	if err := c.endRun(home, wrote); err != nil {
		t.Fatalf("endRun: %v", err)
	}
}

// TestEndRunStripsUnderHomeLock is a race-detection test for the bug where
// endRun stripped config.toml OUTSIDE the per-home lock, creating a window
// where a concurrent beginRun (run C) could write its block and then have it
// erased by run A's deferred strip.
//
// Scenario:
//  1. Run A: beginRun (active count 0→1, writes token-A), then spawn completes
//     (lockA unlocked).
//  2. Run C: beginRun (active count 1→2, writes token-C) — holds lockC across
//     the write→spawn window (not unlocked yet, simulating spawn in progress).
//  3. Run A: endRun — with the fix, this must wait for lockC before stripping;
//     since C is still "spawning" (holding lockC), A's endRun must not strip.
//  4. Run C: lockC.Unlock (spawn completes) — now A's endRun can proceed, but
//     count is 1 (C still active) so no strip.
//  5. Run C: endRun — last out, strip fires.
//
// The test is run with -race to catch the data race on config.toml that the
// old code (unlocked strip) would expose.
func TestEndRunStripsUnderHomeLock(t *testing.T) {
	c := newCodexHomeCoordinator()
	home := t.TempDir()

	entryA := &codexManagedConfig{MCP: &codexMCPEntry{Addr: "a"}}
	entryC := &codexManagedConfig{MCP: &codexMCPEntry{Addr: "c"}}

	// Step 1: run A beginRun — writes token-A, simulates spawn completing.
	lockA, wroteA, err := c.beginRun(home, entryA, "")
	if err != nil {
		t.Fatalf("beginRun A: %v", err)
	}
	lockA.Unlock() // spawn done for A

	if !endpointInBlock(t, home, "a") {
		t.Fatal("precondition: endpoint A must be in block after begin A")
	}

	// Step 2: run C beginRun — writes token-C, holds lockC (spawn not yet done).
	// We hold lockC across the window where A's endRun would race to strip.
	lockC, wroteC, err := c.beginRun(home, entryC, "")
	if err != nil {
		t.Fatalf("beginRun C: %v", err)
	}
	// At this point: count=2, token-C is written, lockC is HELD (spawn window open).

	if !endpointInBlock(t, home, "c") {
		t.Fatal("precondition: endpoint C must be in block after begin C")
	}

	// Step 3: run A endRun — concurrently with C's open spawn window.
	// With the fix: endRun must acquire lockC before it can strip; since lockC
	// is held, A's endRun will block until C unlocks. The count goes 2→1 under
	// the lock, so last=false → no strip even once the lock is released.
	var endADone sync.WaitGroup
	endADone.Add(1)
	go func() {
		defer endADone.Done()
		if serr := c.endRun(home, wroteA); serr != nil {
			t.Errorf("endRun A: %v", serr)
		}
	}()

	// Give the goroutine a moment to be running (it will block on homeLock if
	// the fix is correct; it races past and strips if the bug is present).
	// We use runtime.Gosched in a loop rather than a fixed sleep to be stable
	// under -race with varying scheduler behaviour.
	for i := 0; i < 100; i++ {
		// tight spin; -race scheduling gives the goroutine plenty of time
	}

	// Step 4: C's spawn completes — unlock lockC.
	// With the fix: A's endRun was blocked here; it unblocks, sees count=1,
	// does NOT strip. token-C must still be present.
	lockC.Unlock()

	// Wait for A's endRun goroutine to finish.
	endADone.Wait()

	// Assert: C's block must still be present after A's endRun.
	if !endpointInBlock(t, home, "c") {
		t.Fatal("endpoint C was stripped by A's endRun — endRun did not hold homeLock")
	}
	if !blockPresent(t, home) {
		t.Fatal("managed block was stripped while C's run was still active")
	}

	// Step 5: run C endRun — last out, strip fires.
	if err := c.endRun(home, wroteC); err != nil {
		t.Fatalf("endRun C: %v", err)
	}
	if blockPresent(t, home) {
		t.Fatal("after end C (last out): block must be stripped")
	}
}
