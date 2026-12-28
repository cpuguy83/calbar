//go:build darwin

// Package macos manages the native macOS helper process.
package macos

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	helperEnv        = "CALBAR_MACOS_HELPER"
	stdioFrontendEnv = "CALBAR_STDIO_FRONTEND"
)

type Command struct {
	Type         string        `json:"type"`
	State        string        `json:"state,omitempty"`
	Tooltip      string        `json:"tooltip,omitempty"`
	Events       []Event       `json:"events,omitempty"`
	HiddenEvents []Event       `json:"hiddenEvents,omitempty"`
	Loading      *bool         `json:"loading,omitempty"`
	Stale        *bool         `json:"stale,omitempty"`
	Errors       []string      `json:"errors,omitempty"`
	Notification *Notification `json:"notification,omitempty"`
	RequestID    string        `json:"requestID,omitempty"`
	Start        string        `json:"start,omitempty"`
	End          string        `json:"end,omitempty"`
	Calendars    []string      `json:"calendars,omitempty"`
}

type CalendarEventData struct {
	UID          string   `json:"uid"`
	Summary      string   `json:"summary"`
	Description  string   `json:"description,omitempty"`
	Location     string   `json:"location,omitempty"`
	Start        string   `json:"start"`
	End          string   `json:"end"`
	AllDay       bool     `json:"allDay,omitempty"`
	Organizer    string   `json:"organizer,omitempty"`
	CalendarName string   `json:"calendarName,omitempty"`
	URL          string   `json:"url,omitempty"`
	NotifyAt     []string `json:"notifyAt,omitempty"`
}

type Notification struct {
	ID      uint32               `json:"id"`
	Summary string               `json:"summary"`
	Body    string               `json:"body,omitempty"`
	Actions []NotificationAction `json:"actions,omitempty"`
	Urgency string               `json:"urgency,omitempty"`
}

type NotificationAction struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

type Event struct {
	UID             string `json:"uid"`
	Summary         string `json:"summary"`
	Description     string `json:"description,omitempty"`
	Section         string `json:"section,omitempty"`
	TimeText        string `json:"timeText"`
	TimePrimary     string `json:"timePrimary,omitempty"`
	TimeSecondary   string `json:"timeSecondary,omitempty"`
	Metadata        string `json:"metadata,omitempty"`
	Location        string `json:"location,omitempty"`
	Organizer       string `json:"organizer,omitempty"`
	Source          string `json:"source,omitempty"`
	MeetingURL      string `json:"meetingURL,omitempty"`
	MeetingService  string `json:"meetingService,omitempty"`
	MeetingID       string `json:"meetingID,omitempty"`
	MeetingPasscode string `json:"meetingPasscode,omitempty"`
	MeetingDialIn   string `json:"meetingDialIn,omitempty"`
	MeetingPhoneID  string `json:"meetingPhoneID,omitempty"`
	AllDay          bool   `json:"allDay,omitempty"`
	Ongoing         bool   `json:"ongoing,omitempty"`
	Stale           bool   `json:"stale,omitempty"`
}

type EventMessage struct {
	Type           string              `json:"type"`
	URL            string              `json:"url,omitempty"`
	UID            string              `json:"uid,omitempty"`
	NotificationID uint32              `json:"notificationID,omitempty"`
	ActionKey      string              `json:"actionKey,omitempty"`
	RequestID      string              `json:"requestID,omitempty"`
	Events         []CalendarEventData `json:"events,omitempty"`
	Error          string              `json:"error,omitempty"`
}

type calendarFetchResult struct {
	events []CalendarEventData
	err    error
}

type Frontend struct {
	mu      sync.Mutex
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	encoder *json.Encoder
	started bool
	stdio   bool
	reqID   atomic.Int64
	pending map[string]chan calendarFetchResult

	onActivate           func()
	onCopyConfigPath     func()
	onQuit               func()
	onOpenURL            func(string)
	onSync               func()
	onHide               func(string)
	onUnhide             func(string)
	onNotificationAction func(uint32, string)
}

var shared = &Frontend{
	pending: make(map[string]chan calendarFetchResult),
}

func Shared() *Frontend {
	return shared
}

func (f *Frontend) Start() error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.started {
		return nil
	}

	if os.Getenv(stdioFrontendEnv) == "1" {
		f.encoder = json.NewEncoder(os.Stdout)
		f.started = true
		f.stdio = true
		go func() {
			f.readEvents(os.Stdin)
			f.failPending(errors.New("macOS frontend closed"))
			f.mu.Lock()
			onQuit := f.onQuit
			f.started = false
			f.encoder = nil
			f.mu.Unlock()
			if onQuit != nil {
				onQuit()
			}
		}()
		return nil
	}

	path, err := helperPath()
	if err != nil {
		return err
	}

	cmd := exec.Command(path, "--helper")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("create macOS helper stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		stdin.Close()
		return fmt.Errorf("create macOS helper stdout: %w", err)
	}
	cmd.Stderr = os.Stderr

	if err := cmd.Start(); err != nil {
		stdin.Close()
		return fmt.Errorf("start macOS helper %q: %w", path, err)
	}

	f.cmd = cmd
	f.stdin = stdin
	f.encoder = json.NewEncoder(stdin)
	f.started = true

	go f.readEvents(stdout)
	go func() {
		if err := cmd.Wait(); err != nil {
			slog.Warn("macOS helper exited", "error", err)
		}
		f.mu.Lock()
		f.started = false
		f.cmd = nil
		f.stdin = nil
		f.encoder = nil
		f.mu.Unlock()
		f.failPending(errors.New("macOS helper exited"))
	}()

	return nil
}

func (f *Frontend) failPending(err error) {
	f.mu.Lock()
	pending := f.pending
	f.pending = make(map[string]chan calendarFetchResult)
	f.mu.Unlock()

	for _, ch := range pending {
		select {
		case ch <- calendarFetchResult{err: err}:
		default:
		}
	}
}

// FetchCalendarEvents queries macOS EventKit calendars via the Swift helper.
func (f *Frontend) FetchCalendarEvents(ctx context.Context, start, end time.Time, calendars []string) ([]CalendarEventData, error) {
	reqID := fmt.Sprintf("cal-%d", f.reqID.Add(1))
	respCh := make(chan calendarFetchResult, 1)

	f.mu.Lock()
	if f.pending == nil {
		f.pending = make(map[string]chan calendarFetchResult)
	}
	f.pending[reqID] = respCh
	f.mu.Unlock()

	cleanup := func() {
		f.mu.Lock()
		delete(f.pending, reqID)
		f.mu.Unlock()
	}

	if err := f.Send(Command{
		Type:      "fetch_calendar_events",
		RequestID: reqID,
		Start:     start.UTC().Format(time.RFC3339),
		End:       end.UTC().Format(time.RFC3339),
		Calendars: calendars,
	}); err != nil {
		cleanup()
		return nil, err
	}

	select {
	case res := <-respCh:
		return res.events, res.err
	case <-ctx.Done():
		cleanup()
		return nil, ctx.Err()
	}
}

func (f *Frontend) Stop() error {
	f.mu.Lock()
	cmd := f.cmd
	stdin := f.stdin
	f.started = false
	f.cmd = nil
	f.stdin = nil
	f.encoder = nil
	f.mu.Unlock()

	if stdin != nil {
		stdin.Close()
	}
	if cmd != nil && cmd.Process != nil {
		return cmd.Process.Kill()
	}
	return nil
}

func (f *Frontend) Send(cmd Command) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if !f.started || f.encoder == nil {
		return fmt.Errorf("macOS helper is not running")
	}
	if err := f.encoder.Encode(cmd); err != nil {
		return fmt.Errorf("send macOS helper command %q: %w", cmd.Type, err)
	}
	return nil
}

func (f *Frontend) OnActivate(fn func()) {
	f.mu.Lock()
	f.onActivate = fn
	f.mu.Unlock()
}

func (f *Frontend) OnCopyConfigPath(fn func()) {
	f.mu.Lock()
	f.onCopyConfigPath = fn
	f.mu.Unlock()
}

func (f *Frontend) OnQuit(fn func()) {
	f.mu.Lock()
	f.onQuit = fn
	f.mu.Unlock()
}

func (f *Frontend) OnOpenURL(fn func(string)) {
	f.mu.Lock()
	f.onOpenURL = fn
	f.mu.Unlock()
}

func (f *Frontend) OnSync(fn func()) {
	f.mu.Lock()
	f.onSync = fn
	f.mu.Unlock()
}

func (f *Frontend) OnHide(fn func(string)) {
	f.mu.Lock()
	f.onHide = fn
	f.mu.Unlock()
}

func (f *Frontend) OnUnhide(fn func(string)) {
	f.mu.Lock()
	f.onUnhide = fn
	f.mu.Unlock()
}

func (f *Frontend) OnNotificationAction(fn func(uint32, string)) {
	f.mu.Lock()
	f.onNotificationAction = fn
	f.mu.Unlock()
}

func (f *Frontend) readEvents(r io.Reader) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		var msg EventMessage
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			slog.Warn("invalid macOS helper event", "error", err)
			continue
		}
		f.dispatch(msg)
	}
	if err := scanner.Err(); err != nil {
		slog.Warn("read macOS helper event", "error", err)
	}
}

func (f *Frontend) dispatch(msg EventMessage) {
	f.mu.Lock()
	onActivate := f.onActivate
	onCopyConfigPath := f.onCopyConfigPath
	onQuit := f.onQuit
	onOpenURL := f.onOpenURL
	onSync := f.onSync
	onHide := f.onHide
	onUnhide := f.onUnhide
	onNotificationAction := f.onNotificationAction
	f.mu.Unlock()

	switch msg.Type {
	case "activate":
		if onActivate != nil {
			onActivate()
		}
	case "copy_config_path":
		if onCopyConfigPath != nil {
			onCopyConfigPath()
		}
	case "quit":
		if onQuit != nil {
			onQuit()
		}
	case "open_url":
		if onOpenURL != nil {
			onOpenURL(msg.URL)
		}
	case "sync":
		if onSync != nil {
			onSync()
		}
	case "hide_event":
		if onHide != nil {
			onHide(msg.UID)
		}
	case "unhide_event":
		if onUnhide != nil {
			onUnhide(msg.UID)
		}
	case "notification_action":
		if onNotificationAction != nil {
			onNotificationAction(msg.NotificationID, msg.ActionKey)
		}
	case "calendar_events":
		f.mu.Lock()
		ch, ok := f.pending[msg.RequestID]
		if ok {
			delete(f.pending, msg.RequestID)
		}
		f.mu.Unlock()
		if ok {
			var res calendarFetchResult
			if msg.Error != "" {
				res.err = errors.New(msg.Error)
			} else {
				res.events = msg.Events
			}
			select {
			case ch <- res:
			default:
			}
		}
	default:
		slog.Warn("unknown macOS helper event", "type", msg.Type)
	}
}

func helperPath() (string, error) {
	if path := os.Getenv(helperEnv); path != "" {
		return path, nil
	}

	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("find executable path: %w", err)
	}
	exeDir := filepath.Dir(exe)
	exeBase := filepath.Base(exe)
	candidates := []string{
		filepath.Join(exeDir, "calbar-macos-helper"),
		filepath.Join(exeDir, "..", "Helpers", "calbar-macos-helper"),
		filepath.Join(exeDir, "..", "MacOS", "calbar-macos-helper"),
	}
	if !strings.EqualFold(exeBase, "CalBar") {
		candidates = append(candidates, filepath.Join(exeDir, "CalBar"))
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate, nil
		}
	}

	return "", fmt.Errorf("macOS helper not found; build cmd/calbar-macos-helper/main.swift and place calbar-macos-helper next to calbar or set %s", helperEnv)
}
