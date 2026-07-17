package capabilities

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureCodexPluginsInstallsMissing(t *testing.T) {
	home := t.TempDir()
	pocket := filepath.Join(home, "codex-pocket")
	if err := os.MkdirAll(pocket, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(home, "codex")
	callsLog := filepath.Join(home, "calls.log")
	script := "#!/usr/bin/env bash\necho \"HOME=$CODEX_HOME ARGS=$*\" >> " + callsLog + "\nexit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	s := NewService(home, "/bin/false").WithCodexConfigDir(pocket).WithCodexBinary(bin)
	installed, errs := s.EnsureCodexPlugins(context.Background(), []string{"p@m"}, []string{"https://example.com/m.git"})
	if len(errs) != 0 {
		t.Fatalf("unexpected errs: %v", errs)
	}
	if len(installed) == 0 {
		t.Fatalf("installed set empty")
	}
	calls := readCalls(t, callsLog)
	joined := strings.Join(calls, "\n")
	if !strings.Contains(joined, "plugin marketplace add https://example.com/m.git") ||
		!strings.Contains(joined, "plugin add p@m") {
		t.Fatalf("missing expected shell-outs:\n%s", joined)
	}
	for _, c := range calls {
		if !strings.Contains(c, "HOME="+pocket) {
			t.Fatalf("shell-out escaped the pocket: %q", c)
		}
	}
}

func TestEnsureCodexPluginsSkipsInstalled(t *testing.T) {
	home := t.TempDir()
	pocket := filepath.Join(home, "codex-pocket")
	if err := os.MkdirAll(pocket, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pocket, "config.toml"),
		[]byte("[plugins.\"p@m\"]\nenabled = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewService(home, "/bin/false").WithCodexConfigDir(pocket).WithCodexBinary("/bin/false")
	installed, errs := s.EnsureCodexPlugins(context.Background(), []string{"p@m"}, nil)
	if len(errs) != 0 || len(installed) != 1 || installed[0] != "p@m" {
		t.Fatalf("installed=%v errs=%v", installed, errs)
	}
}

func TestInstalledCodexPluginsFromCacheDirs(t *testing.T) {
	home := t.TempDir()
	pocket := filepath.Join(home, "codex-pocket")
	if err := os.MkdirAll(filepath.Join(pocket, "plugins", "cache", "mkt", "tool"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := NewService(home, "/bin/false").WithCodexConfigDir(pocket)
	keys, err := s.InstalledCodexPlugins()
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || keys[0] != "tool@mkt" {
		t.Fatalf("keys=%v", keys)
	}
}

func TestInstalledCodexPluginsUnionDedup(t *testing.T) {
	home := t.TempDir()
	pocket := filepath.Join(home, "codex-pocket")
	if err := os.MkdirAll(filepath.Join(pocket, "plugins", "cache", "m", "p"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pocket, "config.toml"),
		[]byte("[plugins.\"p@m\"]\nenabled = true\n[plugins.\"other@m\"]\nenabled = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewService(home, "/bin/false").WithCodexConfigDir(pocket)
	keys, err := s.InstalledCodexPlugins()
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 || keys[0] != "other@m" || keys[1] != "p@m" {
		t.Fatalf("want deduped sorted [other@m p@m], got %v", keys)
	}
}
