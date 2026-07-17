package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/winterfx/batonboard/backend-go/internal/config"
	"github.com/winterfx/batonboard/backend-go/internal/db"
	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// TestBuildHandoffBaton verifies the catch-up a newly-@mentioned agent gets:
// other agents' intents + replies + touched files, while excluding its own
// history (already in its --resume session) and prior-to-its-last-turn rows.
func TestBuildHandoffBaton(t *testing.T) {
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
		('docs','u1','docs-agent','private'), ('be','u1','backend-agent','private')`)
	mustExec(`INSERT INTO conversations (id, user_id, title, workspace_path) VALUES ('c1','u1','t','/ws')`)

	// created_at is ordered by insertion via explicit timestamps so the test is
	// deterministic regardless of clock granularity.
	ins := func(id, role, kind, content, name, meta, target, author, ts string) {
		mustExec(`INSERT INTO conversation_messages
			(id, conversation_id, role, kind, content, name, meta, target_agent_id, author_agent_id, created_at)
			VALUES (?,?,?,?,?,?,?,?,?,?)`,
			id, "c1", role, kind, content, nullify(name), nullify(meta), nullify(target), nullify(author), ts)
	}
	// Turn 1: user → docs, docs replies + edits a file.
	ins("m1", "user", "text", "document the auth flow", "", "", "docs", "", "2026-01-01T00:00:01Z")
	ins("m2", "agent", "tool_use", "", "Write", `{"file_path":"/ws/docs/auth.md"}`, "", "docs", "2026-01-01T00:00:02Z")
	ins("m3", "agent", "text", "Added docs/auth.md. Note: auth.go has no rate limiting.", "", "", "", "docs", "2026-01-01T00:00:03Z")

	// Baton for backend-agent's FIRST turn → should include the whole docs turn.
	b, _ := s.buildHandoffBaton(context.Background(), "c1", "be")
	for _, want := range []string{"document the auth flow", "docs-agent", "auth.md", "rate limiting"} {
		if !strings.Contains(b, want) {
			t.Fatalf("baton missing %q:\n%s", want, b)
		}
	}
	if strings.Contains(b, "fetch_message,id=") {
		t.Fatalf("short entries should not carry a truncation pointer:\n%s", b)
	}

	// Now backend-agent replies (its turn). With no delivery cursor recorded
	// (legacy conversations), a subsequent baton falls back to the own-reply
	// anchor: it must NOT echo backend's own reply and drops the now-seen docs
	// turn.
	ins("m4", "agent", "text", "Added rate limiting to auth.go.", "", "", "", "be", "2026-01-01T00:00:04Z")
	b2, _ := s.buildHandoffBaton(context.Background(), "c1", "be")
	if strings.Contains(b2, "rate limiting to auth.go") {
		t.Fatalf("baton echoed agent's own reply:\n%s", b2)
	}
	if b2 != "" {
		t.Fatalf("expected empty baton (nothing new since backend's last turn), got:\n%s", b2)
	}

	// docs-agent, however, hasn't seen backend's reply → its baton should carry it.
	b3, _ := s.buildHandoffBaton(context.Background(), "c1", "docs")
	if !strings.Contains(b3, "rate limiting to auth.go") {
		t.Fatalf("docs baton should include backend's reply:\n%s", b3)
	}
}

// TestBatonCursorParallelStage reproduces the parallel-stage blind spot: two
// agents dispatched in the same stage, the sibling's reply lands BEFORE this
// agent's own reply. The old own-reply-timestamp anchor skipped that reply
// forever; the delivery cursor must surface it on the next turn.
func TestBatonCursorParallelStage(t *testing.T) {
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
	mustExec(`INSERT INTO users (id, email, oauth_sub, name) VALUES ('u4','d@x','local:d@x','D')`)
	mustExec(`INSERT INTO agents (id, user_id, name, visibility) VALUES
		('cx','u4','codex','private'), ('fb','u4','fable','private')`)
	mustExec(`INSERT INTO conversations (id, user_id, title, workspace_path) VALUES ('c4','u4','t','/ws')`)

	ins := func(id, role, content, author, ts string) {
		mustExec(`INSERT INTO conversation_messages
			(id, conversation_id, role, kind, content, author_agent_id, created_at)
			VALUES (?,?,?,'text',?,?,?)`, id, "c4", role, content, nullify(author), ts)
	}
	ctx := context.Background()

	// User fans out to both agents; fable's turn is dispatched while only the
	// user message exists.
	ins("q1", "user", "review the shadows", "", "2026-01-01T00:00:01Z")
	b1, cur1 := s.buildHandoffBaton(ctx, "c4", "fb")
	if !strings.Contains(b1, "review the shadows") {
		t.Fatalf("first baton missing the user message:\n%s", b1)
	}
	if cur1 != "2026-01-01T00:00:01Z" {
		t.Fatalf("cursor after first baton = %q, want the user message ts", cur1)
	}
	s.advanceBatonCursor(ctx, "c4", "fb", cur1)

	// Parallel stage interleaving: codex's reply is persisted BEFORE fable's.
	ins("q2", "agent", "codex: borders too heavy", "cx", "2026-01-01T00:00:02Z")
	ins("q3", "agent", "fable: tokens are the root cause", "fb", "2026-01-01T00:00:03Z")

	// Next fable turn: the baton must include codex's earlier-timestamped
	// reply (the old anchor — fable's own q3 — would have hidden it).
	b2, cur2 := s.buildHandoffBaton(ctx, "c4", "fb")
	if !strings.Contains(b2, "borders too heavy") {
		t.Fatalf("baton lost the sibling reply from the parallel stage:\n%s", b2)
	}
	if strings.Contains(b2, "tokens are the root cause") {
		t.Fatalf("baton echoed fable's own reply:\n%s", b2)
	}
	if strings.Contains(b2, "review the shadows") {
		t.Fatalf("baton re-delivered the already-seen user message:\n%s", b2)
	}
	s.advanceBatonCursor(ctx, "c4", "fb", cur2)

	// Once delivered, the gap is closed: the next baton is empty.
	b3, _ := s.buildHandoffBaton(ctx, "c4", "fb")
	if b3 != "" {
		t.Fatalf("expected empty baton after cursor advance, got:\n%s", b3)
	}

	// A failed dispatch never advances the cursor, so the same gap re-delivers:
	// codex's reply stays visible until fable's turn actually goes out.
	ins("q4", "agent", "codex: also the dialog widths", "cx", "2026-01-01T00:00:04Z")
	bFail, _ := s.buildHandoffBaton(ctx, "c4", "fb") // dispatch fails → no advance
	bRetry, _ := s.buildHandoffBaton(ctx, "c4", "fb")
	if !strings.Contains(bFail, "dialog widths") || !strings.Contains(bRetry, "dialog widths") {
		t.Fatalf("gap must re-deliver until dispatch succeeds:\nfirst:\n%s\nretry:\n%s", bFail, bRetry)
	}

	// Monotonic guard: a stale advance can't move the cursor backwards.
	_, curNow := s.buildHandoffBaton(ctx, "c4", "fb")
	s.advanceBatonCursor(ctx, "c4", "fb", curNow)
	s.advanceBatonCursor(ctx, "c4", "fb", "2026-01-01T00:00:01Z") // stale
	bAfter, _ := s.buildHandoffBaton(ctx, "c4", "fb")
	if bAfter != "" {
		t.Fatalf("stale advance rewound the cursor; baton re-delivered:\n%s", bAfter)
	}
}

func nullify(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// TestTouchedFiles tests the preference table for touchedFiles:
// 1. meta has locations + tool_kind=="edit" → basenames of ALL locations (ignores tool name)
// 2. meta has no locations, name is a file tool, file_path present → legacy single-basename
// 3. name is Bash → nil regardless of meta
func TestTouchedFiles(t *testing.T) {
	cases := []struct {
		name     string
		toolName string
		meta     string
		want     []string
	}{
		{
			name:     "locations + tool_kind edit → all basenames",
			toolName: "file_change",
			meta:     `{"tool_kind":"edit","locations":["a/b.ts","c.md"]}`,
			want:     []string{"b.ts", "c.md"},
		},
		{
			name:     "locations + tool_kind edit, named Write → still uses locations",
			toolName: "Write",
			meta:     `{"tool_kind":"edit","locations":["/ws/src/main.go","/ws/go.mod"],"input":{"file_path":"/ws/src/main.go"}}`,
			want:     []string{"main.go", "go.mod"},
		},
		{
			name:     "no locations, name Write, file_path set → legacy one basename",
			toolName: "Write",
			meta:     `{"input":{"file_path":"/workspace/x.go"}}`,
			want:     []string{"x.go"},
		},
		{
			name:     "no locations, name Edit, file_path set → legacy one basename",
			toolName: "Edit",
			meta:     `{"input":{"file_path":"/ws/pkg/foo.go"}}`,
			want:     []string{"foo.go"},
		},
		{
			name:     "Bash → nil",
			toolName: "Bash",
			meta:     `{"input":{"command":"go test ./..."}}`,
			want:     nil,
		},
		{
			name:     "tool_kind edit but empty locations → fall through to legacy",
			toolName: "Write",
			meta:     `{"tool_kind":"edit","locations":[],"input":{"file_path":"/ws/z.go"}}`,
			want:     []string{"z.go"},
		},
		{
			name:     "no meta → nil",
			toolName: "Write",
			meta:     "",
			want:     nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := touchedFiles(tc.toolName, tc.meta)
			if len(got) != len(tc.want) {
				t.Fatalf("touchedFiles(%q, ...) = %v, want %v", tc.toolName, got, tc.want)
			}
			for i, w := range tc.want {
				if got[i] != w {
					t.Errorf("touchedFiles(%q, ...)[%d] = %q, want %q", tc.toolName, i, got[i], w)
				}
			}
		})
	}
}

// TestBuildHandoffBatonWithLocations verifies that the baton picks up file
// basenames from enriched meta (locations + tool_kind) rather than only from
// the legacy Write/Edit name sniffing.
func TestBuildHandoffBatonWithLocations(t *testing.T) {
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
	mustExec(`INSERT INTO users (id, email, oauth_sub, name) VALUES ('u2','b@x','local:b@x','B')`)
	mustExec(`INSERT INTO agents (id, user_id, name, visibility) VALUES
		('a1','u2','alpha','private'), ('a2','u2','beta','private')`)
	mustExec(`INSERT INTO conversations (id, user_id, title, workspace_path) VALUES ('c2','u2','t','/ws')`)

	ins := func(id, role, kind, content, name, meta, target, author, ts string) {
		mustExec(`INSERT INTO conversation_messages
			(id, conversation_id, role, kind, content, name, meta, target_agent_id, author_agent_id, created_at)
			VALUES (?,?,?,?,?,?,?,?,?,?)`,
			id, "c2", role, kind, content, nullify(name), nullify(meta), nullify(target), nullify(author), ts)
	}

	// alpha edits two files via enriched meta (codex/new-claude style).
	ins("n1", "user", "text", "init the project", "", "", "a1", "", "2026-01-01T00:00:01Z")
	ins("n2", "agent", "tool_use", "", "file_change",
		`{"tool_kind":"edit","locations":["/ws/src/app.ts","/ws/tsconfig.json"]}`,
		"", "a1", "2026-01-01T00:00:02Z")
	ins("n3", "agent", "text", "Bootstrapped the project.", "", "", "", "a1", "2026-01-01T00:00:03Z")

	b, _ := s.buildHandoffBaton(context.Background(), "c2", "a2")
	for _, want := range []string{"app.ts", "tsconfig.json"} {
		if !strings.Contains(b, want) {
			t.Errorf("baton missing %q from locations-enriched meta:\n%s", want, b)
		}
	}
}

// TestHandoffBatonTruncationCitesFetchMessage verifies that an over-cap reply
// is truncated inline with a pointer to the fetch_message tool, and that the
// cited id actually returns the full text through the team-tool path.
func TestHandoffBatonTruncationCitesFetchMessage(t *testing.T) {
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
	mustExec(`INSERT INTO users (id, email, oauth_sub, name) VALUES ('u3','c@x','local:c@x','C')`)
	mustExec(`INSERT INTO agents (id, user_id, name, visibility) VALUES
		('a1','u3','alpha','private'), ('a2','u3','beta','private')`)
	mustExec(`INSERT INTO conversations (id, user_id, title, workspace_path) VALUES ('c3','u3','t','/ws')`)

	long := strings.Repeat("详细分析结论。", 200) // 1400 runes, well over the 400 cap
	mustExec(`INSERT INTO conversation_messages
		(id, conversation_id, role, kind, content, author_agent_id, created_at)
		VALUES ('p1','c3','agent','text',?,'a1','2026-01-01T00:00:01Z')`, long)

	b, _ := s.buildHandoffBaton(context.Background(), "c3", "a2")
	if !strings.Contains(b, `fetch_message,id="p1"`) {
		t.Fatalf("baton does not cite the source message id:\n%s", b)
	}
	if strings.Contains(b, long) {
		t.Error("baton inlined the full text despite being over the cap")
	}

	// The cited id round-trips: fetch_message returns the untruncated row.
	tok := s.teamTok.mint(teamTurnRef{convID: "c3", userID: "u3", agentID: "a2", turnID: "t1"})
	r := s.handleTeamCall("u3", protocol.ReqTeamCall{Token: tok, Tool: "fetch_message", Args: json.RawMessage(`{"id":"p1"}`)})
	if r.Error != "" || r.ToolError != "" {
		t.Fatalf("fetch_message failed: %+v", r)
	}
	if !strings.Contains(r.Result, long) {
		t.Fatalf("fetch_message did not return the full text (len %d)", len(r.Result))
	}
	if !strings.Contains(r.Result, "@alpha") {
		t.Fatalf("fetch_message result missing the author prefix: %.120s", r.Result)
	}
}
