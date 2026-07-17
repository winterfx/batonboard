package daemoncli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// Pair runs the browser-callback pairing handshake against serverURL and
// returns the minted credentials. It does NOT persist anything — callers
// choose how to store the result (cmd/daemon's Login Saves the shared
// credentials.json; the desktop app keeps a per-server store).
//
//  1. POST /api/daemon/pairing/start to obtain a code + approve URL.
//  2. Spin up a localhost HTTP listener on a random port.
//  3. Open the approve URL in the user's default browser.
//  4. Wait for the browser to redirect back to /callback?code=<code>.
//  5. POST /api/daemon/pairing/claim to receive the daemon token.
//
// ctx cancellation aborts the wait (e.g. the desktop app quitting mid-pair).
func Pair(ctx context.Context, serverURL string) (*Credentials, error) {
	serverURL = strings.TrimRight(serverURL, "/")
	hostname, _ := os.Hostname()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen localhost: %w", err)
	}
	callbackURL := fmt.Sprintf("http://%s/callback", ln.Addr().String())

	startResp, err := postJSON[startResponse](serverURL+"/api/daemon/pairing/start", map[string]string{
		"callback_url": callbackURL,
		"hostname":     hostname,
		"os":           runtime.GOOS,
		"arch":         runtime.GOARCH,
	}, "")
	if err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("pairing/start: %w", err)
	}

	fmt.Fprintf(os.Stderr, "open the following URL in a browser to approve this device:\n  %s\n", startResp.ApproveURL)
	fmt.Fprintf(os.Stderr, "code: %s   expires: %s\n", startResp.Code, startResp.ExpiresAt)

	codeCh := make(chan string, 1)
	errCh := make(chan error, 1)
	srv := &http.Server{
		Handler:           callbackHandler(codeCh),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	_ = openInBrowser(startResp.ApproveURL)

	var receivedCode string
	select {
	case receivedCode = <-codeCh:
	case err := <-errCh:
		shutdown(srv)
		return nil, fmt.Errorf("local server: %w", err)
	case <-ctx.Done():
		shutdown(srv)
		return nil, ctx.Err()
	case <-time.After(11 * time.Minute):
		shutdown(srv)
		return nil, errors.New("timed out waiting for approval (codes expire after 10m)")
	}

	// Claim the token. This is the only call that hands us plaintext.
	claim, err := postJSON[claimResponse](serverURL+"/api/daemon/pairing/claim", map[string]string{
		"code": receivedCode,
	}, "")
	shutdown(srv)
	if err != nil {
		return nil, fmt.Errorf("pairing/claim: %w", err)
	}
	return &Credentials{
		ServerURL:   claim.ServerURL,
		DaemonToken: claim.DaemonToken,
		RuntimeID:   claim.RuntimeID,
	}, nil
}

// Login runs the pairing handshake (see Pair) and persists the result to the
// shared credentials.json. Used by cmd/daemon.
func Login(serverURL string) error {
	creds, err := Pair(context.Background(), serverURL)
	if err != nil {
		return err
	}
	path, err := Save(creds)
	if err != nil {
		return fmt.Errorf("save credentials: %w", err)
	}
	fmt.Fprintf(os.Stderr, "paired. runtime_id=%s  saved to %s\n", creds.RuntimeID, path)
	return nil
}

// Status prints the current local credentials (without exposing the
// plaintext token).
func Status() error {
	c, err := Load()
	if err != nil {
		return err
	}
	if c == nil {
		fmt.Println("not logged in (no credentials file)")
		return nil
	}
	masked := "(none)"
	if len(c.DaemonToken) > 8 {
		masked = c.DaemonToken[:4] + "…" + c.DaemonToken[len(c.DaemonToken)-4:]
	}
	fmt.Printf("server:     %s\n", c.ServerURL)
	fmt.Printf("runtime_id: %s\n", c.RuntimeID)
	fmt.Printf("token:      %s\n", masked)
	return nil
}

// Logout forgets the local credentials file. Note: it does NOT revoke the
// token on the server — that's a P3+ concern (server-side admin/UI).
func Logout() error {
	p, err := Delete()
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "removed %s\n", p)
	return nil
}

type startResponse struct {
	Code       string `json:"code"`
	ApproveURL string `json:"approve_url"`
	ExpiresAt  string `json:"expires_at"`
}

type claimResponse struct {
	DaemonToken string `json:"daemon_token"`
	RuntimeID   string `json:"runtime_id"`
	ServerURL   string `json:"server_url"`
}

// callbackHandler accepts GET /callback?code=... and pushes the code to ch.
// Responds with a tiny "you can close this tab" page so the browser doesn't
// look stuck.
func callbackHandler(ch chan<- string) http.Handler {
	mux := http.NewServeMux()
	delivered := false
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		code := r.URL.Query().Get("code")
		if code == "" {
			http.Error(w, "missing code", http.StatusBadRequest)
			return
		}
		if delivered {
			// Late retry; politely ignore.
			_, _ = fmt.Fprintln(w, "already paired")
			return
		}
		delivered = true
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<!doctype html>
<html><body style="font-family:-apple-system,sans-serif;text-align:center;padding:48px">
<h2>Paired</h2><p>You can close this tab.</p></body></html>`)
		ch <- code
	})
	return mux
}

// openInBrowser tries the platform-appropriate command to open a URL. If it
// fails the user can still copy/paste the URL printed to stderr.
func openInBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "linux":
		cmd = exec.Command("xdg-open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		return fmt.Errorf("unsupported platform")
	}
	return cmd.Start()
}

// postJSON marshals payload to JSON, POSTs to url, decodes the response into T.
// authToken is sent as a Bearer header when non-empty.
func postJSON[T any](url string, payload any, authToken string) (*T, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if authToken != "" {
		req.Header.Set("Authorization", "Bearer "+authToken)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out T
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

func shutdown(srv *http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}
