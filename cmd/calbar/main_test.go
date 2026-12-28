package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cpuguy83/calbar/internal/calendar"
	"github.com/cpuguy83/calbar/internal/config"
	"github.com/cpuguy83/calbar/internal/sync"
)

func TestParseCLI(t *testing.T) {
	tests := []struct {
		name        string
		args        []string
		wantConfig  string
		wantVerbose bool
		wantHelp    bool
		wantHelpCmd string
		wantCommand string
		wantArgs    []string
		wantErr     bool
	}{
		{name: "daemon", args: nil},
		{name: "macos launchservices psn arg ignored", args: []string{"-psn_0_123456"}},
		{name: "daemon flags", args: []string{"--config", "test.yaml", "-v"}, wantConfig: "test.yaml", wantVerbose: true},
		{name: "base help", args: []string{"--help"}, wantHelp: true},
		{name: "help command", args: []string{"help", "search"}, wantHelp: true, wantHelpCmd: "search"},
		{name: "command", args: []string{"show"}, wantCommand: "show"},
		{name: "global flags before command", args: []string{"--config", "test.yaml", "toggle"}, wantConfig: "test.yaml", wantCommand: "toggle"},
		{name: "command args preserved", args: []string{"search", "-v"}, wantCommand: "search", wantArgs: []string{"-v"}},
		{name: "unknown command", args: []string{"wat"}, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseCLI(tt.args)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.configPath != tt.wantConfig {
				t.Fatalf("config path got %q, want %q", got.configPath, tt.wantConfig)
			}
			if got.verbose != tt.wantVerbose {
				t.Fatalf("verbose got %v, want %v", got.verbose, tt.wantVerbose)
			}
			if got.help != tt.wantHelp {
				t.Fatalf("help got %v, want %v", got.help, tt.wantHelp)
			}
			if got.helpCommand != tt.wantHelpCmd {
				t.Fatalf("help command got %q, want %q", got.helpCommand, tt.wantHelpCmd)
			}
			if got.command != tt.wantCommand {
				t.Fatalf("command got %q, want %q", got.command, tt.wantCommand)
			}
			if len(got.commandArgs) != len(tt.wantArgs) {
				t.Fatalf("command args got %v, want %v", got.commandArgs, tt.wantArgs)
			}
			for i := range got.commandArgs {
				if got.commandArgs[i] != tt.wantArgs[i] {
					t.Fatalf("command args got %v, want %v", got.commandArgs, tt.wantArgs)
				}
			}
		})
	}
}

func TestParseControlCommand(t *testing.T) {
	help, err := parseControlCommand("show", []string{"--help"})
	if err != nil {
		t.Fatalf("unexpected help error: %v", err)
	}
	if !help {
		t.Fatal("expected help")
	}

	help, err = parseControlCommand("show", []string{"extra"})
	if err == nil {
		t.Fatal("expected error")
	}
	if help {
		t.Fatal("did not expect help")
	}
}

func TestUsageOutput(t *testing.T) {
	var base bytes.Buffer
	printBaseUsage(&base)
	baseText := base.String()
	for _, want := range []string{"Usage:", "Commands:", "calbar [options] <command>", "search"} {
		if !strings.Contains(baseText, want) {
			t.Fatalf("base usage missing %q:\n%s", want, baseText)
		}
	}

	var command bytes.Buffer
	printCommandUsage(&command, "search")
	commandText := command.String()
	for _, want := range []string{"Usage:", "calbar search", "focus search"} {
		if !strings.Contains(commandText, want) {
			t.Fatalf("command usage missing %q:\n%s", want, commandText)
		}
	}
}

func TestNotificationTriggers_UsesEventRemindersByDefault(t *testing.T) {
	start := time.Now().Add(2 * time.Hour).Truncate(time.Second)
	trigger := start.Add(-15 * time.Minute)

	a := &App{}
	a.cfg.Store(&config.Config{Notifications: config.NotificationConfig{Enabled: true}})
	event := calendar.Event{Start: start, NotifyAt: []time.Time{trigger, trigger}}

	got := a.notificationTriggers(event)
	if len(got) != 1 {
		t.Fatalf("expected 1 deduped trigger, got %d", len(got))
	}
	if !got[0].Equal(trigger) {
		t.Fatalf("unexpected trigger time: got %s want %s", got[0], trigger)
	}
}

func TestNotificationTriggers_BeforeOverridesEventReminders(t *testing.T) {
	start := time.Now().Add(2 * time.Hour).Truncate(time.Second)
	eventTrigger := start.Add(-30 * time.Minute)
	override := 10 * time.Minute

	a := &App{}
	a.cfg.Store(&config.Config{Notifications: config.NotificationConfig{Enabled: true, Before: []time.Duration{override}}})
	event := calendar.Event{Start: start, NotifyAt: []time.Time{eventTrigger}}

	got := a.notificationTriggers(event)
	if len(got) != 1 {
		t.Fatalf("expected 1 override trigger, got %d", len(got))
	}

	want := start.Add(-override)
	if !got[0].Equal(want) {
		t.Fatalf("unexpected trigger time: got %s want %s", got[0], want)
	}
}

func TestNotificationTriggers_EmptyBeforeSuppressesEventReminders(t *testing.T) {
	start := time.Now().Add(2 * time.Hour).Truncate(time.Second)
	eventTrigger := start.Add(-30 * time.Minute)

	a := &App{}
	a.cfg.Store(&config.Config{Notifications: config.NotificationConfig{Enabled: true, Before: []time.Duration{}}})
	event := calendar.Event{Start: start, NotifyAt: []time.Time{eventTrigger}}

	got := a.notificationTriggers(event)
	if len(got) != 0 {
		t.Fatalf("expected no triggers, got %d", len(got))
	}
}

func writeConfig(t *testing.T, contents string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func newReloadTestApp(t *testing.T, configPath string, initial *config.Config) *App {
	t.Helper()
	a := &App{
		configPath: configPath,
		reloadCh:   make(chan struct{}, 1),
	}
	a.cfg.Store(initial)
	syncer, err := sync.NewSyncer(initial)
	if err != nil {
		t.Fatalf("build initial syncer: %v", err)
	}
	a.syncer.Store(syncer)
	return a
}

func TestReload_AppliesNewIntervalAndSources(t *testing.T) {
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
	// Pretend the daemon started with a different interval.
	initial.Sync.Interval = time.Minute
	a := newReloadTestApp(t, path, initial)

	a.Reload()

	if got := a.config().Sync.Interval; got != 5*time.Minute {
		t.Fatalf("config interval not reloaded: got %s want 5m", got)
	}
	if got := a.getSyncer().Interval(); got != 5*time.Minute {
		t.Fatalf("syncer interval not reloaded: got %s want 5m", got)
	}
	select {
	case <-a.reloadCh:
		// expected: sync goroutine signalled
	default:
		t.Fatal("expected reload to signal the sync goroutine")
	}
}

func TestReload_FailurePreservesCurrentConfig(t *testing.T) {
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
	a := newReloadTestApp(t, path, initial)
	before := a.config()
	beforeSyncer := a.getSyncer()

	// Corrupt the file so the reload fails.
	if err := os.WriteFile(path, []byte("sources: [: bad yaml"), 0o600); err != nil {
		t.Fatalf("rewrite config: %v", err)
	}

	a.Reload()

	if a.config() != before {
		t.Fatal("config should be unchanged after a failed reload")
	}
	if a.getSyncer() != beforeSyncer {
		t.Fatal("syncer should be unchanged after a failed reload")
	}
	select {
	case <-a.reloadCh:
		t.Fatal("failed reload should not signal the sync goroutine")
	default:
	}
}

func TestReload_NoSourcesPreservesCurrentConfig(t *testing.T) {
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
	a := newReloadTestApp(t, path, initial)
	before := a.config()

	// New config has no usable sources.
	if err := os.WriteFile(path, []byte("sync:\n  interval: 9m\n"), 0o600); err != nil {
		t.Fatalf("rewrite config: %v", err)
	}

	a.Reload()

	if a.config() != before {
		t.Fatal("config should be unchanged when the new config has no sources")
	}
}

func TestRestartRequiredChanges(t *testing.T) {
	base := func() *config.Config {
		d := 3 * time.Second
		return &config.Config{
			UI: config.UIConfig{
				Backend:           "gtk",
				CSSFile:           "/a.css",
				Menu:              config.MenuConfig{Program: "fuzzel", Args: []string{"-d"}},
				HoverDismissDelay: &d,
			},
		}
	}

	if got := restartRequiredChanges(base(), base()); len(got) != 0 {
		t.Fatalf("expected no changes, got %v", got)
	}

	changed := base()
	changed.UI.Backend = "menu"
	changed.UI.CSSFile = "/b.css"
	changed.UI.Menu.Program = "wofi"
	changed.UI.Menu.Args = []string{"-x"}
	d := 9 * time.Second
	changed.UI.HoverDismissDelay = &d

	got := restartRequiredChanges(base(), changed)
	want := []string{"ui.backend", "ui.css_file", "ui.menu.program", "ui.menu.args", "ui.hover_dismiss_delay"}
	if !slices.Equal(got, want) {
		t.Fatalf("unexpected changes: got %v want %v", got, want)
	}
}

func hiddenUIDs(entries []hiddenEntry) []string {
	out := make([]string, len(entries))
	for i, h := range entries {
		out[i] = h.uid
	}
	return out
}

// TestReconcileHiddenEntries_DropsConfigRemovedKeepsValid verifies the
// reload-scoped reconcile: a hidden entry whose event the new config no longer
// produces is dropped, while a hidden entry still present in the results is kept.
func TestReconcileHiddenEntries_DropsConfigRemovedKeepsValid(t *testing.T) {
	a := &App{}
	a.cfg.Store(&config.Config{})
	a.events = []calendar.Event{{UID: "keep"}}
	a.hiddenEntries = []hiddenEntry{
		{uid: "keep", hidden: time.Now()},
		{uid: "removed", hidden: time.Now()},
	}

	a.reconcileHiddenEntries()

	if got := hiddenUIDs(a.hiddenEntries); !slices.Equal(got, []string{"keep"}) {
		t.Fatalf("reconcile should keep only valid hidden entries: got %v", got)
	}
}

// TestReload_SnapshotsHiddenEntriesForReconcile verifies that Reload records the
// current hidden set into pendingHiddenReconcile (so the post-reload sync can
// reconcile it) without clearing the live hiddenEntries list — there must be no
// flash-of-visible between reload and the next sync.
func TestReload_SnapshotsHiddenEntriesForReconcile(t *testing.T) {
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
	a := newReloadTestApp(t, path, initial)
	a.hiddenEntries = []hiddenEntry{{uid: "evt-1", hidden: time.Now()}}

	a.Reload()

	if a.pendingHiddenReconcile == nil {
		t.Fatal("reload should record a pending hidden-state reconcile")
	}
	if got := hiddenUIDs(a.pendingHiddenReconcile); !slices.Equal(got, []string{"evt-1"}) {
		t.Fatalf("snapshot should record current hidden entries: got %v", got)
	}
	if got := hiddenUIDs(a.hiddenEntries); !slices.Equal(got, []string{"evt-1"}) {
		t.Fatalf("reload must not clear the live hidden list: got %v", got)
	}
}

// TestReload_NoPendingReconcileByDefault documents that, absent a reload, no
// reconcile is pending — so ordinary periodic syncs never reap hidden entries.
func TestReload_NoPendingReconcileByDefault(t *testing.T) {
	a := &App{}
	if a.pendingHiddenReconcile != nil {
		t.Fatal("a fresh app should not have a pending hidden reconcile")
	}
}

