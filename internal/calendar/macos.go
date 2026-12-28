package calendar

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/cpuguy83/calbar/internal/macos"
)

type macosCalendarFetcher interface {
	FetchCalendarEvents(ctx context.Context, start, end time.Time, calendars []string) ([]macos.CalendarEventData, error)
}

// MacOSSource fetches events from the local macOS Calendar (EventKit) store via
// the native macOS helper.
type MacOSSource struct {
	name      string
	calendars []string
	fetcher   macosCalendarFetcher
}

// NewMacOSSource creates a new macOS Calendar (EventKit) source.
func NewMacOSSource(name string, calendars []string) *MacOSSource {
	return &MacOSSource{
		name:      name,
		calendars: slices.Clone(calendars),
		fetcher:   macos.Shared(),
	}
}

// Name returns the display name of this calendar source.
func (s *MacOSSource) Name() string {
	return s.name
}

// Fetch retrieves events from macOS Calendar via EventKit.
func (s *MacOSSource) Fetch(ctx context.Context, end time.Time) ([]Event, error) {
	start := time.Now().Add(-24 * time.Hour)

	rawEvents, err := s.fetcher.FetchCalendarEvents(ctx, start, end, s.calendars)
	if err != nil {
		return nil, fmt.Errorf("fetch macos calendar: %w", err)
	}

	events := make([]Event, 0, len(rawEvents))
	for _, raw := range rawEvents {
		ev, err := s.convertEvent(raw)
		if err != nil {
			slog.Warn("skip macos calendar event conversion error", "uid", raw.UID, "error", err)
			continue
		}
		events = append(events, ev)
	}

	slog.Debug("fetched macOS calendar events", "source", s.name, "count", len(events))
	return events, nil
}

func (s *MacOSSource) convertEvent(raw macos.CalendarEventData) (Event, error) {
	start, err := parseMacOSTimestamp(raw.Start)
	if err != nil {
		return Event{}, fmt.Errorf("parse start: %w", err)
	}
	end, err := parseMacOSTimestamp(raw.End)
	if err != nil {
		return Event{}, fmt.Errorf("parse end: %w", err)
	}

	source := s.name
	if raw.CalendarName != "" {
		source = fmt.Sprintf("%s/%s", s.name, raw.CalendarName)
	}

	meeting, description := parseMS365MeetingDetails(raw.Description)

	ev := Event{
		UID:         raw.UID,
		Summary:     raw.Summary,
		Description: description,
		Location:    raw.Location,
		Start:       start,
		End:         end,
		AllDay:      raw.AllDay,
		Organizer:   raw.Organizer,
		Source:      source,
		URL:         raw.URL,
		Meeting:     meeting,
	}

	if ev.Location == "" && ev.Meeting.Service != "" {
		ev.Location = ev.Meeting.Service
	}
	if !ev.AllDay && isEffectivelyAllDay(ev.Start, ev.End) {
		ev.AllDay = true
	}

	for _, ts := range raw.NotifyAt {
		if t, err := parseMacOSTimestamp(ts); err == nil {
			ev.NotifyAt = append(ev.NotifyAt, t)
		}
	}

	return ev, nil
}

func parseMacOSTimestamp(value string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse(time.RFC3339, value); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("invalid timestamp %q", value)
}
