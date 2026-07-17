package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/winterfx/batonboard/backend-go/internal/auth"
	"github.com/winterfx/batonboard/backend-go/internal/daemonws"
	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// Capability + marketplace handlers proxy to the daemon via Hub.RPC. The
// daemon's response JSON is forwarded verbatim — `*json.RawMessage` as the
// RPC out parameter captures the raw payload bytes without re-marshaling.

const (
	rpcTimeoutDiscover        = 10 * time.Second
	rpcTimeoutMarketplaceList = 90 * time.Second // shells out across network
	rpcTimeoutMarketplaceInst = 6 * time.Minute  // git clone + install
	rpcTimeoutPluginUninstall = 3 * time.Minute  // a few `claude plugin uninstall` shell-outs
)

func (s *Server) handleDiscoverCapabilities(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	runtimeID := chi.URLParam(r, "id")
	if !s.userOwnsRuntime(r.Context(), u.ID, runtimeID) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "runtime_not_found"})
		return
	}
	workspace := r.URL.Query().Get("workspace")
	var raw json.RawMessage
	err := s.hub.RPCWithTimeout(
		r.Context(), runtimeID,
		protocol.TypeReqDiscoverCapabilities,
		protocol.ReqDiscoverCapabilities{Workspace: workspace},
		&raw, rpcTimeoutDiscover,
	)
	if mapped := mapRPCError(err); mapped != nil {
		writeJSON(w, mapped.status, mapped.body)
		return
	}
	writeRawJSON(w, raw)
}

func (s *Server) handleMarketplaceList(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	runtimeID := chi.URLParam(r, "id")
	if !s.userOwnsRuntime(r.Context(), u.ID, runtimeID) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "runtime_not_found"})
		return
	}
	refresh := r.URL.Query().Get("refresh") == "1"
	var raw json.RawMessage
	err := s.hub.RPCWithTimeout(
		r.Context(), runtimeID,
		protocol.TypeReqMarketplaceList,
		protocol.ReqMarketplaceList{Refresh: refresh},
		&raw, rpcTimeoutMarketplaceList,
	)
	if mapped := mapRPCError(err); mapped != nil {
		writeJSON(w, mapped.status, mapped.body)
		return
	}
	// The daemon serializes failures as {"error":"..."} with no MarketplaceData
	// shape. Surface that as a non-2xx so the dialog's error UI fires instead
	// of silently treating it as an empty plugin list.
	if msg := extractDaemonError(raw); msg != "" {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "marketplace_list_failed", "message": msg})
		return
	}
	// Append plugins discovered from the user's sidebar marketplace_sources
	// to the daemon-supplied list. Best-effort: if merging fails we fall back
	// to the daemon-only response so the dialog stays usable.
	merged, mergeErr := s.mergeSidebarMarketplaces(r.Context(), u.ID, raw)
	if mergeErr != nil {
		writeRawJSON(w, raw)
		return
	}
	writeRawJSON(w, merged)
}

// extractDaemonError returns the "error" field's value if raw is a payload of
// the form {"error":"..."} (daemon failure envelope), and "" for any other
// shape — including a normal MarketplaceData response that happens to also
// carry an error sub-field.
func extractDaemonError(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var probe struct {
		Error     string             `json:"error"`
		Available *[]json.RawMessage `json:"available"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return ""
	}
	if probe.Available != nil {
		return ""
	}
	return probe.Error
}

type marketplaceInstallReq struct {
	PluginID      string `json:"pluginId"`
	Scope         string `json:"scope"`
	WorkspacePath string `json:"workspacePath"`
}

func (s *Server) handleMarketplaceInstall(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFromContext(r.Context())
	if u == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	runtimeID := chi.URLParam(r, "id")
	if !s.userOwnsRuntime(r.Context(), u.ID, runtimeID) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "runtime_not_found"})
		return
	}
	var req marketplaceInstallReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_json"})
		return
	}
	if req.PluginID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing_pluginId"})
		return
	}
	if req.Scope == "" {
		req.Scope = "user"
	}
	workspacePath := req.WorkspacePath
	if req.Scope == "project" {
		if workspacePath == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error":   "missing_workspace_path",
				"message": "project-scope install needs a workspacePath",
			})
			return
		}
		// claude plugin install --scope project runs from the
		// workspace dir, so the dir has to exist before the daemon
		// shells out. Use the same browse-roots-gated mkdir path
		// agent create uses; rejects anything outside the daemon's
		// configured roots even if the SPA tried to sneak one in.
		var vres protocol.RespValidateDir
		verr := s.hub.RPC(r.Context(), runtimeID, protocol.TypeReqValidateDir,
			protocol.ReqValidateDir{Path: workspacePath, Create: true}, &vres)
		if mapped := mapRPCError(verr); mapped != nil {
			writeJSON(w, mapped.status, mapped.body)
			return
		}
		if !vres.OK {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error":   "invalid_working_dir",
				"message": vres.Error,
			})
			return
		}
		workspacePath = vres.Path
	}
	// If pluginId carries a marketplace name that matches one of the user's
	// sidebar sources (which Claude CLI doesn't know about globally), tell
	// the daemon to lazy-register the marketplace before installing.
	preregisterURL := s.preregisterURLForPlugin(r.Context(), u.ID, req.PluginID)

	var raw json.RawMessage
	err := s.hub.RPCWithTimeout(
		r.Context(), runtimeID,
		protocol.TypeReqMarketplaceInstall,
		protocol.ReqMarketplaceInstall{
			PluginID:                  req.PluginID,
			Scope:                     req.Scope,
			WorkspacePath:             workspacePath,
			PreregisterMarketplaceURL: preregisterURL,
		},
		&raw, rpcTimeoutMarketplaceInst,
	)
	if mapped := mapRPCError(err); mapped != nil {
		writeJSON(w, mapped.status, mapped.body)
		return
	}
	writeRawJSON(w, raw)
}

type rpcErrorResp struct {
	status int
	body   map[string]string
}

func mapRPCError(err error) *rpcErrorResp {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, daemonws.ErrRuntimeOffline):
		return &rpcErrorResp{http.StatusServiceUnavailable, map[string]string{"error": "runtime_offline"}}
	case errors.Is(err, daemonws.ErrRPCTimeout):
		return &rpcErrorResp{http.StatusGatewayTimeout, map[string]string{"error": "runtime_timeout"}}
	default:
		return &rpcErrorResp{http.StatusBadGateway, map[string]string{"error": "rpc_failed", "message": err.Error()}}
	}
}

func writeRawJSON(w http.ResponseWriter, raw json.RawMessage) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if len(raw) == 0 {
		_, _ = w.Write([]byte("null"))
		return
	}
	_, _ = w.Write(raw)
}
