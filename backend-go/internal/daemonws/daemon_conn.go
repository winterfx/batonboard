package daemonws

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

// daemonConn holds the live state of one daemon socket. The hub manages
// concurrency: only the read loop touches caps/lastSeen, and the hub
// reads them through snapshotCaps under daemonConn.mu.
type daemonConn struct {
	hub       *Hub
	conn      *websocket.Conn
	userID    string
	runtimeID string

	pending *pendingRPC

	mu       sync.RWMutex
	caps     []protocol.Capability
	lastSeen time.Time
}

// runLoop reads frames until the socket closes. We send a periodic ping
// from inside this same goroutine via a ticker; the coder/websocket lib
// handles concurrent writes safely.
func (d *daemonConn) runLoop(ctx context.Context) {
	pinger, pingerStop := pingerTicker(ctx, d)
	defer pingerStop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-pinger:
		default:
		}

		mt, data, err := d.conn.Read(ctx)
		if err != nil {
			closed := websocket.CloseStatus(err)
			if closed != -1 {
				slog.Info("daemon ws closed", "runtime", d.runtimeID, "code", closed)
			} else if !errors.Is(err, context.Canceled) {
				slog.Warn("daemon ws read", "runtime", d.runtimeID, "err", err)
			}
			return
		}
		if mt != websocket.MessageText {
			continue
		}
		frame, err := protocol.Decode(data)
		if err != nil {
			slog.Warn("daemon ws decode", "runtime", d.runtimeID, "err", err)
			continue
		}
		d.handleFrame(ctx, frame)
	}
}

func (d *daemonConn) handleFrame(ctx context.Context, f protocol.Frame) {
	switch f.Type {
	case protocol.TypeRegister:
		var p protocol.Register
		if err := f.DecodePayload(&p); err != nil {
			slog.Warn("decode register", "err", err)
			return
		}
		if p.RuntimeID != d.runtimeID {
			slog.Warn("register runtime mismatch", "token_runtime", d.runtimeID, "claim_runtime", p.RuntimeID)
			_ = d.conn.Close(websocket.StatusPolicyViolation, "runtime_mismatch")
			return
		}
		d.mu.Lock()
		d.caps = p.Capabilities
		d.lastSeen = d.hub.now()
		d.mu.Unlock()
		// Persist host info if it was empty (don't overwrite older user-set
		// values for arch/os — those come from pairing).
		_, _ = d.hub.db.ExecContext(
			ctx, `
			UPDATE runtimes
			SET status='online', last_seen_at=?,
			    daemon_version = ?,
			    hostname = COALESCE(NULLIF(hostname,''), ?),
			    os       = COALESCE(NULLIF(os,''), ?),
			    arch     = COALESCE(NULLIF(arch,''), ?)
			WHERE id = ?`,
			d.hub.now().UTC().Format(time.RFC3339),
			p.DaemonVersion,
			p.Hostname, p.OS, p.Arch,
			d.runtimeID,
		)
		d.hub.broadcastRuntimeState(d.userID, d.runtimeID)
		// Wake dispatchers for any agents on this runtime that had
		// todos sitting around — covers the "server booted first,
		// daemon connected later" race that would otherwise leave
		// pre-existing todos waiting for an external trigger.
		d.hub.fireRuntimeOnline(d.userID, d.runtimeID)

	case protocol.TypeHeartbeat:
		var p protocol.Heartbeat
		if err := f.DecodePayload(&p); err != nil {
			return
		}
		d.mu.Lock()
		d.lastSeen = d.hub.now()
		d.mu.Unlock()
		_, _ = d.hub.db.ExecContext(
			ctx, `
			UPDATE runtimes SET status='online', last_seen_at=? WHERE id=?`,
			d.hub.now().UTC().Format(time.RFC3339), d.runtimeID,
		)
		// Don't broadcast on every heartbeat — too noisy. Dashboards rely
		// on snapshot-on-connect plus register/agents_changed/disconnect
		// transitions for accuracy.

	case protocol.TypeAgentsChanged:
		var p protocol.AgentsChanged
		if err := f.DecodePayload(&p); err != nil {
			return
		}
		d.mu.Lock()
		d.caps = p.Capabilities
		d.mu.Unlock()
		d.hub.broadcastRuntimeState(d.userID, d.runtimeID)

	case protocol.TypeTaskEvent:
		var p protocol.TaskEvent
		if err := f.DecodePayload(&p); err != nil {
			return
		}
		if p.ConversationID != "" {
			d.hub.ingestConversationEvent(ctx, d.userID, p)
		} else {
			d.hub.ingestTaskEvent(ctx, d.userID, p)
		}

	case protocol.TypeReqTeamCall:
		d.hub.handleTeamCallFrame(d.userID, f, func(msg []byte) {
			wctx, cancel := context.WithTimeout(context.Background(), writeTimeout)
			defer cancel()
			_ = d.conn.Write(wctx, websocket.MessageText, msg)
		})

	default:
		// Route RPC responses (resp:*) back to the originator. Anything
		// else is a no-op; future message types land here too.
		if f.RequestID != "" && d.pending.deliver(f.RequestID, f) {
			return
		}
		slog.Debug("daemon ws unknown type", "type", f.Type)
	}
}

func (d *daemonConn) snapshotCaps() []protocol.Capability {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if len(d.caps) == 0 {
		return nil
	}
	out := make([]protocol.Capability, len(d.caps))
	copy(out, d.caps)
	return out
}

// pingerTicker returns a chan that fires on each ping interval; the
// runLoop drains it (best-effort). Returns a stop func.
func pingerTicker(ctx context.Context, d *daemonConn) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		t := time.NewTicker(pingInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				writeCtx, cancel := context.WithTimeout(ctx, writeTimeout)
				msg, _ := protocol.Encode(protocol.TypePing, protocol.Ping{Sent: time.Now()})
				_ = d.conn.Write(writeCtx, websocket.MessageText, msg)
				cancel()
				select {
				case ch <- struct{}{}:
				default:
				}
			}
		}
	}()
	return ch, cancel
}
