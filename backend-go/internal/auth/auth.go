// Package auth wires email+password login/registration, browser sessions, and
// the RequireAuth middleware. Passwords are bcrypt-hashed; the email is the
// account identifier. A dev-only GET /dev/login bypass remains for local work
// (gated by DEV_AUTH_BYPASS_EMAIL, never set in int/prod).
package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"github.com/winterfx/batonboard/backend-go/internal/config"
)

// minPasswordLen is the floor for self-registered passwords.
const minPasswordLen = 8

const (
	sessionCookieName = "ot_session"
	sessionTTL        = 30 * 24 * time.Hour
)

// Bootstrap admin password. Empty (the default) disables seeding: EnsureAdmin
// becomes a no-op and the admin account is created by registering the
// cfg.AdminEmail address via the login page instead — never with a password
// that ships in the source. The admin account's email is config-driven
// (cfg.AdminEmail); the desktop single-user build points it at its own local
// user so that user can edit everything.
// TODO: replace with a real role system (users.is_admin + a promote flow).
const adminPassword = ""

// isAdminEmail reports whether email is the configured admin account. In the
// desktop single-user build cfg.AdminEmail is the local user, so the one user
// is always admin.
func (s *Service) isAdminEmail(email string) bool {
	return strings.EqualFold(strings.TrimSpace(email), strings.TrimSpace(s.cfg.AdminEmail))
}

// User is the subset of the users row callers care about.
type User struct {
	ID        string `json:"id"`
	Email     string `json:"email"`
	Name      string `json:"name,omitempty"`
	AvatarURL string `json:"avatar_url,omitempty"`
	// IsAdmin is derived (not stored): true for the hardcoded admin account.
	IsAdmin bool `json:"is_admin"`
}

// Service handles email+password login/registration, session lifecycle, and
// auth middleware.
type Service struct {
	cfg          *config.Config
	db           *sql.DB
	now          func() time.Time
	cookieDomain string // empty means host-only cookie, which is what we want for dev
}

// findUserByEmail returns the user row with the given email, if any.
func (s *Service) findUserByEmail(ctx context.Context, email string) (*User, bool, error) {
	var u User
	err := s.db.QueryRowContext(
		ctx,
		`SELECT id, email, name, avatar_url FROM users WHERE email = ?`, email,
	).Scan(&u.ID, &u.Email, &nullable{&u.Name}, &nullable{&u.AvatarURL})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return &u, true, nil
}

// New constructs an auth Service.
func New(cfg *config.Config, db *sql.DB) *Service {
	return &Service{
		cfg: cfg,
		db:  db,
		now: time.Now,
	}
}

// EnsureAdmin seeds the bootstrap admin account (cfg.AdminEmail / the
// adminPassword const) if it doesn't already exist, so it can log in out of
// the box, and returns its user id. Idempotent — a no-op once the account is
// present, and disabled entirely (returns "") while adminPassword is empty.
// Server build only; the desktop single-user app provisions its own local
// user instead. Temporary: see the adminPassword comment.
func (s *Service) EnsureAdmin(ctx context.Context) (string, error) {
	if adminPassword == "" {
		// Seeding disabled — no bootstrap credential is written. The admin
		// registers cfg.AdminEmail through the login page instead.
		return "", nil
	}
	adminEmail := s.cfg.AdminEmail
	if u, ok, err := s.findUserByEmail(ctx, adminEmail); err != nil {
		return "", err
	} else if ok {
		return u.ID, nil
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(adminPassword), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	id := uuid.NewString()
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT INTO users (id, email, oauth_sub, name, password_hash) VALUES (?, ?, ?, ?, ?)`,
		id, adminEmail, "local:"+adminEmail, "Admin", string(hash),
	); err != nil {
		return "", err
	}
	return id, nil
}

// Mount attaches the unauthenticated auth routes to r:
//
//	POST /auth/register  {email, password, name?}  -> create account + session
//	POST /auth/login     {email, password}         -> sign in
//	POST /auth/logout
//
// If config.DevAuthBypassEmail is set, also mounts GET /dev/login which
// creates (and signs in) a passwordless dev user — used only for local
// development and never enabled in int/prod.
func (s *Service) Mount(r chi.Router) {
	r.Post("/auth/register", s.handleRegister)
	r.Post("/auth/login", s.handleLogin)
	r.Post("/auth/token", s.handleTokenLogin)
	r.Post("/auth/logout", s.handleLogout)
	if s.cfg.DevAuthBypassEmail != "" {
		r.Get("/dev/login", s.handleDevLogin)
	}
}

// handleRegister creates a new account from {email, password, name?}: the
// email is the identifier, the password is bcrypt-hashed. Fails 409 if the
// email is already taken. On success the browser gets a session cookie.
func (s *Service) handleRegister(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email    string `json:"email"`
		Password string `json:"password"`
		Name     string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", err)
		return
	}
	email := strings.ToLower(strings.TrimSpace(body.Email))
	if email == "" || !strings.Contains(email, "@") {
		writeError(w, http.StatusBadRequest, "invalid_email", nil)
		return
	}
	if len(body.Password) < minPasswordLen {
		writeError(w, http.StatusBadRequest, "weak_password", fmt.Errorf("password must be at least %d characters", minPasswordLen))
		return
	}

	if _, ok, err := s.findUserByEmail(r.Context(), email); err != nil {
		writeError(w, http.StatusInternalServerError, "lookup_user", err)
		return
	} else if ok {
		writeError(w, http.StatusConflict, "email_taken", nil)
		return
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(body.Password), bcrypt.DefaultCost)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "hash_password", err)
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		name = email
	}
	id := uuid.NewString()
	if _, err := s.db.ExecContext(
		r.Context(),
		`INSERT INTO users (id, email, oauth_sub, name, password_hash) VALUES (?, ?, ?, ?, ?)`,
		id, email, "local:"+email, name, string(hash),
	); err != nil {
		writeError(w, http.StatusInternalServerError, "create_user", err)
		return
	}

	sessID, err := s.createSession(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "session", err)
		return
	}
	s.setSessionCookie(w, sessID)
	writeJSON(w, http.StatusOK, &User{ID: id, Email: email, Name: name, IsAdmin: s.isAdminEmail(email)})
}

// errInvalidCredentials is returned by verifyCredentials for any failure —
// unknown email, no password set, or wrong password — so callers surface a
// single generic 401 that never reveals which it was.
var errInvalidCredentials = errors.New("invalid credentials")

// verifyCredentials checks an email/password pair against the stored bcrypt
// hash. It returns the matching user (with IsAdmin derived) or
// errInvalidCredentials; any other error is a real lookup failure.
func (s *Service) verifyCredentials(ctx context.Context, email, password string) (*User, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	var (
		u    User
		hash sql.NullString
	)
	err := s.db.QueryRowContext(
		ctx,
		`SELECT id, email, name, avatar_url, password_hash FROM users WHERE email = ?`, email,
	).Scan(&u.ID, &u.Email, &nullable{&u.Name}, &nullable{&u.AvatarURL}, &hash)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !hash.Valid) || (err == nil && hash.String == "") {
		return nil, errInvalidCredentials
	}
	if err != nil {
		return nil, err
	}
	if bcrypt.CompareHashAndPassword([]byte(hash.String), []byte(password)) != nil {
		return nil, errInvalidCredentials
	}
	u.IsAdmin = s.isAdminEmail(u.Email)
	return &u, nil
}

// handleLogin verifies {email, password} against the stored bcrypt hash and
// issues a session cookie. Failures return a generic 401 — we don't reveal
// whether the email exists or the password was wrong.
func (s *Service) handleLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", err)
		return
	}
	u, err := s.verifyCredentials(r.Context(), body.Email, body.Password)
	if errors.Is(err, errInvalidCredentials) {
		writeError(w, http.StatusUnauthorized, "invalid_credentials", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "lookup_user", err)
		return
	}

	sessID, err := s.createSession(r.Context(), u.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "session", err)
		return
	}
	s.setSessionCookie(w, sessID)
	writeJSON(w, http.StatusOK, u)
}

// handleTokenLogin is the non-browser login used by the browser extension (and
// any header-based client). It verifies {email, password} and returns the
// session id in the response body as `token` instead of a cookie, because a
// SameSite=Lax cookie is never sent on the extension's cross-site requests.
// The client stores the token and presents it as `Authorization: Bearer
// <token>`; RequireAuth resolves it via the same sessions table. The session is
// independent of any browser dashboard session (its own row, 30-day TTL), so a
// dashboard logout doesn't revoke it.
func (s *Service) handleTokenLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", err)
		return
	}
	u, err := s.verifyCredentials(r.Context(), body.Email, body.Password)
	if errors.Is(err, errInvalidCredentials) {
		writeError(w, http.StatusUnauthorized, "invalid_credentials", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "lookup_user", err)
		return
	}
	sessID, err := s.createSession(r.Context(), u.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "session", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"token": sessID, "user": u})
}

// handleDevLogin upserts the configured bypass email and signs the
// browser in. Gated by config.DevAuthBypassEmail — the route isn't
// registered when the env var is empty, so production builds with no
// bypass var have zero exposure.
func (s *Service) handleDevLogin(w http.ResponseWriter, r *http.Request) {
	email := s.cfg.DevAuthBypassEmail
	user, err := s.upsertUser(r.Context(), &identity{
		Sub:   "dev:" + email,
		Email: email,
		Name:  "dev (" + email + ")",
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "dev_upsert", err)
		return
	}
	sessID, err := s.createSession(r.Context(), user.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "dev_session", err)
		return
	}
	s.setSessionCookie(w, sessID)
	next := r.URL.Query().Get("next")
	if !isLocalRedirect(next) {
		next = "/"
	}
	http.Redirect(w, r, s.cfg.DashboardURL+next, http.StatusFound)
}

// identity is the minimal user descriptor upsertUser writes. Used by the
// dev-login bypass to create a passwordless local user.
type identity struct {
	Sub   string
	Email string
	Name  string
}

func (s *Service) handleLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(sessionCookieName); err == nil {
		_, _ = s.db.ExecContext(r.Context(), `DELETE FROM sessions WHERE id = ?`, cookie.Value)
	}
	s.clearSessionCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

// upsertUser updates-or-inserts a user keyed by oauth_sub. Only the dev-login
// bypass uses it now (passwordless); regular accounts are created in
// handleRegister with a bcrypt hash.
func (s *Service) upsertUser(ctx context.Context, info *identity) (*User, error) {
	// Try update-by-sub first (idempotent), then fall back to insert.
	res, err := s.db.ExecContext(
		ctx,
		`UPDATE users SET email = ?, name = ? WHERE oauth_sub = ?`,
		info.Email, info.Name, info.Sub,
	)
	if err != nil {
		return nil, fmt.Errorf("update user: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		// No row for this sub. A row may already exist for this EMAIL under a
		// different sub — email is UNIQUE, so a plain INSERT would fail. This
		// happens on the desktop build: EnsureAdmin seeds the local email with a
		// `local:` sub, then the daemon's EnsureUser and /dev/login provision the
		// same email with a `dev:` sub. Adopt the existing row (point its sub at
		// the new identity) instead of colliding — email is the account key.
		adopt, err := s.db.ExecContext(
			ctx,
			`UPDATE users SET oauth_sub = ?, name = ? WHERE email = ?`,
			info.Sub, info.Name, info.Email,
		)
		if err != nil {
			return nil, fmt.Errorf("adopt user by email: %w", err)
		}
		if adopted, _ := adopt.RowsAffected(); adopted == 0 {
			id := uuid.NewString()
			if _, err := s.db.ExecContext(
				ctx,
				`INSERT INTO users (id, email, oauth_sub, name) VALUES (?, ?, ?, ?)`,
				id, info.Email, info.Sub, info.Name,
			); err != nil {
				return nil, fmt.Errorf("insert user: %w", err)
			}
		}
	}

	var u User
	if err := s.db.QueryRowContext(
		ctx,
		`SELECT id, email, name, avatar_url FROM users WHERE oauth_sub = ?`, info.Sub,
	).Scan(&u.ID, &u.Email, &nullable{&u.Name}, &nullable{&u.AvatarURL}); err != nil {
		return nil, fmt.Errorf("load user: %w", err)
	}
	return &u, nil
}

// EnsureUser idempotently creates or updates a user by oauth_sub and returns
// it — the programmatic equivalent of the /dev/login upsert. The desktop
// build uses it to provision its single local user at startup, before the
// WebView signs in. Passing the same (sub, email, name) handleDevLogin uses
// means a later GET /dev/login reuses this exact row rather than forking one.
func (s *Service) EnsureUser(ctx context.Context, sub, email, name string) (*User, error) {
	return s.upsertUser(ctx, &identity{Sub: sub, Email: email, Name: name})
}

func (s *Service) createSession(ctx context.Context, userID string) (string, error) {
	id, err := randToken(32)
	if err != nil {
		return "", err
	}
	expires := s.now().Add(sessionTTL).UTC().Format(time.RFC3339)
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT INTO sessions (id, user_id, expires_at) VALUES (?, ?, ?)`,
		id, userID, expires,
	); err != nil {
		return "", fmt.Errorf("insert session: %w", err)
	}
	return id, nil
}

// LookupSession returns the user for a session id, or (nil, nil) if
// missing or expired. Exposed for non-middleware callers like the
// dashboard WebSocket which can't use chi middleware (the upgrade handler
// reads the cookie itself).
func (s *Service) LookupSession(ctx context.Context, sessID string) (*User, error) {
	return s.lookupSession(ctx, sessID)
}

// lookupSession returns the user for a session id, or (nil, nil) if missing/expired.
func (s *Service) lookupSession(ctx context.Context, sessID string) (*User, error) {
	var (
		u       User
		expires string
	)
	err := s.db.QueryRowContext(
		ctx, `
		SELECT u.id, u.email, u.name, u.avatar_url, s.expires_at
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.id = ?`, sessID,
	).Scan(&u.ID, &u.Email, &nullable{&u.Name}, &nullable{&u.AvatarURL}, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if exp, perr := time.Parse(time.RFC3339, expires); perr == nil && s.now().After(exp) {
		_, _ = s.db.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, sessID)
		return nil, nil
	}
	u.IsAdmin = s.isAdminEmail(u.Email)
	return &u, nil
}

// cookiePath scopes the session cookie to the app's base path so it doesn't
// leak to (or collide with) other services sharing the host (e.g. when served
// under /kanban on a multi-app domain). Root ("") → "/".
func (s *Service) cookiePath() string {
	if s.cfg.BasePath != "" {
		return s.cfg.BasePath
	}
	return "/"
}

func (s *Service) setSessionCookie(w http.ResponseWriter, id string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    id,
		Path:     s.cookiePath(),
		HttpOnly: true,
		Secure:   s.cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode,
		Expires:  s.now().Add(sessionTTL),
		MaxAge:   int(sessionTTL.Seconds()),
		Domain:   s.cookieDomain,
	})
}

func (s *Service) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     s.cookiePath(),
		HttpOnly: true,
		Secure:   s.cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}

// randToken returns base64url-encoded n random bytes.
func randToken(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// isLocalRedirect rejects absolute URLs and protocol-relative redirects to
// prevent open-redirects on the login flow.
func isLocalRedirect(s string) bool {
	if s == "" {
		return false
	}
	if !strings.HasPrefix(s, "/") {
		return false
	}
	if strings.HasPrefix(s, "//") {
		return false
	}
	return true
}

func writeError(w http.ResponseWriter, status int, code string, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	payload := map[string]any{"error": code}
	if err != nil {
		payload["message"] = err.Error()
	}
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// nullable lets us Scan sql NULLs straight into *string without sql.NullString
// noise at every call site.
type nullable struct{ dst *string }

func (n *nullable) Scan(src any) error {
	switch v := src.(type) {
	case nil:
		*n.dst = ""
	case string:
		*n.dst = v
	case []byte:
		*n.dst = string(v)
	default:
		return fmt.Errorf("nullable: unsupported type %T", src)
	}
	return nil
}
