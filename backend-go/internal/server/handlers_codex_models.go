package server

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/winterfx/batonboard/backend-go/pkg/agentkind"
)

// codexStaticModels is the fallback catalog when no custom provider gateway
// is reachable (official ChatGPT login, missing config.toml, or gateway
// failure). Mirrors multica's curated list; the frontend always allows
// free-text entry on top, so staleness degrades gracefully.
func codexStaticModels() []ccswitchModel {
	return []ccswitchModel{
		{ID: "gpt-5.5", Name: "GPT-5.5"},
		{ID: "gpt-5.5-mini", Name: "GPT-5.5 mini"},
		{ID: "gpt-5.4", Name: "GPT-5.4"},
		{ID: "gpt-5.4-mini", Name: "GPT-5.4 mini"},
		{ID: "gpt-5.3-codex", Name: "GPT-5.3 Codex"},
		{ID: "gpt-5", Name: "GPT-5"},
		{ID: "o3", Name: "o3"},
		{ID: "o3-mini", Name: "o3-mini"},
	}
}

// codexHomeDir resolves codex's home: $CODEX_HOME when set, else ~/.codex.
// Mirrors pkg/agentkind's resolveCodexHome (unexported there).
func codexHomeDir() string {
	if h := strings.TrimSpace(os.Getenv("CODEX_HOME")); h != "" {
		return h
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".codex")
}

// parseCodexProviderConfig extracts the three keys the model-list path needs
// from codex's config.toml: top-level model_provider, then base_url and
// env_key inside [model_providers.<name>]. Shared with the spawn-time
// provider-auth resolution in pkg/agentkind.
func parseCodexProviderConfig(raw string) (base, envKey string) {
	return agentkind.ParseCodexProviderConfig(raw)
}

// handleGetCodexModels serves the codex model list, mirroring claude's
// layered fallback: the active custom provider's gateway /v1/models when
// configured and its token env var is set (proxy_enabled=true), else the
// static catalog (proxy_enabled=false).
func (s *Server) handleGetCodexModels(w http.ResponseWriter, r *http.Request) {
	if raw, err := os.ReadFile(filepath.Join(codexHomeDir(), "config.toml")); err == nil {
		base, envKey := parseCodexProviderConfig(string(raw))
		if token := os.Getenv(envKey); base != "" && envKey != "" && token != "" {
			if models := fetchProviderModels(r.Context(), base, token); len(models) > 0 {
				writeJSON(w, http.StatusOK, ccswitchModelsResp{ProxyEnabled: true, Models: models})
				return
			}
		}
	}
	writeJSON(w, http.StatusOK, ccswitchModelsResp{ProxyEnabled: false, Models: codexStaticModels()})
}
