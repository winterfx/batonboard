package daemonws

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/winterfx/batonboard/backend-go/internal/auth"
	"github.com/winterfx/batonboard/backend-go/internal/config"
	"github.com/winterfx/batonboard/backend-go/internal/db"
	"github.com/winterfx/batonboard/backend-go/pkg/protocol"
)

type harness struct {
	t       *testing.T
	cfg     *config.Config
	db      *sql.DB
	hub     *Hub
	ts      *httptest.Server
	wsBase  string
	user    string
	runtime string
	token   string
	session string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	cfg := &config.Config{
		ServerURL:    "http://localhost",
		DashboardURL: "http://localhost",
	}
	conn, err := db.OpenSQLite(t.TempDir())
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	authSvc := auth.New(cfg, conn)
	hub := New(conn, authSvc, db.SQLite)
	mux := http.NewServeMux()
	mux.HandleFunc("/ws/daemon", hub.HandleDaemon)
	mux.HandleFunc("/ws/dashboard", hub.HandleDashboard)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	h := &harness{
		t:      t,
		cfg:    cfg,
		db:     conn,
		hub:    hub,
		ts:     ts,
		wsBase: strings.Replace(ts.URL, "http://", "ws://", 1),
	}
	h.seed()
	return h
}

func (h *harness) seed() {
	h.t.Helper()
	h.user = uuid.NewString()
	h.runtime = uuid.NewString()
	h.session = uuid.NewString()
	plain := "mdt_test-" + uuid.NewString()
	h.token = plain
	sum := sha256.Sum256([]byte(plain))
	hash := hex.EncodeToString(sum[:])

	exec := func(stmt string, args ...any) {
		if _, err := h.db.Exec(stmt, args...); err != nil {
			h.t.Fatalf("seed %q: %v", stmt, err)
		}
	}
	exec(`INSERT INTO users (id, email, oauth_sub, name) VALUES (?, ?, ?, ?)`, h.user, "t@x.com", "sub-"+h.user, "Tester")
	exec(`INSERT INTO sessions (id, user_id, expires_at) VALUES (?, ?, ?)`,
		h.session, h.user, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	exec(`INSERT INTO runtimes (id, user_id, name) VALUES (?, ?, ?)`, h.runtime, h.user, "test-rt")
	exec(`INSERT INTO daemon_tokens (id, token_hash, user_id, runtime_id) VALUES (?, ?, ?, ?)`,
		uuid.NewString(), hash, h.user, h.runtime)
}

func (h *harness) dialDaemon(ctx context.Context) *websocket.Conn {
	h.t.Helper()
	c, resp, err := websocket.Dial(ctx, h.wsBase+"/ws/daemon", &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + h.token}},
	})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		h.t.Fatalf("dial daemon: %v", err)
	}
	return c
}

func (h *harness) dialDashboard(ctx context.Context) *websocket.Conn {
	h.t.Helper()
	c, resp, err := websocket.Dial(ctx, h.wsBase+"/ws/dashboard", &websocket.DialOptions{
		HTTPHeader: http.Header{"Cookie": []string{"ot_session=" + h.session}},
	})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		h.t.Fatalf("dial dashboard: %v", err)
	}
	return c
}

func writeFrame(t *testing.T, c *websocket.Conn, typ string, body any) {
	t.Helper()
	msg, err := protocol.Encode(typ, body)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := c.Write(ctx, websocket.MessageText, msg); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func readFrame(t *testing.T, c *websocket.Conn, want string, timeout time.Duration) protocol.Frame {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		_, data, err := c.Read(ctx)
		cancel()
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		f, err := protocol.Decode(data)
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		if want == "" || f.Type == want {
			return f
		}
		// Discard until we see what we want.
	}
	t.Fatalf("timeout waiting for %q frame", want)
	return protocol.Frame{}
}

func TestDaemonAuthRejectsBadToken(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, resp, err := websocket.Dial(ctx, h.wsBase+"/ws/daemon", &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer mdt_bogus"}},
	})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err == nil {
		t.Fatalf("expected dial error on bad token")
	}
}

func TestRegisterThenSnapshotThenDisconnect(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	dc := h.dialDashboard(ctx)
	defer dc.Close(websocket.StatusNormalClosure, "")

	// Initial snapshot frame: runtime exists (from seed) but offline.
	frame := readFrame(t, dc, protocol.TypeRuntimeState, 2*time.Second)
	var rs protocol.RuntimeState
	if err := frame.DecodePayload(&rs); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if rs.RuntimeID != h.runtime || rs.Status != "offline" {
		t.Fatalf("initial snapshot wrong: %+v", rs)
	}

	// Daemon connects + registers.
	daemonConn := h.dialDaemon(ctx)
	writeFrame(t, daemonConn, protocol.TypeRegister, protocol.Register{
		RuntimeID: h.runtime, Hostname: "smoke", OS: "darwin", Arch: "arm64",
		Capabilities: []protocol.Capability{{Kind: "claude", Version: "1.0.0"}},
	})

	frame = readFrame(t, dc, protocol.TypeRuntimeState, 3*time.Second)
	_ = frame.DecodePayload(&rs)
	if rs.Status != "online" || len(rs.Capabilities) != 1 || rs.Capabilities[0].Kind != "claude" {
		t.Fatalf("after register: %+v", rs)
	}

	// Verify DB flipped to online with hostname filled.
	var status, hostname string
	err := h.db.QueryRow(`SELECT status, COALESCE(hostname,'') FROM runtimes WHERE id=?`, h.runtime).Scan(&status, &hostname)
	if err != nil {
		t.Fatalf("db check: %v", err)
	}
	if status != "online" || hostname != "smoke" {
		t.Fatalf("db state: status=%s hostname=%s", status, hostname)
	}

	// Daemon disconnects → dashboard sees offline.
	_ = daemonConn.Close(websocket.StatusNormalClosure, "bye")

	frame = readFrame(t, dc, protocol.TypeRuntimeState, 3*time.Second)
	_ = frame.DecodePayload(&rs)
	if rs.Status != "offline" {
		t.Fatalf("after disconnect: %+v", rs)
	}
}

func TestRegisterMismatchClosesConnection(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c := h.dialDaemon(ctx)
	writeFrame(t, c, protocol.TypeRegister, protocol.Register{
		RuntimeID: "wrong-runtime-id",
	})
	// Server should close the socket with PolicyViolation.
	_, _, err := c.Read(ctx)
	if err == nil {
		t.Fatalf("expected close on register mismatch")
	}
	if code := websocket.CloseStatus(err); code != websocket.StatusPolicyViolation {
		t.Fatalf("close status = %v (err=%v)", code, err)
	}
}
