package daemonrt

import (
	"context"
	"testing"
)

// TestCancelConversationAgentScoped: an agent-scoped cancel must kill only the
// named agent's turns of that conversation; "" keeps the historical
// stop-everything behaviour.
func TestCancelConversationAgentScoped(t *testing.T) {
	newRunner := func() (*taskRunner, map[string]bool) {
		tr := &taskRunner{
			running:   map[string]context.CancelFunc{},
			turnConv:  map[string]string{},
			turnAgent: map[string]string{},
		}
		fired := map[string]bool{}
		add := func(key, conv, agent string) {
			tr.running[key] = func() { fired[key] = true }
			tr.turnConv[key] = conv
			tr.turnAgent[key] = agent
		}
		add("t1", "c1", "alice")
		add("t2", "c1", "bob")
		add("t3", "c2", "alice") // other conversation — never touched
		return tr, fired
	}

	tr, fired := newRunner()
	if !tr.CancelConversation("c1", "alice") {
		t.Fatal("expected a running turn for c1/alice")
	}
	if !fired["t1"] || fired["t2"] || fired["t3"] {
		t.Fatalf("agent-scoped cancel fired the wrong turns: %v", fired)
	}

	tr, fired = newRunner()
	if !tr.CancelConversation("c1", "") {
		t.Fatal("expected running turns for c1")
	}
	if !fired["t1"] || !fired["t2"] || fired["t3"] {
		t.Fatalf("conversation-wide cancel fired the wrong turns: %v", fired)
	}

	if tr.CancelConversation("c1", "nobody") {
		t.Fatal("unknown agent should cancel nothing")
	}
}
