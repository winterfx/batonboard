//go:build wails

// Command desktop (Wails v3) is the macOS single-user local build.
//
// Strategy: the in-process backend (internal/desktop.Stack) serves the SPA
// and the WebSocket endpoints on a loopback ephemeral port, and the Wails
// WebView is pointed *directly at that loopback URL*. There is no team /
// remote-server mode and no login wall — the app always runs as your local
// single-user board. Because the WebView's origin is then
// http://127.0.0.1:<port>, the SPA's existing same-origin logic
// (window.location.host in useDashboardWS.ts, withBase in lib/base.ts) works
// unchanged — including WebSockets, which WKWebView cannot route over Wails'
// internal wails:// asset scheme.
//
// This requires Wails v3 (currently beta), whose WebviewWindowOptions.URL
// loads an arbitrary URL. Wails v2 has no first-class external-URL load.
//
// Build:
//
//	wails3 build -tags "wails embed_ui"   # embed_ui bakes the built SPA into the binary
package main

import (
	"context"
	_ "embed"
	"encoding/base64"
	"fmt"
	"html"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"syscall"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"github.com/winterfx/batonboard/backend-go/internal/desktop"
)

// version is stamped at build time via -ldflags "-X main.version=...".
var version = "dev"

const appName = "Open Kanban"

// About-window art, embedded so the bundle is self-contained. The About
// window loads inline HTML with no asset-server origin, so these are
// inlined as base64 data URIs rather than referenced by path.
//
//go:embed assets/app-icon.png
var appIconPNG []byte

//go:embed assets/fable5-verified-badge.png
var fable5BadgePNG []byte

func main() {
	// Parent context for the in-process backend; cancelled on quit. The Stack
	// also has its own cancel via Stop().
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	// Codex Team-MCP uses os.Executable as its bridge command. In a packaged
	// desktop build that is this GUI binary, so intercept the helper subcommand
	// before constructing the Wails application or it would open a new window for
	// every @mentioned Codex agent.
	if handled, err := runHeadlessSubcommand(ctx, os.Args[1:]); handled {
		if err != nil {
			log.Printf("desktop: team-mcp bridge failed: %v", err)
		}
		return
	}

	app := application.New(application.Options{
		Name:        appName,
		Description: "Open Kanban — local single-user board",
		Mac: application.MacOptions{
			ApplicationShouldTerminateAfterLastWindowClosed: true,
		},
		// TODO(desktop): enable single-instance so a second launch focuses the
		// existing window instead of opening a second backend that fights over
		// the same SQLite file:
		//   SingleInstance: &application.SingleInstanceOptions{UniqueID: "app.batonboard.desktop"},
	})

	// Bring up the in-process local backend on a loopback port. On failure the
	// window shows a welcome page with the error instead of refusing to launch.
	var initialURL, initialHTML string
	stack, err := desktop.Start(ctx)
	if err != nil {
		log.Printf("desktop: start failed: %v", err)
		initialHTML = welcomeHTML(err.Error())
	} else {
		initialURL = stack.LoginURL
		// Wire the OS-native folder picker so chat mode's "Browse…" opens a real
		// macOS directory chooser. PromptForSingleSelection dispatches to the
		// main thread internally, so calling it from the HTTP handler goroutine
		// is safe. Empty result = user cancelled.
		stack.SetNativeOpenFile(func(path string) error {
			return exec.Command("open", path).Start()
		})
		// External links: WKWebView drops target="_blank" clicks and vscode://
		// navigations, so the SPA posts them to /api/native/open-url and this
		// hands them to the OS (default browser / VS Code).
		stack.SetNativeOpenURL(func(url string) error {
			return exec.Command("open", url).Start()
		})
		stack.SetNativeDirPicker(func(context.Context) (string, error) {
			return app.Dialog.OpenFile().
				CanChooseFiles(false).
				CanChooseDirectories(true).
				CanCreateDirectories(true).
				SetTitle("Choose a workspace folder").
				PromptForSingleSelection()
		})
	}

	// The window registers itself with app on creation; we don't need the
	// handle afterward (no runtime mode-switching to re-point it).
	_ = app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:  appName,
		Width:  1280,
		Height: 860,
		// /dev/login auto-signs-in the local user (sets the session cookie) and
		// redirects to the SPA. The WebView origin becomes the loopback server,
		// so the SPA's same-origin API/WS logic works unchanged. A failed start
		// shows initialHTML instead.
		URL:  initialURL,
		HTML: initialHTML,
		// Standard title bar — a hidden-inset bar would let the macOS traffic
		// lights overlap the SPA's own top-left header.
		Mac: application.MacWindow{
			TitleBar: application.MacTitleBarDefault,
		},
	})

	setupMenu(app)

	if err := app.Run(); err != nil {
		log.Fatalf("desktop: run: %v", err)
	}
	if stack != nil {
		stack.Stop()
	}
}

// welcomeHTML is the placeholder the window shows when the local backend fails
// to start. errMsg, when non-empty, surfaces why the start failed.
func welcomeHTML(errMsg string) string {
	note := ""
	if errMsg != "" {
		note = `<p class="err">Couldn't start: ` + html.EscapeString(errMsg) + `</p>`
	}
	return fmt.Sprintf(`<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<style>
  :root { color-scheme: light dark; }
  html, body { margin:0; height:100%%; }
  body { font:15px -apple-system,BlinkMacSystemFont,system-ui,sans-serif;
    background:linear-gradient(180deg,#FFF7EE,#FDEFE2); color:#3A2A20;
    display:flex; flex-direction:column; align-items:center; justify-content:center;
    gap:10px; text-align:center; padding:32px; -webkit-user-select:none; }
  @media (prefers-color-scheme: dark){ body{ background:linear-gradient(180deg,#2A211B,#1E1814); color:#F0E6DC; } }
  h1 { margin:0; font-size:22px; font-weight:650; }
  p  { margin:0; opacity:.7; }
  .err { color:#B4501E; opacity:1; margin-top:8px; }
</style></head>
<body><h1>%s</h1><p>Starting your local board…</p>%s</body></html>`,
		html.EscapeString(appName), note)
}

// setupMenu builds the macOS menu bar. It mirrors the standard application
// menu but swaps the default native "About" for a custom About window, and
// keeps the Edit/View/Window menus so copy/paste and window management work
// inside the WebView.
func setupMenu(app *application.App) {
	menu := application.NewMenu()

	// First submenu becomes the macOS application menu (titled after the app).
	appMenu := menu.AddSubmenu(appName)
	appMenu.Add("About " + appName).OnClick(func(*application.Context) {
		showAboutWindow(app)
	})
	appMenu.AddSeparator()
	appMenu.AddRole(application.ServicesMenu)
	appMenu.AddSeparator()
	appMenu.AddRole(application.Hide)
	appMenu.AddRole(application.HideOthers)
	appMenu.AddRole(application.UnHide)
	appMenu.AddSeparator()
	appMenu.AddRole(application.Quit)

	// Standard menus — Edit gives the WebView cut/copy/paste/select-all.
	menu.AddRole(application.EditMenu)
	menu.AddRole(application.ViewMenu)
	menu.AddRole(application.WindowMenu)

	app.Menu.SetApplicationMenu(menu)
}

// aboutWin is reused so repeated "About" clicks focus the existing window
// instead of stacking new ones.
var aboutWin *application.WebviewWindow

func showAboutWindow(app *application.App) {
	if aboutWin != nil {
		aboutWin.Focus()
		return
	}
	w := app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:         "About " + appName,
		Width:         440,
		Height:        560,
		DisableResize: true,
		HTML:          aboutHTML(),
		Mac: application.MacWindow{
			TitleBar: application.MacTitleBarHiddenInset,
		},
	})
	w.OnWindowEvent(events.Common.WindowClosing, func(*application.WindowEvent) {
		aboutWin = nil
	})
	aboutWin = w
}

func dataURI(png []byte) string {
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
}

// aboutHTML renders the self-contained About page: app icon, name, version,
// and the "Fable 5 Verified" badge. Warm palette to match the brand.
func aboutHTML() string {
	return fmt.Sprintf(
		`<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<style>
  :root { color-scheme: light dark; }
  html, body { margin: 0; height: 100%%; }
  body {
    font: 14px -apple-system, BlinkMacSystemFont, "SF Pro Text", system-ui, sans-serif;
    background: linear-gradient(180deg, #FFF7EE 0%%, #FDEFE2 100%%);
    color: #3A2A20;
    display: flex; flex-direction: column; align-items: center;
    justify-content: center; gap: 14px; padding: 28px 26px; box-sizing: border-box;
    -webkit-user-select: none; user-select: none; text-align: center;
  }
  @media (prefers-color-scheme: dark) {
    body { background: linear-gradient(180deg,#2A211B 0%%,#1E1814 100%%); color:#F0E6DC; }
  }
  .icon { width: 104px; height: 104px; border-radius: 24px;
          box-shadow: 0 8px 24px rgba(180,80,30,.28); }
  h1 { margin: 4px 0 0; font-size: 21px; font-weight: 650; letter-spacing: -.01em; }
  .ver { margin: 0; font-size: 12.5px; opacity: .62; }
  .badge { width: 100%%; max-width: 360px; margin-top: 6px; filter: drop-shadow(0 4px 10px rgba(120,60,20,.18)); }
  .foot { font-size: 11.5px; opacity: .5; margin-top: 2px; }
</style></head>
<body>
  <img class="icon" src="%s" alt="">
  <h1>%s</h1>
  <p class="ver">Version %s · local single-user build</p>
  <img class="badge" src="%s" alt="Fable 5 Verified">
  <p class="foot">Built with Claude · Fable 5</p>
</body></html>`,
		dataURI(appIconPNG),
		html.EscapeString(appName),
		html.EscapeString(version),
		dataURI(fable5BadgePNG),
	)
}
