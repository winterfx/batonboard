// Package pairing implements the daemon-pairing endpoints:
//
//	POST /api/daemon/pairing/start    (public)  daemon → registers callback,
//	                                             returns short code + approve URL
//	GET  /api/daemon/pairing/preview  (authed)  SPA   → fetches code metadata
//	                                             so the approve page can show
//	                                             hostname/os
//	POST /api/daemon/pairing/approve  (authed)  SPA   → creates runtime row
//	                                             bound to current user; flips
//	                                             code to "approved"
//	POST /api/daemon/pairing/claim    (public)  daemon → consumes the code,
//	                                             receives plaintext daemon
//	                                             token + runtime_id
//
// The daemon talks "public" endpoints because at that point it has no
// session cookie. The SPA hits "authed" endpoints with the user's session
// cookie so we know who is approving.
package pairing

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/winterfx/batonboard/backend-go/internal/auth"
	"github.com/winterfx/batonboard/backend-go/internal/config"
	"github.com/winterfx/batonboard/backend-go/internal/db"
)

const (
	pairingTTL  = 10 * time.Minute
	tokenPrefix = "mdt_"
)

// Service holds the pairing handlers.
type Service struct {
	cfg  *config.Config
	db   *sql.DB
	auth *auth.Service
	now  func() time.Time
}

// New constructs a pairing Service.
func New(cfg *config.Config, db *sql.DB, authSvc *auth.Service) *Service {
	return &Service{cfg: cfg, db: db, auth: authSvc, now: time.Now}
}

// MountPublic attaches the public endpoints (no session required). These
// must reject malformed bodies firmly because daemons hit them anonymously.
func (s *Service) MountPublic(r chi.Router) {
	r.Post("/api/daemon/pairing/start", s.handleStart)
	r.Post("/api/daemon/pairing/claim", s.handleClaim)
}

// MountAuthed attaches the SPA-facing endpoints (require user session).
func (s *Service) MountAuthed(r chi.Router) {
	r.Get("/api/daemon/pairing/preview", s.handlePreview)
	r.Post("/api/daemon/pairing/approve", s.handleApprove)
}

// --- start ---------------------------------------------------------------

type startReq struct {
	CallbackURL string `json:"callback_url"`
	Hostname    string `json:"hostname"`
	OS          string `json:"os"`
	Arch        string `json:"arch"`
}

type startResp struct {
	Code       string `json:"code"`
	ApproveURL string `json:"approve_url"`
	ExpiresAt  string `json:"expires_at"`
}

func (s *Service) handleStart(w http.ResponseWriter, r *http.Request) {
	var req startReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", err)
		return
	}
	if !isLocalhostHTTP(req.CallbackURL) {
		writeError(w, http.StatusBadRequest, "callback_must_be_localhost", nil)
		return
	}

	code, err := randPairingCode()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "rand_code", err)
		return
	}
	now := s.now().UTC()
	if _, err := s.db.ExecContext(
		r.Context(), `
		INSERT INTO pairing_codes
		  (code, status, hostname, os, arch, callback_url, expires_at)
		VALUES (?, 'pending', ?, ?, ?, ?, ?)`,
		code, req.Hostname, req.OS, req.Arch, req.CallbackURL,
		now.Add(pairingTTL).Format(time.RFC3339),
	); err != nil {
		writeError(w, http.StatusInternalServerError, "save_code", err)
		return
	}

	approve := s.cfg.DashboardURL + "/pair?code=" + url.QueryEscape(code)
	writeJSON(w, http.StatusOK, startResp{
		Code:       code,
		ApproveURL: approve,
		ExpiresAt:  now.Add(pairingTTL).Format(time.RFC3339),
	})
}

// --- preview -------------------------------------------------------------

type previewResp struct {
	Code        string `json:"code"`
	Hostname    string `json:"hostname"`
	OS          string `json:"os"`
	Arch        string `json:"arch"`
	Status      string `json:"status"`
	ExpiresAt   string `json:"expires_at"`
	AlreadyMine bool   `json:"already_mine"` // true if same user already approved
}

func (s *Service) handlePreview(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		writeError(w, http.StatusUnauthorized, "unauthenticated", nil)
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		writeError(w, http.StatusBadRequest, "missing_code", nil)
		return
	}
	var (
		status, hostname, osStr, arch, expires string
		userID                                 sql.NullString
	)
	err := s.db.QueryRowContext(
		r.Context(), `
		SELECT status, hostname, os, arch, expires_at, user_id
		FROM pairing_codes WHERE code = ?`, code,
	).Scan(&status, nullStr{&hostname}, nullStr{&osStr}, nullStr{&arch}, &expires, &userID)
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "unknown_code", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "load_code", err)
		return
	}
	if s.codeExpired(expires) {
		writeError(w, http.StatusGone, "expired", nil)
		return
	}
	writeJSON(w, http.StatusOK, previewResp{
		Code:        code,
		Hostname:    hostname,
		OS:          osStr,
		Arch:        arch,
		Status:      status,
		ExpiresAt:   expires,
		AlreadyMine: userID.Valid && userID.String == user.ID,
	})
}

// --- approve -------------------------------------------------------------

type approveReq struct {
	Code        string `json:"code"`
	RuntimeName string `json:"runtime_name"`
}

type approveResp struct {
	RuntimeID   string `json:"runtime_id"`
	CallbackURL string `json:"callback_url"`
}

func (s *Service) handleApprove(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		writeError(w, http.StatusUnauthorized, "unauthenticated", nil)
		return
	}
	var req approveReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", err)
		return
	}
	name := strings.TrimSpace(req.RuntimeName)
	if name == "" {
		writeError(w, http.StatusBadRequest, "missing_runtime_name", nil)
		return
	}
	if req.Code == "" {
		writeError(w, http.StatusBadRequest, "missing_code", nil)
		return
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "begin", err)
		return
	}
	defer func() { _ = tx.Rollback() }()

	var (
		status, expires, callback string
		hostname, osStr, arch     sql.NullString
	)
	err = tx.QueryRowContext(
		r.Context(), `
		SELECT status, expires_at, callback_url, hostname, os, arch
		FROM pairing_codes WHERE code = ?`, req.Code,
	).Scan(&status, &expires, &callback, &hostname, &osStr, &arch)
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "unknown_code", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "load_code", err)
		return
	}
	if status != "pending" {
		writeError(w, http.StatusConflict, "code_not_pending", nil)
		return
	}
	if s.codeExpired(expires) {
		writeError(w, http.StatusGone, "expired", nil)
		return
	}

	// Reuse an existing runtime for this (user, hostname) instead of always
	// minting a new one. That way deleting the daemon's local credentials
	// and re-pairing the same machine lands back on the same runtime — its
	// re-pairs from the same host reuse the existing runtime row — rather
	// than spawning a duplicate. Agents are no longer bound to a runtime, so
	// just prefer the most recently created row for this hostname. Falls back
	// to a new runtime when no host match exists (a new/unknown machine).
	var runtimeID string
	if strings.TrimSpace(hostname.String) != "" {
		err = tx.QueryRowContext(
			r.Context(), `
			SELECT id FROM runtimes
			WHERE user_id = ? AND hostname = ?
			ORDER BY created_at DESC
			LIMIT 1`, user.ID, hostname.String,
		).Scan(&runtimeID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusInternalServerError, "lookup_runtime", err)
			return
		}
	}
	if runtimeID == "" {
		runtimeID = uuid.NewString()
		if _, err := tx.ExecContext(
			r.Context(), `
			INSERT INTO runtimes (id, user_id, name, hostname, os, arch, status)
			VALUES (?, ?, ?, ?, ?, ?, 'offline')`,
			runtimeID, user.ID, name, hostname.String, osStr.String, arch.String,
		); err != nil {
			writeError(w, http.StatusInternalServerError, "create_runtime", err)
			return
		}
	} else if _, err := tx.ExecContext(
		r.Context(), `
		UPDATE runtimes SET name = ?, os = ?, arch = ? WHERE id = ?`,
		name, osStr.String, arch.String, runtimeID,
	); err != nil {
		writeError(w, http.StatusInternalServerError, "update_runtime", err)
		return
	}
	if _, err := tx.ExecContext(
		r.Context(), `
		UPDATE pairing_codes
		SET status='approved', user_id=?, runtime_id=?, runtime_name=?
		WHERE code=?`,
		user.ID, runtimeID, name, req.Code,
	); err != nil {
		writeError(w, http.StatusInternalServerError, "approve_code", err)
		return
	}
	if err := tx.Commit(); err != nil {
		writeError(w, http.StatusInternalServerError, "commit", err)
		return
	}

	writeJSON(w, http.StatusOK, approveResp{
		RuntimeID:   runtimeID,
		CallbackURL: appendCodeToCallback(callback, req.Code),
	})
}

// --- claim ---------------------------------------------------------------

type claimReq struct {
	Code string `json:"code"`
}

type claimResp struct {
	DaemonToken string `json:"daemon_token"`
	RuntimeID   string `json:"runtime_id"`
	ServerURL   string `json:"server_url"`
}

func (s *Service) handleClaim(w http.ResponseWriter, r *http.Request) {
	var req claimReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", err)
		return
	}
	if req.Code == "" {
		writeError(w, http.StatusBadRequest, "missing_code", nil)
		return
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "begin", err)
		return
	}
	defer func() { _ = tx.Rollback() }()

	var (
		status, expires   string
		userID, runtimeID sql.NullString
	)
	err = tx.QueryRowContext(
		r.Context(), `
		SELECT status, expires_at, user_id, runtime_id
		FROM pairing_codes WHERE code = ?`, req.Code,
	).Scan(&status, &expires, &userID, &runtimeID)
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "unknown_code", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "load_code", err)
		return
	}
	if status != "approved" {
		writeError(w, http.StatusConflict, "code_not_approved", nil)
		return
	}
	if s.codeExpired(expires) {
		writeError(w, http.StatusGone, "expired", nil)
		return
	}
	if !userID.Valid || !runtimeID.Valid {
		writeError(w, http.StatusInternalServerError, "incomplete_approval", nil)
		return
	}

	token, err := randDaemonToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "rand_token", err)
		return
	}
	hash := hashToken(token)
	// One active token per runtime: revoke any prior tokens (e.g. the one
	// whose local credentials were just deleted before re-pairing this same
	// runtime) so only the freshly-claimed token works.
	if _, err := tx.ExecContext(
		r.Context(), `
		UPDATE daemon_tokens SET revoked_at = ?
		WHERE runtime_id = ? AND revoked_at IS NULL`, db.NowISO(), runtimeID.String,
	); err != nil {
		writeError(w, http.StatusInternalServerError, "revoke_old_tokens", err)
		return
	}
	if _, err := tx.ExecContext(
		r.Context(), `
		INSERT INTO daemon_tokens (id, token_hash, user_id, runtime_id)
		VALUES (?, ?, ?, ?)`,
		uuid.NewString(), hash, userID.String, runtimeID.String,
	); err != nil {
		writeError(w, http.StatusInternalServerError, "save_token", err)
		return
	}
	if _, err := tx.ExecContext(
		r.Context(), `
		UPDATE pairing_codes SET status='consumed' WHERE code=?`,
		req.Code,
	); err != nil {
		writeError(w, http.StatusInternalServerError, "consume_code", err)
		return
	}
	if err := tx.Commit(); err != nil {
		writeError(w, http.StatusInternalServerError, "commit", err)
		return
	}

	writeJSON(w, http.StatusOK, claimResp{
		DaemonToken: token,
		RuntimeID:   runtimeID.String,
		ServerURL:   s.cfg.ServerURL,
	})
}

// --- helpers -------------------------------------------------------------

// EnsureLocalRuntime find-or-creates a runtime for (userID, hostname) and
// mints a fresh daemon token bound to it, revoking any prior active token for
// that runtime (one active token per runtime — the same invariant handleClaim
// enforces). It returns the plaintext token (only knowable at mint time) and
// the runtime ID, ready to hand to daemonrt.Run.
//
// This is the desktop build's substitute for the browser pairing dance: when
// server and daemon are the same process there is no code to approve, so we
// reproduce the runtime + token writes that handleApprove/handleClaim do over
// HTTP. Re-runs (every app launch) reuse the per-hostname runtime row and just
// rotate the token.
func EnsureLocalRuntime(ctx context.Context, conn *sql.DB, userID, hostname, name string) (token, runtimeID string, err error) {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return "", "", fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if strings.TrimSpace(hostname) != "" {
		err = tx.QueryRowContext(
			ctx, `
			SELECT id FROM runtimes
			WHERE user_id = ? AND hostname = ?
			ORDER BY created_at DESC
			LIMIT 1`, userID, hostname,
		).Scan(&runtimeID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", "", fmt.Errorf("lookup runtime: %w", err)
		}
	}
	if runtimeID == "" {
		runtimeID = uuid.NewString()
		if _, err = tx.ExecContext(
			ctx, `
			INSERT INTO runtimes (id, user_id, name, hostname, os, arch, status)
			VALUES (?, ?, ?, ?, ?, ?, 'offline')`,
			runtimeID, userID, name, hostname, runtime.GOOS, runtime.GOARCH,
		); err != nil {
			return "", "", fmt.Errorf("create runtime: %w", err)
		}
	}

	token, err = randDaemonToken()
	if err != nil {
		return "", "", fmt.Errorf("rand token: %w", err)
	}
	if _, err = tx.ExecContext(
		ctx, `
		UPDATE daemon_tokens SET revoked_at = ?
		WHERE runtime_id = ? AND revoked_at IS NULL`, db.NowISO(), runtimeID,
	); err != nil {
		return "", "", fmt.Errorf("revoke old tokens: %w", err)
	}
	if _, err = tx.ExecContext(
		ctx, `
		INSERT INTO daemon_tokens (id, token_hash, user_id, runtime_id)
		VALUES (?, ?, ?, ?)`,
		uuid.NewString(), hashToken(token), userID, runtimeID,
	); err != nil {
		return "", "", fmt.Errorf("save token: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return "", "", fmt.Errorf("commit: %w", err)
	}
	return token, runtimeID, nil
}

// randPairingCode returns 8 random bytes base32-encoded (no padding) — 13
// chars, alphabet [A-Z2-7]. Short enough to fit in a URL, long enough to
// resist guessing in a 10-minute window.
func randPairingCode() (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return strings.TrimRight(base32.StdEncoding.EncodeToString(buf), "="), nil
}

// randDaemonToken returns the "mdt_" prefix plus 32 random bytes b64url.
func randDaemonToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return tokenPrefix + base64.RawURLEncoding.EncodeToString(buf), nil
}

// hashToken returns the lowercase-hex SHA256 of the plaintext token.
func hashToken(t string) string {
	sum := sha256.Sum256([]byte(t))
	return hex.EncodeToString(sum[:])
}

// IsValidTokenFormat is a cheap pre-DB sanity check.
func IsValidTokenFormat(t string) bool {
	return strings.HasPrefix(t, tokenPrefix) && len(t) > len(tokenPrefix)+20
}

// LookupRuntimeByToken verifies a plaintext daemon token and returns the
// bound runtime + user IDs. Returns (nil,nil) when no match.
func LookupRuntimeByToken(ctx context.Context, db *sql.DB, plaintext string) (runtimeID, userID string, ok bool, err error) {
	if !IsValidTokenFormat(plaintext) {
		return "", "", false, nil
	}
	row := db.QueryRowContext(ctx, `
		SELECT runtime_id, user_id FROM daemon_tokens
		WHERE token_hash = ? AND revoked_at IS NULL`, hashToken(plaintext))
	err = row.Scan(&runtimeID, &userID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return runtimeID, userID, true, nil
}

func (s *Service) codeExpired(expires string) bool {
	exp, err := time.Parse(time.RFC3339, expires)
	if err != nil {
		return true
	}
	return s.now().After(exp)
}

// isLocalhostHTTP guards the callback URL: must be http(s) and the host
// must resolve to 127.0.0.1 / ::1 / localhost. Stops daemons from tricking
// the user into approving a callback at attacker.com.
func isLocalhostHTTP(raw string) bool {
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	host := u.Hostname()
	switch host {
	case "127.0.0.1", "::1", "localhost":
		return true
	}
	return false
}

// appendCodeToCallback adds ?code= to the daemon's callback URL, preserving
// any existing query.
func appendCodeToCallback(raw, code string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	q.Set("code", code)
	u.RawQuery = q.Encode()
	return u.String()
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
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

// nullStr is a tiny helper to scan a NULL TEXT into *string without
// sql.NullString plumbing at the call site.
type nullStr struct{ dst *string }

func (n nullStr) Scan(src any) error {
	switch v := src.(type) {
	case nil:
		*n.dst = ""
	case string:
		*n.dst = v
	case []byte:
		*n.dst = string(v)
	default:
		return fmt.Errorf("nullStr: unsupported %T", src)
	}
	return nil
}
