package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestParseCodexProviderConfig(t *testing.T) {
	raw := `# 填写你默认使用的模型
model = "gpt-5.5"
model_provider = "trend"
model_reasoning_effort = "high"

[model_providers.other]
base_url = "https://wrong.example.com/v1"
env_key = "WRONG_TOKEN"

[model_providers.trend]
name = 'trend'
# API的基本URL
base_url = "https://api.example.com/prod/v1" # inline comment
env_key = "RDSEC_API_TOKEN"

[projects."/Users/x"]
trust_level = "trusted"
`
	base, envKey := parseCodexProviderConfig(raw)
	if base != "https://api.example.com/prod/v1" {
		t.Errorf("base = %q, want https://api.example.com/prod/v1", base)
	}
	if envKey != "RDSEC_API_TOKEN" {
		t.Errorf("envKey = %q, want RDSEC_API_TOKEN", envKey)
	}

	// No top-level model_provider → nothing resolves.
	base, envKey = parseCodexProviderConfig("[model_providers.x]\nbase_url = \"https://x\"\nenv_key = \"K\"\n")
	if base != "" || envKey != "" {
		t.Errorf("expected empty result without model_provider, got %q/%q", base, envKey)
	}
}

// codexModelsReq issues an authenticated GET against the models route.
func codexModelsReq(t *testing.T, s *Server, bearer string) ccswitchModelsResp {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/api/cc-switch/models?harness=codex", nil)
	r.Header.Set("Authorization", "Bearer "+bearer)
	w := httptest.NewRecorder()
	s.Routes().ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", w.Code, w.Body.String())
	}
	var resp ccswitchModelsResp
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("bad JSON: %v", err)
	}
	return resp
}

func TestCodexModelsDynamicFromProviderGateway(t *testing.T) {
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok-123" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.5"},{"id":"claude-fable-5"}]}`))
	}))
	defer gw.Close()

	home := t.TempDir()
	cfg := "model_provider = \"gw\"\n[model_providers.gw]\nbase_url = \"" + gw.URL + "/v1\"\nenv_key = \"TEST_GW_TOKEN\"\n"
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", home)
	t.Setenv("TEST_GW_TOKEN", "tok-123")

	s, sess := setupSettingsServer(t)
	resp := codexModelsReq(t, s, sess)
	if !resp.ProxyEnabled {
		t.Errorf("proxy_enabled = false, want true (dynamic gateway path)")
	}
	ids := map[string]bool{}
	for _, m := range resp.Models {
		ids[m.ID] = true
	}
	// 网关全量：不过滤模型家族。
	if !ids["gpt-5.5"] || !ids["claude-fable-5"] {
		t.Errorf("models = %v, want gateway's full list", resp.Models)
	}
}

func TestCodexModelsStaticFallback(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir()) // no config.toml → static catalog
	s, sess := setupSettingsServer(t)
	resp := codexModelsReq(t, s, sess)
	if resp.ProxyEnabled {
		t.Errorf("proxy_enabled = true, want false (static fallback)")
	}
	found := false
	for _, m := range resp.Models {
		if m.ID == "gpt-5.5" {
			found = true
		}
	}
	if !found {
		t.Errorf("static catalog missing gpt-5.5: %v", resp.Models)
	}
}
