package daemonrt

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// makeFakeBin writes a tiny shell script to dir/name that exits with the given
// code and returns the full path.
func makeFakeBin(t *testing.T, dir, name string, exitCode int) string {
	t.Helper()
	path := filepath.Join(dir, name)
	script := "#!/bin/sh\nexit " + string(rune('0'+exitCode)) + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("makeFakeBin: %v", err)
	}
	return path
}

func TestPluginSupportProbe(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	exit0 := makeFakeBin(t, dir, "exit0", 0)
	exit1 := makeFakeBin(t, dir, "exit1", 1)

	cases := []struct {
		name string
		kind string
		bin  string
		want bool
	}{
		{"claude always true", "claude", exit1, true},
		{"codex exit0", "codex", exit0, true},
		{"codex exit1", "codex", exit1, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := pluginSupportProbe(ctx, c.kind, c.bin)
			if got != c.want {
				t.Errorf("pluginSupportProbe(%q, %q) = %v, want %v", c.kind, c.bin, got, c.want)
			}
		})
	}
}

func TestVersionBelow(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"0.142.5", "0.100.0", false},
		{"0.99.9", "0.100.0", true},
		{"0.100.0", "0.100.0", false},
		{"0.100.1", "0.100.0", false},
		{"1.0", "0.100.0", false},
		{"0.100.0-beta", "0.100.0", false}, // pre-release tag ignored
		{"garbage", "0.100.0", true},       // unparseable compares as 0.0.0
		{"", "0.100.0", true},
	}
	for _, c := range cases {
		if got := versionBelow(c.a, c.b); got != c.want {
			t.Errorf("versionBelow(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}
