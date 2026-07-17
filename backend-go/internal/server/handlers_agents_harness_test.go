package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/winterfx/batonboard/backend-go/internal/config"
	"github.com/winterfx/batonboard/backend-go/internal/db"
)

// setupHarnessServer creates a Server backed by an in-memory SQLite DB,
// seeds a user + session, and returns the server and a bearer-auth helper.
func setupHarnessServer(t *testing.T) (s *Server, bearerToken string) {
	t.Helper()
	conn, err := db.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	if _, err := conn.Exec(`INSERT INTO users (id, email, oauth_sub, name) VALUES ('u1','alice@x','local:alice@x','Alice')`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	sessID := "test-session-harness"
	if _, err := conn.Exec(
		`INSERT INTO sessions (id, user_id, expires_at) VALUES (?, ?, ?)`,
		sessID, "u1", "2099-01-01T00:00:00Z",
	); err != nil {
		t.Fatalf("insert session: %v", err)
	}

	cfg := &config.Config{DBDriver: "sqlite", DashboardURL: "http://localhost"}
	s = New(cfg, conn)
	return s, sessID
}

// agentReq issues an authenticated request against the agent handlers.
func agentReq(t *testing.T, s *Server, method, path, body, bearer string) *httptest.ResponseRecorder {
	t.Helper()
	var bodyReader *strings.Reader
	if body != "" {
		bodyReader = strings.NewReader(body)
	} else {
		bodyReader = strings.NewReader("")
	}
	r := httptest.NewRequest(method, path, bodyReader)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+bearer)
	w := httptest.NewRecorder()
	s.Routes().ServeHTTP(w, r)
	return w
}

// TestHarnessCreateCodex verifies that creating an agent with harness=codex
// succeeds and the value is stored and returned correctly.
func TestHarnessCreateCodex(t *testing.T) {
	s, tok := setupHarnessServer(t)

	// Create agent with harness=codex.
	w := agentReq(t, s, http.MethodPost, "/api/agents",
		`{"name":"codex-agent","harness":"codex"}`, tok)
	if w.Code != http.StatusCreated {
		t.Fatalf("create codex agent: got %d, body=%s", w.Code, w.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("bad create response: %s", w.Body.String())
	}

	// List agents and find the codex agent.
	w2 := agentReq(t, s, http.MethodGet, "/api/agents", "", tok)
	if w2.Code != http.StatusOK {
		t.Fatalf("list agents: got %d, body=%s", w2.Code, w2.Body.String())
	}
	var agents []agentDTO
	if err := json.Unmarshal(w2.Body.Bytes(), &agents); err != nil {
		t.Fatalf("parse agents: %v", err)
	}
	var found *agentDTO
	for i := range agents {
		if agents[i].ID == created.ID {
			found = &agents[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("created agent %s not in list", created.ID)
	}
	if found.Harness != "codex" {
		t.Fatalf("harness = %q, want codex", found.Harness)
	}
}

// TestHarnessCreateInvalid verifies that an unknown harness value is rejected.
func TestHarnessCreateInvalid(t *testing.T) {
	s, tok := setupHarnessServer(t)

	w := agentReq(t, s, http.MethodPost, "/api/agents",
		`{"name":"bad-agent","harness":"gemini"}`, tok)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid harness: got %d, body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "invalid harness") {
		t.Fatalf("expected 'invalid harness' error, got: %s", w.Body.String())
	}
}

// TestHarnessCodexCapabilitiesAccepted verifies that codex agents can have capabilities
// and that they are persisted correctly.
func TestHarnessCodexCapabilitiesAccepted(t *testing.T) {
	s, tok := setupHarnessServer(t)

	// Create a codex agent with capabilities — must succeed.
	w := agentReq(t, s, http.MethodPost, "/api/agents",
		`{"name":"codex-caps","harness":"codex","capabilities":["x@y"]}`, tok)
	if w.Code != http.StatusCreated {
		t.Fatalf("codex+capabilities create: got %d, body=%s", w.Code, w.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("bad create response: %s", w.Body.String())
	}

	// Verify capabilities are persisted in the DB.
	var capsJSON string
	if err := s.db.QueryRow(`SELECT capabilities FROM agents WHERE id = ?`, created.ID).Scan(&capsJSON); err != nil {
		t.Fatalf("read capabilities: %v", err)
	}
	if !strings.Contains(capsJSON, "x@y") {
		t.Fatalf("capabilities not persisted, got: %s", capsJSON)
	}

	// Update with different capabilities — must also succeed.
	w2 := agentReq(t, s, http.MethodPatch, "/api/agents/"+created.ID,
		`{"name":"codex-caps","harness":"codex","capabilities":["a@b","c@d"]}`, tok)
	if w2.Code != http.StatusOK {
		t.Fatalf("codex+capabilities update: got %d, body=%s", w2.Code, w2.Body.String())
	}
	if err := s.db.QueryRow(`SELECT capabilities FROM agents WHERE id = ?`, created.ID).Scan(&capsJSON); err != nil {
		t.Fatalf("read capabilities after update: %v", err)
	}
	if !strings.Contains(capsJSON, "a@b") || !strings.Contains(capsJSON, "c@d") {
		t.Fatalf("updated capabilities not persisted, got: %s", capsJSON)
	}
}

// TestHarnessCodexSandboxRejected verifies that codex agents cannot have sandbox=true.
func TestHarnessCodexSandboxRejected(t *testing.T) {
	s, tok := setupHarnessServer(t)

	w := agentReq(t, s, http.MethodPost, "/api/agents",
		`{"name":"codex-sandbox","harness":"codex","sandbox":true}`, tok)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("codex+sandbox: got %d, body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "claude-only") {
		t.Fatalf("expected 'claude-only' error, got: %s", w.Body.String())
	}
}

// TestHarnessCodexSandboxForcedZero verifies that a codex agent stores
// sandbox=0 even when the caller OMITS the sandbox flag (which otherwise
// defaults to 1). Sandbox is claude-only, so a codex agent must never persist
// sandbox=1 — the create/update handlers force it to 0 for non-claude harnesses.
func TestHarnessCodexSandboxForcedZero(t *testing.T) {
	s, tok := setupHarnessServer(t)

	// Create a codex agent with NO sandbox field — default would be 1.
	w := agentReq(t, s, http.MethodPost, "/api/agents",
		`{"name":"codex-nosandbox","harness":"codex"}`, tok)
	if w.Code != http.StatusCreated {
		t.Fatalf("create codex agent: got %d, body=%s", w.Code, w.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("bad create response: %s", w.Body.String())
	}

	var sandbox int
	if err := s.db.QueryRow(`SELECT sandbox FROM agents WHERE id = ?`, created.ID).Scan(&sandbox); err != nil {
		t.Fatalf("read sandbox: %v", err)
	}
	if sandbox != 0 {
		t.Fatalf("codex agent stored sandbox=%d, want 0", sandbox)
	}

	// Update the same agent (still codex, still no sandbox) — must stay 0.
	w2 := agentReq(t, s, http.MethodPatch, "/api/agents/"+created.ID,
		`{"name":"codex-nosandbox","harness":"codex"}`, tok)
	if w2.Code != http.StatusOK {
		t.Fatalf("update codex agent: got %d, body=%s", w2.Code, w2.Body.String())
	}
	if err := s.db.QueryRow(`SELECT sandbox FROM agents WHERE id = ?`, created.ID).Scan(&sandbox); err != nil {
		t.Fatalf("read sandbox after update: %v", err)
	}
	if sandbox != 0 {
		t.Fatalf("codex agent stored sandbox=%d after update, want 0", sandbox)
	}
}

// TestHarnessEmptyDefaultsClaude verifies that omitting harness defaults to "claude".
func TestHarnessEmptyDefaultsClaude(t *testing.T) {
	s, tok := setupHarnessServer(t)

	w := agentReq(t, s, http.MethodPost, "/api/agents",
		`{"name":"default-claude-agent"}`, tok)
	if w.Code != http.StatusCreated {
		t.Fatalf("create default agent: got %d, body=%s", w.Code, w.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("bad create response: %s", w.Body.String())
	}

	w2 := agentReq(t, s, http.MethodGet, "/api/agents", "", tok)
	if w2.Code != http.StatusOK {
		t.Fatalf("list agents: got %d", w2.Code)
	}
	var agents []agentDTO
	if err := json.Unmarshal(w2.Body.Bytes(), &agents); err != nil {
		t.Fatalf("parse agents: %v", err)
	}
	var found *agentDTO
	for i := range agents {
		if agents[i].ID == created.ID {
			found = &agents[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("created agent %s not in list", created.ID)
	}
	if found.Harness != "claude" {
		t.Fatalf("harness = %q, want claude", found.Harness)
	}
}

// TestHarnessUpdateInvalidation verifies that changing the harness clears
// conversation_agent_sessions and task.agent_session_id, while a no-change
// update leaves them intact.
func TestHarnessUpdateInvalidation(t *testing.T) {
	s, tok := setupHarnessServer(t)
	conn := s.db

	// Seed an agent (claude by default), a conversation, and a task.
	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}
	mustExec(`INSERT INTO agents (id, user_id, name, visibility, harness) VALUES ('ag1','u1','the-agent','private','claude')`)
	mustExec(`INSERT INTO conversations (id, user_id, title, workspace_path) VALUES ('conv1','u1','t','/ws')`)
	mustExec(`INSERT INTO conversation_agent_sessions (conversation_id, agent_id, session_id) VALUES ('conv1','ag1','sess-abc')`)
	mustExec(`INSERT INTO tasks (id, user_id, title, status, assigned_agent_id, reviewer_id, agent_session_id)
		VALUES ('task1','u1','t','todo','ag1','u1','sess-abc')`)

	// Update that does NOT change harness — sessions must remain.
	w := agentReq(t, s, http.MethodPatch, "/api/agents/ag1",
		`{"name":"the-agent","harness":"claude"}`, tok)
	if w.Code != http.StatusOK {
		t.Fatalf("update (same harness): got %d, body=%s", w.Code, w.Body.String())
	}
	var sessID string
	if err := conn.QueryRow(`SELECT session_id FROM conversation_agent_sessions WHERE agent_id = 'ag1'`).Scan(&sessID); err != nil {
		t.Fatalf("session row should still exist after same-harness update: %v", err)
	}
	if sessID != "sess-abc" {
		t.Fatalf("session_id should be unchanged, got %q", sessID)
	}
	var taskSessID *string
	if err := conn.QueryRow(`SELECT agent_session_id FROM tasks WHERE id = 'task1'`).Scan(&taskSessID); err != nil {
		t.Fatalf("scan task: %v", err)
	}
	if taskSessID == nil || *taskSessID != "sess-abc" {
		t.Fatalf("task.agent_session_id should be unchanged, got %v", taskSessID)
	}

	// Update that CHANGES harness claude→codex — both rows must be cleared.
	w2 := agentReq(t, s, http.MethodPatch, "/api/agents/ag1",
		`{"name":"the-agent","harness":"codex"}`, tok)
	if w2.Code != http.StatusOK {
		t.Fatalf("update (change harness): got %d, body=%s", w2.Code, w2.Body.String())
	}

	// conversation_agent_sessions row must be deleted.
	var count int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM conversation_agent_sessions WHERE agent_id = 'ag1'`).Scan(&count); err != nil {
		t.Fatalf("count cas: %v", err)
	}
	if count != 0 {
		t.Fatalf("expected conversation_agent_sessions cleared, got %d rows", count)
	}

	// tasks.agent_session_id must be NULL.
	var nullableSess *string
	if err := conn.QueryRow(`SELECT agent_session_id FROM tasks WHERE id = 'task1'`).Scan(&nullableSess); err != nil {
		t.Fatalf("scan task after harness change: %v", err)
	}
	if nullableSess != nil {
		t.Fatalf("task.agent_session_id should be NULL, got %q", *nullableSess)
	}
}
