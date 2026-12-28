//go:build !darwin

// Package macos manages the native macOS helper process.
package macos

import (
	"context"
	"fmt"
	"time"
)

type Command struct {
	Type         string
	State        string
	Tooltip      string
	Events       []Event
	HiddenEvents []Event
	Loading      *bool
	Stale        *bool
	Errors       []string
	Notification *Notification
	RequestID    string
	Start        string
	End          string
	Calendars    []string
}

type CalendarEventData struct {
	UID          string
	Summary      string
	Description  string
	Location     string
	Start        string
	End          string
	AllDay       bool
	Organizer    string
	CalendarName string
	URL          string
	NotifyAt     []string
}

type Notification struct {
	ID      uint32
	Summary string
	Body    string
	Actions []NotificationAction
	Urgency string
}

type NotificationAction struct {
	Key   string
	Label string
}

type Event struct {
	UID             string
	Summary         string
	Description     string
	Section         string
	TimeText        string
	TimePrimary     string
	TimeSecondary   string
	Metadata        string
	Location        string
	Organizer       string
	Source          string
	MeetingURL      string
	MeetingService  string
	MeetingID       string
	MeetingPasscode string
	MeetingDialIn   string
	MeetingPhoneID  string
	AllDay          bool
	Stale           bool
}

type Frontend struct{}

func Shared() *Frontend {
	return &Frontend{}
}

func HelperAvailable() bool {
	return false
}

func (f *Frontend) Start() error {
	return fmt.Errorf("macOS helper is not available on this platform")
}

func (f *Frontend) Stop() error {
	return nil
}

func (f *Frontend) Send(cmd Command) error {
	return fmt.Errorf("macOS helper is not available on this platform")
}

func (f *Frontend) FetchCalendarEvents(ctx context.Context, start, end time.Time, calendars []string) ([]CalendarEventData, error) {
	return nil, fmt.Errorf("macOS Calendar source is only supported on macOS")
}

func (f *Frontend) OnActivate(fn func()) {}

func (f *Frontend) OnCopyConfigPath(fn func()) {}

func (f *Frontend) OnQuit(fn func()) {}

func (f *Frontend) OnOpenURL(fn func(string)) {}

func (f *Frontend) OnSync(fn func()) {}

func (f *Frontend) OnHide(fn func(string)) {}

func (f *Frontend) OnUnhide(fn func(string)) {}

func (f *Frontend) OnNotificationAction(fn func(uint32, string)) {}
