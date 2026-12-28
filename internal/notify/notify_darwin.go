//go:build darwin

// Package notify provides desktop notifications on macOS via the native helper.
package notify

import (
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/cpuguy83/calbar/internal/macos"
)

type commandSender interface {
	Send(macos.Command) error
	OnNotificationAction(func(uint32, string))
}

// Notifier sends desktop notifications via the macOS Swift helper.
type Notifier struct {
	frontend commandSender
	appName  string

	mu       sync.Mutex
	nextID   uint32
	notified map[string]time.Time
}

// New creates a new macOS notifier backed by the native helper.
func New(appName string) (*Notifier, error) {
	return &Notifier{
		frontend: macos.Shared(),
		appName:  appName,
		notified: make(map[string]time.Time),
	}, nil
}

// Close closes the notifier.
func (n *Notifier) Close() error {
	return nil
}

// Notification represents a desktop notification.
type Notification struct {
	Summary string
	Body    string
	Icon    string
	Timeout time.Duration
	Actions []Action
	Urgency Urgency

	EventUID string
}

// Action represents a notification action button.
type Action struct {
	Key   string
	Label string
}

// Urgency levels for notifications.
type Urgency byte

const (
	UrgencyLow      Urgency = 0
	UrgencyNormal   Urgency = 1
	UrgencyCritical Urgency = 2
)

// Send dispatches a notification to the macOS helper and returns its ID.
func (n *Notifier) Send(notif Notification) (uint32, error) {
	n.mu.Lock()
	if notif.EventUID != "" {
		if lastNotified, ok := n.notified[notif.EventUID]; ok && time.Since(lastNotified) < time.Minute {
			n.mu.Unlock()
			return 0, nil
		}
		n.notified[notif.EventUID] = time.Now()
	}
	n.nextID++
	id := n.nextID
	n.mu.Unlock()

	actions := make([]macos.NotificationAction, 0, len(notif.Actions))
	for _, a := range notif.Actions {
		actions = append(actions, macos.NotificationAction{
			Key:   a.Key,
			Label: a.Label,
		})
	}

	cmd := macos.Command{
		Type: "send_notification",
		Notification: &macos.Notification{
			ID:      id,
			Summary: notif.Summary,
			Body:    notif.Body,
			Actions: actions,
			Urgency: urgencyName(notif.Urgency),
		},
	}

	if err := n.frontend.Send(cmd); err != nil {
		return 0, fmt.Errorf("send macOS notification: %w", err)
	}

	slog.Debug("sent macOS notification", "id", id, "summary", notif.Summary)
	return id, nil
}

// WatchActions registers a callback invoked when a notification action is clicked.
func (n *Notifier) WatchActions(callback func(id uint32, actionKey string)) error {
	n.frontend.OnNotificationAction(callback)
	return nil
}

// CleanupOldNotifications removes tracking entries older than maxAge.
func (n *Notifier) CleanupOldNotifications(maxAge time.Duration) {
	n.mu.Lock()
	defer n.mu.Unlock()

	cutoff := time.Now().Add(-maxAge)
	for uid, t := range n.notified {
		if t.Before(cutoff) {
			delete(n.notified, uid)
		}
	}
}

func urgencyName(u Urgency) string {
	switch u {
	case UrgencyCritical:
		return "critical"
	case UrgencyLow:
		return "low"
	default:
		return "normal"
	}
}
