package agentkind

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseCodexProviderConfig(t *testing.T) {
	cases := []struct {
		name     string
		raw      string
		wantBase string
		wantKey  string
	}{
		{
			name: "custom provider with env_key",
			raw: `model = "gpt-5.6"
model_provider = "trend"

[model_providers.trend]
name = "trend"
base_url = "https://gw.example.com/v1" # gateway
env_key = "RDSEC_API_TOKEN"
`,
			wantBase: "https://gw.example.com/v1",
			wantKey:  "RDSEC_API_TOKEN",
		},
		{
			name:    "no model_provider",
			raw:     `model = "gpt-5.6"`,
			wantKey: "",
		},
		{
			name: "provider without section",
			raw: `model_provider = "openai"
[tui]
theme = "dark"
`,
			wantKey: "",
		},
		{
			name: "model_provider inside a table is ignored",
			raw: `[tui]
model_provider = "trend"

[model_providers.trend]
env_key = "TOKEN"
`,
			wantKey: "",
		},
		{
			name: "other provider sections skipped",
			raw: `model_provider = "b"
[model_providers.a]
env_key = "A_TOKEN"
[model_providers.b]
env_key = "B_TOKEN"
`,
			wantKey: "B_TOKEN",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base, key := ParseCodexProviderConfig(tc.raw)
			if base != tc.wantBase || key != tc.wantKey {
				t.Fatalf("got (%q, %q), want (%q, %q)", base, key, tc.wantBase, tc.wantKey)
			}
		})
	}
}

// writeProviderConfig writes a pocket config.toml declaring provider "trend"
// with the given env_key and returns the codex home dir.
func writeProviderConfig(t *testing.T, envKey string) string {
	t.Helper()
	home := t.TempDir()
	raw := "model_provider = \"trend\"\n[model_providers.trend]\nenv_key = \"" + envKey + "\"\n"
	if envKey == "" {
		raw = "model_provider = \"trend\"\n[model_providers.trend]\nname = \"trend\"\n"
	}
	if err := os.WriteFile(filepath.Join(home, codexConfigFile), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestEnsureProviderEnv_AlreadyPresent(t *testing.T) {
	home := writeProviderConfig(t, "PROV_TOKEN")
	b := &CodexBackend{LookupLoginEnv: func(context.Context, string) (string, error) {
		t.Fatal("probe must not run when the variable is already set")
		return "", nil
	}}
	in := []string{"PATH=/bin", "PROV_TOKEN=abc"}
	out, err := b.ensureProviderEnv(context.Background(), home, in)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 {
		t.Fatalf("env changed: %v", out)
	}
}

func TestEnsureProviderEnv_ProbeInjects(t *testing.T) {
	home := writeProviderConfig(t, "PROV_TOKEN")
	b := &CodexBackend{LookupLoginEnv: func(_ context.Context, name string) (string, error) {
		if name != "PROV_TOKEN" {
			t.Fatalf("probed %q", name)
		}
		return "secret", nil
	}}
	out, err := b.ensureProviderEnv(context.Background(), home, []string{"PATH=/bin", "PROV_TOKEN="})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range out {
		if e == "PROV_TOKEN=secret" {
			found = true
		}
		if e == "PROV_TOKEN=" {
			t.Fatalf("stale empty entry kept: %v", out)
		}
	}
	if !found {
		t.Fatalf("token not injected: %v", out)
	}
}

func TestEnsureProviderEnv_ProbeEmptyFailsWithActionableError(t *testing.T) {
	home := writeProviderConfig(t, "PROV_TOKEN")
	b := &CodexBackend{LookupLoginEnv: func(context.Context, string) (string, error) {
		return "", nil
	}}
	_, err := b.ensureProviderEnv(context.Background(), home, []string{"PATH=/bin"})
	if err == nil {
		t.Fatal("want error")
	}
	if !strings.Contains(err.Error(), "PROV_TOKEN") || !strings.Contains(err.Error(), "launchctl setenv") {
		t.Fatalf("error not actionable: %v", err)
	}
}

func TestEnsureProviderEnv_NoEnvKeyNoop(t *testing.T) {
	home := writeProviderConfig(t, "")
	b := &CodexBackend{LookupLoginEnv: func(context.Context, string) (string, error) {
		t.Fatal("probe must not run without an env_key")
		return "", nil
	}}
	out, err := b.ensureProviderEnv(context.Background(), home, []string{"PATH=/bin"})
	if err != nil || len(out) != 1 {
		t.Fatalf("want noop, got %v, %v", out, err)
	}
}

func TestEnsureProviderEnv_MissingConfigNoop(t *testing.T) {
	b := &CodexBackend{}
	out, err := b.ensureProviderEnv(context.Background(), t.TempDir(), []string{"PATH=/bin"})
	if err != nil || len(out) != 1 {
		t.Fatalf("want noop, got %v, %v", out, err)
	}
}

func TestEnsureProviderEnv_ConfigReadError(t *testing.T) {
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, codexConfigFile), 0o700); err != nil {
		t.Fatal(err)
	}
	b := &CodexBackend{}
	_, err := b.ensureProviderEnv(context.Background(), home, []string{"PATH=/bin"})
	if err == nil || !strings.Contains(err.Error(), "read codex provider config") {
		t.Fatalf("want config read error, got %v", err)
	}
}

func TestEnsureProviderEnv_MalformedEnvKeyIgnored(t *testing.T) {
	home := t.TempDir()
	raw := "model_provider = \"t\"\n[model_providers.t]\nenv_key = \"$(rm -rf /)\"\n"
	if err := os.WriteFile(filepath.Join(home, codexConfigFile), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	b := &CodexBackend{LookupLoginEnv: func(context.Context, string) (string, error) {
		t.Fatal("probe must not run for a non-env-var-shaped env_key")
		return "", nil
	}}
	if _, err := b.ensureProviderEnv(context.Background(), home, []string{"PATH=/bin"}); err != nil {
		t.Fatal(err)
	}
}

func TestExtractBetweenMarkers(t *testing.T) {
	const b, e = "__OT_ENV_BEGIN__", "__OT_ENV_END__"
	cases := []struct {
		out  string
		want string
	}{
		{b + "tok" + e, "tok"},
		{"rc noise\nmore " + b + "tok" + e, "tok"},
		// rc noise that itself contains the begin marker: LAST begin wins.
		{b + "junk" + e + " noise " + b + "tok" + e, "tok"},
		{b + "unterminated", ""},
		{"no markers", ""},
		{b + e, ""},
	}
	for _, tc := range cases {
		if got := extractBetweenMarkers([]byte(tc.out), b, e); got != tc.want {
			t.Errorf("extractBetweenMarkers(%q) = %q, want %q", tc.out, got, tc.want)
		}
	}
}
