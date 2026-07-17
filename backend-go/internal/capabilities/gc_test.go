package capabilities

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/winterfx/batonboard/backend-go/pkg/agentkindtest"
)

func TestGCPluginsRemovesUnreferenced(t *testing.T) {
	home := t.TempDir()
	claudePocket := filepath.Join(home, "cp")
	codexPocket := filepath.Join(home, "xp")
	for _, d := range []string{claudePocket, codexPocket} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// claude pocket ledger: keep@m stays, drop@m goes
	if err := os.MkdirAll(filepath.Join(claudePocket, "plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudePocket, "plugins", "installed_plugins.json"), []byte(`{
		"plugins": {
			"keep@m": [{"scope":"user","installPath":"/k","version":"1"}],
			"drop@m": [{"scope":"user","installPath":"/d","version":"1"}]
		}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// codex pocket: keep@m + gone@m installed
	if err := os.WriteFile(filepath.Join(codexPocket, "config.toml"),
		[]byte("[plugins.\"keep@m\"]\nenabled = true\n[plugins.\"gone@m\"]\nenabled = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	callsLog := filepath.Join(home, "calls.log")
	script := "#!/usr/bin/env bash\necho \"BIN=$(basename $0) CFG=$CLAUDE_CONFIG_DIR XHOME=$CODEX_HOME ARGS=$*\" >> " + callsLog + "\nexit 0\n"
	claudeBin := filepath.Join(home, "claude")
	codexBin := filepath.Join(home, "codex")
	for _, b := range []string{claudeBin, codexBin} {
		if err := os.WriteFile(b, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	s := NewService(home, claudeBin).WithConfigDir(claudePocket).
		WithCodexConfigDir(codexPocket).WithCodexBinary(codexBin)
	res := s.GCPlugins(context.Background(), []string{"keep@m"})
	if len(res.Errors) != 0 || res.CodexSkipped {
		t.Fatalf("unexpected: %+v", res)
	}
	if len(res.ClaudeRemoved) != 1 || res.ClaudeRemoved[0] != "drop@m" {
		t.Fatalf("claude removed = %v", res.ClaudeRemoved)
	}
	if len(res.CodexRemoved) != 1 || res.CodexRemoved[0] != "gone@m" {
		t.Fatalf("codex removed = %v", res.CodexRemoved)
	}
	joined := strings.Join(readCalls(t, callsLog), "\n")
	if !strings.Contains(joined, "plugin uninstall drop@m") || strings.Contains(joined, "uninstall keep@m") {
		t.Fatalf("claude uninstall calls wrong:\n%s", joined)
	}
	if !strings.Contains(joined, "plugin remove gone@m") || strings.Contains(joined, "remove keep@m") {
		t.Fatalf("codex remove calls wrong:\n%s", joined)
	}
}

func TestGCPluginsSkipsCodexWhileActive(t *testing.T) {
	home := t.TempDir()
	codexPocket := filepath.Join(home, "xp")
	if err := os.MkdirAll(codexPocket, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexPocket, "config.toml"),
		[]byte("[plugins.\"gone@m\"]\nenabled = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	release := agentkindtest.HoldCodexRun(t, codexPocket)
	defer release()

	s := NewService(home, "/bin/false").WithCodexConfigDir(codexPocket).WithCodexBinary("/bin/false")
	res := s.GCPlugins(context.Background(), nil)
	if !res.CodexSkipped || len(res.CodexRemoved) != 0 {
		t.Fatalf("must skip while active: %+v", res)
	}
}

func TestGCPluginsNoopWithoutPockets(t *testing.T) {
	s := NewService(t.TempDir(), "/bin/false")
	res := s.GCPlugins(context.Background(), nil)
	if len(res.ClaudeRemoved)+len(res.CodexRemoved)+len(res.Errors) != 0 || res.CodexSkipped {
		t.Fatalf("expected total no-op: %+v", res)
	}
}
