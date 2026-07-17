package daemonws

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

const (
	defaultRPCTimeout = 5 * time.Second
)

// pendingRPC tracks in-flight server→daemon RPCs. The reader goroutine in
// daemon_conn routes resp:* frames here by request_id.
type pendingRPC struct {
	mu sync.Mutex
	m  map[string]chan protocol.Frame
}

func newPendingRPC() *pendingRPC {
	return &pendingRPC{m: map[string]chan protocol.Frame{}}
}

func (p *pendingRPC) register(id string) chan protocol.Frame {
	ch := make(chan protocol.Frame, 1)
	p.mu.Lock()
	p.m[id] = ch
	p.mu.Unlock()
	return ch
}

func (p *pendingRPC) deliver(id string, f protocol.Frame) bool {
	p.mu.Lock()
	ch, ok := p.m[id]
	delete(p.m, id)
	p.mu.Unlock()
	if !ok {
		return false
	}
	select {
	case ch <- f:
	default:
	}
	return true
}

func (p *pendingRPC) cancel(id string) {
	p.mu.Lock()
	delete(p.m, id)
	p.mu.Unlock()
}

// RPC sends a request frame to the daemon owning runtimeID and waits for
// a matching response. Times out after defaultRPCTimeout. Use
// RPCWithTimeout for long-running RPCs (e.g. marketplace install).
func (h *Hub) RPC(ctx context.Context, runtimeID, reqType string, body any, out any) error {
	return h.RPCWithTimeout(ctx, runtimeID, reqType, body, out, defaultRPCTimeout)
}

// RPCWithTimeout is RPC with a caller-specified deadline. Use for operations
// that legitimately need more than 5s (marketplace list ~ tens of seconds,
// marketplace install ~ minutes). The write step still uses the default
// timeout — only the wait-for-reply leg honors the longer deadline.
func (h *Hub) RPCWithTimeout(ctx context.Context, runtimeID, reqType string, body any, out any, timeout time.Duration) error {
	h.mu.RLock()
	dc, ok := h.byRuntimeID[runtimeID]
	h.mu.RUnlock()
	if !ok {
		return ErrRuntimeOffline
	}

	id := uuid.NewString()
	ch := dc.pending.register(id)
	defer dc.pending.cancel(id)

	msg, err := protocol.EncodeReply(reqType, id, body)
	if err != nil {
		return fmt.Errorf("encode rpc: %w", err)
	}

	slog.Info("rpc send", "type", reqType, "runtime", runtimeID, "request_id", id, "timeout_ms", timeout.Milliseconds())
	start := time.Now()

	wctx, cancel := context.WithTimeout(ctx, defaultRPCTimeout)
	defer cancel()
	if err := dc.conn.Write(wctx, websocket.MessageText, msg); err != nil {
		slog.Warn("rpc write failed", "type", reqType, "runtime", runtimeID, "request_id", id, "err", err)
		return fmt.Errorf("write rpc: %w", err)
	}

	if timeout <= 0 {
		timeout = defaultRPCTimeout
	}
	select {
	case <-ctx.Done():
		slog.Warn("rpc canceled", "type", reqType, "runtime", runtimeID, "request_id", id, "elapsed_ms", time.Since(start).Milliseconds(), "err", ctx.Err())
		return ctx.Err()
	case <-time.After(timeout):
		slog.Warn("rpc timeout", "type", reqType, "runtime", runtimeID, "request_id", id, "elapsed_ms", time.Since(start).Milliseconds())
		return ErrRPCTimeout
	case f := <-ch:
		if out != nil {
			if err := f.DecodePayload(out); err != nil {
				slog.Warn("rpc decode failed", "type", reqType, "runtime", runtimeID, "request_id", id, "elapsed_ms", time.Since(start).Milliseconds(), "err", err)
				return fmt.Errorf("decode rpc response: %w", err)
			}
		}
		slog.Info("rpc ok", "type", reqType, "runtime", runtimeID, "request_id", id, "elapsed_ms", time.Since(start).Milliseconds())
		return nil
	}
}

// ErrRuntimeOffline is returned by RPC / SendToRuntime when no daemon is
// connected for the requested runtime.
var ErrRuntimeOffline = errors.New("runtime offline")

// ErrRPCTimeout is returned by RPC when the daemon doesn't respond in
// time.
var ErrRPCTimeout = errors.New("rpc timeout")

// SendToRuntime sends a fire-and-forget frame to the daemon for runtimeID.
// Unlike RPC there's no request_id and no waiting for a reply — the
// daemon owns its own response timing (task_event frames stream back
// asynchronously).
func (h *Hub) SendToRuntime(ctx context.Context, runtimeID, typ string, body any) error {
	h.mu.RLock()
	dc, ok := h.byRuntimeID[runtimeID]
	h.mu.RUnlock()
	if !ok {
		return ErrRuntimeOffline
	}
	msg, err := protocol.Encode(typ, body)
	if err != nil {
		return fmt.Errorf("encode frame: %w", err)
	}
	slog.Info("send to runtime", "type", typ, "runtime", runtimeID)
	wctx, cancel := context.WithTimeout(ctx, defaultRPCTimeout)
	defer cancel()
	if err := dc.conn.Write(wctx, websocket.MessageText, msg); err != nil {
		slog.Warn("send to runtime failed", "type", typ, "runtime", runtimeID, "err", err)
		return fmt.Errorf("write frame: %w", err)
	}
	return nil
}
