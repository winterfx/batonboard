package daemonrt

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/winterfx/batonboard/backend-go/internal/capabilities"
)

func TestTaskRunUsesPluginDirsNotProjectScope(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, "claude")
	callsLog := filepath.Join(home, "calls.log")
	script := "#!/usr/bin/env bash\necho \"ARGS=$*\" >> " + callsLog + "\nexit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	pocket := filepath.Join(home, "pocket")
	if err := os.MkdirAll(filepath.Join(pocket, "plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pocket, "plugins", "installed_plugins.json"),
		[]byte(`{"plugins":{"p@m":[{"scope":"user","installPath":"/cache/p","version":"1"}]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	caps := capabilities.NewService(home, bin).WithConfigDir(pocket)

	dirs, errs := caps.ResolvePluginDirs(context.Background(), []string{"p@m"}, nil)
	if len(errs) != 0 || len(dirs) != 1 || dirs[0] != "/cache/p" {
		t.Fatalf("resolve = %v errs=%v", dirs, errs)
	}
	// Already installed in the pocket => zero shell-outs, in particular no
	// project-scope install.
	if _, err := os.Stat(callsLog); !os.IsNotExist(err) {
		t.Fatalf("unexpected shell-outs: see %s", callsLog)
	}
}

func TestCodexPluginGatesFullTable(t *testing.T) {
	home := t.TempDir()
	pocket := filepath.Join(home, "codex-pocket")
	if err := os.MkdirAll(pocket, 0o755); err != nil {
		t.Fatal(err)
	}
	// two installed plugins in the pocket config; agent declares only one
	if err := os.WriteFile(filepath.Join(pocket, "config.toml"),
		[]byte("[plugins.\"mine@m\"]\nenabled = true\n[plugins.\"other@m\"]\nenabled = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	caps := capabilities.NewService(home, "/bin/false").WithCodexConfigDir(pocket).WithCodexBinary("/bin/false")
	tr := &taskRunner{caps: caps}
	gates := tr.codexPluginGates(context.Background(), []string{"mine@m"}, nil, "task", "t1")
	if len(gates) != 2 || gates["mine@m"] != true || gates["other@m"] != false {
		t.Fatalf("gates=%v", gates)
	}
}

func TestCodexPluginGatesNilWhenNothingToManage(t *testing.T) {
	home := t.TempDir()
	pocket := filepath.Join(home, "empty-pocket")
	if err := os.MkdirAll(pocket, 0o755); err != nil {
		t.Fatal(err)
	}
	caps := capabilities.NewService(home, "/bin/false").WithCodexConfigDir(pocket).WithCodexBinary("/bin/false")
	tr := &taskRunner{caps: caps}
	if gates := tr.codexPluginGates(context.Background(), nil, nil, "task", "t1"); gates != nil {
		t.Fatalf("want nil, got %v", gates)
	}
}

func TestTaskTimeoutFromEnv(t *testing.T) {
	t.Run("unset uses default", func(t *testing.T) {
		t.Setenv("OPEN_TICKETS_TASK_TIMEOUT", "")
		if got := taskTimeoutFromEnv(); got != defaultTaskTimeout {
			t.Errorf("got %v, want default %v", got, defaultTaskTimeout)
		}
	})
	t.Run("valid duration", func(t *testing.T) {
		t.Setenv("OPEN_TICKETS_TASK_TIMEOUT", "90m")
		if got := taskTimeoutFromEnv(); got != 90*time.Minute {
			t.Errorf("got %v, want 90m", got)
		}
	})
	for _, bad := range []string{"nonsense", "0", "-5m"} {
		t.Run("invalid falls back: "+bad, func(t *testing.T) {
			t.Setenv("OPEN_TICKETS_TASK_TIMEOUT", bad)
			if got := taskTimeoutFromEnv(); got != defaultTaskTimeout {
				t.Errorf("%q: got %v, want default %v", bad, got, defaultTaskTimeout)
			}
		})
	}
}
