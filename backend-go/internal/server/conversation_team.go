package server

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// teamTurnRef identifies the live turn a team token was minted for.
type teamTurnRef struct {
	convID  string
	userID  string
	agentID string // "" = the raw/default agent
	turnID  string
}

// teamTokens maps opaque per-turn bearer tokens to their turn. A token is
// minted when a turn dispatches and revoked when it completes, so an agent
// can only call team tools while its own turn is in flight. In-memory, like
// convOrchestrator: a server restart loses in-flight turns anyway.
type teamTokens struct {
	mu        sync.Mutex
	byToken   map[string]*teamTokenState
	tokByTurn map[string]string
}

type teamTokenState struct {
	ref       teamTurnRef
	delegated map[string]bool // "<agentID>\x00<task>" already queued this turn
	fetches   int             // fetch_history calls made this turn (capped)
	fetchMsgs int             // fetch_message calls made this turn (capped separately)
}

func newTeamTokens() *teamTokens {
	return &teamTokens{byToken: map[string]*teamTokenState{}, tokByTurn: map[string]string{}}
}

func (t *teamTokens) mint(ref teamTurnRef) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	tok := uuid.NewString()
	t.byToken[tok] = &teamTokenState{ref: ref, delegated: map[string]bool{}}
	t.tokByTurn[ref.turnID] = tok
	return tok
}

func (t *teamTokens) ref(token string) (teamTurnRef, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	st, ok := t.byToken[token]
	if !ok {
		return teamTurnRef{}, false
	}
	return st.ref, true
}

// claimDelegation records that this turn queued delegation key (agentID+task).
// fresh=false means the exact same delegation was already made — the model
// repeated the tool call — so the caller should answer "already queued"
// instead of enqueueing twice.
func (t *teamTokens) claimDelegation(token, key string) (fresh, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	st, found := t.byToken[token]
	if !found {
		return false, false
	}
	if st.delegated[key] {
		return false, true
	}
	st.delegated[key] = true
	return true, true
}

// releaseDelegation un-claims a delegation key — used when the claimed
// delegation could not actually be enqueued (budget cap), so a later retry
// reports the real error instead of a false "already queued".
func (t *teamTokens) releaseDelegation(token, key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if st, ok := t.byToken[token]; ok {
		delete(st.delegated, key)
	}
}

// claimFetch counts one fetch_history call against the turn's cap. ok=false
// means the token is unknown/expired; allowed=false means the cap is already
// exhausted (the failed call is not counted further).
func (t *teamTokens) claimFetch(token string) (allowed, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	st, found := t.byToken[token]
	if !found {
		return false, false
	}
	if st.fetches >= fetchHistoryTurnCap {
		return false, true
	}
	st.fetches++
	return true, true
}

// claimFetchMessage is claimFetch's twin for the fetch_message tool, counted
// against its own per-turn cap.
func (t *teamTokens) claimFetchMessage(token string) (allowed, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	st, found := t.byToken[token]
	if !found {
		return false, false
	}
	if st.fetchMsgs >= fetchMessageTurnCap {
		return false, true
	}
	st.fetchMsgs++
	return true, true
}

func (t *teamTokens) revokeTurn(turnID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if tok, ok := t.tokByTurn[turnID]; ok {
		delete(t.byToken, tok)
		delete(t.tokByTurn, turnID)
	}
}

const (
	teamToolDelegate      = "delegate"
	teamToolListTeammates = "list_teammates"
	teamToolFetchHistory  = "fetch_history"
	teamToolFetchMessage  = "fetch_message"

	teamBudgetExhaustedMsg = "collaboration budget for this message is exhausted — " +
		"finish the remaining work yourself and summarize."
)

// handleTeamCall executes one team tool invocation from an in-flight turn
// (arriving over the daemon WS). userID is the runtime owner reporting the
// call; it must match the token's user so one user's daemon can't drive
// another user's conversation.
func (s *Server) handleTeamCall(userID string, req protocol.ReqTeamCall) protocol.RespTeamCall {
	ctx := context.Background()
	ref, ok := s.teamTok.ref(req.Token)
	if !ok || ref.userID != userID {
		return protocol.RespTeamCall{Error: "invalid or expired turn token"}
	}
	switch req.Tool {
	case teamToolListTeammates:
		return protocol.RespTeamCall{Result: s.teammateRoster(ctx, ref)}
	case teamToolDelegate:
		return s.teamDelegate(ctx, ref, req)
	case teamToolFetchHistory:
		return s.teamFetchHistory(ctx, ref, req)
	case teamToolFetchMessage:
		return s.teamFetchMessage(ctx, ref, req)
	default:
		return protocol.RespTeamCall{ToolError: "unknown team tool: " + req.Tool}
	}
}

// conversationTeam returns the agent ids that belong to a conversation's
// team: agents that have a session here (they've completed a turn before)
// plus agents in the current batch (planned or delegated, possibly not yet
// run). Team tools are scoped to this set — an agent the user never
// @-mentioned into the chat is not a teammate.
func (s *Server) conversationTeam(ctx context.Context, convID string) map[string]bool {
	team := map[string]bool{}
	rows, err := s.db.QueryContext(ctx,
		`SELECT agent_id FROM conversation_agent_sessions WHERE conversation_id = ?`, convID)
	if err == nil {
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil && id != "" {
				team[id] = true
			}
		}
	}
	for _, id := range s.convOrch.batchMembers(convID) {
		team[id] = true
	}
	return team
}

func (s *Server) teamDelegate(ctx context.Context, ref teamTurnRef, req protocol.ReqTeamCall) protocol.RespTeamCall {
	var args struct {
		Agent string `json:"agent"`
		Task  string `json:"task"`
	}
	if err := json.Unmarshal(req.Args, &args); err != nil {
		return protocol.RespTeamCall{ToolError: `delegate expects {"agent": "<teammate name>", "task": "<what they should do>"}`}
	}
	args.Agent, args.Task = strings.TrimSpace(args.Agent), strings.TrimSpace(args.Task)
	if args.Agent == "" || args.Task == "" {
		return protocol.RespTeamCall{ToolError: "both agent and task are required"}
	}
	agentID := s.resolveAgentByName(ctx, ref.userID, args.Agent)
	if agentID != "" && agentID == ref.agentID {
		return protocol.RespTeamCall{ToolError: "that's you — delegate hands work to a DIFFERENT teammate. Just do the task yourself."}
	}
	team := s.conversationTeam(ctx, ref.convID)
	delete(team, ref.agentID)
	if agentID == "" || !team[agentID] {
		roster := strings.Join(s.teamMemberNames(ctx, team), ", ")
		if roster == "" {
			roster = "(none — ask the user to @-mention other agents to add them)"
		}
		if agentID == "" {
			return protocol.RespTeamCall{ToolError: fmt.Sprintf("no teammate named %q — teammates in this conversation: %s", args.Agent, roster)}
		}
		return protocol.RespTeamCall{ToolError: fmt.Sprintf("%q exists but is not part of this conversation — you can only delegate to teammates already in the chat: %s. To bring in a new agent, ask the user to @-mention them.", args.Agent, roster)}
	}
	key := agentID + "\x00" + args.Task
	fresh, ok := s.teamTok.claimDelegation(req.Token, key)
	if !ok {
		return protocol.RespTeamCall{Error: "invalid or expired turn token"}
	}
	if !fresh {
		return protocol.RespTeamCall{Result: "already queued for @" + args.Agent}
	}
	if !s.convOrch.enqueue(ref.convID, planItem{agentID: agentID, subtask: args.Task}) {
		s.teamTok.releaseDelegation(req.Token, key)
		return protocol.RespTeamCall{ToolError: teamBudgetExhaustedMsg}
	}
	s.hub.EmitConversationNote(ref.userID, ref.convID, "plan", "🔁 委派给 @"+args.Agent+"："+args.Task)
	return protocol.RespTeamCall{Result: "queued for @" + args.Agent + " — they'll be woken with your task after the current stage completes"}
}

// teammateRoster lists the CALLER's teammates in this conversation (batch
// members + agents with a session here), excluding the caller itself, with
// description and declared skills. Agents outside the conversation are not
// listed — bringing in a new agent is the user's call (@-mention).
func (s *Server) teammateRoster(ctx context.Context, ref teamTurnRef) string {
	team := s.conversationTeam(ctx, ref.convID)
	delete(team, ref.agentID)
	if len(team) == 0 {
		// Remind the caller who it is — an agent reading its own "@name" in
		// the message otherwise concludes that agent "isn't in the chat".
		if ref.agentID != "" {
			var name string
			_ = s.db.QueryRowContext(ctx, `SELECT name FROM agents WHERE id = ?`, ref.agentID).Scan(&name)
			if name != "" {
				return fmt.Sprintf("(no OTHER teammates in this conversation — %q is YOU, so @%s tasks are yours to do yourself; ask the user to @-mention other agents to add them)", name, name)
			}
		}
		return "(no teammates in this conversation — ask the user to @-mention other agents to add them)"
	}
	type mate struct{ name, desc, caps string }
	mates := make([]mate, 0, len(team))
	for id := range team {
		var m mate
		if s.db.QueryRowContext(ctx, `
			SELECT name, COALESCE(description,''), COALESCE(capabilities,'[]') FROM agents
			WHERE id = ?`, id).Scan(&m.name, &m.desc, &m.caps) != nil {
			continue
		}
		mates = append(mates, m)
	}
	sort.Slice(mates, func(i, j int) bool { return mates[i].name < mates[j].name })
	var b strings.Builder
	for _, m := range mates {
		if m.desc == "" {
			m.desc = "(no description)"
		}
		fmt.Fprintf(&b, "- %s: %s", m.name, m.desc)
		if skills := capabilityList(m.caps); skills != "" {
			fmt.Fprintf(&b, " [skills: %s]", skills)
		}
		b.WriteByte('\n')
	}
	if b.Len() == 0 {
		return "(no teammates in this conversation — ask the user to @-mention other agents to add them)"
	}
	return strings.TrimRight(b.String(), "\n")
}

// teamMemberNames resolves a set of member agent ids to their names, sorted.
func (s *Server) teamMemberNames(ctx context.Context, team map[string]bool) []string {
	names := make([]string, 0, len(team))
	for id := range team {
		var n string
		if s.db.QueryRowContext(ctx, `SELECT name FROM agents WHERE id = ?`, id).Scan(&n) == nil && n != "" {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	return names
}

// capabilityList renders the agents.capabilities JSON array as a comma list
// of skill names; marketplace ids like "code-review@some-marketplace" are
// shown as their plugin name.
func capabilityList(raw string) string {
	var ids []string
	if json.Unmarshal([]byte(raw), &ids) != nil || len(ids) == 0 {
		return ""
	}
	names := make([]string, 0, len(ids))
	for _, id := range ids {
		if i := strings.IndexByte(id, '@'); i > 0 {
			id = id[:i]
		}
		if id != "" {
			names = append(names, id)
		}
	}
	return strings.Join(names, ", ")
}
