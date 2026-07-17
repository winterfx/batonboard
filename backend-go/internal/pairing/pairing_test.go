package pairing

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/winterfx/batonboard/backend-go/internal/auth"
	"github.com/winterfx/batonboard/backend-go/internal/config"
	"github.com/winterfx/batonboard/backend-go/internal/db"
)

type fixture struct {
	t      *testing.T
	cfg    *config.Config
	db     *sql.DB
	auth   *auth.Service
	pair   *Service
	router http.Handler
}

func newFixture(t *testing.T) *fixture {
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

	authSvc := auth.New(cfg, conn)
	pairSvc := New(cfg, conn, authSvc)

	r := chi.NewRouter()
	pairSvc.MountPublic(r)
	r.Group(func(r chi.Router) {
		r.Use(authSvc.RequireAuth)
		pairSvc.MountAuthed(r)
	})

	return &fixture{t: t, cfg: cfg, db: conn, auth: authSvc, pair: pairSvc, router: r}
}

// loginAs creates a user + session and returns the (userID, sessionID).
func (f *fixture) loginAs(email, sub string) (userID, sessID string) {
	f.t.Helper()
	// Use the db directly — auth.upsertUser/createSession are unexported.
	// Drive them through a tiny shim by hitting the auth pkg internals via
	// the SQL we know it would emit.
	userID = sub + "-" + email
	_, err := f.db.Exec(`INSERT INTO users (id, email, oauth_sub, name)
		VALUES (?, ?, ?, ?)`, userID, email, sub, "Test "+email)
	if err != nil {
		f.t.Fatalf("insert user: %v", err)
	}
	sessID = "sess-" + sub
	expires := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	_, err = f.db.Exec(`INSERT INTO sessions (id, user_id, expires_at)
		VALUES (?, ?, ?)`, sessID, userID, expires)
	if err != nil {
		f.t.Fatalf("insert session: %v", err)
	}
	return userID, sessID
}

func (f *fixture) do(method, path string, body any, sessID string) *httptest.ResponseRecorder {
	f.t.Helper()
	var rdr *bytes.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			f.t.Fatalf("marshal: %v", err)
		}
		rdr = bytes.NewReader(b)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rdr)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if sessID != "" {
		req.AddCookie(&http.Cookie{Name: "ot_session", Value: sessID})
	}
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	return rec
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v; body=%s", err, rec.Body.String())
	}
	return out
}

func TestPairingHappyPath(t *testing.T) {
	f := newFixture(t)
	userID, sess := f.loginAs("a@x.com", "sub-a")

	// 1) daemon starts pairing.
	rec := f.do(http.MethodPost, "/api/daemon/pairing/start", startReq{
		CallbackURL: "http://127.0.0.1:54321/callback",
		Hostname:    "macbook-pro",
		OS:          "darwin",
		Arch:        "arm64",
	}, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	start := decode[startResp](t, rec)
	if start.Code == "" || !strings.Contains(start.ApproveURL, start.Code) {
		t.Fatalf("bad start response: %+v", start)
	}

	// 2) SPA previews the code.
	rec = f.do(http.MethodGet, "/api/daemon/pairing/preview?code="+start.Code, nil, sess)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview: %d %s", rec.Code, rec.Body)
	}
	prev := decode[previewResp](t, rec)
	if prev.Hostname != "macbook-pro" || prev.OS != "darwin" || prev.Status != "pending" {
		t.Fatalf("bad preview: %+v", prev)
	}

	// 3) SPA approves.
	rec = f.do(http.MethodPost, "/api/daemon/pairing/approve", approveReq{
		Code:        start.Code,
		RuntimeName: "macbook-pro",
	}, sess)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body)
	}
	ap := decode[approveResp](t, rec)
	if !strings.HasPrefix(ap.CallbackURL, "http://127.0.0.1:54321/callback?code=") {
		t.Fatalf("bad callback: %s", ap.CallbackURL)
	}

	// 4) daemon claims.
	rec = f.do(http.MethodPost, "/api/daemon/pairing/claim", claimReq{Code: start.Code}, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("claim: %d %s", rec.Code, rec.Body)
	}
	cl := decode[claimResp](t, rec)
	if !strings.HasPrefix(cl.DaemonToken, tokenPrefix) {
		t.Fatalf("bad token: %s", cl.DaemonToken)
	}
	if cl.RuntimeID != ap.RuntimeID {
		t.Fatalf("runtime mismatch: %s vs %s", cl.RuntimeID, ap.RuntimeID)
	}

	// DB state checks.
	var runtimeOwner string
	if err := f.db.QueryRow(`SELECT user_id FROM runtimes WHERE id = ?`, cl.RuntimeID).Scan(&runtimeOwner); err != nil {
		t.Fatalf("load runtime: %v", err)
	}
	if runtimeOwner != userID {
		t.Fatalf("runtime owner = %s, want %s", runtimeOwner, userID)
	}

	var tokenCount int
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM daemon_tokens WHERE runtime_id = ?`, cl.RuntimeID).Scan(&tokenCount); err != nil {
		t.Fatalf("count tokens: %v", err)
	}
	if tokenCount != 1 {
		t.Fatalf("expected 1 token, got %d", tokenCount)
	}

	// Plaintext token should round-trip via LookupRuntimeByToken.
	rid, uid, ok, err := LookupRuntimeByToken(context.Background(), f.db, cl.DaemonToken)
	if err != nil || !ok {
		t.Fatalf("lookup token: err=%v ok=%v", err, ok)
	}
	if rid != cl.RuntimeID || uid != userID {
		t.Fatalf("token resolves wrong owner: rid=%s uid=%s", rid, uid)
	}

	// Pairing code should be consumed and not re-claimable.
	rec = f.do(http.MethodPost, "/api/daemon/pairing/claim", claimReq{Code: start.Code}, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("second claim: %d %s", rec.Code, rec.Body)
	}
}

func TestApproveRequiresAuth(t *testing.T) {
	f := newFixture(t)
	rec := f.do(http.MethodPost, "/api/daemon/pairing/start", startReq{
		CallbackURL: "http://127.0.0.1:5/callback",
	}, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	start := decode[startResp](t, rec)

	rec = f.do(http.MethodPost, "/api/daemon/pairing/approve", approveReq{Code: start.Code, RuntimeName: "r"}, "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestStartRejectsRemoteCallback(t *testing.T) {
	f := newFixture(t)
	rec := f.do(http.MethodPost, "/api/daemon/pairing/start", startReq{
		CallbackURL: "https://evil.example.com/callback",
	}, "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d %s", rec.Code, rec.Body)
	}
}

func TestPreviewExpired(t *testing.T) {
	f := newFixture(t)
	_, sess := f.loginAs("b@x.com", "sub-b")

	// Insert a code that's already expired.
	expired := time.Now().Add(-1 * time.Minute).UTC().Format(time.RFC3339)
	_, err := f.db.Exec(`INSERT INTO pairing_codes
		(code, status, callback_url, expires_at) VALUES (?, 'pending', 'http://127.0.0.1/cb', ?)`,
		"OLDCODE", expired)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	rec := f.do(http.MethodGet, "/api/daemon/pairing/preview?code=OLDCODE", nil, sess)
	if rec.Code != http.StatusGone {
		t.Fatalf("expected 410, got %d %s", rec.Code, rec.Body)
	}
}

func TestClaimRejectsUnapproved(t *testing.T) {
	f := newFixture(t)
	rec := f.do(http.MethodPost, "/api/daemon/pairing/start", startReq{
		CallbackURL: "http://127.0.0.1:9/cb",
	}, "")
	start := decode[startResp](t, rec)

	rec = f.do(http.MethodPost, "/api/daemon/pairing/claim", claimReq{Code: start.Code}, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on unapproved claim, got %d %s", rec.Code, rec.Body)
	}
}

func TestApproveRequiresPending(t *testing.T) {
	f := newFixture(t)
	_, sess := f.loginAs("c@x.com", "sub-c")

	rec := f.do(http.MethodPost, "/api/daemon/pairing/start", startReq{
		CallbackURL: "http://127.0.0.1:7/cb",
	}, "")
	start := decode[startResp](t, rec)

	// First approve OK.
	rec = f.do(http.MethodPost, "/api/daemon/pairing/approve", approveReq{
		Code: start.Code, RuntimeName: "rt",
	}, sess)
	if rec.Code != http.StatusOK {
		t.Fatalf("first approve: %d %s", rec.Code, rec.Body)
	}
	// Second approve must fail — code is already 'approved'.
	rec = f.do(http.MethodPost, "/api/daemon/pairing/approve", approveReq{
		Code: start.Code, RuntimeName: "rt",
	}, sess)
	if rec.Code != http.StatusConflict {
		t.Fatalf("second approve: %d %s", rec.Code, rec.Body)
	}
}

func TestIsLocalhostHTTP(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"http://127.0.0.1:54321/cb", true},
		{"http://localhost:54321/cb", true},
		{"http://[::1]:54321/cb", true},
		{"https://example.com/cb", false},
		{"file:///etc/passwd", false},
		{"", false},
		{"::1/cb", false},
	}
	for _, tc := range cases {
		if got := isLocalhostHTTP(tc.in); got != tc.want {
			t.Errorf("isLocalhostHTTP(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}
