package server

import (
	"reflect"
	"testing"
)

// TestConvOrchestratorInFlight covers the load-time running snapshot GET
// /conversations/{id} exposes: a bare reservation is "running, nobody yet",
// dispatched stage turns and joined turns list their agents, and completion /
// abort clear it — so a client opening the thread mid-batch can restore its
// spinner without waiting for the next streamed event.
func TestConvOrchestratorInFlight(t *testing.T) {
	c := newConvOrchestrator()

	if running, _ := c.inFlight("conv"); running {
		t.Fatal("no batch reserved, want running=false")
	}

	if !c.reserve("conv", "u1", "/ws", "m1") {
		t.Fatal("reserve failed")
	}
	running, agents := c.inFlight("conv")
	if !running || len(agents) != 0 {
		t.Fatalf("bare reservation: want running=true with no agents, got %v %v", running, agents)
	}

	c.setStages("conv", []stage{{planItem{agentID: "b"}, planItem{agentID: "a"}}})
	seq := 0
	newTurnID := func() string { seq++; return string(rune('0' + seq)) }
	turns, _, _, ok := c.startNextStage("conv", newTurnID)
	if !ok || len(turns) != 2 {
		t.Fatalf("startNextStage: got %d turns ok=%v", len(turns), ok)
	}
	running, agents = c.inFlight("conv")
	if !running || !reflect.DeepEqual(agents, []string{"a", "b"}) {
		t.Fatalf("stage running: want [a b], got %v %v", running, agents)
	}

	// A joined turn shows up alongside the stage turns.
	if _, _, joined := c.joinBatchIfIdle("conv", planItem{agentID: "j"}, newTurnID); !joined {
		t.Fatal("joinBatchIfIdle failed")
	}
	if _, agents = c.inFlight("conv"); !reflect.DeepEqual(agents, []string{"a", "b", "j"}) {
		t.Fatalf("with joined turn: want [a b j], got %v", agents)
	}

	// Completing a turn drops its agent from the snapshot.
	if _, _, ok := c.completeTurn("conv", turns[0].turnID); !ok {
		t.Fatal("completeTurn failed")
	}
	if _, agents = c.inFlight("conv"); len(agents) != 2 {
		t.Fatalf("after one completion: want 2 agents, got %v", agents)
	}

	c.abort("conv")
	if running, _ := c.inFlight("conv"); running {
		t.Fatal("after abort: want running=false")
	}
}
