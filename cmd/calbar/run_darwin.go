//go:build darwin

package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// platformLogWriter returns os.Stderr when attached to a terminal, pipe, or
// explicit file (such as LaunchAgent's StandardErrorPath), and falls back to
// ~/Library/Logs/calbar.log when launched from Finder/Spotlight where stderr
// points to /dev/null.
func platformLogWriter() io.Writer {
	if !stderrIsDevNull() {
		return os.Stderr
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return os.Stderr
	}
	logDir := filepath.Join(home, "Library", "Logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return os.Stderr
	}
	f, err := os.OpenFile(filepath.Join(logDir, "calbar.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return os.Stderr
	}
	return f
}

func stderrIsDevNull() bool {
	stderrInfo, err := os.Stderr.Stat()
	if err != nil {
		return true
	}
	nullInfo, err := os.Stat(os.DevNull)
	if err != nil {
		return false
	}
	return os.SameFile(stderrInfo, nullInfo)
}

// Run starts the macOS application.
func (a *App) Run() error {
	if err := a.activate(); err != nil {
		return fmt.Errorf("activation failed: %w", err)
	}

	a.watchSignals()

	a.cleanup()
	return nil
}

// scheduleUIUpdate schedules a UI update.
func (a *App) scheduleUIUpdate() {
	a.updateUI()
}
