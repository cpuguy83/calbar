//go:build darwin

package main

import "fmt"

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
