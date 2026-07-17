package daemonrt

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/winterfx/batonboard/backend-go/internal/capabilities"
	"github.com/winterfx/batonboard/backend-go/internal/connstore"
	"github.com/winterfx/batonboard/backend-go/internal/daemoncli"
	"github.com/winterfx/batonboard/backend-go/pkg/agentkind"
	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// daemonConfigDir is where daemon-owned state lives (credentials.json,
// connectors.json) — derived from the credentials path so all three
// overrides (OPEN_TICKETS_CONFIG_DIR, XDG_CONFIG_HOME, ~/.config) stay in
// one place.
func daemonConfigDir() string {
	p, err := daemoncli.Path()
	if err != nil {
		return ""
	}
	return filepath.Dir(p)
}

// defaultRegistry is built once on first use and shared across reconnects.
// It must be lazy, not a package-var initializer: the desktop app repairs the
// minimal launchd PATH (augmentPath) at runtime, after package init, and the
// codex probe below needs that repaired PATH to find the binary.
var defaultRegistry = sync.OnceValue(buildDefaultRegistry)

// buildDefaultRegistry assembles the backends this daemon can dispatch to.
// Claude and the mock backend are always present; codex is registered only when
// a `codex` binary is on PATH, so a host without codex installed simply reports
// no codex capability (rather than accepting codex tasks it can't run). The
// registered kinds are logged once at startup for diagnosis.
func buildDefaultRegistry() *agentkind.Registry {
	cb := agentkind.DefaultClaudeBackend()
	if home, err := pkgHome("claude"); err == nil {
		cb.ConfigDir = home
	} else {
		slog.Warn("claude pocket home unavailable; sessions fall back to ~/.claude", "err", err)
	}
	backends := []agentkind.Backend{
		cb,
		&agentkind.MockBackend{},
	}
	if _, err := exec.LookPath("codex"); err == nil {
		cb := agentkind.DefaultCodexBackend()
		if home, err := pkgHome("codex"); err == nil {
			cb.ConfigDir = home
		} else {
			slog.Warn("codex pocket home unavailable; sessions fall back to ~/.codex", "err", err)
		}
		if userHome, err := os.UserHomeDir(); err == nil {
			cb.RealConfigPath = filepath.Join(userHome, ".codex", "config.toml")
		}
		backends = append(backends, cb)
	} else {
		slog.Info("codex binary not found on PATH; codex backend not registered")
	}
	reg := agentkind.NewRegistry(backends...)
	slog.Info("agent backends registered", "kinds", strings.Join(reg.Kinds(), ", "))
	return reg
}

const (
	heartbeatEvery = 15 * time.Second
	reprobeEvery   = 5 * time.Minute
	dialTimeout    = 10 * time.Second
	writeTimeout   = 5 * time.Second
)

// Config controls the daemon WS client.
type Config struct {
	Server    string
	Token     string
	RuntimeID string
	DaemonVer string // e.g. version from build info; optional
}

// Run loops forever: dial → register → heartbeat/reprobe until the socket
// drops, then reconnect with exponential backoff. Returns only when ctx
// is canceled.
func Run(ctx context.Context, cfg Config) error {
	if cfg.Server == "" || cfg.Token == "" || cfg.RuntimeID == "" {
		return fmt.Errorf("daemonrt: missing config")
	}
	backoff := time.Second
	bridge := newTeamBridge()
	teamAddr, err := startTeamMCP(bridge)
	if err != nil {
		slog.Warn("team MCP endpoint failed to start; team tools disabled", "err", err)
		teamAddr = ""
	}
	for ctx.Err() == nil {
		err := connectOnce(ctx, cfg, bridge, teamAddr)
		if ctx.Err() != nil {
			return nil //nolint:nilerr // ctx cancelled = clean shutdown; connectOnce's err is incidental
		}
		// A policy-violation close means the server deliberately kicked us:
		// "superseded" (another daemon took over this runtime) or
		// "runtime_mismatch". Reconnecting would just kick the new owner off
		// in turn — an endless ping-pong — so stand down cleanly instead.
		if websocket.CloseStatus(err) == websocket.StatusPolicyViolation {
			slog.Warn("daemon standing down — server closed the connection; another daemon owns this runtime", "err", err)
			// Surface it to the terminal too: the singleton lock catches a
			// duplicate up front, but if the daemon already running is an old
			// build without the lock, this is the only signal the user gets
			// that the one they just started is redundant.
			fmt.Fprintln(os.Stderr,
				"another batonboard-daemon is already connected for this runtime — exiting (only one daemon per server is allowed).")
			return nil
		}
		if err != nil {
			slog.Warn("daemon ws session ended", "err", err, "retry_in", backoff)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > 30*time.Second {
			backoff = 30 * time.Second
		}
	}
	return nil
}

// RunWithCreds is a convenience that loads creds from disk.
func RunWithCreds(ctx context.Context, daemonVer string) error {
	creds, err := daemoncli.Load()
	if err != nil {
		return err
	}
	if creds == nil {
		return fmt.Errorf("no credentials — run `batonboard-daemon login` first")
	}
	// Refuse to start a second daemon for the same (server, runtime): two of
	// them just supersede each other's WS connection in a loop on the server.
	release, err := acquireSingleton(creds.ServerURL, creds.RuntimeID)
	if err != nil {
		return err
	}
	defer release()
	return Run(ctx, Config{
		Server: creds.ServerURL, Token: creds.DaemonToken, RuntimeID: creds.RuntimeID,
		DaemonVer: daemonVer,
	})
}

func connectOnce(ctx context.Context, cfg Config, bridge *teamBridge, teamAddr string) error {
	browser, err := NewDirBrowser()
	if err != nil {
		slog.Warn("dir browser init", "err", err)
		browser = &DirBrowser{} // disabled, returns "browsing disabled"
	}
	slog.Info("dir browser ready", "roots", browser.Roots())

	wsURL, err := toWS(cfg.Server, "/ws/daemon")
	if err != nil {
		return err
	}
	dctx, cancel := context.WithTimeout(ctx, dialTimeout)
	conn, resp, err := websocket.Dial(dctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + cfg.Token}},
	})
	cancel()
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return fmt.Errorf("dial: %w", err)
	}
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "bye") }()
	// Symmetric with the server-side cap in daemonws/hub.go. Most frames
	// from the server are tiny (RunTask, CancelTask, RPC requests), but
	// we don't want a future large RPC payload to trip this either.
	conn.SetReadLimit(64 << 20)

	hostname, _ := os.Hostname()
	caps := ProbeCapabilities(ctx)
	reg := protocol.Register{
		RuntimeID:     cfg.RuntimeID,
		Hostname:      hostname,
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		Capabilities:  caps,
		DaemonVersion: cfg.DaemonVer,
	}
	if err := writeFrame(ctx, conn, protocol.TypeRegister, reg); err != nil {
		return fmt.Errorf("register: %w", err)
	}
	slog.Info("daemon connected", "runtime_id", cfg.RuntimeID, "caps", capsSummary(caps))

	bridge.SetSender(func(wctx context.Context, data []byte) error {
		return conn.Write(wctx, websocket.MessageText, data)
	})
	defer func() {
		bridge.SetSender(nil)
		bridge.FailAll("server connection lost")
	}()

	sessCtx, sessCancel := context.WithCancel(ctx)
	defer sessCancel()

	capsSvc := capabilities.NewService("", "")
	if home, err := pkgHome("claude"); err == nil {
		capsSvc = capsSvc.WithConfigDir(home)
	} else {
		slog.Warn("claude pocket home unavailable; capabilities fall back to ~/.claude", "err", err)
	}
	if home, err := pkgHome("codex"); err == nil {
		capsSvc = capsSvc.WithCodexConfigDir(home)
	} else {
		slog.Warn("codex pocket home unavailable; codex capabilities disabled", "err", err)
	}
	if bin := strings.TrimSpace(os.Getenv("OPEN_TICKETS_CODEX_BINARY")); bin != "" {
		capsSvc = capsSvc.WithCodexBinary(bin)
	}
	// Personal connector store: lives next to credentials.json in the daemon
	// config dir. Preflight reports its names as a satisfaction source; spawn
	// injects its values filtered per plugin declaration.
	connectors := connstore.New(daemonConfigDir())
	capsSvc = capsSvc.WithConnectorNames(connectors.Names)
	runner := newTaskRunner(defaultRegistry(), capsSvc, teamAddr, connectors)

	// Reader goroutine drains the read pump and dispatches inbound
	// frames (RPC requests, run_task, cancel_task). coder/websocket
	// handles pongs itself.
	readErr := make(chan error, 1)
	go func() {
		for {
			_, data, err := conn.Read(sessCtx)
			if err != nil {
				readErr <- err
				return
			}
			frame, derr := protocol.Decode(data)
			if derr != nil {
				slog.Warn("daemon decode", "err", derr)
				continue
			}
			handleServerFrame(sessCtx, conn, browser, runner, capsSvc, bridge, frame)
		}
	}()

	beatTick := time.NewTicker(heartbeatEvery)
	defer beatTick.Stop()
	probeTick := time.NewTicker(reprobeEvery)
	defer probeTick.Stop()

	lastCaps := caps
	for {
		select {
		case <-sessCtx.Done():
			return sessCtx.Err()
		case err := <-readErr:
			return err
		case <-beatTick.C:
			if err := writeFrame(sessCtx, conn, protocol.TypeHeartbeat, protocol.Heartbeat{
				RuntimeID: cfg.RuntimeID, Sent: time.Now(),
			}); err != nil {
				return fmt.Errorf("heartbeat write: %w", err)
			}
		case <-probeTick.C:
			fresh := ProbeCapabilities(sessCtx)
			if !sameCaps(fresh, lastCaps) {
				lastCaps = fresh
				if err := writeFrame(sessCtx, conn, protocol.TypeAgentsChanged, protocol.AgentsChanged{
					RuntimeID: cfg.RuntimeID, Capabilities: fresh,
				}); err != nil {
					return fmt.Errorf("agents_changed write: %w", err)
				}
			}
		}
	}
}

// handleServerFrame dispatches inbound frames from the server: dir-browse
// RPCs, task dispatch, ping. Unknown frame types are ignored.
//
// Capability / marketplace RPCs spawn goroutines so they can run for
// seconds (list) or minutes (install) without blocking heartbeats or
// other inbound frames.
func handleServerFrame(
	ctx context.Context, conn *websocket.Conn,
	browser *DirBrowser, runner *taskRunner, caps *capabilities.Service,
	bridge *teamBridge,
	f protocol.Frame,
) {
	switch f.Type {
	case protocol.TypeReqListDir:
		var req protocol.ReqListDir
		_ = f.DecodePayload(&req)
		_ = replyFrame(ctx, conn, protocol.TypeRespListDir, f.RequestID, browser.ListDir(req))
	case protocol.TypeReqValidateDir:
		var req protocol.ReqValidateDir
		_ = f.DecodePayload(&req)
		_ = replyFrame(ctx, conn, protocol.TypeRespValidateDir, f.RequestID, browser.ValidateDir(req))
	case protocol.TypeReqRemoveDir:
		var req protocol.ReqRemoveDir
		_ = f.DecodePayload(&req)
		_ = replyFrame(ctx, conn, protocol.TypeRespRemoveDir, f.RequestID, browser.RemoveDir(req))
	case protocol.TypeReqDiscoverCapabilities:
		var req protocol.ReqDiscoverCapabilities
		_ = f.DecodePayload(&req)
		go func() {
			res, err := caps.Discover(req.Workspace)
			if err != nil {
				_ = replyFrame(ctx, conn, protocol.TypeRespDiscoverCapabilities, f.RequestID,
					map[string]string{"error": err.Error()})
				return
			}
			_ = replyFrame(ctx, conn, protocol.TypeRespDiscoverCapabilities, f.RequestID, res)
		}()
	case protocol.TypeReqConnectorList:
		entries := runner.connectors.List()
		values := make([]protocol.ConnectorEntry, len(entries))
		for i, e := range entries {
			values[i] = protocol.ConnectorEntry{Name: e.Name, UpdatedAt: e.UpdatedAt}
		}
		_ = replyFrame(ctx, conn, protocol.TypeRespConnectorList, f.RequestID,
			protocol.RespConnectorList{Values: values})
	case protocol.TypeReqEnvProbe:
		var req protocol.ReqEnvProbe
		_ = f.DecodePayload(&req)
		probes := caps.ProbeEnv(req.Names)
		results := make([]protocol.EnvProbeResult, len(probes))
		for i, p := range probes {
			results[i] = protocol.EnvProbeResult{Name: p.Name, Satisfied: p.Satisfied, Source: p.Source}
		}
		_ = replyFrame(ctx, conn, protocol.TypeRespEnvProbe, f.RequestID,
			protocol.RespEnvProbe{Results: results})
	case protocol.TypeReqConnectorSet:
		var req protocol.ReqConnectorSet
		_ = f.DecodePayload(&req)
		resp := protocol.RespConnectorOK{OK: true}
		if err := runner.connectors.Set(req.Name, req.Value); err != nil {
			resp = protocol.RespConnectorOK{Error: err.Error()}
		}
		_ = replyFrame(ctx, conn, protocol.TypeRespConnectorSet, f.RequestID, resp)
	case protocol.TypeReqConnectorDelete:
		var req protocol.ReqConnectorDelete
		_ = f.DecodePayload(&req)
		resp := protocol.RespConnectorOK{OK: true}
		if err := runner.connectors.Delete(req.Name); err != nil {
			resp = protocol.RespConnectorOK{Error: err.Error()}
		}
		_ = replyFrame(ctx, conn, protocol.TypeRespConnectorDelete, f.RequestID, resp)
	case protocol.TypeReqMarketplaceList:
		var req protocol.ReqMarketplaceList
		_ = f.DecodePayload(&req)
		go func() {
			data, err := caps.ListMarketplacePlugins(ctx, req.Refresh)
			if err != nil {
				_ = replyFrame(ctx, conn, protocol.TypeRespMarketplaceList, f.RequestID,
					map[string]string{"error": err.Error()})
				return
			}
			_ = replyFrame(ctx, conn, protocol.TypeRespMarketplaceList, f.RequestID, data)
		}()
	case protocol.TypeReqMarketplaceInstall:
		var req protocol.ReqMarketplaceInstall
		_ = f.DecodePayload(&req)
		go func() {
			result, err := caps.InstallMarketplacePlugin(ctx, req.PluginID, req.Scope, req.WorkspacePath, req.PreregisterMarketplaceURL)
			if err != nil {
				_ = replyFrame(ctx, conn, protocol.TypeRespMarketplaceInstall, f.RequestID,
					map[string]string{"error": err.Error()})
				return
			}
			_ = replyFrame(ctx, conn, protocol.TypeRespMarketplaceInstall, f.RequestID, result)
		}()
	case protocol.TypeReqUninstallProjectPlugins:
		var req protocol.ReqUninstallProjectPlugins
		_ = f.DecodePayload(&req)
		go func() {
			r := caps.UninstallProjectPlugins(ctx, req.WorkspacePath)
			_ = replyFrame(ctx, conn, protocol.TypeRespUninstallProjectPlugins, f.RequestID,
				protocol.RespUninstallProjectPlugins{Removed: r.Removed, Errors: r.Errors})
		}()
	case protocol.TypeReqMarketplaceRemove:
		var req protocol.ReqMarketplaceRemove
		_ = f.DecodePayload(&req)
		go func() {
			_ = replyFrame(ctx, conn, protocol.TypeRespMarketplaceRemove, f.RequestID,
				caps.RemoveMarketplace(ctx, req.Name))
		}()
	case protocol.TypeReqMarketplaceUpdate:
		var req protocol.ReqMarketplaceUpdate
		_ = f.DecodePayload(&req)
		go func() {
			r := caps.UpdatePluginsFromMarketplace(ctx, req.Marketplace)
			_ = replyFrame(ctx, conn, protocol.TypeRespMarketplaceUpdate, f.RequestID,
				protocol.RespMarketplaceUpdate{Updated: r.Updated, Errors: r.Errors})
		}()
	case protocol.TypeReqResolveWorkspaceFile:
		var req protocol.ReqResolveWorkspaceFile
		_ = f.DecodePayload(&req)
		go func() {
			_ = replyFrame(ctx, conn, protocol.TypeRespResolveWorkspaceFile, f.RequestID, resolveWorkspaceFile(req))
		}()
	case protocol.TypeReqReadSessionJSONL:
		var req protocol.ReqReadSessionJSONL
		_ = f.DecodePayload(&req)
		_ = replyFrame(ctx, conn, protocol.TypeRespReadSessionJSONL, f.RequestID, readSessionJSONL(req))
	case protocol.TypeRunTask:
		var req protocol.RunTask
		if err := f.DecodePayload(&req); err != nil {
			return
		}
		runner.Run(ctx, conn, req)
	case protocol.TypeChatMessage:
		var req protocol.ChatMessage
		if err := f.DecodePayload(&req); err != nil {
			return
		}
		runner.RunChat(ctx, conn, req)
	case protocol.TypeCancelTask:
		var req protocol.CancelTask
		if err := f.DecodePayload(&req); err != nil {
			return
		}
		runner.Cancel(req.TaskID)
	case protocol.TypeReqAgentPlan:
		var req protocol.ReqAgentPlan
		_ = f.DecodePayload(&req)
		go func() {
			_ = replyFrame(ctx, conn, protocol.TypeRespAgentPlan, f.RequestID, runAgentPlan(ctx, defaultRegistry(), caps, req))
		}()
	case protocol.TypeRunConversationTurn:
		var req protocol.RunConversationTurn
		if err := f.DecodePayload(&req); err != nil {
			return
		}
		runner.RunConversationTurn(ctx, conn, req)
	case protocol.TypeCancelConversationTurn:
		var req protocol.CancelConversationTurn
		if err := f.DecodePayload(&req); err != nil {
			return
		}
		runner.CancelConversation(req.ConversationID, req.AgentID)
	case protocol.TypeCleanupTaskWorkspace:
		var req protocol.CleanupTaskWorkspace
		if err := f.DecodePayload(&req); err != nil {
			return
		}
		// Spin into a goroutine so a slow rm -rf doesn't block the
		// daemon's read loop — workspace teardown is fire-and-forget.
		go runner.CleanupWorkspace(req)
	case protocol.TypeForgetCredentials:
		// Server reset revoked this runtime's token. Drop our local
		// credentials so the next `daemon run` re-pairs cleanly, then exit.
		slog.Warn("server requested credential reset — deleting local credentials and exiting")
		if _, err := daemoncli.Delete(); err != nil {
			slog.Error("forget credentials", "err", err)
		}
		os.Exit(0)
	case protocol.TypeReqGCPlugins:
		var req protocol.ReqGCPlugins
		if err := f.DecodePayload(&req); err != nil {
			slog.Warn("gc_plugins: bad payload; refusing to GC with empty keep-set", "err", err)
			break
		}
		go func() {
			result := caps.GCPlugins(ctx, req.Keep)
			_ = replyFrame(ctx, conn, protocol.TypeRespGCPlugins, f.RequestID,
				protocol.RespGCPlugins{
					ClaudeRemoved: result.ClaudeRemoved,
					CodexRemoved:  result.CodexRemoved,
					CodexSkipped:  result.CodexSkipped,
					Errors:        result.Errors,
				})
		}()
	case protocol.TypeRespTeamCall:
		if !bridge.Deliver(f) {
			slog.Debug("stale team call response", "request_id", f.RequestID)
		}
	case protocol.TypePing:
		// drained; nothing to do
	}
}

func replyFrame(ctx context.Context, conn *websocket.Conn, typ, requestID string, body any) error {
	msg, err := protocol.EncodeReply(typ, requestID, body)
	if err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	return conn.Write(wctx, websocket.MessageText, msg)
}

func writeFrame(ctx context.Context, conn *websocket.Conn, typ string, body any) error {
	msg, err := protocol.Encode(typ, body)
	if err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	if err := conn.Write(wctx, websocket.MessageText, msg); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("write deadline")
		}
		return err
	}
	return nil
}

// toWS rewrites http(s)://host[:port] into ws(s)://host[:port]<path>.
func toWS(server, path string) (string, error) {
	u, err := url.Parse(server)
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	default:
		return "", fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	u.Path = strings.TrimRight(u.Path, "/") + path
	return u.String(), nil
}

func sameCaps(a, b []protocol.Capability) bool {
	if len(a) != len(b) {
		return false
	}
	ca := make([]protocol.Capability, len(a))
	cb := make([]protocol.Capability, len(b))
	copy(ca, a)
	copy(cb, b)
	sort.Slice(ca, func(i, j int) bool { return ca[i].Kind < ca[j].Kind })
	sort.Slice(cb, func(i, j int) bool { return cb[i].Kind < cb[j].Kind })
	for i := range ca {
		if ca[i] != cb[i] {
			return false
		}
	}
	return true
}

func capsSummary(caps []protocol.Capability) string {
	if len(caps) == 0 {
		return "(none)"
	}
	parts := make([]string, 0, len(caps))
	for _, c := range caps {
		parts = append(parts, c.Kind+"@"+c.Version)
	}
	return strings.Join(parts, ", ")
}
