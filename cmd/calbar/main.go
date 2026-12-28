// calbar is a system tray calendar app that displays upcoming events.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	gosync "sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/cpuguy83/calbar/internal/calendar"
	"github.com/cpuguy83/calbar/internal/clipboard"
	"github.com/cpuguy83/calbar/internal/config"
	"github.com/cpuguy83/calbar/internal/links"
	"github.com/cpuguy83/calbar/internal/notify"
	"github.com/cpuguy83/calbar/internal/sync"
	"github.com/cpuguy83/calbar/internal/tray"
	"github.com/cpuguy83/calbar/internal/ui"
	"github.com/cpuguy83/calbar/internal/ui/menu"
)

// hiddenEntry tracks a hidden event UID and when it was hidden.
type hiddenEntry struct {
	uid    string
	hidden time.Time
}

func main() {
	cli, err := parseCLI(os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "calbar: %v\n\n", err)
		printBaseUsage(os.Stderr)
		os.Exit(2)
	}
	if cli.help {
		printUsage(os.Stdout, cli.helpCommand)
		return
	}

	if cli.command != "" {
		help, err := parseControlCommand(cli.command, cli.commandArgs)
		if err != nil {
			fmt.Fprintf(os.Stderr, "calbar %s: %v\n\n", cli.command, err)
			printCommandUsage(os.Stderr, cli.command)
			os.Exit(2)
		}
		if help {
			printCommandUsage(os.Stdout, cli.command)
			return
		}

		setupLogging(cli.verbose)
		if err := sendControlCommand(cli.command); err != nil {
			slog.Error("command failed", "command", cli.command, "error", err)
			os.Exit(1)
		}
		return
	}

	setupLogging(cli.verbose)
	if err := runDaemon(cli.configPath); err != nil {
		slog.Error("app failed", "error", err)
		os.Exit(1)
	}
}

type cliOptions struct {
	configPath  string
	verbose     bool
	help        bool
	helpCommand string
	command     string
	commandArgs []string
}

func parseCLI(args []string) (cliOptions, error) {
	filtered := make([]string, 0, len(args))
	for _, arg := range args {
		// macOS LaunchServices may pass a process serial number flag (-psn_...).
		if strings.HasPrefix(arg, "-psn_") {
			continue
		}
		filtered = append(filtered, arg)
	}

	fs := flag.NewFlagSet("calbar", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	configPath, verbose, help := addBaseFlags(fs)
	if err := fs.Parse(filtered); err != nil {
		return cliOptions{}, err
	}

	cli := cliOptions{configPath: *configPath, verbose: *verbose, help: *help}
	remaining := fs.Args()
	if cli.help {
		return cli, nil
	}
	if len(remaining) == 0 {
		return cli, nil
	}
	if remaining[0] == "help" {
		cli.help = true
		if len(remaining) > 2 {
			return cliOptions{}, fmt.Errorf("help takes at most one command")
		}
		if len(remaining) == 2 {
			if _, ok := controlCommandMethods[remaining[1]]; !ok {
				return cliOptions{}, fmt.Errorf("unknown command %q", remaining[1])
			}
			cli.helpCommand = remaining[1]
		}
		return cli, nil
	}
	cli.command = remaining[0]
	cli.commandArgs = remaining[1:]
	if _, ok := controlCommandMethods[cli.command]; !ok {
		return cliOptions{}, fmt.Errorf("unknown command %q", cli.command)
	}
	return cli, nil
}

func parseControlCommand(command string, args []string) (bool, error) {
	fs := flag.NewFlagSet("calbar "+command, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	help := addHelpFlags(fs)
	if err := fs.Parse(args); err != nil {
		return false, err
	}
	if *help {
		return true, nil
	}
	if fs.NArg() != 0 {
		return false, fmt.Errorf("%s takes no arguments", command)
	}
	return false, nil
}

func addBaseFlags(fs *flag.FlagSet) (*string, *bool, *bool) {
	configPath := fs.String("config", "", "path to config file (default: ~/.config/calbar/config.yaml)")
	verbose := fs.Bool("v", false, "verbose logging")
	help := addHelpFlags(fs)
	return configPath, verbose, help
}

func addHelpFlags(fs *flag.FlagSet) *bool {
	help := fs.Bool("help", false, "show help")
	fs.BoolFunc("h", "show help", func(string) error {
		*help = true
		return nil
	})
	return help
}

func printUsage(w io.Writer, command string) {
	if command != "" {
		printCommandUsage(w, command)
		return
	}
	printBaseUsage(w)
}

func printBaseUsage(w io.Writer) {
	fmt.Fprintln(w, "CalBar displays upcoming calendar events in a tray popup or menu launcher.")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Usage:")
	fmt.Fprintln(w, "  calbar [options]")
	fmt.Fprintln(w, "  calbar [options] <command> [command options]")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Commands:")
	for _, name := range controlCommandNames {
		fmt.Fprintf(w, "  %-8s %s\n", name, controlCommandDescriptions[name])
	}
	fmt.Fprintln(w, "  help     Show help for calbar or a command")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Options:")
	fmt.Fprintln(w, "  -config string")
	fmt.Fprintln(w, "        path to config file (default: ~/.config/calbar/config.yaml)")
	fmt.Fprintln(w, "  -v")
	fmt.Fprintln(w, "        verbose logging")
	fmt.Fprintln(w, "  -h, -help")
	fmt.Fprintln(w, "        show help")
}

func printCommandUsage(w io.Writer, command string) {
	desc := controlCommandDescriptions[command]
	if desc == "" {
		desc = "Control the active CalBar instance"
	}
	fmt.Fprintf(w, "Usage:\n  calbar %s [options]\n\n", command)
	fmt.Fprintln(w, desc+".")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Options:")
	fmt.Fprintln(w, "  -h, -help")
	fmt.Fprintln(w, "        show help")
}

func runDaemon(configPath string) error {
	if activateExistingInstance() {
		return nil
	}

	// Load configuration
	var cfg *config.Config
	var resolvedConfigPath string
	var err error
	if configPath != "" {
		resolvedConfigPath, err = filepath.Abs(config.ResolvePath(configPath))
		if err != nil {
			return fmt.Errorf("resolve config path %q: %w", configPath, err)
		}
		cfg, err = config.LoadFrom(configPath)
	} else {
		resolvedConfigPath, err = config.DefaultPath()
		if err != nil {
			return fmt.Errorf("resolve default config path: %w", err)
		}
		cfg, err = config.Load()
	}
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	slog.Info("starting calbar",
		"interval", cfg.Sync.Interval,
		"time_range", cfg.UI.TimeRange,
		"backend", cfg.UI.Backend,
	)

	// Create app
	app := &App{
		configPath:      resolvedConfigPath,
		quitCh:          make(chan struct{}),
		reloadCh:        make(chan struct{}, 1),
		notifiedEvents:  make(map[string]time.Time),
		notificationIDs: make(map[uint32]string),
	}
	app.cfg.Store(cfg)

	return app.Run()
}

func setupLogging(verbose bool) {
	level := slog.LevelInfo
	if verbose {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(platformLogWriter(), &slog.HandlerOptions{Level: level}))
	slog.SetDefault(logger)
}

// App is the main calbar application.
type App struct {
	cfg        atomic.Pointer[config.Config]
	configPath string
	tray       *tray.Tray
	ui         ui.UI
	notifier   *notify.Notifier
	syncer     atomic.Pointer[sync.Syncer]
	control    *controlServer

	mu            gosync.RWMutex
	events        []calendar.Event
	hiddenEntries []hiddenEntry // UIDs hidden by user, sorted by hide time (oldest first)
	// pendingHiddenReconcile is a snapshot of hiddenEntries captured at reload
	// time. When non-nil, the next completed sync reconciles hidden state against
	// the new config (dropping entries whose events the new config no longer
	// produces) and clears it. nil means no reload-scoped reconcile is pending.
	pendingHiddenReconcile []hiddenEntry
	lastSync               time.Time
	lastSyncErr            error
	syncErrors             []string
	syncing                bool

	// Notification tracking
	notifiedEvents  map[string]time.Time
	notificationIDs map[uint32]string // notification ID -> meeting URL

	// Context for background goroutines
	ctx    context.Context
	cancel context.CancelFunc

	// reloadMu serializes concurrent Reload calls.
	reloadMu gosync.Mutex
	// reloadCh signals the sync goroutine to reset its ticker after a reload.
	reloadCh chan struct{}

	quitOnce gosync.Once
	quitCh   chan struct{}
	quitFn   func()
}

// config returns the current configuration. Safe for concurrent use.
func (a *App) config() *config.Config {
	return a.cfg.Load()
}

// getSyncer returns the current syncer. Safe for concurrent use.
func (a *App) getSyncer() *sync.Syncer {
	return a.syncer.Load()
}

// selectBackend determines which UI backend to use based on config.
func (a *App) selectBackend() (ui.UI, error) {
	cfg := a.config()
	backend := cfg.UI.Backend

	switch backend {
	case "native":
		if !ui.NativeAvailable() {
			return nil, fmt.Errorf("native UI requested but not available")
		}
		slog.Info("using native backend")
		return ui.NewNative(ui.Config{
			TimeRange:          cfg.UI.TimeRange,
			EventEndGrace:      cfg.UI.EventEndGrace,
			HoverDismissDelay:  *cfg.UI.HoverDismissDelay,
			NotificationBefore: cfg.Notifications.Before,
		}), nil

	case "gtk":
		if !ui.GTKAvailable() {
			return nil, fmt.Errorf("GTK requested but not available (build with CGO and GTK libraries)")
		}
		slog.Info("using GTK backend")
		return ui.NewGTK(ui.Config{
			TimeRange:          cfg.UI.TimeRange,
			EventEndGrace:      cfg.UI.EventEndGrace,
			HoverDismissDelay:  *cfg.UI.HoverDismissDelay,
			NotificationBefore: cfg.Notifications.Before,
			CSSFile:            cfg.UI.CSSFile,
		}), nil

	case "menu":
		slog.Info("using menu backend")
		return menu.New(menu.Config{
			Program:            cfg.UI.Menu.Program,
			Args:               cfg.UI.Menu.Args,
			TimeRange:          cfg.UI.TimeRange,
			EventEndGrace:      cfg.UI.EventEndGrace,
			NotificationBefore: cfg.Notifications.Before,
		})

	case "auto", "":
		// Auto: prefer the platform-native UI, then GTK, then menu.
		if ui.NativeAvailable() {
			slog.Info("auto-selected native backend")
			return ui.NewNative(ui.Config{
				TimeRange:          cfg.UI.TimeRange,
				EventEndGrace:      cfg.UI.EventEndGrace,
				HoverDismissDelay:  *cfg.UI.HoverDismissDelay,
				NotificationBefore: cfg.Notifications.Before,
			}), nil
		}
		if ui.GTKAvailable() {
			slog.Info("auto-selected GTK backend")
			return ui.NewGTK(ui.Config{
				TimeRange:          cfg.UI.TimeRange,
				EventEndGrace:      cfg.UI.EventEndGrace,
				HoverDismissDelay:  *cfg.UI.HoverDismissDelay,
				NotificationBefore: cfg.Notifications.Before,
				CSSFile:            cfg.UI.CSSFile,
			}), nil
		}
		slog.Info("GTK not available, falling back to menu backend")
		return menu.New(menu.Config{
			Program:            cfg.UI.Menu.Program,
			Args:               cfg.UI.Menu.Args,
			TimeRange:          cfg.UI.TimeRange,
			EventEndGrace:      cfg.UI.EventEndGrace,
			NotificationBefore: cfg.Notifications.Before,
		})

	default:
		return nil, fmt.Errorf("unknown UI backend: %s", backend)
	}
}

// activate initializes all app components.
func (a *App) activate() error {
	var err error

	// Create context for background goroutines
	a.ctx, a.cancel = context.WithCancel(context.Background())

	// Create syncer
	syncer, err := sync.NewSyncer(a.config())
	if err != nil {
		return fmt.Errorf("create syncer: %w", err)
	}

	if syncer.SourceCount() == 0 {
		return fmt.Errorf("no calendar sources configured")
	}
	a.syncer.Store(syncer)

	// Initialize tray
	a.tray, err = tray.New()
	if err != nil {
		return fmt.Errorf("create tray: %w", err)
	}

	// Select and create UI backend
	a.ui, err = a.selectBackend()
	if err != nil {
		return fmt.Errorf("create UI backend: %w", err)
	}

	// Initialize UI
	if err := a.ui.Init(); err != nil {
		return fmt.Errorf("init UI: %w", err)
	}

	a.control, err = startControlServer(a)
	if err != nil {
		return fmt.Errorf("start control server: %w", err)
	}

	// Set up action handler
	a.ui.OnAction(func(action ui.Action) {
		switch action.Type {
		case ui.ActionOpenURL:
			slog.Debug("opening URL", "url", action.URL)
			links.Open(action.URL)
		case ui.ActionSync:
			a.triggerSync()
		}
	})

	// Set up hide handler
	a.ui.OnHide(func(uid string) {
		a.hideEvent(uid)
	})

	// Set up unhide handler
	a.ui.OnUnhide(func(uid string) {
		a.unhideEvent(uid)
	})

	// Set tray click handler to toggle UI
	a.tray.OnActivate(func() {
		slog.Debug("tray activated, toggling UI")
		a.ui.Toggle()
	})
	a.tray.OnCopyConfigPath(func() {
		if err := a.CopyConfigPath(); err != nil {
			slog.Warn("failed to copy config path", "path", a.configPath, "error", err)
		}
	})
	a.tray.OnQuit(func() {
		a.Quit()
	})

	if err := a.tray.Start(); err != nil {
		return fmt.Errorf("start tray: %w", err)
	}

	// Initialize notifications
	if a.config().Notifications.Enabled {
		a.notifier = a.setupNotifier()
	}

	// Start sync goroutine
	go func() {
		a.triggerSync()
		ticker := time.NewTicker(a.getSyncer().Interval())
		defer ticker.Stop()

		for {
			select {
			case <-ticker.C:
				a.triggerSync()
			case <-a.reloadCh:
				// Config reloaded: pick up the (possibly new) interval and
				// sync immediately against the new sources.
				ticker.Reset(a.getSyncer().Interval())
				a.triggerSync()
			case <-a.ctx.Done():
				return
			}
		}
	}()

	// Start notification checker goroutine
	go a.notificationLoop()

	slog.Info("calbar running",
		"sources", a.getSyncer().SourceCount(),
		"sync_interval", a.getSyncer().Interval(),
	)

	return nil
}

// setupNotifier creates the desktop notifier and wires up notification action
// handling. Returns nil (and logs a warning) if the notifier cannot be created.
func (a *App) setupNotifier() *notify.Notifier {
	n, err := notify.New("CalBar")
	if err != nil {
		slog.Warn("failed to initialize notifications", "error", err)
		return nil
	}
	// Watch for notification actions (e.g., "Join Meeting" button)
	n.WatchActions(func(id uint32, actionKey string) {
		if actionKey == "join" {
			a.mu.RLock()
			url := a.notificationIDs[id]
			a.mu.RUnlock()

			if url != "" {
				slog.Debug("opening meeting from notification", "url", url)
				links.Open(url)
			}
		}
	})
	return n
}

// CopyConfigPath copies the resolved config path to the clipboard.
func (a *App) CopyConfigPath() error {
	if a.configPath == "" {
		return fmt.Errorf("config path is not set")
	}
	return clipboard.Copy(a.configPath)
}

// watchSignals handles OS signals until the app quits. SIGINT and SIGTERM
// trigger shutdown; SIGHUP reloads the configuration in place. It returns when
// the app is quitting (either via a signal or another path closing quitCh).
func (a *App) watchSignals() {
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigCh)

	for {
		select {
		case sig := <-sigCh:
			if sig == syscall.SIGHUP {
				slog.Info("received SIGHUP, reloading configuration")
				a.Reload()
				continue
			}
			slog.Info("received signal, shutting down", "signal", sig.String())
			a.Quit()
			return
		case <-a.quitCh:
			return
		}
	}
}

// Quit requests application shutdown through the active runtime loop.
func (a *App) Quit() {
	a.quitOnce.Do(func() {
		if a.cancel != nil {
			a.cancel()
		}
		if a.quitFn != nil {
			a.quitFn()
		}
		close(a.quitCh)
	})
}

// cleanup releases resources when the app is shutting down.
func (a *App) cleanup() {
	if a.cancel != nil {
		a.cancel()
	}
	if a.tray != nil {
		a.tray.Stop()
	}
	if a.notifier != nil {
		a.notifier.Close()
	}
	if a.control != nil {
		a.control.Close()
	}
}

// Reload re-reads the configuration file and applies hot-reloadable changes in
// place, without restarting the daemon (the tray icon and any UI session are
// preserved). It is triggered by SIGHUP, the D-Bus Reload method, or
// `calbar reload`.
//
// Hot-reloadable: calendar sources, filters, sync interval/time_range/output,
// ui.time_range, ui.event_end_grace, and notification settings. Settings that
// are fixed when a component is constructed (ui.backend, ui.css_file,
// ui.menu.program/args, ui.hover_dismiss_delay) cannot be applied live; if any
// of them changed, a warning is logged and the running value is kept until the
// next restart.
//
// Reload is all-or-nothing: if the new config fails to parse, has no usable
// sources, or the syncer cannot be built, the current configuration is left
// untouched.
func (a *App) Reload() {
	a.reloadMu.Lock()
	defer a.reloadMu.Unlock()

	slog.Info("reloading configuration", "path", a.configPath)

	newCfg, err := config.LoadFrom(a.configPath)
	if err != nil {
		slog.Error("reload failed; keeping current configuration", "error", err)
		return
	}

	newSyncer, err := sync.NewSyncer(newCfg)
	if err != nil {
		slog.Error("reload failed; keeping current configuration", "error", err)
		return
	}
	if newSyncer.SourceCount() == 0 {
		slog.Error("reload failed; keeping current configuration", "error", "no calendar sources configured")
		return
	}

	oldCfg := a.config()

	// Warn about settings that only take effect on restart.
	logRestartRequiredChanges(oldCfg, newCfg)

	// Swap config and syncer atomically for concurrent readers.
	a.cfg.Store(newCfg)
	a.syncer.Store(newSyncer)

	// Create or tear down the notifier if notifications were toggled.
	a.reconcileNotifier(oldCfg, newCfg)

	// Snapshot the current hidden entries so the post-reload sync can reconcile
	// hidden state against the new config (dropping entries the new config no
	// longer produces). The live list is left intact so the popup keeps hiding
	// those events until the reconcile happens.
	a.mu.Lock()
	a.pendingHiddenReconcile = slices.Clone(a.hiddenEntries)
	if a.pendingHiddenReconcile == nil {
		// Ensure non-nil so onSyncComplete recognises a pending reconcile even
		// when there are currently no hidden entries.
		a.pendingHiddenReconcile = []hiddenEntry{}
	}
	a.mu.Unlock()

	// Nudge the sync goroutine to pick up the (possibly new) interval and sync
	// immediately against the new sources. Non-blocking: a pending signal is
	// sufficient.
	select {
	case a.reloadCh <- struct{}{}:
	default:
	}

	slog.Info("configuration reloaded",
		"sources", newSyncer.SourceCount(),
		"sync_interval", newSyncer.Interval(),
	)
}

// reconcileNotifier creates or tears down the desktop notifier when the
// notifications.enabled setting changes during a reload.
func (a *App) reconcileNotifier(oldCfg, newCfg *config.Config) {
	if oldCfg.Notifications.Enabled == newCfg.Notifications.Enabled {
		return
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	if newCfg.Notifications.Enabled {
		if a.notifier == nil {
			a.notifier = a.setupNotifier()
		}
		return
	}

	if a.notifier != nil {
		a.notifier.Close()
		a.notifier = nil
	}
}

// logRestartRequiredChanges warns when settings that are fixed at construction
// time differ between the old and new config, since a live reload cannot apply
// them.
func logRestartRequiredChanges(oldCfg, newCfg *config.Config) {
	if changed := restartRequiredChanges(oldCfg, newCfg); len(changed) > 0 {
		slog.Warn("some changed settings require a restart to take effect", "settings", changed)
	}
}

// restartRequiredChanges returns the names of settings that differ between the
// old and new config but can only be applied by restarting (they are baked into
// a component when it is constructed).
func restartRequiredChanges(oldCfg, newCfg *config.Config) []string {
	var changed []string
	if oldCfg.UI.Backend != newCfg.UI.Backend {
		changed = append(changed, "ui.backend")
	}
	if oldCfg.UI.CSSFile != newCfg.UI.CSSFile {
		changed = append(changed, "ui.css_file")
	}
	if oldCfg.UI.Menu.Program != newCfg.UI.Menu.Program {
		changed = append(changed, "ui.menu.program")
	}
	if !slices.Equal(oldCfg.UI.Menu.Args, newCfg.UI.Menu.Args) {
		changed = append(changed, "ui.menu.args")
	}
	if !durationPtrEqual(oldCfg.UI.HoverDismissDelay, newCfg.UI.HoverDismissDelay) {
		changed = append(changed, "ui.hover_dismiss_delay")
	}
	return changed
}

// durationPtrEqual reports whether two optional durations are equal.
func durationPtrEqual(x, y *time.Duration) bool {
	if x == nil || y == nil {
		return x == y
	}
	return *x == *y
}

// hideEvent hides an event by UID (ephemeral, until restart).
func (a *App) hideEvent(uid string) {
	a.mu.Lock()
	// Check if already hidden to avoid duplicates
	alreadyHidden := false
	for _, e := range a.hiddenEntries {
		if e.uid == uid {
			alreadyHidden = true
			break
		}
	}
	if !alreadyHidden {
		a.hiddenEntries = append(a.hiddenEntries, hiddenEntry{uid: uid, hidden: time.Now()})
	}
	a.gcHiddenEntries()
	a.mu.Unlock()

	slog.Debug("event hidden", "uid", uid)
	a.scheduleUIUpdate()
}

// unhideEvent removes an event from the hidden list.
func (a *App) unhideEvent(uid string) {
	a.mu.Lock()
	a.hiddenEntries = slices.DeleteFunc(a.hiddenEntries, func(e hiddenEntry) bool {
		return e.uid == uid
	})
	a.gcHiddenEntries()
	a.mu.Unlock()

	slog.Debug("event unhidden", "uid", uid)
	a.scheduleUIUpdate()
}

// visibleEvents returns events that are not hidden by the user.
// Must be called with at least RLock held.
func (a *App) visibleEvents() []calendar.Event {
	if len(a.hiddenEntries) == 0 {
		return a.events
	}
	// Build a set of hidden UIDs for O(1) lookup
	hiddenSet := make(map[string]struct{}, len(a.hiddenEntries))
	for _, h := range a.hiddenEntries {
		hiddenSet[h.uid] = struct{}{}
	}
	visible := make([]calendar.Event, 0, len(a.events))
	for _, e := range a.events {
		if _, hidden := hiddenSet[e.UID]; !hidden {
			visible = append(visible, e)
		}
	}
	return visible
}

// hiddenEvents returns events that are hidden by the user, sorted by hide time (most recent first).
// Must be called with at least RLock held.
func (a *App) hiddenEvents() []calendar.Event {
	if len(a.hiddenEntries) == 0 {
		return nil
	}

	// Build a map of UID -> event for quick lookup
	eventByUID := make(map[string]calendar.Event, len(a.events))
	for _, e := range a.events {
		eventByUID[e.UID] = e
	}

	// Iterate in reverse order (newest first) since slice is sorted oldest-first
	var result []calendar.Event
	for _, entry := range slices.Backward(a.hiddenEntries) {
		if e, ok := eventByUID[entry.uid]; ok {
			result = append(result, e)
		}
	}
	return result
}

// gcHiddenEntries removes hidden entries for events that are no longer visible
// (either removed by sync or past their end time + grace period).
// Must be called with Lock held.
func (a *App) gcHiddenEntries() {
	if len(a.hiddenEntries) == 0 {
		return
	}

	// Build a map of UID -> event for quick lookup
	eventByUID := make(map[string]calendar.Event, len(a.events))
	for _, e := range a.events {
		eventByUID[e.UID] = e
	}

	now := time.Now()
	eventEndGrace := a.config().UI.EventEndGrace

	a.hiddenEntries = slices.DeleteFunc(a.hiddenEntries, func(h hiddenEntry) bool {
		e, exists := eventByUID[h.uid]
		if !exists {
			// Event no longer in sync results
			return true
		}
		if e.End.Add(eventEndGrace).Before(now) {
			// Event has ended
			return true
		}
		return false
	})
}

// reconcileHiddenEntries drops hidden entries whose events are no longer present
// in the current sync results (e.g. their source was removed or they're now
// excluded by a changed filter). Unlike gcHiddenEntries it does not apply the
// time-based "ended" check — it only removes entries the active config no longer
// produces. Used on a reload-triggered sync against the pre-reload snapshot.
// Must be called with Lock held.
func (a *App) reconcileHiddenEntries() {
	if len(a.hiddenEntries) == 0 {
		return
	}

	present := make(map[string]struct{}, len(a.events))
	for _, e := range a.events {
		present[e.UID] = struct{}{}
	}

	a.hiddenEntries = slices.DeleteFunc(a.hiddenEntries, func(h hiddenEntry) bool {
		_, ok := present[h.uid]
		return !ok
	})
}

func (a *App) beginSync() bool {
	a.mu.Lock()
	if a.syncing {
		a.mu.Unlock()
		return false
	}
	a.syncing = true
	a.mu.Unlock()
	a.ui.SetLoading(true)
	return true
}

func (a *App) endSync() {
	a.mu.Lock()
	a.syncing = false
	a.mu.Unlock()
	a.ui.SetLoading(false)
}

func (a *App) triggerSync() {
	if !a.beginSync() {
		slog.Debug("sync request ignored; already syncing")
		return
	}

	go func() {
		events, failures, err := a.getSyncer().SyncWithProgress(a.ctx, a.onSourceSync)
		a.onSyncComplete(events, failures, err)
	}()
}

func sourceNameMatches(eventSource, sourceName string) bool {
	return eventSource == sourceName || strings.HasPrefix(eventSource, sourceName+"/")
}

func sourceFailed(eventSource string, failedSet map[string]bool) bool {
	for sourceName := range failedSet {
		if sourceNameMatches(eventSource, sourceName) {
			return true
		}
	}
	return false
}

// onSourceSync publishes each successful source as soon as it finishes so one
// slow auth flow cannot hide unrelated source results until the whole sync ends.
func (a *App) onSourceSync(result sync.SourceResult) {
	if result.Err != nil {
		return
	}

	events := slices.Clone(result.Events)
	for i := range events {
		events[i].Stale = false
	}

	a.mu.Lock()
	a.events = slices.DeleteFunc(a.events, func(e calendar.Event) bool {
		return sourceNameMatches(e.Source, result.Name)
	})
	a.events = calendar.Merge(a.events, events)
	a.mu.Unlock()

	a.scheduleUIUpdate()
}

func formatSyncFailures(failures []sync.SourceFailure, err error) []string {
	if len(failures) == 0 {
		if err != nil {
			return []string{err.Error()}
		}
		return nil
	}

	messages := make([]string, 0, len(failures))
	for _, failure := range failures {
		messages = append(messages, failure.Error())
	}
	return messages
}

// onSyncComplete is called after each sync completes.
func (a *App) onSyncComplete(events []calendar.Event, failures []sync.SourceFailure, err error) {
	a.mu.Lock()
	syncErrors := formatSyncFailures(failures, err)
	if err != nil {
		slog.Warn("sync failed", "error", err)
		a.lastSyncErr = err
		a.syncErrors = syncErrors
		// Keep old events on complete failure
	} else {
		// Build set of failed sources for quick lookup
		failedSet := make(map[string]bool, len(failures))
		failedSources := make([]string, 0, len(failures))
		for _, failure := range failures {
			failedSet[failure.Name] = true
			failedSources = append(failedSources, failure.Name)
		}

		// Keep old events from failed sources, marking them as stale
		var merged []calendar.Event
		for _, e := range a.events {
			if sourceFailed(e.Source, failedSet) {
				e.Stale = true
				merged = append(merged, e)
			}
		}

		// Add new events from successful sources (not stale)
		for i := range events {
			events[i].Stale = false
		}
		merged = append(merged, events...)

		// Merge and sort
		a.events = calendar.Merge(merged)
		a.lastSyncErr = nil
		a.syncErrors = syncErrors

		// If a reload captured a snapshot of hidden entries, reconcile now:
		// drop hidden entries whose events the new config no longer produces.
		// Events from failed sources are carried forward above, so a transient
		// source failure on the reload sync does not drop hidden state. Ordinary
		// periodic syncs (no pending snapshot) never reap hidden entries.
		if a.pendingHiddenReconcile != nil {
			a.reconcileHiddenEntries()
			a.pendingHiddenReconcile = nil
		}

		if len(failures) > 0 {
			slog.Warn("some sources failed, keeping stale events", "failed_sources", failedSources)
		}
	}
	a.lastSync = time.Now()
	a.mu.Unlock()
	a.endSync()

	// Update UI - schedule on appropriate thread
	a.scheduleUIUpdate()
}

// updateUI updates the UI and tray based on current state.
func (a *App) updateUI() {
	a.mu.RLock()
	events := a.visibleEvents()
	hidden := a.hiddenEvents()
	lastSync := a.lastSync
	lastSyncErr := a.lastSyncErr
	syncErrors := slices.Clone(a.syncErrors)
	syncing := a.syncing
	a.mu.RUnlock()

	// Update UI with events
	a.ui.SetEvents(events)
	a.ui.SetHiddenEvents(hidden)
	a.ui.SetLoading(syncing)

	// Update stale state
	isStale := len(syncErrors) > 0 || lastSyncErr != nil || time.Since(lastSync) > 2*a.getSyncer().Interval()
	a.ui.SetStale(isStale)
	a.ui.SetSyncErrors(syncErrors)

	// Update tray state
	if isStale {
		a.tray.SetState(tray.StateStale)
	} else {
		// Check for imminent events
		a.updateTrayState()
	}

	// Update tooltip
	a.updateTrayTooltip()
}

// updateTrayState updates the tray icon based on upcoming events.
func (a *App) updateTrayState() {
	a.mu.RLock()
	events := a.visibleEvents()
	a.mu.RUnlock()

	now := time.Now()
	eventEndGrace := a.config().UI.EventEndGrace

	for _, e := range events {
		// Keep events visible for a grace period after they end
		if e.End.Add(eventEndGrace).Before(now) {
			continue
		}

		startsIn := e.Start.Sub(now)
		if startsIn > 0 && startsIn <= 15*time.Minute {
			a.tray.SetState(tray.StateImminent)
			return
		}
	}

	a.tray.SetState(tray.StateNormal)
}

// updateTrayTooltip updates the tray tooltip with the next event.
func (a *App) updateTrayTooltip() {
	a.mu.RLock()
	events := a.visibleEvents()
	a.mu.RUnlock()

	now := time.Now()
	cfg := a.config()
	cutoff := now.Add(cfg.UI.TimeRange)
	eventEndGrace := cfg.UI.EventEndGrace

	for _, e := range events {
		// Skip all-day events for tooltip
		if e.AllDay {
			continue
		}
		// Keep events visible for a grace period after they end
		if e.End.Add(eventEndGrace).Before(now) {
			continue
		}
		if e.Start.After(cutoff) {
			continue
		}

		startsIn := e.Start.Sub(now)
		var timeStr string
		if startsIn < 0 {
			timeStr = "Now"
		} else if startsIn < time.Hour {
			timeStr = fmt.Sprintf("in %d min", int(startsIn.Minutes()))
		} else {
			timeStr = e.Start.Format("3:04 PM")
		}

		a.tray.SetTooltip(fmt.Sprintf("%s - %s", e.Summary, timeStr))
		return
	}

	a.tray.SetTooltip("No upcoming events")
}

// notificationLoop checks for upcoming events and sends notifications.
func (a *App) notificationLoop() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			a.checkNotifications()
			// Also update tray state periodically
			a.scheduleUIUpdate()
		case <-a.ctx.Done():
			return
		}
	}
}

// checkNotifications sends notifications for upcoming events.
func (a *App) checkNotifications() {
	cfg := a.config()
	if !cfg.Notifications.Enabled {
		return
	}

	a.mu.RLock()
	notifier := a.notifier
	a.mu.RUnlock()
	if notifier == nil {
		return
	}

	a.mu.RLock()
	events := a.visibleEvents()
	a.mu.RUnlock()

	now := time.Now()
	eventEndGrace := cfg.UI.EventEndGrace

	for _, e := range events {
		// Keep events visible for a grace period after they end
		if e.End.Add(eventEndGrace).Before(now) {
			continue
		}

		for _, trigger := range a.notificationTriggers(e) {
			if trigger.Before(now) || trigger.After(now.Add(time.Minute)) {
				continue
			}

			key := fmt.Sprintf("%s-%d", e.UID, trigger.Unix())
			if _, ok := a.notifiedEvents[key]; ok {
				continue
			}

			startsIn := e.Start.Sub(now)
			a.sendNotification(notifier, e, startsIn)
			a.notifiedEvents[key] = now
		}
	}

	// Cleanup old entries
	cutoff := now.Add(-24 * time.Hour)
	for k, t := range a.notifiedEvents {
		if t.Before(cutoff) {
			delete(a.notifiedEvents, k)
		}
	}
}

func (a *App) notificationTriggers(event calendar.Event) []time.Time {
	before := a.config().Notifications.Before
	if before != nil {
		triggers := make([]time.Time, 0, len(before))
		for _, b := range before {
			triggers = append(triggers, event.Start.Add(-b))
		}
		return dedupeTimes(triggers)
	}

	return dedupeTimes(event.NotifyAt)
}

func dedupeTimes(times []time.Time) []time.Time {
	if len(times) < 2 {
		return times
	}

	clone := append([]time.Time(nil), times...)
	sort.Slice(clone, func(i, j int) bool {
		return clone[i].Before(clone[j])
	})

	result := clone[:0]
	for _, t := range clone {
		if len(result) > 0 && result[len(result)-1].Equal(t) {
			continue
		}
		result = append(result, t)
	}
	return result
}

// sendNotification sends a notification for an event.
func (a *App) sendNotification(notifier *notify.Notifier, event calendar.Event, startsIn time.Duration) {
	body := fmt.Sprintf("Starts in %s", formatDuration(startsIn))

	notif := notify.Notification{
		Summary:  event.Summary,
		Body:     body,
		EventUID: event.UID,
		Urgency:  notify.UrgencyNormal,
	}

	// Add join action if meeting link detected
	meetingLink := event.Meeting.URL
	if meetingLink == "" {
		meetingLink = links.DetectFromEvent(event.Location, event.Description, event.URL)
	}
	if meetingLink != "" {
		notif.Actions = []notify.Action{
			{Key: "join", Label: "Join Meeting"},
		}
	}

	if startsIn <= 5*time.Minute {
		notif.Urgency = notify.UrgencyCritical
	}

	id, err := notifier.Send(notif)
	if err != nil {
		slog.Warn("failed to send notification", "error", err)
		return
	}
	if id != 0 {
		slog.Info("sent notification", "id", id, "summary", event.Summary, "starts_in", formatDuration(startsIn))
	}

	// Track notification ID -> meeting URL for join action
	if meetingLink != "" && id != 0 {
		a.mu.Lock()
		a.notificationIDs[id] = meetingLink
		a.mu.Unlock()
	}
}

// formatDuration formats a duration for display.
func formatDuration(d time.Duration) string {
	if d < 0 {
		return "now"
	}
	if d < time.Minute {
		return "< 1 min"
	}
	if d < time.Hour {
		mins := int(d.Minutes())
		if mins == 1 {
			return "1 minute"
		}
		return fmt.Sprintf("%d minutes", mins)
	}
	hours := int(d.Hours())
	mins := int(d.Minutes()) % 60
	if mins == 0 {
		if hours == 1 {
			return "1 hour"
		}
		return fmt.Sprintf("%d hours", hours)
	}
	return fmt.Sprintf("%dh %dm", hours, mins)
}
