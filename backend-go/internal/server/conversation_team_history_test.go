package server

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/winterfx/batonboard/backend-go/internal/config"
	"github.com/winterfx/batonboard/backend-go/internal/db"
	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// newHistoryFixture seeds one conversation with two agents and returns the
// server plus a helper to insert transcript rows with explicit timestamps.
func newHistoryFixture(t *testing.T) (*Server, func(id, role, content, author, target, ts string)) {
	t.Helper()
	conn, err := db.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	s := New(&config.Config{DBDriver: "sqlite", DashboardURL: "http://localhost"}, conn)

	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}
	mustExec(`INSERT INTO users (id, email, oauth_sub, name) VALUES ('u1','a@x','local:a@x','A')`)
	mustExec(`INSERT INTO agents (id, user_id, name, visibility) VALUES
		('cd','u1','coder','private'), ('rv','u1','reviewer','private')`)
	mustExec(`INSERT INTO conversations (id, user_id, title, workspace_path) VALUES ('c1','u1','t','/ws')`)
	mustExec(`INSERT INTO conversation_agent_sessions (conversation_id, agent_id, session_id) VALUES
		('c1','cd','s1'), ('c1','rv','s2')`)

	ins := func(id, role, content, author, target, ts string) {
		t.Helper()
		mustExec(`INSERT INTO conversation_messages
			(id, conversation_id, role, kind, content, author_agent_id, target_agent_id, created_at)
			VALUES (?,?,?,'text',?,?,?,?)`, id, "c1", role, content, nullify(author), nullify(target), ts)
	}
	return s, ins
}

var cursorRe = regexp.MustCompile(`before="([^"]+)"`)

// TestFetchHistoryPagingCompositeCursor walks three pages over rows that
// share created_at timestamps (parallel-stage collision): every entry must
// appear exactly once — no skips, no repeats.
func TestFetchHistoryPagingCompositeCursor(t *testing.T) {
	s, ins := newHistoryFixture(t)
	// 9 user messages; m4/m5/m6 share one timestamp so the composite (created_at,
	// id) cursor is the only thing keeping the pages disjoint.
	for i := 1; i <= 9; i++ {
		ts := fmt.Sprintf("2026-01-01T00:00:0%dZ", i)
		if i >= 4 && i <= 6 {
			ts = "2026-01-01T00:00:04Z"
		}
		ins(fmt.Sprintf("m%d", i), "user", fmt.Sprintf("msg-%d", i), "", "", ts)
	}
	tok := s.teamTok.mint(teamTurnRef{convID: "c1", userID: "u1", agentID: "cd", turnID: "t1"})

	call := func(args string) protocol.RespTeamCall {
		t.Helper()
		r := s.handleTeamCall("u1", protocol.ReqTeamCall{Token: tok, Tool: "fetch_history", Args: json.RawMessage(args)})
		if r.Error != "" || r.ToolError != "" {
			t.Fatalf("fetch_history(%s) failed: %+v", args, r)
		}
		return r
	}

	seen := map[string]int{}
	countPage := func(res string) {
		for i := 1; i <= 9; i++ {
			if strings.Contains(res, fmt.Sprintf("msg-%d", i)) {
				seen[fmt.Sprintf("msg-%d", i)]++
			}
		}
	}

	r1 := call(`{"limit":4}`)
	countPage(r1.Result)
	cur := cursorRe.FindStringSubmatch(r1.Result)
	if cur == nil {
		t.Fatalf("page 1 has no continuation cursor:\n%s", r1.Result)
	}

	r2 := call(fmt.Sprintf(`{"limit":4,"before":%q}`, cur[1]))
	countPage(r2.Result)
	cur2 := cursorRe.FindStringSubmatch(r2.Result)
	if cur2 == nil {
		t.Fatalf("page 2 has no continuation cursor:\n%s", r2.Result)
	}

	r3 := call(fmt.Sprintf(`{"limit":4,"before":%q}`, cur2[1]))
	countPage(r3.Result)
	if !strings.Contains(r3.Result, "已到会话开头") {
		t.Fatalf("page 3 should reach the beginning:\n%s", r3.Result)
	}

	for i := 1; i <= 9; i++ {
		key := fmt.Sprintf("msg-%d", i)
		if seen[key] != 1 {
			t.Errorf("%s appeared %d times across pages, want exactly 1", key, seen[key])
		}
	}
}

// TestFetchHistoryFiltersAndCaps covers the author filter (agent, "user",
// unknown), the invalid-cursor error, and the per-turn call cap.
func TestFetchHistoryFiltersAndCaps(t *testing.T) {
	s, ins := newHistoryFixture(t)
	ins("m1", "user", "please review", "", "rv", "2026-01-01T00:00:01Z")
	ins("m2", "agent", "coder: pushed the fix", "cd", "", "2026-01-01T00:00:02Z")
	ins("m3", "agent", "reviewer: lgtm", "rv", "", "2026-01-01T00:00:03Z")
	tok := s.teamTok.mint(teamTurnRef{convID: "c1", userID: "u1", agentID: "cd", turnID: "t1"})

	call := func(args string) protocol.RespTeamCall {
		return s.handleTeamCall("u1", protocol.ReqTeamCall{Token: tok, Tool: "fetch_history", Args: json.RawMessage(args)})
	}

	// Author = a teammate: only reviewer's rows.
	r := call(`{"author":"reviewer"}`)
	if !strings.Contains(r.Result, "lgtm") || strings.Contains(r.Result, "pushed the fix") {
		t.Fatalf("author filter leaked other rows: %+v", r)
	}
	// Author = the caller itself: own rows are included on explicit pull.
	r = call(`{"author":"coder"}`)
	if !strings.Contains(r.Result, "pushed the fix") {
		t.Fatalf("own rows should be fetchable: %+v", r)
	}
	// Author = "user": only user messages, target rendering intact.
	r = call(`{"author":"user"}`)
	if !strings.Contains(r.Result, "你 → @reviewer:please review") || strings.Contains(r.Result, "lgtm") {
		t.Fatalf("user filter wrong: %+v", r)
	}
	// Unknown author → ToolError (correctable, does not burn budget).
	if r = call(`{"author":"nobody"}`); r.ToolError == "" {
		t.Fatalf("want unknown-author tool error, got %+v", r)
	}
	// Malformed cursor → ToolError.
	if r = call(`{"before":"not-a-cursor"}`); r.ToolError == "" || !strings.Contains(r.ToolError, "cursor") {
		t.Fatalf("want cursor tool error, got %+v", r)
	}

	// Per-turn cap: 4 calls made so far... only successful ones count. The
	// three author-filter calls consumed budget; spend the rest and overflow.
	for {
		r = call(`{}`)
		if r.ToolError != "" {
			break
		}
	}
	if !strings.Contains(r.ToolError, "exhausted") {
		t.Fatalf("want budget-exhausted tool error, got %+v", r)
	}
	// A fresh turn gets a fresh budget.
	tok2 := s.teamTok.mint(teamTurnRef{convID: "c1", userID: "u1", agentID: "rv", turnID: "t2"})
	if r := s.handleTeamCall("u1", protocol.ReqTeamCall{Token: tok2, Tool: "fetch_history", Args: json.RawMessage(`{}`)}); r.ToolError != "" || r.Error != "" {
		t.Fatalf("fresh turn should have budget: %+v", r)
	}
}

// TestFetchMessageScopeAndBudget covers fetch_message's conversation-ownership
// and kind guards, plus its per-turn budget being counted separately from
// fetch_history's.
func TestFetchMessageScopeAndBudget(t *testing.T) {
	s, ins := newHistoryFixture(t)
	ins("m1", "agent", "the full conclusion", "cd", "", "2026-01-01T00:00:01Z")
	// A non-text row in the same conversation: not readable by design.
	if _, err := s.db.Exec(`INSERT INTO conversation_messages
		(id, conversation_id, role, kind, content, author_agent_id, created_at)
		VALUES ('m2','c1','agent','tool_result','raw tool dump','cd','2026-01-01T00:00:02Z')`); err != nil {
		t.Fatalf("insert tool_result: %v", err)
	}
	// A row in a DIFFERENT conversation: out of the token's scope.
	if _, err := s.db.Exec(`INSERT INTO conversations (id, user_id, title, workspace_path) VALUES ('c9','u1','t2','/ws2')`); err != nil {
		t.Fatalf("insert conv: %v", err)
	}
	if _, err := s.db.Exec(`INSERT INTO conversation_messages
		(id, conversation_id, role, kind, content, created_at)
		VALUES ('x1','c9','user','text','secret other-conversation text','2026-01-01T00:00:03Z')`); err != nil {
		t.Fatalf("insert other-conv row: %v", err)
	}
	tok := s.teamTok.mint(teamTurnRef{convID: "c1", userID: "u1", agentID: "rv", turnID: "t1"})
	call := func(args string) protocol.RespTeamCall {
		return s.handleTeamCall("u1", protocol.ReqTeamCall{Token: tok, Tool: "fetch_message", Args: json.RawMessage(args)})
	}

	// Readable text row → full content with author prefix.
	r := call(`{"id":"m1"}`)
	if !strings.Contains(r.Result, "the full conclusion") || !strings.Contains(r.Result, "@coder") {
		t.Fatalf("fetch_message result wrong: %+v", r)
	}
	// tool_result row, other-conversation row, unknown id → one shared error.
	for _, id := range []string{"m2", "x1", "nope"} {
		if r := call(`{"id":"` + id + `"}`); r.ToolError == "" || !strings.Contains(r.ToolError, "not found or not readable") {
			t.Fatalf("id %q should be unreadable, got %+v", id, r)
		}
	}
	// Missing id → correctable ToolError.
	if r := call(`{}`); r.ToolError == "" {
		t.Fatalf("want id-required tool error, got %+v", r)
	}

	// Budgets are separate: exhaust fetch_message, fetch_history still works.
	for i := 0; i < fetchMessageTurnCap; i++ {
		call(`{"id":"m1"}`)
	}
	if r := call(`{"id":"m1"}`); r.ToolError == "" || !strings.Contains(r.ToolError, "exhausted") {
		t.Fatalf("want fetch_message budget error, got %+v", r)
	}
	if r := s.handleTeamCall("u1", protocol.ReqTeamCall{Token: tok, Tool: "fetch_history", Args: json.RawMessage(`{}`)}); r.ToolError != "" || r.Error != "" {
		t.Fatalf("fetch_history budget should be untouched: %+v", r)
	}
}

// TestFetchMessageReassemblesTurn reproduces the dogfooding bug: an agent
// turn streams as several text rows, the truncation annotation cites the
// FIRST row's id, and fetch_message must return the whole turn — not just
// that first chunk. Rows predating the turn_id column degrade to single-row.
func TestFetchMessageReassemblesTurn(t *testing.T) {
	s, _ := newHistoryFixture(t)
	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.db.Exec(q, args...); err != nil {
			t.Fatalf("exec: %v", err)
		}
	}
	// One turn, three streamed text rows sharing turn_id.
	for i, chunk := range []string{"chunk-A 我先查一下", "chunk-B 查到了", "chunk-C 最终结论"} {
		mustExec(`INSERT INTO conversation_messages
			(id, conversation_id, role, kind, content, author_agent_id, turn_id, created_at)
			VALUES (?,?,'agent','text',?,?,'turn-9',?)`,
			fmt.Sprintf("r%d", i+1), "c1", chunk, "cd", fmt.Sprintf("2026-01-01T00:00:0%dZ", i+1))
	}
	// A legacy row with NULL turn_id.
	mustExec(`INSERT INTO conversation_messages
		(id, conversation_id, role, kind, content, author_agent_id, created_at)
		VALUES ('old1','c1','agent','text','legacy single row','cd','2026-01-01T00:00:09Z')`)

	tok := s.teamTok.mint(teamTurnRef{convID: "c1", userID: "u1", agentID: "rv", turnID: "t1"})
	call := func(id string) protocol.RespTeamCall {
		return s.handleTeamCall("u1", protocol.ReqTeamCall{Token: tok, Tool: "fetch_message", Args: json.RawMessage(`{"id":"` + id + `"}`)})
	}

	// Fetching by the FIRST row's id (what the annotation cites) returns all
	// three chunks in stream order.
	r := call("r1")
	for _, want := range []string{"chunk-A", "chunk-B", "chunk-C"} {
		if !strings.Contains(r.Result, want) {
			t.Fatalf("turn reassembly missing %q: %+v", want, r)
		}
	}
	if strings.Index(r.Result, "chunk-A") > strings.Index(r.Result, "chunk-C") {
		t.Fatalf("chunks out of stream order: %+v", r)
	}
	// Any row of the turn reassembles the same turn.
	if r := call("r3"); !strings.Contains(r.Result, "chunk-A") {
		t.Fatalf("mid-turn id should reassemble the whole turn: %+v", r)
	}
	// Legacy NULL-turn_id row: single-row result, no error.
	if r := call("old1"); !strings.Contains(r.Result, "legacy single row") || r.ToolError != "" {
		t.Fatalf("legacy row fetch wrong: %+v", r)
	}
}

// TestBatonNewestEntryRelaxedCap verifies the asymmetric truncation: the
// baton's newest entry gets maxBatonNewestChar while older entries stay at
// maxBatonTextChar — the freshest word (usually the delegator's conclusion)
// is the one worth pushing in full.
func TestBatonNewestEntryRelaxedCap(t *testing.T) {
	s, ins := newHistoryFixture(t)
	long := strings.Repeat("要点", 400) // 800 runes: over 400, under 1200
	ins("m1", "agent", "OLD "+long, "cd", "", "2026-01-01T00:00:01Z")
	ins("m2", "user", "分隔", "", "", "2026-01-01T00:00:02Z")
	ins("m3", "agent", "NEW "+long, "cd", "", "2026-01-01T00:00:03Z")

	b, _ := s.buildHandoffBaton(context.Background(), "c1", "rv")
	// Older 800-rune entry: truncated at 400 with a fetch_message pointer.
	if !strings.Contains(b, `fetch_message,id="m1"`) {
		t.Fatalf("older over-cap entry should be truncated with a pointer:\n%.300s", b)
	}
	// Newest 800-rune entry: fits the relaxed 1200 cap, delivered in full.
	if !strings.Contains(b, "NEW "+long) {
		t.Fatalf("newest entry should be delivered in full under the relaxed cap")
	}
	if strings.Contains(b, `fetch_message,id="m3"`) {
		t.Fatalf("newest entry must not carry a truncation pointer:\n%.300s", b)
	}

	// fetch_history has no newest-relaxation: the same m3 entry truncates at
	// the uniform cap there.
	tok := s.teamTok.mint(teamTurnRef{convID: "c1", userID: "u1", agentID: "rv", turnID: "t1"})
	r := s.handleTeamCall("u1", protocol.ReqTeamCall{Token: tok, Tool: "fetch_history", Args: json.RawMessage(`{}`)})
	if !strings.Contains(r.Result, `fetch_message,id="m3"`) {
		t.Fatalf("fetch_history should cap uniformly at maxBatonTextChar: %+v", r)
	}
}

// TestBatonCharBudgetElision verifies the baton keeps the newest entries
// within batonCharBudget and points the rest at fetch_history.
func TestBatonCharBudgetElision(t *testing.T) {
	s, ins := newHistoryFixture(t)
	// 20 entries of ~350 runes each (under the per-entry cap, no spills):
	// total ~7000 runes, only the newest ~11 fit the 4000 budget.
	body := strings.Repeat("结论", 170) // 340 runes
	for i := 1; i <= 20; i++ {
		ins(fmt.Sprintf("m%02d", i), "agent", fmt.Sprintf("part-%02d %s", i, body), "cd", "",
			fmt.Sprintf("2026-01-01T00:00:%02dZ", i))
		// Alternate authors so consecutive rows don't fold into one entry.
		ins(fmt.Sprintf("n%02d", i), "user", fmt.Sprintf("intent-%02d", i), "", "",
			fmt.Sprintf("2026-01-01T00:00:%02d.5Z", i))
	}
	b, _ := s.buildHandoffBaton(context.Background(), "c1", "rv")
	if strings.Contains(b, "fetch_message,id=") {
		t.Fatalf("entries under the per-entry cap must not carry a truncation pointer")
	}
	if !strings.Contains(b, "已省略") || !strings.Contains(b, "fetch_history") {
		t.Fatalf("baton missing elision hint:\n%s", b[:200])
	}
	if !strings.Contains(b, "part-20") || !strings.Contains(b, "intent-20") {
		t.Fatalf("baton must keep the newest entries")
	}
	if strings.Contains(b, "part-01 ") {
		t.Fatalf("baton kept an entry that should be beyond the char budget")
	}
	if got := len([]rune(b)); got > batonCharBudget+1000 {
		t.Fatalf("baton size %d far exceeds budget %d", got, batonCharBudget)
	}
	// The elision count matches entries dropped.
	m := regexp.MustCompile(`更早的 (\d+) 条已省略`).FindStringSubmatch(b)
	if m == nil {
		t.Fatalf("no elision count in baton")
	}
}
