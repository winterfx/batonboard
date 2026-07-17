package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/winterfx/batonboard/backend-go/internal/config"
	"github.com/winterfx/batonboard/backend-go/internal/db"
	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

func TestTeamTokens(t *testing.T) {
	tt := newTeamTokens()
	tok := tt.mint(teamTurnRef{convID: "c1", userID: "u1", agentID: "a1", turnID: "t1"})
	if tok == "" {
		t.Fatal("mint returned empty token")
	}
	ref, ok := tt.ref(tok)
	if !ok || ref.convID != "c1" || ref.userID != "u1" || ref.agentID != "a1" || ref.turnID != "t1" {
		t.Fatalf("ref mismatch: %+v ok=%v", ref, ok)
	}
	if _, ok := tt.ref("nope"); ok {
		t.Fatal("unknown token resolved")
	}

	// 同一 turn 重复委派去重。
	fresh, ok := tt.claimDelegation(tok, "a2\x00do x")
	if !ok || !fresh {
		t.Fatalf("first claim: fresh=%v ok=%v", fresh, ok)
	}
	fresh, ok = tt.claimDelegation(tok, "a2\x00do x")
	if !ok || fresh {
		t.Fatalf("dup claim should not be fresh: fresh=%v ok=%v", fresh, ok)
	}

	// 释放已声明的委派，后续可以重新声明。
	tt.releaseDelegation(tok, "a2\x00do x")
	fresh, ok = tt.claimDelegation(tok, "a2\x00do x")
	if !ok || !fresh {
		t.Fatalf("after release, claim should be fresh: fresh=%v ok=%v", fresh, ok)
	}

	// turn 结束后 token 失效。
	tt.revokeTurn("t1")
	if _, ok := tt.ref(tok); ok {
		t.Fatal("revoked token still resolves")
	}
	if _, ok := tt.claimDelegation(tok, "k"); ok {
		t.Fatal("revoked token still claims")
	}
}

func TestHandleTeamCallDelegate(t *testing.T) {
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
	mustExec(`INSERT INTO agents (id, user_id, name, description, visibility, capabilities) VALUES
		('rv','u1','reviewer','reviews code','private','["code-review@mp"]'),
		('cd','u1','coder','writes code','private','[]'),
		('ux','u1','designer','draws mockups','private','[]')`)
	mustExec(`INSERT INTO conversations (id, user_id, title, workspace_path) VALUES ('c1','u1','t','/ws')`)
	// reviewer 已在会话里跑过（有 session）→ 成员；coder 在当前批次的计划里 →
	// 成员；designer 存在但从未被 @ 进会话 → 非成员。
	mustExec(`INSERT INTO conversation_agent_sessions (conversation_id, agent_id, session_id) VALUES ('c1','rv','sess-1')`)

	if !s.convOrch.reserve("c1", "u1", "/ws", "m1") {
		t.Fatal("reserve failed")
	}
	s.convOrch.setStages("c1", []stage{{planItem{agentID: "cd", subtask: "plan work"}}})
	tok := s.teamTok.mint(teamTurnRef{convID: "c1", userID: "u1", agentID: "", turnID: "t1"})

	call := func(tool, args string) protocol.RespTeamCall {
		return s.handleTeamCall("u1", protocol.ReqTeamCall{Token: tok, Tool: tool, Args: json.RawMessage(args)})
	}

	// 未知 agent 名 → ToolError 携带成员 roster，模型可在同 turn 纠正。
	r := call("delegate", `{"agent":"reviwer","task":"check auth.go"}`)
	if r.ToolError == "" || !strings.Contains(r.ToolError, "reviewer") {
		t.Fatalf("want roster-bearing tool error, got %+v", r)
	}

	// 存在但不在会话里的 agent → ToolError，且不入队。
	r = call("delegate", `{"agent":"designer","task":"draw it"}`)
	if r.ToolError == "" || !strings.Contains(r.ToolError, "not part of this conversation") {
		t.Fatalf("want non-member tool error, got %+v", r)
	}

	// 委派给自己 → ToolError。
	tokRV := s.teamTok.mint(teamTurnRef{convID: "c1", userID: "u1", agentID: "rv", turnID: "t2"})
	if r := s.handleTeamCall("u1", protocol.ReqTeamCall{
		Token: tokRV, Tool: "delegate",
		Args: json.RawMessage(`{"agent":"reviewer","task":"loop"}`),
	}); r.ToolError == "" || !strings.Contains(r.ToolError, "you") {
		t.Fatalf("want self-delegate tool error, got %+v", r)
	}

	// 正确委派（成员）→ 成功 + 批次里多一个 stage（基线 1 个计划 stage）。
	r = call("delegate", `{"agent":"reviewer","task":"check auth.go"}`)
	if r.Result == "" || r.ToolError != "" || r.Error != "" {
		t.Fatalf("want success, got %+v", r)
	}
	if got := len(s.convOrch.batches["c1"].stages); got != 2 {
		t.Fatalf("want 2 stages (plan + delegated), got %d", got)
	}

	// 一模一样的重复调用 → 去重，不再入队。
	r = call("delegate", `{"agent":"reviewer","task":"check auth.go"}`)
	if !strings.Contains(r.Result, "already") {
		t.Fatalf("want dedupe answer, got %+v", r)
	}
	if got := len(s.convOrch.batches["c1"].stages); got != 2 {
		t.Fatalf("dedupe still enqueued: %d stages", got)
	}

	// 预算耗尽（maxDynamicTurns=4）→ ToolError 引导收尾。
	for i := 0; i < maxDynamicTurns; i++ {
		call("delegate", fmt.Sprintf(`{"agent":"reviewer","task":"task %d"}`, i))
	}
	r = call("delegate", `{"agent":"reviewer","task":"one too many"}`)
	if r.ToolError == "" || !strings.Contains(r.ToolError, "budget") {
		t.Fatalf("want budget-containing tool error, got %+v", r)
	}

	// 同一个超预算的委派，重试应该仍返回预算错误（不是"已入队"）。
	r = call("delegate", `{"agent":"reviewer","task":"one too many"}`)
	if r.ToolError == "" || !strings.Contains(r.ToolError, "budget") {
		t.Fatalf("retry of over-budget delegation should still return budget error, got %+v", r)
	}
	if r.Result != "" {
		t.Fatalf("retry should not return Result, got %+v", r)
	}

	// 坏 token / 用户不匹配 → 通道错误。
	if r := s.handleTeamCall("u1", protocol.ReqTeamCall{Token: "bad", Tool: "delegate"}); r.Error == "" {
		t.Fatalf("want token error, got %+v", r)
	}
	if r := s.handleTeamCall("other-user", protocol.ReqTeamCall{Token: tok, Tool: "delegate"}); r.Error == "" {
		t.Fatalf("want user-mismatch error, got %+v", r)
	}

	// list_teammates → 只列会话成员（session 的 reviewer + 批次里的 coder），
	// 带描述与 skills；非成员 designer 不出现。
	r = call("list_teammates", ``)
	for _, want := range []string{"reviewer", "reviews code", "[skills: code-review]", "coder"} {
		if !strings.Contains(r.Result, want) {
			t.Fatalf("roster missing %q: %+v", want, r)
		}
	}
	if strings.Contains(r.Result, "designer") {
		t.Fatalf("roster leaked non-member: %+v", r)
	}

	// 从 reviewer 自己的 turn 看 roster → 排除自己，只剩 coder。
	rr := s.handleTeamCall("u1", protocol.ReqTeamCall{Token: tokRV, Tool: "list_teammates"})
	if strings.Contains(rr.Result, "reviewer") || !strings.Contains(rr.Result, "coder") {
		t.Fatalf("self-excluded roster wrong: %+v", rr)
	}
}

// TestDispatchConvTurnRevokesTokenOnSendFailure covers finding 2 of the
// final-review: dispatchConvTurn must not leave a minted token stranded when
// SendToRuntime fails after pickOnlineRuntime found a (DB-only) runtime — no
// terminal event will ever arrive for that turn, so nothing else would ever
// call revokeTurn.
func TestDispatchConvTurnRevokesTokenOnSendFailure(t *testing.T) {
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
	mustExec(`INSERT INTO conversations (id, user_id, title, workspace_path) VALUES ('c1','u1','t','/ws')`)
	// A runtime row marked online in the DB, but with no live WS connection
	// registered in s.hub — pickOnlineRuntime finds it, but SendToRuntime then
	// fails with ErrRuntimeOffline, exercising the send-error abort branch.
	mustExec(`INSERT INTO runtimes (id, user_id, name, status, last_seen_at) VALUES ('rt1','u1','box','online','2026-01-01T00:00:00Z')`)

	if !s.convOrch.reserve("c1", "u1", "/ws", "m1") {
		t.Fatal("reserve failed")
	}
	const turnID = "t1"
	s.dispatchConvTurn(context.Background(), "c1", s.convOrch.batches["c1"], "m1", planItem{agentID: "", subtask: "do x"}, turnID)

	// The batch should have been aborted (cleared) by the send failure.
	if _, ok := s.convOrch.batches["c1"]; ok {
		t.Fatal("batch should be aborted after SendToRuntime failure")
	}
	// The token minted for this turn must be revoked, not stranded forever.
	if got := len(s.teamTok.byToken); got != 0 {
		t.Fatalf("want 0 live tokens after send failure, got %d", got)
	}
}
