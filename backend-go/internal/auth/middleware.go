package auth

import (
	"context"
	"net/http"
	"strings"
)

type ctxKey int

const userCtxKey ctxKey = 1

// sessionToken pulls the session id from the request: an `Authorization: Bearer
// <token>` header takes precedence over the ot_session cookie. Header-based auth
// exists for non-browser clients (the browser extension) whose cross-site
// requests never carry the SameSite=Lax cookie. Both resolve to the same
// sessions table, so a token is just a session id presented via header.
func (s *Service) sessionToken(r *http.Request) string {
	if h := r.Header.Get("Authorization"); h != "" {
		if rest, ok := strings.CutPrefix(h, "Bearer "); ok {
			if t := strings.TrimSpace(rest); t != "" {
				return t
			}
		}
	}
	if cookie, err := r.Cookie(sessionCookieName); err == nil {
		return cookie.Value
	}
	return ""
}

// RequireAuth wraps a handler and rejects unauthenticated requests with 401.
// On success the *User is injected into the request context.
func (s *Service) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := s.sessionToken(r)
		if token == "" {
			writeError(w, http.StatusUnauthorized, "unauthenticated", nil)
			return
		}
		user, err := s.lookupSession(r.Context(), token)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "session_lookup", err)
			return
		}
		if user == nil {
			writeError(w, http.StatusUnauthorized, "unauthenticated", nil)
			return
		}
		ctx := context.WithValue(r.Context(), userCtxKey, user)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// UserFromContext returns the authenticated user, or nil if the request
// wasn't wrapped by RequireAuth.
func UserFromContext(ctx context.Context) *User {
	u, _ := ctx.Value(userCtxKey).(*User)
	return u
}
