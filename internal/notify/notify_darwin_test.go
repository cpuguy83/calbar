//go:build darwin

package notify

import (
	"testing"
	"time"

	"github.com/cpuguy83/calbar/internal/macos"
)

type mockSender struct {
	sent   []macos.Command
	action func(uint32, string)
}

func (m *mockSender) Send(cmd macos.Command) error {
	m.sent = append(m.sent, cmd)
	return nil
}

func (m *mockSender) OnNotificationAction(fn func(uint32, string)) {
	m.action = fn
}

func TestDarwinNotifier_SendDedupAndActions(t *testing.T) {
	mock := &mockSender{}
	n := &Notifier{
		frontend: mock,
		appName:  "CalBar",
		notified: make(map[string]time.Time),
	}

	var gotID uint32
	var gotKey string
	if err := n.WatchActions(func(id uint32, key string) {
		gotID = id
		gotKey = key
	}); err != nil {
		t.Fatalf("WatchActions() error = %v", err)
	}

	id, err := n.Send(Notification{
		Summary:  "Standup",
		Body:     "Starts in 5 minutes",
		EventUID: "ev-1",
		Urgency:  UrgencyCritical,
		Actions:  []Action{{Key: "join", Label: "Join Meeting"}},
	})
	if err != nil {
		t.Fatalf("Send() error = %v", err)
	}
	if id != 1 {
		t.Fatalf("Send() id = %d, want 1", id)
	}
	if len(mock.sent) != 1 {
		t.Fatalf("sent %d commands, want 1", len(mock.sent))
	}
	cmd := mock.sent[0]
	if cmd.Type != "send_notification" || cmd.Notification == nil {
		t.Fatalf("unexpected command: %#v", cmd)
	}
	if cmd.Notification.Summary != "Standup" || cmd.Notification.Urgency != "critical" || len(cmd.Notification.Actions) != 1 {
		t.Fatalf("unexpected notification payload: %#v", cmd.Notification)
	}

	// Duplicate within 1 minute should be suppressed.
	dupID, err := n.Send(Notification{Summary: "Standup", EventUID: "ev-1"})
	if err != nil || dupID != 0 || len(mock.sent) != 1 {
		t.Fatalf("duplicate Send() = (%d, %v), sent=%d; want suppressed", dupID, err, len(mock.sent))
	}

	// Simulate clicking the Join action.
	mock.action(id, "join")
	if gotID != 1 || gotKey != "join" {
		t.Fatalf("action callback got (%d, %q), want (1, %q)", gotID, gotKey, "join")
	}
}
