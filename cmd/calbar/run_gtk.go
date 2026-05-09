//go:build linux && !nogtk && cgo

package main

import (
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"

	"github.com/cpuguy83/calbar/internal/ui"

	"github.com/jwijenbergh/puregotk/v4/gio"
	"github.com/jwijenbergh/puregotk/v4/glib"
	"github.com/jwijenbergh/puregotk/v4/gtk"
)

// disableIconNodes appends "icon-nodes" to the GDK_DISABLE environment variable
// so GTK skips its built-in symbolic-icon SVG->render-node converter.
//
// GTK 4.20-4.23 ship a simple markup SVG parser (the "icon-nodes" path) that is
// the default for symbolic icons. It silently drops <g> elements and any
// transform= on them, so themed symbolic icons that orient geometry via
// transform="rotate(...)" / "matrix(...)" (e.g. WhiteSur's edit-find-symbolic,
// which rotates a horizontal handle 45 degrees) render wrong: the magnifier
// handle points straight right instead of diagonally.
//
// Disabling "icon-nodes" makes GTK fall back to its full internal GtkSvg
// renderer, which applies transforms correctly and still recolors symbolic
// icons. GtkSvg exists from GTK 4.22 onward, so on 4.22+ this restores the
// correct render with no librsvg or gdk-pixbuf loader wiring. The flag (and the
// broken parser) are removed in GTK 4.24, where this becomes a harmless no-op;
// it is likewise ignored by older GTK that predates the flag.
//
// Must run before any GDK/GTK call so GDK reads it at init time.
func disableIconNodes() {
	const feature = "icon-nodes"
	existing := os.Getenv("GDK_DISABLE")
	for _, f := range strings.Split(existing, ",") {
		if strings.TrimSpace(f) == feature {
			return
		}
	}
	if existing == "" {
		os.Setenv("GDK_DISABLE", feature)
		return
	}
	os.Setenv("GDK_DISABLE", existing+","+feature)
}

// gtkCallbacks holds stable callback references to avoid exhausting purego callback slots.
type gtkCallbacks struct {
	updateUIOnce sync.Once
	updateUICb   glib.SourceFunc
}

var callbacks gtkCallbacks

// Run starts the application with the appropriate main loop.
func (a *App) Run() error {
	// Check if we're using GTK backend
	backend := a.config().UI.Backend
	useGTK := backend == "gtk" || (backend == "auto" || backend == "") && ui.GTKAvailable()

	if useGTK {
		return a.runWithGTK()
	}
	return a.runWithoutGTK()
}

// runWithGTK runs the application with GTK main loop.
func (a *App) runWithGTK() error {
	// Force GTK's full SVG renderer for symbolic icons so themed icons that use
	// transform="rotate(...)" render correctly under GTK 4.22+. Must precede the
	// first GTK call below.
	disableIconNodes()

	gtkApp := gtk.NewApplication("com.github.cpuguy83.calbar", gio.GApplicationFlagsNoneValue)
	a.quitFn = func() {
		var cb glib.SourceFunc = func(data uintptr) bool {
			gtkApp.Quit()
			return false
		}
		glib.IdleAdd(&cb, 0)
	}

	activateCb := func(app gio.Application) {
		// Hold the application open even without visible windows
		gtkApp.Hold()

		if err := a.activate(); err != nil {
			slog.Error("activation failed", "error", err)
			gtkApp.Quit()
		}
	}
	gtkApp.ConnectActivate(&activateCb)

	// Handle signals: SIGINT/SIGTERM quit GTK gracefully, SIGHUP reloads config.
	go a.watchSignals()

	// Run GTK main loop (blocks until app.Quit() is called)
	if code := gtkApp.Run(0, nil); code != 0 {
		return fmt.Errorf("GTK application exited with code %d", code)
	}

	// Cleanup
	a.cleanup()
	return nil
}

// runWithoutGTK runs the application without GTK (menu backend).
func (a *App) runWithoutGTK() error {
	if err := a.activate(); err != nil {
		return fmt.Errorf("activation failed: %w", err)
	}
	a.quitFn = nil

	a.watchSignals()

	a.cleanup()
	return nil
}

// getUpdateUICb returns a stable callback pointer for UI updates.
func (a *App) getUpdateUICb() *glib.SourceFunc {
	callbacks.updateUIOnce.Do(func() {
		callbacks.updateUICb = func(data uintptr) bool {
			a.updateUI()
			return false
		}
	})
	return &callbacks.updateUICb
}

// scheduleUIUpdate schedules a UI update on the appropriate thread.
func (a *App) scheduleUIUpdate() {
	// Check if we're using GTK backend
	backend := a.config().UI.Backend
	useGTK := backend == "gtk" || (backend == "auto" || backend == "") && ui.GTKAvailable()

	if useGTK {
		glib.IdleAdd(a.getUpdateUICb(), 0)
	} else {
		// For menu backend, just update directly
		a.updateUI()
	}
}
