//go:build linux && !nogtk && cgo

package ui

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cpuguy83/calbar/internal/calendar"
	"github.com/jwijenbergh/puregotk/v4/gtk"
)

func TestCollapsedAllDayPreviewDoesNotWidenPopup(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if !gtk.InitCheck() {
		t.Skip("GTK display unavailable")
	}

	p := Popup{allDaySection: gtk.NewBox(gtk.OrientationVerticalValue, 0)}
	p.allDaySection.RefSink()
	defer p.allDaySection.Unref()

	content := gtk.NewBox(gtk.OrientationVerticalValue, 0)
	content.RefSink()
	defer content.Unref()
	content.SetSizeRequest(380, -1)
	content.Append(&p.allDaySection.Widget)

	now := time.Now()
	p.populateAllDayEvents([]calendar.Event{
		{Summary: strings.Repeat("Long all-day event title ", 25)},
		{Summary: "Another all-day event"},
	}, now, false)

	var naturalWidth int
	content.Measure(gtk.OrientationHorizontalValue, -1, nil, &naturalWidth, nil, nil)
	if naturalWidth != 380 {
		t.Errorf("popup natural width = %d, want 380", naturalWidth)
	}
}
