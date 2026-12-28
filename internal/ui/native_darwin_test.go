//go:build darwin

package ui

import (
	"testing"
	"time"

	"github.com/cpuguy83/calbar/internal/calendar"
)

func TestFilterNativeEvents_Treats24HourPlusAsAllDayAndLimitsToToday(t *testing.T) {
	now := time.Date(2026, 12, 14, 15, 0, 0, 0, time.Local)
	todayMidnight := time.Date(2026, 12, 14, 0, 0, 0, 0, time.Local)
	tomorrowMidnight := todayMidnight.Add(24 * time.Hour)

	events := []calendar.Event{
		{
			UID:     "cross-tz-all-day",
			Summary: "Colleague OOO (EST all-day)",
			Start:   todayMidnight.Add(-3 * time.Hour), // 9 PM yesterday local
			End:     todayMidnight.Add(21 * time.Hour), // 9 PM today local (24h duration)
			AllDay:  false,
			Source:  "MSFT",
		},
		{
			UID:     "future-all-day",
			Summary: "Holiday later this week",
			Start:   tomorrowMidnight.Add(24 * time.Hour),
			End:     tomorrowMidnight.Add(48 * time.Hour),
			AllDay:  true,
			Source:  "iCloud",
		},
		{
			UID:     "timed-meeting",
			Summary: "Sync",
			Start:   now.Add(time.Hour),
			End:     now.Add(2 * time.Hour),
			AllDay:  false,
			Source:  "MSFT",
		},
	}

	got := filterNativeEvents(events, now, 7*24*time.Hour, 5*time.Minute)
	if len(got) != 2 {
		t.Fatalf("len(got) = %d, want 2 (%#v)", len(got), got)
	}

	if got[0].UID != "cross-tz-all-day" || !got[0].AllDay || got[0].Ongoing {
		t.Fatalf("cross-tz 24h event = %#v, want AllDay=true Ongoing=false", got[0])
	}
	if got[1].UID != "timed-meeting" || got[1].AllDay {
		t.Fatalf("timed event = %#v, want AllDay=false", got[1])
	}
}

func TestCompactNativeTime_FormatsAMAndPM(t *testing.T) {
	am := time.Date(2026, 12, 15, 9, 5, 0, 0, time.Local)
	if got := compactNativeTime(am); got != "9:05am" {
		t.Fatalf("compactNativeTime(AM) = %q, want %q", got, "9:05am")
	}

	pm := time.Date(2026, 12, 15, 14, 15, 0, 0, time.Local)
	if got := compactNativeTime(pm); got != "2:15pm" {
		t.Fatalf("compactNativeTime(PM) = %q, want %q", got, "2:15pm")
	}
}
