//go:build !darwin && (!linux || nogtk || !cgo)

package main

import (
	"fmt"
)

// Run starts the application without GTK.
func (a *App) Run() error {
	if err := a.activate(); err != nil {
		return fmt.Errorf("activation failed: %w", err)
	}

	a.watchSignals()

	a.cleanup()
	return nil
}

// scheduleUIUpdate schedules a UI update.
// Without GTK, we just update directly.
func (a *App) scheduleUIUpdate() {
	a.updateUI()
}
