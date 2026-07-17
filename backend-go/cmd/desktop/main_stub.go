//go:build !wails

// Command desktop without the `wails` build tag runs the local backend
// HEADLESS: it brings up the same in-process stack the GUI build uses
// (DB + Server + Hub + watcher + local agent runner) on a loopback port and
// prints the URL to open in a browser. This is the fast way to exercise the
// full local app without the Wails GUI toolchain.
//
// The real windowed app lives in main_wails.go behind `//go:build wails`, so
// a plain `go build ./...` / `go test ./...` never needs Wails or its
// CGO/WebKit dependencies (mirrors how internal/webui gates SPA embedding
// behind `embed_ui`).
//
// Run headless (serves the embedded SPA):
//
//	go run -tags embed_ui ./cmd/desktop      # after `cd frontend && npm run build`
//
// or point at a built SPA on disk without embedding:
//
//	FRONTEND_DIR=../frontend/dist go run ./cmd/desktop
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/winterfx/batonboard/backend-go/internal/desktop"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "desktop: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	stack, err := desktop.Start(ctx)
	if err != nil {
		return fmt.Errorf("start: %w", err)
	}
	defer stack.Stop()

	fmt.Printf("\n  Open Kanban (local) is running.\n")
	fmt.Printf("  Open this URL in your browser to sign in:\n\n      %s\n\n", stack.LoginURL)
	fmt.Printf("  Press Ctrl-C to stop.\n\n")

	<-ctx.Done()
	fmt.Println("\ndesktop: shutting down…")
	return nil
}
