package server

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/winterfx/batonboard/backend-go/internal/auth"
	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// Connectors are PERSONAL, per-runtime credentials: the values live in a
// 0600 file on the daemon host and never touch the server's database. These
// handlers are pure WS-RPC proxies to the runtime's daemon — a set request
// carries the plaintext through the paired socket exactly once, and list
// responses carry names only. Team-shared service-account credentials
// (watcher integrations) are a different thing and stay in /api/settings.

// connectorNameRE mirrors the daemon store's validation so bad names fail
// fast with a 400 instead of a round-trip.
var connectorNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

const rpcTimeoutConnector = 10 * time.Second

// runtimeForConnectorRPC authorizes the {id} runtime for the calling user and
// returns its id, or "" after writing the error response.
func (s *Server) runtimeForConnectorRPC(w http.ResponseWriter, r *http.Request) string {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return ""
	}
	runtimeID := chi.URLParam(r, "id")
	if !s.userOwnsRuntime(r.Context(), u.ID, runtimeID) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "runtime_not_found"})
		return ""
	}
	return runtimeID
}

func (s *Server) handleRuntimeConnectorList(w http.ResponseWriter, r *http.Request) {
	runtimeID := s.runtimeForConnectorRPC(w, r)
	if runtimeID == "" {
		return
	}
	var raw json.RawMessage
	err := s.hub.RPCWithTimeout(r.Context(), runtimeID,
		protocol.TypeReqConnectorList, protocol.ReqConnectorList{},
		&raw, rpcTimeoutConnector)
	if mapped := mapRPCError(err); mapped != nil {
		writeJSON(w, mapped.status, mapped.body)
		return
	}
	writeRawJSON(w, raw)
}

// handleRuntimeEnvProbe proxies req:env_probe: which of the POSTed names
// would an agent spawned by this runtime see satisfied (connector store,
// claude settings.json env block, or daemon process env). Names only on the
// wire both ways — the daemon never returns values. The SPA uses this to
// render marketplace-plugin requirement status against the actual spawn env
// instead of just the connector store.
func (s *Server) handleRuntimeEnvProbe(w http.ResponseWriter, r *http.Request) {
	runtimeID := s.runtimeForConnectorRPC(w, r)
	if runtimeID == "" {
		return
	}
	var body struct {
		Names []string `json:"names"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_json"})
		return
	}
	names := make([]string, 0, len(body.Names))
	for _, n := range body.Names {
		if connectorNameRE.MatchString(n) {
			names = append(names, n)
		}
	}
	if len(names) == 0 || len(names) > 200 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_names", "message": "1-200 env-var shaped names required"})
		return
	}
	var raw json.RawMessage
	err := s.hub.RPCWithTimeout(r.Context(), runtimeID,
		protocol.TypeReqEnvProbe, protocol.ReqEnvProbe{Names: names},
		&raw, rpcTimeoutConnector)
	if mapped := mapRPCError(err); mapped != nil {
		writeJSON(w, mapped.status, mapped.body)
		return
	}
	writeRawJSON(w, raw)
}

// applyConnectorWrite runs one set/delete RPC and translates the daemon's
// RespConnectorOK into HTTP.
func (s *Server) applyConnectorWrite(w http.ResponseWriter, r *http.Request, msgType string, req any) {
	runtimeID := s.runtimeForConnectorRPC(w, r)
	if runtimeID == "" {
		return
	}
	var resp protocol.RespConnectorOK
	err := s.hub.RPCWithTimeout(r.Context(), runtimeID, msgType, req, &resp, rpcTimeoutConnector)
	if mapped := mapRPCError(err); mapped != nil {
		writeJSON(w, mapped.status, mapped.body)
		return
	}
	if resp.Error != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "connector_write", "message": resp.Error})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRuntimeConnectorSet(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	if !connectorNameRE.MatchString(name) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_name", "message": "name must be env-var shaped (letters, digits, underscore)"})
		return
	}
	var body struct {
		Value string `json:"value"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_json"})
		return
	}
	value := strings.TrimSpace(body.Value)
	if value == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "empty_value", "message": "use DELETE to remove a stored value"})
		return
	}
	s.applyConnectorWrite(w, r, protocol.TypeReqConnectorSet, protocol.ReqConnectorSet{Name: name, Value: value})
}

func (s *Server) handleRuntimeConnectorDelete(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "name")
	if !connectorNameRE.MatchString(name) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_name"})
		return
	}
	s.applyConnectorWrite(w, r, protocol.TypeReqConnectorDelete, protocol.ReqConnectorDelete{Name: name})
}
