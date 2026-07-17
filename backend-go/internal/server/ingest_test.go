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

// ingest POSTs body to handleIngestTask and returns the recorder.
func ingest(s *Server, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/api/ingest/tasks", strings.NewReader(body))
	w := httptest.NewRecorder()
	s.handleIngestTask(w, r)
	return w
}

// TestIngestTask exercises the public, unauthenticated task-ingest endpoint:
// a happy path (type/content/agent-by-name/reviewer-by-email) plus the
// required-field and resolution failures.
func TestIngestTask(t *testing.T) {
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
	mustExec(`INSERT INTO users (id, email, oauth_sub, name) VALUES
		('u-alice', 'alice@x', 'local:alice@x', 'Alice')`)
	mustExec(`INSERT INTO agents (id, user_id, name, visibility) VALUES
		('a-bug', 'u-alice', 'bug-fixer', 'private')`)

	// Happy path: unrecognised content (no alert_name) falls back to type as
	// title and pretty-printed JSON as description; agent resolves by name,
	// reviewer by email (and becomes owner).
	w := ingest(s, `{"type":"alert","content":{"host":"web-1","msg":"500"},"agent":"bug-fixer","reviewer":"alice@x","priority":"high"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: code = %d, body = %s", w.Code, w.Body.String())
	}
	var resp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.ID == "" {
		t.Fatalf("bad create response: %s", w.Body.String())
	}
	var typ, title, desc, status, userID, reviewerID, agentID string
	row := conn.QueryRow(`SELECT type, title, description, status, user_id, reviewer_id, assigned_agent_id FROM tasks WHERE id = ?`, resp.ID)
	if err := row.Scan(&typ, &title, &desc, &status, &userID, &reviewerID, &agentID); err != nil {
		t.Fatalf("scan task: %v", err)
	}
	if typ != "alert" || title != "alert" {
		t.Fatalf("type/title = %q/%q, want alert/alert", typ, title)
	}
	if status != "todo" {
		t.Fatalf("status = %q, want todo", status)
	}
	if userID != "u-alice" || reviewerID != "u-alice" {
		t.Fatalf("owner/reviewer = %q/%q, want u-alice/u-alice", userID, reviewerID)
	}
	if agentID != "a-bug" {
		t.Fatalf("agent = %q, want a-bug", agentID)
	}
	for _, want := range []string{"web-1", "500"} {
		if !strings.Contains(desc, want) {
			t.Fatalf("description missing %q: %s", want, desc)
		}
	}

	// Failure cases: error key + status code.
	cases := []struct {
		name string
		body string
		code int
		key  string
	}{
		{"missing type", `{"agent":"bug-fixer","reviewer":"alice@x"}`, 400, "missing_type"},
		{"bad priority", `{"type":"alert","agent":"bug-fixer","reviewer":"alice@x","priority":"urgent"}`, 400, "invalid_priority"},
		{"missing reviewer", `{"type":"alert","agent":"bug-fixer"}`, 400, "missing_reviewer"},
		{"unknown reviewer", `{"type":"alert","agent":"bug-fixer","reviewer":"nobody@x"}`, 400, "invalid_reviewer"},
		{"missing agent", `{"type":"alert","reviewer":"alice@x"}`, 400, "missing_agent"},
		{"unknown agent", `{"type":"alert","agent":"ghost","reviewer":"alice@x"}`, 404, "agent_not_found"},
		{"bad json", `{`, 400, "bad_json"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := ingest(s, c.body)
			if w.Code != c.code {
				t.Fatalf("code = %d, want %d (body %s)", w.Code, c.code, w.Body.String())
			}
			var e struct {
				Error string `json:"error"`
			}
			_ = json.Unmarshal(w.Body.Bytes(), &e)
			if e.Error != c.key {
				t.Fatalf("error = %q, want %q", e.Error, c.key)
			}
		})
	}
}

// TestIngestAlertParsing proves a type:"alert" payload is parsed into a
// severity-prefixed title and a markdown brief (which becomes the prompt),
// rather than dumped as raw JSON.
func TestIngestAlertParsing(t *testing.T) {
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
	mustExec(`INSERT INTO users (id, email, oauth_sub, name) VALUES ('u-a', 'a@x', 'local:a@x', 'A')`)
	mustExec(`INSERT INTO agents (id, user_id, name, visibility) VALUES ('ag', 'u-a', 'sre', 'private')`)

	body := `{
	  "type": "alert",
	  "agent": "sre",
	  "reviewer": "a@x",
	  "content": {
	    "alert_id": "cfbe0580-bce6-40a8-bac5-598531b92176",
	    "alert": {
	      "alert_name": "SDS APIs Response Status alert",
	      "alert_time": "2026-06-22T05:47:17.158196Z",
	      "severity": "p2",
	      "team": "sp",
	      "source": "grafana",
	      "env": "prod",
	      "geo_location": "us",
	      "sop_id": "1973586370"
	    },
	    "report_url": "https://support.example.com/#/admin/alertReports/cfbe0580",
	    "analysis_summary": {
	      "text": "SDS API server errors across Azure credentials endpoint.",
	      "conclusion_status": "investigate",
	      "conclusion_actions": ["Contact UIC backend team"]
	    },
	    "error_analysis": {
	      "time_span": "2026-06-22 04:48 ~ 05:41 UTC",
	      "total_records": 100,
	      "total_traces": 63,
	      "cluster_count": 37,
	      "issues": [
	        {"title": "HTTP 500 on /computers/{id}", "count": 41, "pct": 41, "trace_count": 39}
	      ]
	    }
	  }
	}`
	w := ingest(s, body)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: code = %d, body = %s", w.Code, w.Body.String())
	}
	var resp struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)

	var typ, title, desc string
	if err := conn.QueryRow(`SELECT type, title, description FROM tasks WHERE id = ?`, resp.ID).
		Scan(&typ, &title, &desc); err != nil {
		t.Fatalf("scan task: %v", err)
	}
	if typ != "alert" {
		t.Fatalf("type = %q, want alert", typ)
	}
	if title != "[P2] SDS APIs Response Status alert" {
		t.Fatalf("title = %q", title)
	}
	// The description (== prompt body) carries the structured brief.
	for _, want := range []string{
		"**Severity:** P2", "**Team:** sp", "**Env:** prod",
		"## Summary", "SDS API server errors",
		"**Conclusion:** investigate", "Contact UIC backend team",
		"## Error analysis", "**Time span:** 2026-06-22 04:48 ~ 05:41 UTC",
		"**Records:** 100", "**Traces:** 63",
		"HTTP 500 on /computers/{id}", "41%", "39 traces",
		"## Links", "report_url", "1973586370",
	} {
		// "report_url" is the value's substring; assert the URL host instead.
		if want == "report_url" {
			want = "support.example.com"
		}
		if !strings.Contains(desc, want) {
			t.Fatalf("description missing %q\n---\n%s", want, desc)
		}
	}
}
