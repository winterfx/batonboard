package daemonws

import "testing"

func TestDaemonUpdateAvailable(t *testing.T) {
	cases := []struct {
		name              string
		daemonVer, latest string
		want              bool
	}{
		// The bug this fixes: server and daemon versions are now independent,
		// so equal stamped versions must NOT prompt.
		{"same concrete version", "1.2.0", "1.2.0", false},
		{"daemon older", "1.1.0", "1.2.0", true},
		{"daemon newer (e.g. local build ahead)", "1.3.0", "1.2.0", true},

		// Either side unknown/dev disables the check — no false prompts on
		// dev/unstamped daemons or servers without a daemon dist dir.
		{"daemon dev", "dev", "1.2.0", false},
		{"latest dev", "1.2.0", "dev", false},
		{"daemon empty", "", "1.2.0", false},
		{"latest empty (no dist dir)", "1.2.0", "", false},
		{"both empty", "", "", false},
		{"both dev", "dev", "dev", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := daemonUpdateAvailable(c.daemonVer, c.latest); got != c.want {
				t.Errorf("daemonUpdateAvailable(%q, %q) = %v, want %v", c.daemonVer, c.latest, got, c.want)
			}
		})
	}
}
