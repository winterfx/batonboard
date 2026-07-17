package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/winterfx/batonboard/backend-go/internal/config"
	"github.com/winterfx/batonboard/backend-go/internal/db"
)

func newTestService(t *testing.T) *Service {
	t.Helper()
	cfg := &config.Config{
		ServerURL:    "http://localhost:8787",
		DashboardURL: "http://localhost:5173",
	}
	conn, err := db.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return New(cfg, conn)
}

func TestUpsertUserIsIdempotent(t *testing.T) {
	s := newTestService(t)
	ctx := context.Background()

	u1, err := s.upsertUser(ctx, &identity{Sub: "sub-1", Email: "a@x.com", Name: "Alice"})
	if err != nil {
		t.Fatalf("first upsert: %v", err)
	}
	u2, err := s.upsertUser(ctx, &identity{Sub: "sub-1", Email: "a@x.com", Name: "Alice Renamed"})
	if err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	if u1.ID != u2.ID {
		t.Fatalf("user id changed across upserts: %s -> %s", u1.ID, u2.ID)
	}
	if u2.Name != "Alice Renamed" {
		t.Fatalf("name not refreshed: %q", u2.Name)
	}
}

// postJSON drives a handler with a JSON body and returns the recorder.
func postJSON(t *testing.T, h http.HandlerFunc, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	h(rec, req)
	return rec
}

func TestRegisterThenLogin(t *testing.T) {
	s := newTestService(t)

	// Register a new account.
	rec := postJSON(t, s.handleRegister, `{"email":"User@X.com","password":"hunter2pw","name":"U"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("register: expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	if c := rec.Result().Cookies(); len(c) == 0 || c[0].Name != sessionCookieName {
		t.Fatalf("register: expected a session cookie")
	}

	// Duplicate email (case-insensitive) → 409.
	rec = postJSON(t, s.handleRegister, `{"email":"user@x.com","password":"anotherpw1"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate register: expected 409, got %d", rec.Code)
	}

	// Too-short password → 400.
	rec = postJSON(t, s.handleRegister, `{"email":"new@x.com","password":"short"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("weak password: expected 400, got %d", rec.Code)
	}

	// Correct login.
	rec = postJSON(t, s.handleLogin, `{"email":"user@x.com","password":"hunter2pw"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("login: expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Wrong password → 401.
	rec = postJSON(t, s.handleLogin, `{"email":"user@x.com","password":"wrongwrong"}`)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad login: expected 401, got %d", rec.Code)
	}

	// Unknown email → 401 (not 404 — don't reveal existence).
	rec = postJSON(t, s.handleLogin, `{"email":"ghost@x.com","password":"whatever1"}`)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unknown email: expected 401, got %d", rec.Code)
	}
}

// A passwordless (dev-login) account must not be loginable via the password
// endpoint.
func TestLoginRejectsPasswordlessAccount(t *testing.T) {
	s := newTestService(t)
	if _, err := s.upsertUser(context.Background(), &identity{Sub: "dev:d@x.com", Email: "d@x.com", Name: "dev"}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	rec := postJSON(t, s.handleLogin, `{"email":"d@x.com","password":"anything1"}`)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for passwordless account, got %d", rec.Code)
	}
}

func TestRequireAuth(t *testing.T) {
	s := newTestService(t)
	user, err := s.upsertUser(context.Background(), &identity{Sub: "sub-2", Email: "b@x.com"})
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	sess, err := s.createSession(context.Background(), user.ID)
	if err != nil {
		t.Fatalf("createSession: %v", err)
	}

	called := false
	handler := s.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := UserFromContext(r.Context())
		if u == nil || u.ID != user.ID {
			t.Fatalf("user not injected")
		}
		called = true
		w.WriteHeader(http.StatusOK)
	}))

	// No cookie → 401.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/me", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}

	// Valid cookie → 200.
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sess})
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if !called {
		t.Fatalf("inner handler not called")
	}

	// Valid Bearer token (= session id) → 200. This is the browser-extension path.
	called = false
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/me", nil)
	req.Header.Set("Authorization", "Bearer "+sess)
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("bearer: expected 200, got %d", rec.Code)
	}
	if !called {
		t.Fatalf("bearer: inner handler not called")
	}

	// Garbage Bearer token → 401.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/me", nil)
	req.Header.Set("Authorization", "Bearer not-a-real-session")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad bearer: expected 401, got %d", rec.Code)
	}
}

// TestTokenLogin checks the extension login: it returns a usable token in the
// body (not a cookie), and that token authenticates via the Bearer header.
func TestTokenLogin(t *testing.T) {
	s := newTestService(t)

	rec := postJSON(t, s.handleRegister, `{"email":"ext@x.com","password":"hunter2pw","name":"Ext"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("register: expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Wrong password → 401, no token.
	rec = postJSON(t, s.handleTokenLogin, `{"email":"ext@x.com","password":"wrongwrong"}`)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad token login: expected 401, got %d", rec.Code)
	}

	// Correct login → 200 with a token, and no cookie is set.
	rec = postJSON(t, s.handleTokenLogin, `{"email":"ext@x.com","password":"hunter2pw"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("token login: expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	if c := rec.Result().Cookies(); len(c) != 0 {
		t.Fatalf("token login should not set a cookie, got %d", len(c))
	}
	var body struct {
		Token string `json:"token"`
		User  User   `json:"user"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decode token response: %v", err)
	}
	if body.Token == "" {
		t.Fatalf("token login: empty token")
	}
	if body.User.Email != "ext@x.com" {
		t.Fatalf("token login: unexpected user %q", body.User.Email)
	}

	// The returned token authenticates a protected request.
	handler := s.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	authRec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	req.Header.Set("Authorization", "Bearer "+body.Token)
	handler.ServeHTTP(authRec, req)
	if authRec.Code != http.StatusOK {
		t.Fatalf("token auth: expected 200, got %d", authRec.Code)
	}
}

func TestIsLocalRedirect(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"/", true},
		{"/dashboard", true},
		{"", false},
		{"//evil.com", false},
		{"http://evil.com", false},
		{"javascript:alert(1)", false},
	}
	for _, tc := range cases {
		if got := isLocalRedirect(tc.in); got != tc.want {
			t.Errorf("isLocalRedirect(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

// TestUpsertAdoptsSeededAdminEmail reproduces the desktop first-boot ordering:
// a previously-seeded admin row holds the local email with a `local:` sub, then
// the daemon's EnsureUser provisions the SAME email with a `dev:` sub. Email is
// UNIQUE, so a plain INSERT would fail with "UNIQUE constraint failed:
// users.email" and disable local agents + break /dev/login. upsertUser must
// instead adopt the existing row, leaving exactly one user that is still the
// (email-derived) admin.
func TestUpsertAdoptsSeededAdminEmail(t *testing.T) {
	s := newTestService(t)
	s.cfg.AdminEmail = "local@batonboard.app"
	ctx := context.Background()

	// Seed the admin row the way EnsureAdmin does when a bootstrap password is
	// configured (it's a no-op while adminPassword is empty): a `local:` sub on
	// the admin email.
	adminID := "seeded-admin-id"
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT INTO users (id, email, oauth_sub, name, password_hash) VALUES (?, ?, ?, ?, ?)`,
		adminID, "local@batonboard.app", "local:local@batonboard.app", "Admin", "unused-hash",
	); err != nil {
		t.Fatalf("seed admin row: %v", err)
	}

	// Daemon/dev-login provisioning with a different sub on the same email.
	u, err := s.EnsureUser(ctx, "dev:local@batonboard.app", "local@batonboard.app", "dev")
	if err != nil {
		t.Fatalf("EnsureUser after seeded admin row must not collide: %v", err)
	}
	if u.ID != adminID {
		t.Fatalf("adopted user id = %q, want the seeded admin row %q", u.ID, adminID)
	}
	if !s.isAdminEmail(u.Email) {
		t.Fatalf("adopted user should still be admin by email")
	}

	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM users WHERE email = ?`, "local@batonboard.app").Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 1 {
		t.Fatalf("user rows for email = %d, want 1 (adopted, not duplicated)", n)
	}

	// And /dev/login's later upsert (same dev: sub) keeps resolving the row.
	again, err := s.EnsureUser(ctx, "dev:local@batonboard.app", "local@batonboard.app", "dev")
	if err != nil || again.ID != adminID {
		t.Fatalf("repeat EnsureUser: id=%q err=%v, want stable %q", again.ID, err, adminID)
	}
}
