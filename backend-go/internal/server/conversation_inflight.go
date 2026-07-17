package server

import (
	"sort"
	"sync"

	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// planItem is one turn: an agent (empty = the raw/default agent) and its sub-task.
type planItem struct {
	agentID string
	subtask string
}

// A stage is a set of turns to run TOGETHER. Size 1 = serial; size >1 = a
// parallel group (only used for independent read-only work). Stages run in
// order with a barrier between them.
type stage []planItem

// convBatch is the in-flight multi-stage run one user message kicks off:
// remaining (not-yet-dispatched) stages, the turn ids of the currently-running
// stage (for the barrier), and the context to dispatch each turn.
type convBatch struct {
	userID    string
	workspace string
	msgID     string
	// planned flips true once setStages installs the plan. Until then the
	// batch is a bare reservation: nothing may join it, and startNextStage
	// treats it as busy rather than drained (a drained look-alike would let a
	// concurrent terminal event promote a second follow-up over it).
	planned  bool
	stages   []stage         // [0] is the next stage to dispatch
	pending  map[string]bool // turn ids of the running stage; empty ⇒ stage done
	dynCount int             // dynamic (delegate-tool) turns added, capped
	members  map[string]bool // agent ids in this batch (planned + delegated); "" = raw agent
	// joined holds user-initiated concurrent turns: a message to an agent with
	// no running or planned work starts immediately instead of queueing.
	// Joined turns are outside the stage barrier — stages advance without
	// waiting for them — but the batch won't drain (follow-ups stay queued,
	// no idle) until they finish.
	joined map[string]bool
	// turnAgents maps every in-flight turn (stage or joined) → its agent id,
	// so joinBatchIfIdle can tell whether an agent is currently busy.
	turnAgents map[string]string
	// Staged conversation attachments: the first dispatched turn takes them
	// (shared workspace ⇒ one write serves the batch); rows are marked
	// delivered only after that turn's send succeeds.
	atts   []protocol.Attachment
	attIDs []string
}

func newConvBatch(userID, workspace, msgID string) *convBatch {
	return &convBatch{
		userID: userID, workspace: workspace, msgID: msgID,
		pending: map[string]bool{}, members: map[string]bool{},
		joined: map[string]bool{}, turnAgents: map[string]string{},
	}
}

// maxDynamicTurns caps agent-initiated handoffs per batch so a delegation loop
// terminates.
const maxDynamicTurns = 4

// followUp is a user message accepted while a batch was running. It waits in
// the conversation's queue and is promoted to its own batch — atomically, under
// the orchestrator lock — the moment the running batch drains.
type followUp struct {
	userID    string
	workspace string
	msgID     string
	content   string
	agentIDs  []string
}

// maxQueuedFollowUps bounds the per-conversation follow-up queue so a runaway
// client can't pile up unbounded work behind one batch.
const maxQueuedFollowUps = 8

// convOrchestrator serializes STAGES per conversation. One user message → one
// batch → ordered stages; a stage's turns run concurrently, and the next stage
// waits for all of them (barrier). A message arriving while a batch runs is
// queued as a follow-up and starts its own batch when the current one drains.
type convOrchestrator struct {
	mu      sync.Mutex
	batches map[string]*convBatch
	queues  map[string][]followUp
}

func newConvOrchestrator() *convOrchestrator {
	return &convOrchestrator{batches: map[string]*convBatch{}, queues: map[string][]followUp{}}
}

// reserve claims a conversation for a new batch. Stages are filled later via
// setStages once planning is done. Returns false if one is already running.
func (c *convOrchestrator) reserve(id, userID, workspace, msgID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.batches[id]; ok {
		return false
	}
	c.batches[id] = newConvBatch(userID, workspace, msgID)
	return true
}

// reserveOrEnqueue claims the conversation for a new batch, or — when one is
// already running — queues the message as a follow-up. The check-and-queue is
// one critical section, so a message can never fall between "batch running"
// and "batch drained" and be silently stranded. reserved=false && queued=false
// means the follow-up queue is full.
func (c *convOrchestrator) reserveOrEnqueue(id string, f followUp) (reserved, queued bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.batches[id]; !ok {
		c.batches[id] = newConvBatch(f.userID, f.workspace, f.msgID)
		return true, false
	}
	if len(c.queues[id]) >= maxQueuedFollowUps {
		return false, false
	}
	c.queues[id] = append(c.queues[id], f)
	return false, true
}

// setStages installs the planned stages for a reserved conversation. Every
// planned agent becomes a batch member immediately — teammates are visible to
// each other (list_teammates / delegate) even before their stage starts.
func (c *convOrchestrator) setStages(id string, stages []stage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if b := c.batches[id]; b != nil {
		b.stages = stages
		b.planned = true
		for _, st := range stages {
			for _, it := range st {
				b.members[it.agentID] = true
			}
		}
	}
}

// batchMembers returns the named agents participating in the conversation's
// in-flight batch (planned or delegated). Empty when no batch is running; the
// raw agent ("") is not listed.
func (c *convOrchestrator) batchMembers(id string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	b := c.batches[id]
	if b == nil {
		return nil
	}
	out := make([]string, 0, len(b.members))
	for a := range b.members {
		if a != "" {
			out = append(out, a)
		}
	}
	return out
}

// stageTurn is one turn to dispatch: the plan item plus the unique turn id the
// daemon keys its process on (so a parallel stage's turns don't cancel each
// other).
type stageTurn struct {
	item   planItem
	turnID string
}

// startNextStage pops the next stage, marks its turns pending (barrier), and
// returns them to dispatch. newTurnID mints a unique id per turn.
//
// ok=true with no turns means the conversation is busy but there is nothing
// new to dispatch: the batch is still being planned, or all stages are done
// while user-joined turns are running (the batch must not drain under them).
// ok=false means the batch drained: if a follow-up was queued, the
// conversation is atomically re-reserved for it and the follow-up returned, so
// no second message can slip in between the two batches.
func (c *convOrchestrator) startNextStage(id string, newTurnID func() string) ([]stageTurn, *convBatch, *followUp, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	b := c.batches[id]
	if b != nil && !b.planned {
		// A bare reservation (plan still being computed) — also what a stale
		// duplicate drain sees after a concurrent one promoted a follow-up.
		return nil, b, nil, true
	}
	if b != nil && len(b.stages) == 0 && len(b.joined) > 0 {
		return nil, b, nil, true // stages done; joined turns keep the batch open
	}
	if b == nil || len(b.stages) == 0 {
		delete(c.batches, id)
		if q := c.queues[id]; len(q) > 0 {
			f := q[0]
			if len(q) == 1 {
				delete(c.queues, id)
			} else {
				c.queues[id] = q[1:]
			}
			c.batches[id] = newConvBatch(f.userID, f.workspace, f.msgID)
			return nil, nil, &f, false
		}
		return nil, nil, nil, false
	}
	st := b.stages[0]
	b.stages = b.stages[1:]
	b.pending = map[string]bool{}
	out := make([]stageTurn, 0, len(st))
	for _, it := range st {
		tid := newTurnID()
		b.pending[tid] = true
		b.turnAgents[tid] = it.agentID
		out = append(out, stageTurn{item: it, turnID: tid})
	}
	return out, b, nil, true
}

// completeTurn marks one in-flight turn done. advance=true tells the caller to
// run startStage: for a stage turn that's the barrier (last pending turn of
// the stage); a user-joined turn never advances the stage pipeline and only
// signals when it was the very last thing running — so the batch can drain.
// Exactly one completion observes each advance condition (deletions are
// serialized under the lock), so stages can't be double-popped and the batch
// can't be double-drained.
func (c *convOrchestrator) completeTurn(id, turnID string) (advance bool, b *convBatch, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	b = c.batches[id]
	if b == nil {
		return false, nil, false
	}
	wasJoined := b.joined[turnID]
	delete(b.pending, turnID)
	delete(b.joined, turnID)
	delete(b.turnAgents, turnID)
	if wasJoined {
		return len(b.pending) == 0 && len(b.stages) == 0 && len(b.joined) == 0, b, true
	}
	return len(b.pending) == 0, b, true
}

// joinBatchIfIdle starts a user message as a concurrent turn of the running
// batch, if its agent is fully idle there: no in-flight turn (stage or
// joined), nothing planned in the remaining stages. Different agents don't
// wait on each other; the same agent stays serial (busy → the caller falls
// back to the follow-up queue). The raw agent ("") never joins — its id is
// indistinguishable from "cancel everything" on the cancel path. Joined turns
// are capped like a parallel stage to bound concurrent CLIs.
func (c *convOrchestrator) joinBatchIfIdle(id string, item planItem, newTurnID func() string) (string, *convBatch, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	b := c.batches[id]
	if b == nil || !b.planned || item.agentID == "" || len(b.joined) >= maxParallelStage {
		return "", nil, false
	}
	for _, a := range b.turnAgents {
		if a == item.agentID {
			return "", nil, false
		}
	}
	for _, st := range b.stages {
		for _, it := range st {
			if it.agentID == item.agentID {
				return "", nil, false
			}
		}
	}
	tid := newTurnID()
	b.joined[tid] = true
	b.turnAgents[tid] = item.agentID
	b.members[item.agentID] = true
	return tid, b, true
}

// inFlight reports whether a batch is running for the conversation, plus the
// agent ids of its currently-running turns (stage or joined; the raw agent
// shows as ""). GET /conversations/{id} exposes this so a client that loads
// mid-batch (reload, view switch) can restore its running indicator instead of
// waiting for the next streamed event.
func (c *convOrchestrator) inFlight(id string) (bool, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	b := c.batches[id]
	if b == nil {
		return false, nil
	}
	seen := map[string]bool{}
	agents := []string{}
	for _, a := range b.turnAgents {
		if !seen[a] {
			seen[a] = true
			agents = append(agents, a)
		}
	}
	sort.Strings(agents)
	return true, agents
}

// queuedMsgIDs returns the message ids of the conversation's queued
// follow-ups, in queue order. GET /conversations/{id} exposes them so a client
// can render those messages as still-waiting instead of settled history.
func (c *convOrchestrator) queuedMsgIDs(id string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, 0, len(c.queues[id]))
	for _, f := range c.queues[id] {
		out = append(out, f.msgID)
	}
	return out
}

// enqueue appends a dynamically-delegated turn as a new single-turn stage at
// the end of the batch, bounded by maxDynamicTurns. Returns false if there's no
// active batch or the cap is hit.
func (c *convOrchestrator) enqueue(id string, item planItem) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	b := c.batches[id]
	if b == nil || b.dynCount >= maxDynamicTurns {
		return false
	}
	b.dynCount++
	b.stages = append(b.stages, stage{item})
	b.members[item.agentID] = true
	return true
}

// setAttachments stages the pending attachment queue on a reserved batch.
func (c *convOrchestrator) setAttachments(id string, atts []protocol.Attachment, ids []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if b := c.batches[id]; b != nil {
		b.atts, b.attIDs = atts, ids
	}
}

// takeAttachments pops the batch's staged attachments — first dispatch wins,
// so the blobs ride exactly one WS frame per batch.
func (c *convOrchestrator) takeAttachments(id string) ([]protocol.Attachment, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	b := c.batches[id]
	if b == nil || len(b.atts) == 0 {
		return nil, nil
	}
	atts, ids := b.atts, b.attIDs
	b.atts, b.attIDs = nil, nil
	return atts, ids
}

// dropAgentStages removes an agent's turns from the batch's not-yet-dispatched
// stages (an agent-scoped stop: its in-flight turn is killed on the daemon, and
// its planned future work must not start either). Stages left empty vanish;
// other agents' turns are untouched. Returns true if anything was dropped.
func (c *convOrchestrator) dropAgentStages(id, agentID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	b := c.batches[id]
	if b == nil {
		return false
	}
	dropped := false
	var stages []stage
	for _, st := range b.stages {
		var keep stage
		for _, it := range st {
			if it.agentID == agentID {
				dropped = true
				continue
			}
			keep = append(keep, it)
		}
		if len(keep) > 0 {
			stages = append(stages, keep)
		}
	}
	b.stages = stages
	return dropped
}

// abort clears a conversation's batch (dispatch failure / cancel) and drops any
// queued follow-ups — a stopped conversation must not immediately restart from
// its queue.
func (c *convOrchestrator) abort(id string) {
	c.mu.Lock()
	delete(c.batches, id)
	delete(c.queues, id)
	c.mu.Unlock()
}
