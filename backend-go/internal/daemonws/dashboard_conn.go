package daemonws

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/coder/websocket"
)

// dashboardConn holds a live dashboard browser socket. Reads are discarded
// (no client→server messages in P3); writes come from hub.broadcast through
// the send channel.
type dashboardConn struct {
	hub    *Hub
	conn   *websocket.Conn
	userID string
	send   chan []byte
}

func (d *dashboardConn) runLoop(ctx context.Context) {
	readCtx, cancelRead := context.WithCancel(ctx)
	defer cancelRead()

	// Reader: drain to detect client disconnect.
	go func() {
		for {
			if _, _, err := d.conn.Read(readCtx); err != nil {
				cancelRead()
				return
			}
		}
	}()

	for {
		select {
		case <-readCtx.Done():
			return
		case msg := <-d.send:
			writeCtx, cancel := context.WithTimeout(readCtx, writeTimeout)
			err := d.conn.Write(writeCtx, websocket.MessageText, msg)
			cancel()
			if err != nil {
				if !errors.Is(err, context.Canceled) {
					slog.Warn("dashboard ws write", "user", d.userID, "err", err)
				}
				return
			}
		case <-time.After(pingInterval):
			// Keepalive — coder/websocket does its own pongs, this just
			// surfaces a write so dead client sockets get cleaned up.
			writeCtx, cancel := context.WithTimeout(readCtx, writeTimeout)
			err := d.conn.Write(writeCtx, websocket.MessageText, []byte(`{"type":"ping"}`))
			cancel()
			if err != nil {
				return
			}
		}
	}
}
