package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
	_ "modernc.org/sqlite"
)

type ccswitchModel struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type ccswitchModelsResp struct {
	ProxyEnabled bool            `json:"proxy_enabled"`
	Models       []ccswitchModel `json:"models"`
}

// bracketSuffix strips context-window suffixes like "[1M]" from model IDs.
var bracketSuffix = regexp.MustCompile(`\[.*?\]`)

// ccModelsCache memoizes the active provider's /models response for a few
// minutes so opening the agent dialog doesn't hit the gateway every time.
// Keyed by baseURL+token: switching providers in cc-switch invalidates it
// naturally. Package-level is fine — the server is a singleton.
var ccModelsCache struct {
	sync.Mutex
	key     string
	models  []ccswitchModel
	expires time.Time
}

// fetchProviderModels asks the active provider's gateway for its authoritative
// model list (GET <base>/v1/models, the standard models-list endpoint served
// by Anthropic, OpenAI-compatible gateways, and corporate proxies alike).
// Returns nil on any failure — the caller falls back to the local
// model_pricing heuristic. Both auth header styles are sent (Bearer +
// x-api-key) so it works against either convention.
func fetchProviderModels(ctx context.Context, baseURL, token string) []ccswitchModel {
	if baseURL == "" || token == "" {
		return nil
	}
	key := baseURL + "\x00" + token
	ccModelsCache.Lock()
	if ccModelsCache.key == key && time.Now().Before(ccModelsCache.expires) {
		m := ccModelsCache.models
		ccModelsCache.Unlock()
		return m
	}
	ccModelsCache.Unlock()

	u := strings.TrimRight(baseURL, "/")
	if strings.HasSuffix(u, "/v1") {
		u += "/models"
	} else {
		u += "/v1/models"
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u+"?limit=1000", nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("x-api-key", token)
	req.Header.Set("anthropic-version", "2023-06-01")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var body struct {
		Data []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&body); err != nil {
		return nil
	}
	models := make([]ccswitchModel, 0, len(body.Data))
	for _, d := range body.Data {
		if d.ID == "" {
			continue
		}
		name := d.DisplayName
		if name == d.ID {
			name = "" // avoid rendering the id twice in the combobox row
		}
		models = append(models, ccswitchModel{ID: d.ID, Name: name})
	}
	if len(models) == 0 {
		return nil
	}
	sort.Slice(models, func(i, j int) bool { return models[i].ID < models[j].ID })
	ccModelsCache.Lock()
	ccModelsCache.key = key
	ccModelsCache.models = models
	ccModelsCache.expires = time.Now().Add(5 * time.Minute)
	ccModelsCache.Unlock()
	return models
}

// handleGetCCSwitchModels reads cc-switch's local SQLite DB and returns the
// proxy status and the model list for the currently active provider.
// It derives the model set by extracting model-ID prefixes from the active
// provider's settings_config (e.g. "deepseek" → all deepseek-* models,
// "claude" → all claude-* models), then looks them up in model_pricing.
// Returns an empty response if cc-switch is not found, so the frontend
// degrades gracefully to a plain text input.
func (s *Server) handleGetCCSwitchModels(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("harness") == protocol.HarnessCodex {
		s.handleGetCodexModels(w, r)
		return
	}
	home, err := os.UserHomeDir()
	if err != nil {
		writeJSON(w, http.StatusOK, ccswitchModelsResp{})
		return
	}
	dbPath := filepath.Join(home, ".cc-switch", "cc-switch.db")
	if _, err := os.Stat(dbPath); err != nil {
		writeJSON(w, http.StatusOK, ccswitchModelsResp{})
		return
	}
	db, err := sql.Open("sqlite", dbPath+"?mode=ro&_pragma=busy_timeout(3000)")
	if err != nil {
		writeJSON(w, http.StatusOK, ccswitchModelsResp{})
		return
	}
	defer func() { _ = db.Close() }()

	var proxyEnabled bool
	_ = db.QueryRowContext(r.Context(),
		"SELECT proxy_enabled FROM proxy_config WHERE app_type='claude'").
		Scan(&proxyEnabled)

	// Read the active provider's settings_config to discover its model set.
	var settingsRaw string
	err = db.QueryRowContext(r.Context(),
		"SELECT settings_config FROM providers WHERE app_type='claude' AND is_current=1").
		Scan(&settingsRaw)
	if err != nil {
		// No active provider — return empty model list.
		writeJSON(w, http.StatusOK, ccswitchModelsResp{ProxyEnabled: proxyEnabled})
		return
	}

	// Parse env block. Preferred source: ask the provider's gateway itself for
	// its model list — the env-prefix heuristic below badly under-reports
	// gateways that serve many families (e.g. a corporate proxy exposing
	// claude + gemini + deepseek while its env only names one default model).
	var cfg struct {
		Env map[string]string `json:"env"`
	}
	if err := json.Unmarshal([]byte(settingsRaw), &cfg); err != nil {
		writeJSON(w, http.StatusOK, ccswitchModelsResp{ProxyEnabled: proxyEnabled})
		return
	}
	token := cfg.Env["ANTHROPIC_AUTH_TOKEN"]
	if token == "" {
		token = cfg.Env["ANTHROPIC_API_KEY"]
	}
	if models := fetchProviderModels(r.Context(), cfg.Env["ANTHROPIC_BASE_URL"], token); len(models) > 0 {
		writeJSON(w, http.StatusOK, ccswitchModelsResp{
			ProxyEnabled: proxyEnabled,
			Models:       models,
		})
		return
	}

	// Fallback: collect model-ID prefixes from *MODEL* keys and look them up
	// in cc-switch's local pricing table.
	prefixes := map[string]struct{}{}
	for k, v := range cfg.Env {
		if !strings.Contains(k, "MODEL") {
			continue
		}
		id := strings.TrimSpace(bracketSuffix.ReplaceAllString(v, ""))
		if id == "" {
			continue
		}
		// Take the part before the first "-" as the provider prefix.
		// "deepseek-v4-pro" → "deepseek", "claude-fable-5" → "claude".
		if dash := strings.Index(id, "-"); dash > 0 {
			prefixes[id[:dash]] = struct{}{}
		} else {
			prefixes[id] = struct{}{}
		}
	}
	if len(prefixes) == 0 {
		writeJSON(w, http.StatusOK, ccswitchModelsResp{ProxyEnabled: proxyEnabled})
		return
	}

	// Build a query that matches all model-id prefixes.
	var clauses []string
	var args []any
	for p := range prefixes {
		clauses = append(clauses, "model_id LIKE ?")
		args = append(args, p+"-%")
	}
	query := "SELECT model_id, display_name FROM model_pricing WHERE " +
		strings.Join(clauses, " OR ") + " ORDER BY display_name"

	rows, err := db.QueryContext(r.Context(), query, args...)
	if err != nil {
		writeJSON(w, http.StatusOK, ccswitchModelsResp{ProxyEnabled: proxyEnabled})
		return
	}
	defer func() { _ = rows.Close() }()

	var models []ccswitchModel
	for rows.Next() {
		var m ccswitchModel
		if err := rows.Scan(&m.ID, &m.Name); err == nil {
			models = append(models, m)
		}
	}
	writeJSON(w, http.StatusOK, ccswitchModelsResp{
		ProxyEnabled: proxyEnabled,
		Models:       models,
	})
}
