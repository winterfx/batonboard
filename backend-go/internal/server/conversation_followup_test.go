package server

import (
	"fmt"
	"testing"
)

// seqIDs returns a turn-id minter yielding "t1", "t2", ...
func seqIDs() func() string {
	n := 0
	return func() string { n++; return fmt.Sprintf("t%d", n) }
}

// TestReserveOrEnqueueQueuesAndPromotes covers the follow-up lifecycle: a
// message sent while a batch runs is queued, and when the batch drains it is
// atomically promoted to a fresh batch (returned by startNextStage) in FIFO
// order — no gap where a third message could steal the slot.
func TestReserveOrEnqueueQueuesAndPromotes(t *testing.T) {
	c := newConvOrchestrator()

	reserved, queued := c.reserveOrEnqueue("c1", followUp{userID: "u1", workspace: "/ws", msgID: "m1", content: "first"})
	if !reserved || queued {
		t.Fatalf("first message: got reserved=%v queued=%v, want reserved", reserved, queued)
	}
	c.setStages("c1", []stage{{{agentID: "a", subtask: "work"}}})

	// Two follow-ups while the batch is running.
	for i, content := range []string{"second", "third"} {
		reserved, queued = c.reserveOrEnqueue("c1", followUp{userID: "u1", workspace: "/ws", msgID: fmt.Sprintf("m%d", i+2), content: content})
		if reserved || !queued {
			t.Fatalf("follow-up %q: got reserved=%v queued=%v, want queued", content, reserved, queued)
		}
	}

	next := seqIDs()
	// runBatch mirrors production: plan one stage, dispatch it, complete its
	// turn, then drain — returning whatever follow-up the drain promoted.
	runBatch := func() *followUp {
		t.Helper()
		c.setStages("c1", []stage{{{agentID: "a", subtask: "work"}}})
		turns, _, fu, ok := c.startNextStage("c1", next)
		if !ok || len(turns) != 1 || fu != nil {
			t.Fatalf("stage dispatch: turns=%d fu=%v ok=%v", len(turns), fu, ok)
		}
		if _, _, ok := c.completeTurn("c1", turns[0].turnID); !ok {
			t.Fatal("completeTurn found no batch")
		}
		_, _, fu, ok = c.startNextStage("c1", next)
		if ok {
			t.Fatal("drain should not report busy")
		}
		return fu
	}

	// Batch 1 drains → "second" is promoted and holds the reservation.
	if fu := runBatch(); fu == nil || fu.content != "second" || fu.msgID != "m2" {
		t.Fatalf("batch drain: want follow-up 'second', got %+v", fu)
	}
	// The promotion re-reserved the conversation: a new message queues, and an
	// early terminal event hitting the still-unplanned batch reads busy rather
	// than draining it out from under the coming plan.
	if reserved, queued := c.reserveOrEnqueue("c1", followUp{msgID: "m4", content: "fourth"}); reserved || !queued {
		t.Fatalf("post-promotion message: got reserved=%v queued=%v, want queued", reserved, queued)
	}
	if turns, _, fu, ok := c.startNextStage("c1", next); !ok || turns != nil || fu != nil {
		t.Fatalf("unplanned batch must read busy: turns=%v fu=%v ok=%v", turns, fu, ok)
	}
	// FIFO: "third" runs before "fourth"; then the queue empties out.
	if fu := runBatch(); fu == nil || fu.content != "third" {
		t.Fatalf("second drain: want 'third', got %+v", fu)
	}
	if fu := runBatch(); fu == nil || fu.content != "fourth" {
		t.Fatalf("third drain: want 'fourth', got %+v", fu)
	}
	if fu := runBatch(); fu != nil {
		t.Fatalf("final drain: want idle, got %+v", fu)
	}
	if reserved, _ := c.reserveOrEnqueue("c1", followUp{msgID: "m5"}); !reserved {
		t.Fatal("conversation should be free after the queue drained")
	}
}

// TestFollowUpQueueCap: the per-conversation queue refuses message
// maxQueuedFollowUps+1 instead of growing without bound.
func TestFollowUpQueueCap(t *testing.T) {
	c := newConvOrchestrator()
	if reserved, _ := c.reserveOrEnqueue("c1", followUp{msgID: "m0"}); !reserved {
		t.Fatal("reserve failed")
	}
	for i := 0; i < maxQueuedFollowUps; i++ {
		if _, queued := c.reserveOrEnqueue("c1", followUp{msgID: fmt.Sprintf("q%d", i)}); !queued {
			t.Fatalf("message %d should queue", i)
		}
	}
	if reserved, queued := c.reserveOrEnqueue("c1", followUp{msgID: "overflow"}); reserved || queued {
		t.Fatalf("over-cap message: got reserved=%v queued=%v, want refusal", reserved, queued)
	}
}

// TestAbortDropsFollowUpQueue: Stop must not let a queued follow-up
// immediately restart the conversation.
func TestAbortDropsFollowUpQueue(t *testing.T) {
	c := newConvOrchestrator()
	c.reserveOrEnqueue("c1", followUp{msgID: "m1"})
	c.reserveOrEnqueue("c1", followUp{msgID: "m2", content: "queued"})
	c.abort("c1")
	if _, _, fu, ok := c.startNextStage("c1", seqIDs()); ok || fu != nil {
		t.Fatalf("aborted conversation revived: fu=%+v ok=%v", fu, ok)
	}
}

// TestDropAgentStages: an agent-scoped stop removes only that agent's
// not-yet-dispatched turns; other agents' work and stage order survive.
func TestDropAgentStages(t *testing.T) {
	c := newConvOrchestrator()
	c.reserveOrEnqueue("c1", followUp{msgID: "m1"})
	c.setStages("c1", []stage{
		{{agentID: "a", subtask: "1"}, {agentID: "b", subtask: "2"}},
		{{agentID: "a", subtask: "3"}},
		{{agentID: "b", subtask: "4"}},
	})
	if !c.dropAgentStages("c1", "a") {
		t.Fatal("expected drops for agent a")
	}
	next := seqIDs()
	turns, _, _, ok := c.startNextStage("c1", next)
	if !ok || len(turns) != 1 || turns[0].item.agentID != "b" || turns[0].item.subtask != "2" {
		t.Fatalf("stage 1 after drop: %+v ok=%v", turns, ok)
	}
	c.completeTurn("c1", turns[0].turnID)
	// Stage of only-"a" vanished entirely; b's later stage is next.
	turns, _, _, ok = c.startNextStage("c1", next)
	if !ok || len(turns) != 1 || turns[0].item.subtask != "4" {
		t.Fatalf("stage 2 after drop: %+v ok=%v", turns, ok)
	}
	if c.dropAgentStages("c2", "a") {
		t.Fatal("no batch → nothing to drop")
	}
}

// TestJoinBatchIfIdle covers the join guards: only a named agent with no
// in-flight turn and no planned stage work may start immediately; everything
// else falls back to the follow-up queue.
func TestJoinBatchIfIdle(t *testing.T) {
	c := newConvOrchestrator()
	next := seqIDs()
	item := planItem{agentID: "b", subtask: "hi"}

	if _, _, ok := c.joinBatchIfIdle("c1", item, next); ok {
		t.Fatal("no batch → must not join")
	}
	c.reserveOrEnqueue("c1", followUp{userID: "u1", workspace: "/ws", msgID: "m1"})
	if _, _, ok := c.joinBatchIfIdle("c1", item, next); ok {
		t.Fatal("unplanned batch → must not join")
	}
	c.setStages("c1", []stage{
		{{agentID: "a", subtask: "1"}},
		{{agentID: "d", subtask: "2"}},
	})
	turns, _, _, _ := c.startNextStage("c1", next) // agent a now in flight
	if _, _, ok := c.joinBatchIfIdle("c1", planItem{agentID: ""}, next); ok {
		t.Fatal("raw agent must not join")
	}
	if _, _, ok := c.joinBatchIfIdle("c1", planItem{agentID: "a"}, next); ok {
		t.Fatal("agent with an in-flight stage turn must not join (per-agent serial)")
	}
	if _, _, ok := c.joinBatchIfIdle("c1", planItem{agentID: "d"}, next); ok {
		t.Fatal("agent planned in a later stage must not join (ordering)")
	}
	tid, b, ok := c.joinBatchIfIdle("c1", item, next)
	if !ok || tid == "" || b == nil {
		t.Fatal("idle agent should join")
	}
	if !b.members["b"] {
		t.Fatal("joined agent must become a batch member")
	}
	if _, _, ok := c.joinBatchIfIdle("c1", item, next); ok {
		t.Fatal("agent with an in-flight joined turn must not re-join")
	}
	// Cap: fill the remaining joined slots, then refuse.
	for i := 0; len(b.joined) < maxParallelStage; i++ {
		if _, _, ok := c.joinBatchIfIdle("c1", planItem{agentID: fmt.Sprintf("x%d", i)}, next); !ok {
			t.Fatalf("join %d under cap should succeed", i)
		}
	}
	if _, _, ok := c.joinBatchIfIdle("c1", planItem{agentID: "y"}, next); ok {
		t.Fatal("join above maxParallelStage must be refused")
	}
	_ = turns
}

// TestJoinedTurnDoesNotBlockStagesButHoldsDrain: stages advance while a joined
// turn runs, but the batch won't drain (won't promote follow-ups / go idle)
// until the joined turn finishes.
func TestJoinedTurnDoesNotBlockStagesButHoldsDrain(t *testing.T) {
	c := newConvOrchestrator()
	next := seqIDs()
	c.reserveOrEnqueue("c1", followUp{userID: "u1", workspace: "/ws", msgID: "m1"})
	c.setStages("c1", []stage{
		{{agentID: "a", subtask: "1"}},
		{{agentID: "a", subtask: "2"}},
	})
	st1, _, _, _ := c.startNextStage("c1", next)
	joinID, _, ok := c.joinBatchIfIdle("c1", planItem{agentID: "b", subtask: "side"}, next)
	if !ok {
		t.Fatal("join failed")
	}
	c.reserveOrEnqueue("c1", followUp{msgID: "m2", content: "later"}) // queues behind the batch

	// Joined turn completing mid-stage never advances the pipeline.
	if advance, _, _ := c.completeTurn("c1", "never-matches"); advance {
		t.Fatal("unknown turn must not advance")
	}
	// Stage 1 completes → barrier advances to stage 2 even though b still runs.
	advance, _, _ := c.completeTurn("c1", st1[0].turnID)
	if !advance {
		t.Fatal("stage turn completion must advance the barrier")
	}
	st2, _, fu, busy := c.startNextStage("c1", next)
	if !busy || len(st2) != 1 || fu != nil {
		t.Fatalf("stage 2 should dispatch: turns=%d fu=%v busy=%v", len(st2), fu, busy)
	}
	// Stage 2 completes while b runs: drain must hold (busy, no promotion).
	if advance, _, _ := c.completeTurn("c1", st2[0].turnID); !advance {
		t.Fatal("last stage turn must advance")
	}
	turns, _, fu, busy := c.startNextStage("c1", next)
	if !busy || len(turns) != 0 || fu != nil {
		t.Fatalf("joined turn must hold the batch open: turns=%d fu=%v busy=%v", len(turns), fu, busy)
	}
	// The joined turn is now the last thing running: its completion drains the
	// batch and promotes the queued follow-up.
	advance, _, _ = c.completeTurn("c1", joinID)
	if !advance {
		t.Fatal("last joined turn must signal the drain")
	}
	if _, _, fu, busy := c.startNextStage("c1", next); busy || fu == nil || fu.content != "later" {
		t.Fatalf("drain should promote the follow-up: fu=%+v busy=%v", fu, busy)
	}
}
