package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/winterfx/batonboard/backend-go/internal/config"
	"github.com/winterfx/batonboard/backend-go/internal/db"
)

// TestNotifyTaskReview proves the global review notification: one POST to the
// configured team webhook, carrying an @mention for the task's single reviewer.
func TestNotifyTaskReview(t *testing.T) {
	conn, err := db.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	s := New(&config.Config{DBDriver: "sqlite", DashboardURL: "http://localhost"}, conn)

	var mu sync.Mutex
	var hits int
	var lastBody string
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		hits++
		lastBody = string(b)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(sink.Close)

	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}
	mustExec(`INSERT INTO users (id, email, oauth_sub, name) VALUES
		('u-owner', 'owner@x', 'local:owner@x', 'Owner'),
		('u-rev',   'alice@x', 'local:alice@x', 'Alice')`)
	// Created by u-owner, reviewed by Alice.
	mustExec(`INSERT INTO tasks (id, user_id, title, status, priority, reviewer_id) VALUES
		('t1', 'u-owner', 'review me', 'review', 'high', 'u-rev')`)

	// No global webhook configured yet → no send.
	s.notifyTaskReview("t1", "review me")
	mu.Lock()
	got := hits
	mu.Unlock()
	if got != 0 {
		t.Fatalf("no webhook configured: %d posts, want 0", got)
	}

	// Configure the global team webhook, then notify.
	if err := s.setAppSetting(context.Background(), appKeyTeamsWebhook, sink.URL); err != nil {
		t.Fatalf("set webhook: %v", err)
	}
	s.notifyTaskReview("t1", "review me")
	mu.Lock()
	got = hits
	body := lastBody
	mu.Unlock()
	if got != 1 {
		t.Fatalf("with webhook: %d posts, want 1", got)
	}
	// The reviewer (Alice) is @mentioned by name and email.
	for _, want := range []string{"Reviewers:", "mention", "Alice", "alice@x", "review me"} {
		if !strings.Contains(body, want) {
			t.Fatalf("card body missing %q\nbody: %s", want, body)
		}
	}
}

// TestTaskReviewerMentions checks the reviewer lookup returns the single
// reviewer, falling back to email when the reviewer has no name.
func TestTaskReviewerMentions(t *testing.T) {
	conn, err := db.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	s := New(&config.Config{DBDriver: "sqlite"}, conn)

	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}
	mustExec(`INSERT INTO users (id, email, oauth_sub, name) VALUES
		('u-owner', 'owner@x', 'local:owner@x', 'Owner'),
		('u-rev',   'bob@x',   'local:bob@x',   '')`)
	mustExec(`INSERT INTO tasks (id, user_id, title, status, reviewer_id) VALUES
		('t1', 'u-owner', 'x', 'review', 'u-rev')`)

	got := s.taskReviewerMentions(context.Background(), "t1")
	if len(got) != 1 {
		t.Fatalf("got %d mentions, want 1", len(got))
	}
	if got[0].Email != "bob@x" {
		t.Fatalf("email = %q, want bob@x", got[0].Email)
	}
	if got[0].Name != "bob@x" {
		t.Fatalf("name = %q, want bob@x (email fallback)", got[0].Name)
	}
}
