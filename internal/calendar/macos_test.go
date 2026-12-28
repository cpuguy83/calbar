package calendar

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cpuguy83/calbar/internal/macos"
)

type stubMacOSFetcher struct {
	events        []macos.CalendarEventData
	err           error
	gotCalendars  []string
	gotStartIsSet bool
	gotEnd        time.Time
}

func (f *stubMacOSFetcher) FetchCalendarEvents(_ context.Context, start, end time.Time, calendars []string) ([]macos.CalendarEventData, error) {
	f.gotStartIsSet = !start.IsZero()
	f.gotEnd = end
	f.gotCalendars = slices.Clone(calendars)
	return f.events, f.err
}

func TestMacOSSourceFetch_ConvertsEventsAndReminders(t *testing.T) {
	fetcher := &stubMacOSFetcher{
		events: []macos.CalendarEventData{
			{
				UID:          "ek-1_1765818000",
				Summary:      "Dentist",
				Description:  "Bring insurance card",
				Location:     "Downtown Seattle",
				Start:        "2026-12-15T17:00:00Z",
				End:          "2026-12-15T18:00:00Z",
				AllDay:       false,
				Organizer:    "clinic@example.com",
				CalendarName: "Personal",
				URL:          "https://example.com/appt",
				NotifyAt:     []string{"2026-12-15T16:45:00Z"},
			},
			{
				UID:          "ek-2_1765843200",
				Summary:      "Holiday",
				Start:        "2026-12-16T08:00:00Z",
				End:          "2026-12-17T08:00:00Z",
				AllDay:       true,
				CalendarName: "Family",
			},
		},
	}

	src := &MacOSSource{
		name:      "Apple",
		calendars: []string{"Personal", "Family"},
		fetcher:   fetcher,
	}

	end := time.Now().Add(7 * 24 * time.Hour)
	events, err := src.Fetch(context.Background(), end)
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	if !fetcher.gotStartIsSet || !fetcher.gotEnd.Equal(end) {
		t.Fatalf("unexpected query window: startSet=%v end=%s", fetcher.gotStartIsSet, fetcher.gotEnd)
	}
	if !slices.Equal(fetcher.gotCalendars, []string{"Personal", "Family"}) {
		t.Fatalf("got calendars %v, want [Personal Family]", fetcher.gotCalendars)
	}
	if len(events) != 2 {
		t.Fatalf("len(events) = %d, want 2", len(events))
	}

	ev := events[0]
	if ev.Source != "Apple/Personal" {
		t.Fatalf("Source = %q, want %q", ev.Source, "Apple/Personal")
	}
	if ev.Summary != "Dentist" || ev.Location != "Downtown Seattle" || ev.Organizer != "clinic@example.com" {
		t.Fatalf("unexpected event fields: %#v", ev)
	}
	if len(ev.NotifyAt) != 1 || !ev.NotifyAt[0].Equal(time.Date(2026, 12, 15, 16, 45, 0, 0, time.UTC)) {
		t.Fatalf("unexpected NotifyAt: %v", ev.NotifyAt)
	}

	allDay := events[1]
	if !allDay.AllDay || allDay.Source != "Apple/Family" {
		t.Fatalf("unexpected all-day event: %#v", allDay)
	}
}
