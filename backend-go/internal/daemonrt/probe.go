// Package daemonrt is the on-host daemon runtime: WS client to the
// server, capability probing of installed agent CLIs, and (in later
// phases) task execution.
package daemonrt

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// probedKinds are the agent CLIs we look for. Each present CLI is reported
// as a capability on register/heartbeat so the server can filter runtimes by
// harness when dispatching non-claude tasks.
var probedKinds = []probeSpec{
	{kind: "claude", args: []string{"--version"}},
	{kind: "codex", args: []string{"--version"}},
}

type probeSpec struct {
	kind string
	args []string
}

// ProbeCapabilities runs the version flag on each known agent CLI. CLIs
// missing from PATH are skipped (logged, since an empty capability list
// makes the runtime undispatchable and is otherwise invisible). Returns
// nil if none found.
func ProbeCapabilities(ctx context.Context) []protocol.Capability {
	var out []protocol.Capability
	for _, p := range probedKinds {
		if version, bin, ok := probeOne(ctx, p.kind, p.args); ok {
			if p.kind == protocol.HarnessCodex && versionBelow(version, codexMinVersion) {
				slog.Warn("codex version below tested floor; app-server protocol may not match",
					"version", version, "floor", codexMinVersion)
			}
			out = append(out, protocol.Capability{
				Kind:          p.kind,
				Version:       version,
				PluginSupport: pluginSupportProbe(ctx, p.kind, bin),
			})
		}
	}
	return out
}

var versionRE = regexp.MustCompile(`\d+\.\d+(?:\.\d+)?(?:[-+]\S+)?`)

// codexMinVersion is the floor the Phase-1 protocol assumptions were tested
// against (app-server JSON-RPC, thread/* methods). Older releases speak the
// legacy `codex proto` event protocol we deliberately don't implement.
const codexMinVersion = "0.100.0"

// versionBelow reports whether semver-ish a < b, comparing numeric
// major.minor.patch fields. Pre-release/build suffixes are ignored;
// unparseable fields compare as 0.
func versionBelow(a, b string) bool {
	pa, pb := versionNums(a), versionNums(b)
	for i := 0; i < 3; i++ {
		if pa[i] != pb[i] {
			return pa[i] < pb[i]
		}
	}
	return false
}

func versionNums(v string) [3]int {
	var out [3]int
	v, _, _ = strings.Cut(v, "-")
	v, _, _ = strings.Cut(v, "+")
	parts := strings.SplitN(v, ".", 3)
	for i := 0; i < len(parts) && i < 3; i++ {
		n, err := strconv.Atoi(strings.TrimSpace(parts[i]))
		if err != nil {
			break
		}
		out[i] = n
	}
	return out
}

// missLogged dedupes the not-on-PATH log to once per kind per process:
// re-probes run every reprobeEvery, and a host that intentionally lacks
// one CLI shouldn't accumulate the same line forever.
var missLogged sync.Map

func probeOne(ctx context.Context, kind string, args []string) (version, bin string, ok bool) {
	resolved, err := exec.LookPath(kind)
	if err != nil {
		if _, dup := missLogged.LoadOrStore(kind, true); !dup {
			slog.Info("agent CLI not found on PATH; capability not advertised",
				"kind", kind, "PATH", os.Getenv("PATH"))
		}
		return "", "", false
	}
	missLogged.Delete(kind) // reappeared (or first success): re-arm the miss log
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, kind, args...).Output()
	if err != nil {
		slog.Warn("agent CLI version probe failed; capability not advertised",
			"kind", kind, "bin", resolved, "err", err)
		return "", "", false
	}
	line := strings.TrimSpace(string(out))
	if line == "" {
		return "", resolved, true
	}
	if m := versionRE.FindString(line); m != "" {
		return m, resolved, true
	}
	// fall back to the raw first line so we still report SOMETHING
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	return strings.TrimSpace(line), resolved, true
}

// pluginSupportProbe reports whether the given harness binary supports the
// plugin subsystem. For claude, this is always true when the binary is
// present. For codex, it runs `<bin> plugin --help` with a 10-second timeout;
// exit 0 means the subcommand exists.
func pluginSupportProbe(ctx context.Context, kind, bin string) bool {
	if kind == protocol.HarnessClaude {
		return true
	}
	// codex: probe `plugin --help`; exit 0 → subcommand exists
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := exec.CommandContext(cctx, bin, "plugin", "--help").Run()
	return err == nil
}
