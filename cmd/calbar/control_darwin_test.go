//go:build darwin

package main

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cpuguy83/calbar/internal/calendar"
	"github.com/cpuguy83/calbar/internal/config"
	"github.com/cpuguy83/calbar/internal/ui"
)

type stubControlUI struct {
	shown   atomic.Int32
	toggled atomic.Int32
}

func (s *stubControlUI) Init() error                      { return nil }
func (s *stubControlUI) Show()                            { s.shown.Add(1) }
func (s *stubControlUI) Hide()                            {}
func (s *stubControlUI) Toggle()                          { s.toggled.Add(1) }
func (s *stubControlUI) Search()                          {}
func (s *stubControlUI) SetEvents([]calendar.Event)       {}
func (s *stubControlUI) SetHiddenEvents([]calendar.Event) {}
func (s *stubControlUI) SetStale(bool)                    {}
func (s *stubControlUI) SetLoading(bool)                  {}
func (s *stubControlUI) SetSyncErrors([]string)           {}
func (s *stubControlUI) OnAction(func(ui.Action))         {}
func (s *stubControlUI) OnHide(func(uid string))          {}
func (s *stubControlUI) OnUnhide(func(uid string))        {}

func TestDarwinControlServer_CommandsAndStaleSocketCleanup(t *testing.T) {
	// macOS sockaddr_un.sun_path is limited to 104 bytes, so keep the temp path short.
	dir, err := os.MkdirTemp("/tmp", "calbar-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	sockPath := filepath.Join(dir, "control.sock")
	// Pre-create a stale socket file to verify startup cleans it up.
	if err := os.WriteFile(sockPath, nil, 0o600); err != nil {
		t.Fatalf("create stale file: %v", err)
	}

	stubUI := &stubControlUI{}
	app := &App{ui: stubUI}

	srv, err := startControlServerAt(app, sockPath)
	if err != nil {
		t.Fatalf("startControlServerAt() error = %v", err)
	}
	defer srv.Close()

	// Starting a second server on the active socket must fail.
	if _, err := startControlServerAt(app, sockPath); err == nil {
		t.Fatal("expected second startControlServerAt() to fail while first is running")
	}

	if err := sendControlCommandAt(sockPath, "show"); err != nil {
		t.Fatalf("sendControlCommandAt(show) error = %v", err)
	}
	if err := sendControlCommandAt(sockPath, "toggle"); err != nil {
		t.Fatalf("sendControlCommandAt(toggle) error = %v", err)
	}
	if stubUI.shown.Load() != 1 || stubUI.toggled.Load() != 1 {
		t.Fatalf("got shown=%d toggled=%d, want 1 and 1", stubUI.shown.Load(), stubUI.toggled.Load())
	}
}

func TestDarwinControlServer_Reload(t *testing.T) {
	path := writeConfig(t, `
sync:
  interval: 5m
sources:
  - name: Primary
    type: ics
    url: https://example.com/a.ics
`)
	initial, err := config.LoadFrom(path)
	if err != nil {
		t.Fatalf("load initial: %v", err)
	}
	initial.Sync.Interval = time.Minute
	app := newReloadTestApp(t, path, initial)

	dir, err := os.MkdirTemp("/tmp", "calbar-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sockPath := filepath.Join(dir, "control.sock")

	srv, err := startControlServerAt(app, sockPath)
	if err != nil {
		t.Fatalf("startControlServerAt() error = %v", err)
	}
	defer srv.Close()

	if err := sendControlCommandAt(sockPath, "reload"); err != nil {
		t.Fatalf("sendControlCommandAt(reload) error = %v", err)
	}
	if got := app.config().Sync.Interval; got != 5*time.Minute {
		t.Fatalf("config interval not reloaded: got %s want 5m", got)
	}
}
