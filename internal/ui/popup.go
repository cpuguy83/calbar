//go:build linux && !nogtk && cgo

// Package ui provides the GTK4/libadwaita popup window for calbar.
package ui

import (
	"fmt"
	"html"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cpuguy83/calbar/internal/calendar"
	"github.com/cpuguy83/calbar/internal/gtk4layershell"
	"github.com/cpuguy83/calbar/internal/links"

	"github.com/jwijenbergh/puregotk/v4/adw"
	"github.com/jwijenbergh/puregotk/v4/gdk"
	"github.com/jwijenbergh/puregotk/v4/glib"
	"github.com/jwijenbergh/puregotk/v4/graphene"
	"github.com/jwijenbergh/puregotk/v4/gtk"
	"github.com/jwijenbergh/puregotk/v4/pango"
)

// stableCallback stores a callback function with sync.Once to ensure it's only
// initialized once. This is needed because puregotk caches callbacks by pointer
// address, so we need to return the same pointer each time to avoid exhausting
// purego's limited callback slots.
type stableCallback[T any] struct {
	once sync.Once
	fn   T
}

var htmlLineEndingReplacer = strings.NewReplacer("\r\n", "\n", "\r", "\n")

// get returns a pointer to the callback function, initializing it on first call.
func (s *stableCallback[T]) get(init func() T) *T {
	s.once.Do(func() {
		s.fn = init()
	})
	return &s.fn
}

// Popup is the main popup window showing upcoming events.
type Popup struct {
	window        *gtk.Window
	content       *gtk.Box
	listBox       *gtk.ListBox
	allDaySection *gtk.Box
	statusBar     *gtk.Box
	statusText    *gtk.Label
	hiddenCount   *gtk.Label
	syncErrorIcon *gtk.Label
	syncButton    *gtk.Button
	syncIndicator *gtk.Box
	searchButton  *gtk.Button
	searchBox     *gtk.Box
	searchEntry   *gtk.SearchEntry

	// Details panel
	stack             *gtk.Stack
	listView          *gtk.Box
	detailsView       *gtk.Box
	hiddenView        *gtk.Box
	syncErrorsView    *gtk.Box
	detailsEvent      *calendar.Event
	detailsFromHidden bool // true if viewing details from hidden events list

	mu                 sync.RWMutex
	events             []calendar.Event
	hiddenEvents       []calendar.Event
	timeRange          time.Duration
	eventEndGrace      time.Duration
	stale              bool
	lastSync           time.Time
	loading            bool
	syncErrors         []string
	searchQuery        string
	pointerInside      bool
	hoverDismissDelay  time.Duration
	notificationBefore []time.Duration
	cssFile            string

	dismissTimer uint
	onJoin       func(url string)
	onHide       func(uid string)
	onUnhide     func(uid string)
	onSync       func()

	// Stable callback references to avoid exhausting purego callback slots.
	eventRowClickCb        stableCallback[func(gtk.GestureClick, int, float64, float64)]
	eventRowRightClickCb   stableCallback[func(gtk.GestureClick, int, float64, float64)]
	allDayToggleClickCb    stableCallback[func(gtk.GestureClick, int, float64, float64)]
	hiddenIndicatorClickCb stableCallback[func(gtk.GestureClick, int, float64, float64)]
	syncErrorClickCb       stableCallback[func(gtk.GestureClick, int, float64, float64)]
	unhideRowClickCb       stableCallback[func(gtk.GestureClick, int, float64, float64)]
	unhideBtnClickCb       stableCallback[func(gtk.Button)]
	joinClickCb            stableCallback[func(gtk.Button)]
	hideClickCb            stableCallback[func(gtk.Button)]
	unhideClickCb          stableCallback[func(gtk.Button)]
	syncClickCb            stableCallback[func(gtk.Button)]
	searchClickCb          stableCallback[func(gtk.Button)]
	searchCloseClickCb     stableCallback[func(gtk.Button)]
	searchChangedCb        stableCallback[func(gtk.SearchEntry)]
	searchStopCb           stableCallback[func(gtk.SearchEntry)]
	backBtnClickCb         stableCallback[func(gtk.Button)]
	hiddenBackBtnClickCb   stableCallback[func(gtk.Button)]
	syncErrorsBackBtnCb    stableCallback[func(gtk.Button)]
	updateListCb           stableCallback[glib.SourceFunc]
	updateHiddenViewCb     stableCallback[glib.SourceFunc]
	updateStatusCb         stableCallback[glib.SourceFunc]
	showCb                 stableCallback[glib.SourceFunc]
	searchShowCb           stableCallback[glib.SourceFunc]
	hideCb                 stableCallback[glib.SourceFunc]
	toggleCb               stableCallback[glib.SourceFunc]
	dismissTimerCb         stableCallback[glib.SourceFunc]
	clickOutsidePressedCb  stableCallback[func(gtk.GestureClick, int, float64, float64)]
	clickOutsideReleasedCb stableCallback[func(gtk.GestureClick, int, float64, float64)]

	// State for click-outside detection and all-day expansion (accessed only from GTK main thread)
	clickOutsideContent bool
	allDayExpanded      bool

	// Widget -> data lookup for stable callbacks (accessed only from GTK main thread)
	widgetEvents map[uintptr]*calendar.Event
	widgetLinks  map[uintptr]string

	// Track view-local lookup entries so repeated details/hidden rebuilds don't
	// retain stale event/link data until the next full list refresh.
	detailsLookupPtrs []uintptr
	hiddenLookupPtrs  []uintptr
}

type unrefable interface {
	Unref()
}

type widgetAppender interface {
	Append(*gtk.Widget)
}

type widgetChildSetter interface {
	SetChild(*gtk.Widget)
}

type widgetContainer interface {
	GetFirstChild() *gtk.Widget
	Remove(*gtk.Widget)
}

func clearChildren(parent widgetContainer) {
	for child := parent.GetFirstChild(); child != nil; child = parent.GetFirstChild() {
		parent.Remove(child)
		child.Unref()
	}
}

func appendOwned(parent widgetAppender, child *gtk.Widget, owner unrefable) {
	parent.Append(child)
	owner.Unref()
}

func setOwnedChild(parent widgetChildSetter, child *gtk.Widget, owner unrefable) {
	parent.SetChild(child)
	owner.Unref()
}

func (p *Popup) clearLookupEntries(ptrs []uintptr) []uintptr {
	for _, ptr := range ptrs {
		delete(p.widgetEvents, ptr)
		delete(p.widgetLinks, ptr)
	}
	return nil
}

func (p *Popup) clearDetailsLookup() {
	p.detailsLookupPtrs = p.clearLookupEntries(p.detailsLookupPtrs)
}

func (p *Popup) clearHiddenLookup() {
	p.hiddenLookupPtrs = p.clearLookupEntries(p.hiddenLookupPtrs)
}

// Stable callback getters - these return pointers to the same function each time,
// allowing puregotk to reuse the same purego callback slot.

func (p *Popup) getEventRowClickCb() *func(gtk.GestureClick, int, float64, float64) {
	return p.eventRowClickCb.get(func() func(gtk.GestureClick, int, float64, float64) {
		return func(gesture gtk.GestureClick, nPress int, x, y float64) {
			widget := gesture.GetWidget()
			if widget == nil {
				return
			}
			defer widget.Unref()
			if event, ok := p.widgetEvents[widget.GoPointer()]; ok {
				p.showDetails(*event)
			}
		}
	})
}

func (p *Popup) getEventRowRightClickCb() *func(gtk.GestureClick, int, float64, float64) {
	return p.eventRowRightClickCb.get(func() func(gtk.GestureClick, int, float64, float64) {
		return func(gesture gtk.GestureClick, nPress int, x, y float64) {
			widget := gesture.GetWidget()
			if widget == nil {
				return
			}
			defer widget.Unref()
			if event, ok := p.widgetEvents[widget.GoPointer()]; ok {
				slog.Debug("hide event via right-click", "uid", event.UID)
				if p.onHide != nil {
					p.onHide(event.UID)
				}
			}
		}
	})
}

func (p *Popup) getAllDayToggleClickCb() *func(gtk.GestureClick, int, float64, float64) {
	return p.allDayToggleClickCb.get(func() func(gtk.GestureClick, int, float64, float64) {
		return func(gesture gtk.GestureClick, nPress int, x, y float64) {
			p.allDayExpanded = !p.allDayExpanded
			p.updateList()
		}
	})
}

func (p *Popup) getJoinClickCb() *func(gtk.Button) {
	return p.joinClickCb.get(func() func(gtk.Button) {
		return func(btn gtk.Button) {
			if link, ok := p.widgetLinks[btn.GoPointer()]; ok {
				slog.Debug("join clicked", "url", link)
				if p.onJoin != nil {
					p.onJoin(link)
				} else {
					links.Open(link)
				}
				p.Hide()
			}
		}
	})
}

func (p *Popup) getHideClickCb() *func(gtk.Button) {
	return p.hideClickCb.get(func() func(gtk.Button) {
		return func(btn gtk.Button) {
			if p.detailsEvent != nil {
				slog.Debug("hide event via button", "uid", p.detailsEvent.UID)
				if p.onHide != nil {
					p.onHide(p.detailsEvent.UID)
				}
				p.hideDetails()
			}
		}
	})
}

func (p *Popup) getHiddenIndicatorClickCb() *func(gtk.GestureClick, int, float64, float64) {
	return p.hiddenIndicatorClickCb.get(func() func(gtk.GestureClick, int, float64, float64) {
		return func(gesture gtk.GestureClick, nPress int, x, y float64) {
			p.showHiddenView()
		}
	})
}

func (p *Popup) getSyncErrorClickCb() *func(gtk.GestureClick, int, float64, float64) {
	return p.syncErrorClickCb.get(func() func(gtk.GestureClick, int, float64, float64) {
		return func(gesture gtk.GestureClick, nPress int, x, y float64) {
			p.mu.RLock()
			hasErrors := len(p.syncErrors) > 0
			p.mu.RUnlock()
			if !hasErrors {
				return
			}
			p.showSyncErrorsView()
		}
	})
}

func (p *Popup) getUnhideRowClickCb() *func(gtk.GestureClick, int, float64, float64) {
	return p.unhideRowClickCb.get(func() func(gtk.GestureClick, int, float64, float64) {
		return func(gesture gtk.GestureClick, nPress int, x, y float64) {
			widget := gesture.GetWidget()
			if widget == nil {
				return
			}
			defer widget.Unref()
			if event, ok := p.widgetEvents[widget.GoPointer()]; ok {
				// Show details view for hidden event
				p.detailsFromHidden = true
				p.showDetails(*event)
			}
		}
	})
}

func (p *Popup) getUnhideBtnClickCb() *func(gtk.Button) {
	return p.unhideBtnClickCb.get(func() func(gtk.Button) {
		return func(btn gtk.Button) {
			if event, ok := p.widgetEvents[btn.GoPointer()]; ok {
				slog.Debug("unhide event from button", "uid", event.UID)
				if p.onUnhide != nil {
					p.onUnhide(event.UID)
				}
			}
		}
	})
}

func (p *Popup) getUnhideClickCb() *func(gtk.Button) {
	return p.unhideClickCb.get(func() func(gtk.Button) {
		return func(btn gtk.Button) {
			if p.detailsEvent != nil && p.onUnhide != nil {
				slog.Debug("unhide event from details", "uid", p.detailsEvent.UID)
				p.onUnhide(p.detailsEvent.UID)
				p.hideDetails()
			}
		}
	})
}

func (p *Popup) getSyncClickCb() *func(gtk.Button) {
	return p.syncClickCb.get(func() func(gtk.Button) {
		return func(btn gtk.Button) {
			if p.onSync != nil {
				slog.Debug("manual sync requested")
				p.onSync()
			}
		}
	})
}

func (p *Popup) getSearchClickCb() *func(gtk.Button) {
	return p.searchClickCb.get(func() func(gtk.Button) {
		return func(btn gtk.Button) {
			p.showSearch()
		}
	})
}

func (p *Popup) getSearchCloseClickCb() *func(gtk.Button) {
	return p.searchCloseClickCb.get(func() func(gtk.Button) {
		return func(btn gtk.Button) {
			p.hideSearch()
		}
	})
}

func (p *Popup) getSearchChangedCb() *func(gtk.SearchEntry) {
	return p.searchChangedCb.get(func() func(gtk.SearchEntry) {
		return func(entry gtk.SearchEntry) {
			query := strings.TrimSpace(entry.GetText())
			p.mu.Lock()
			changed := p.searchQuery != query
			p.searchQuery = query
			p.mu.Unlock()
			if changed {
				p.updateList()
			}
		}
	})
}

func (p *Popup) getSearchStopCb() *func(gtk.SearchEntry) {
	return p.searchStopCb.get(func() func(gtk.SearchEntry) {
		return func(entry gtk.SearchEntry) {
			p.hideSearch()
		}
	})
}

func (p *Popup) getHiddenBackBtnClickCb() *func(gtk.Button) {
	return p.hiddenBackBtnClickCb.get(func() func(gtk.Button) {
		return func(btn gtk.Button) {
			p.hideHiddenView()
		}
	})
}

func (p *Popup) getSyncErrorsBackBtnClickCb() *func(gtk.Button) {
	return p.syncErrorsBackBtnCb.get(func() func(gtk.Button) {
		return func(btn gtk.Button) {
			p.hideSyncErrorsView()
		}
	})
}

func (p *Popup) getBackBtnClickCb() *func(gtk.Button) {
	return p.backBtnClickCb.get(func() func(gtk.Button) {
		return func(btn gtk.Button) {
			p.hideDetails()
		}
	})
}

func (p *Popup) getUpdateListCb() *glib.SourceFunc {
	return p.updateListCb.get(func() glib.SourceFunc {
		return func(data uintptr) bool {
			p.updateList()
			return false
		}
	})
}

func (p *Popup) getUpdateHiddenViewCb() *glib.SourceFunc {
	return p.updateHiddenViewCb.get(func() glib.SourceFunc {
		return func(data uintptr) bool {
			// Only refresh if hidden view is currently visible
			if p.stack != nil && p.stack.GetVisibleChildName() == "hidden" {
				p.showHiddenView()
			}
			return false
		}
	})
}

func (p *Popup) getUpdateStatusCb() *glib.SourceFunc {
	return p.updateStatusCb.get(func() glib.SourceFunc {
		return func(data uintptr) bool {
			p.updateStatusBar()
			return false
		}
	})
}

func (p *Popup) getShowCb() *glib.SourceFunc {
	return p.showCb.get(func() glib.SourceFunc {
		return func(data uintptr) bool {
			// Reset to list view when showing
			if p.stack != nil {
				p.stack.SetVisibleChildName("list")
			}
			p.detailsEvent = nil
			p.detailsFromHidden = false
			p.updateList()
			p.window.SetVisible(true)
			p.window.Present()
			return false
		}
	})
}

func (p *Popup) getSearchShowCb() *glib.SourceFunc {
	return p.searchShowCb.get(func() glib.SourceFunc {
		return func(data uintptr) bool {
			if p.stack != nil {
				p.stack.SetVisibleChildName("list")
			}
			p.detailsEvent = nil
			p.detailsFromHidden = false
			p.updateList()
			p.window.SetVisible(true)
			p.window.Present()
			p.showSearch()
			return false
		}
	})
}

func (p *Popup) getHideCb() *glib.SourceFunc {
	return p.hideCb.get(func() glib.SourceFunc {
		return func(data uintptr) bool {
			p.hideAll()
			return false
		}
	})
}

func (p *Popup) getToggleCb() *glib.SourceFunc {
	return p.toggleCb.get(func() glib.SourceFunc {
		return func(data uintptr) bool {
			if p.window.IsVisible() {
				p.hideAll()
			} else {
				// Reset to list view when showing
				if p.stack != nil {
					p.stack.SetVisibleChildName("list")
				}
				p.detailsEvent = nil
				p.detailsFromHidden = false
				p.updateList()
				p.window.SetVisible(true)
				p.window.Present()
			}
			return false
		}
	})
}

func (p *Popup) getDismissTimerCb() *glib.SourceFunc {
	return p.dismissTimerCb.get(func() glib.SourceFunc {
		return func(data uintptr) bool {
			p.mu.RLock()
			pointerInside := p.pointerInside
			p.mu.RUnlock()
			// Only dismiss if pointer is still outside the content
			if p.window.IsVisible() && !pointerInside {
				p.hideAll()
			}
			p.dismissTimer = 0
			return false
		}
	})
}

func (p *Popup) getClickOutsidePressedCb() *func(gtk.GestureClick, int, float64, float64) {
	return p.clickOutsidePressedCb.get(func() func(gtk.GestureClick, int, float64, float64) {
		return func(gesture gtk.GestureClick, nPress int, x, y float64) {
			// Hit-test: check if the click is inside the content widget
			bounds := graphene.RectAlloc()
			point := graphene.PointAlloc()
			defer bounds.Free()
			defer point.Free()
			point.Init(float32(x), float32(y))

			if p.content.ComputeBounds(&p.window.Widget, bounds) {
				p.clickOutsideContent = !bounds.ContainsPoint(point)
			} else {
				// Can't compute bounds - treat as outside to be safe
				p.clickOutsideContent = true
			}
			slog.Debug("click-outside pressed", "x", x, "y", y, "outside", p.clickOutsideContent)
		}
	})
}

func (p *Popup) getClickOutsideReleasedCb() *func(gtk.GestureClick, int, float64, float64) {
	return p.clickOutsideReleasedCb.get(func() func(gtk.GestureClick, int, float64, float64) {
		return func(gesture gtk.GestureClick, nPress int, x, y float64) {
			if p.clickOutsideContent {
				slog.Debug("click-outside released, dismissing")
				p.clickOutsideContent = false
				p.hideAll()
			}
		}
	})
}

// NewPopup creates a new popup window.
func NewPopup(timeRange, eventEndGrace, hoverDismissDelay time.Duration, notificationBefore []time.Duration, cssFile string) *Popup {
	return &Popup{
		timeRange:          timeRange,
		eventEndGrace:      eventEndGrace,
		loading:            true,
		hoverDismissDelay:  hoverDismissDelay,
		notificationBefore: append([]time.Duration(nil), notificationBefore...),
		cssFile:            cssFile,
	}
}

// Init initializes the GTK widgets. Must be called from GTK main thread.
func (p *Popup) Init() {
	// Initialize widget -> data lookup maps
	p.widgetEvents = make(map[uintptr]*calendar.Event)
	p.widgetLinks = make(map[uintptr]string)

	// Initialize libadwaita for automatic dark/light mode support
	adw.Init()

	p.window = gtk.NewWindow()
	p.window.SetTitle("CalBar")

	// Layer shell setup for Wayland compositors.
	// We make the window fullscreen (anchor all 4 edges, exclusive_zone=0)
	// so it acts as a transparent overlay. The actual popup content is placed
	// in the top-right corner via alignment. Clicks on the transparent area
	// outside the content widget dismiss the popup (swaync-style).
	if gtk4layershell.IsSupported() {
		slog.Debug("layer shell supported")
		winPtr := p.window.GoPointer()
		gtk4layershell.InitForWindow(winPtr)
		gtk4layershell.SetLayer(winPtr, gtk4layershell.LayerTop)
		gtk4layershell.SetAnchor(winPtr, gtk4layershell.EdgeTop, true)
		gtk4layershell.SetAnchor(winPtr, gtk4layershell.EdgeBottom, true)
		gtk4layershell.SetAnchor(winPtr, gtk4layershell.EdgeLeft, true)
		gtk4layershell.SetAnchor(winPtr, gtk4layershell.EdgeRight, true)
		gtk4layershell.SetExclusiveZone(winPtr, 0)
		gtk4layershell.SetKeyboardMode(winPtr, gtk4layershell.KeyboardModeOnDemand)
		gtk4layershell.SetNamespace(winPtr, "calbar-popup")
		p.window.SetDecorated(false)
	}

	// Hide on close request
	closeRequestCb := func(w gtk.Window) bool {
		p.window.SetVisible(false)
		return true
	}
	p.window.ConnectCloseRequest(&closeRequestCb)

	// Escape to close (or go back from details)
	keyController := gtk.NewEventControllerKey()
	keyPressedCb := func(ctrl gtk.EventControllerKey, keyval, keycode uint, state gdk.ModifierType) bool {
		if keyval == uint(gdk.KEY_f) || keyval == uint(gdk.KEY_F) {
			if state&gdk.ControlMaskValue != 0 || state&gdk.MetaMaskValue != 0 || state&gdk.SuperMaskValue != 0 {
				if p.stack != nil && p.stack.GetVisibleChildName() != "list" {
					p.stack.SetVisibleChildName("list")
				}
				p.showSearch()
				return true
			}
		}
		if keyval == uint(gdk.KEY_Escape) {
			if p.stack != nil && p.stack.GetVisibleChildName() == "list" && p.searchBox != nil && p.searchBox.GetVisible() {
				p.hideSearch()
				return true
			}
			// If showing details, go back to list
			if p.stack != nil && p.stack.GetVisibleChildName() == "details" {
				p.hideDetails()
				return true
			}
			if p.stack != nil && p.stack.GetVisibleChildName() == "hidden" {
				p.hideHiddenView()
				return true
			}
			if p.stack != nil && p.stack.GetVisibleChildName() == "sync-errors" {
				p.hideSyncErrorsView()
				return true
			}
			p.hideAll()
			return true
		}
		return false
	}
	keyController.ConnectKeyPressed(&keyPressedCb)
	p.window.AddController(&keyController.EventController)

	// Build UI
	p.buildUI()
	p.applyCSS()
	p.updateList()
}

// buildUI constructs the widget hierarchy.
// The window is fullscreen (transparent overlay). The actual popup content
// is placed in the top-right corner via an alignment wrapper.
func (p *Popup) buildUI() {
	// Alignment wrapper: pushes content to top-right corner of the fullscreen surface
	wrapper := gtk.NewBox(gtk.OrientationVerticalValue, 0)
	wrapper.AddCssClass("popup-overlay")
	wrapper.SetHalign(gtk.AlignEndValue)
	wrapper.SetValign(gtk.AlignStartValue)
	// Margins from the screen edge
	wrapper.SetMarginTop(8)
	wrapper.SetMarginEnd(8)
	p.window.SetChild(&wrapper.Widget)

	// Main container (the visible popup)
	p.content = gtk.NewBox(gtk.OrientationVerticalValue, 0)
	p.content.AddCssClass("popup-container")
	p.content.SetSizeRequest(380, 580)
	wrapper.Append(&p.content.Widget)

	// Click-outside-to-dismiss: a gesture on the window detects clicks
	// outside the content area using hit-testing with ComputeBounds.
	clickOutside := gtk.NewGestureClick()
	clickOutside.ConnectPressed(p.getClickOutsidePressedCb())
	clickOutside.ConnectReleased(p.getClickOutsideReleasedCb())
	p.window.AddController(&clickOutside.EventController)

	// Hover dismiss: track pointer enter/leave on the content widget.
	// When the pointer leaves the content, start the dismiss timer.
	if p.hoverDismissDelay != 0 {
		motionController := gtk.NewEventControllerMotion()
		enterCb := func(ctrl gtk.EventControllerMotion, x, y float64) {
			slog.Debug("pointer entered popup content", "x", x, "y", y)
			p.mu.Lock()
			p.pointerInside = true
			p.mu.Unlock()
			// Cancel any pending dismiss
			if p.dismissTimer != 0 {
				glib.SourceRemove(p.dismissTimer)
				p.dismissTimer = 0
			}
		}
		leaveCb := func(ctrl gtk.EventControllerMotion) {
			slog.Debug("pointer left popup content")
			p.mu.Lock()
			p.pointerInside = false
			p.mu.Unlock()
			if p.window.IsVisible() {
				p.startDismissTimer()
			}
		}
		motionController.ConnectEnter(&enterCb)
		motionController.ConnectLeave(&leaveCb)
		p.content.AddController(&motionController.EventController)
	}

	// Stack for switching between list and details views
	p.stack = gtk.NewStack()
	p.stack.SetTransitionType(gtk.StackTransitionTypeSlideLeftRightValue)
	p.stack.SetTransitionDuration(200)
	p.stack.SetVexpand(true)
	p.content.Append(&p.stack.Widget)

	// List view (contains header, scroll, and all-day section)
	p.listView = gtk.NewBox(gtk.OrientationVerticalValue, 0)
	p.stack.AddNamed(&p.listView.Widget, "list")

	// Header
	header := p.buildHeader()
	p.listView.Append(&header.Widget)

	// Search row
	searchBox := p.buildSearchBox()
	p.listView.Append(&searchBox.Widget)

	// Scrolled event list
	scrolled := gtk.NewScrolledWindow()
	scrolled.SetVexpand(true)
	scrolled.SetPolicy(gtk.PolicyNeverValue, gtk.PolicyAutomaticValue)
	scrolled.AddCssClass("event-scroll")
	p.listView.Append(&scrolled.Widget)

	p.listBox = gtk.NewListBox()
	p.listBox.SetSelectionMode(gtk.SelectionNoneValue)
	p.listBox.AddCssClass("event-list")
	scrolled.SetChild(&p.listBox.Widget)

	// All-day section (fixed at bottom, outside scroll)
	p.allDaySection = gtk.NewBox(gtk.OrientationVerticalValue, 0)
	p.allDaySection.AddCssClass("all-day-section")
	p.allDaySection.SetVisible(false) // Hidden until populated
	p.listView.Append(&p.allDaySection.Widget)

	// Details view
	p.detailsView = gtk.NewBox(gtk.OrientationVerticalValue, 0)
	p.stack.AddNamed(&p.detailsView.Widget, "details")

	// Hidden events view
	p.hiddenView = gtk.NewBox(gtk.OrientationVerticalValue, 0)
	p.stack.AddNamed(&p.hiddenView.Widget, "hidden")

	// Sync errors view
	p.syncErrorsView = gtk.NewBox(gtk.OrientationVerticalValue, 0)
	p.stack.AddNamed(&p.syncErrorsView.Widget, "sync-errors")

	// Status bar (always visible at bottom, outside stack)
	p.statusBar = gtk.NewBox(gtk.OrientationHorizontalValue, 8)
	p.statusBar.AddCssClass("status-bar")

	// Left side: status text
	p.statusText = gtk.NewLabel("")
	p.statusText.SetXalign(0)
	p.statusText.SetHexpand(true)
	p.statusText.SetEllipsize(pango.EllipsizeEndValue)
	p.statusBar.Append(&p.statusText.Widget)

	p.syncErrorIcon = gtk.NewLabel("⚠")
	p.syncErrorIcon.AddCssClass("sync-error-indicator")
	p.syncErrorIcon.SetCursorFromName("pointer")
	p.syncErrorIcon.SetVisible(false)
	syncErrorClick := gtk.NewGestureClick()
	syncErrorClick.ConnectReleased(p.getSyncErrorClickCb())
	p.syncErrorIcon.AddController(&syncErrorClick.EventController)
	p.statusBar.Append(&p.syncErrorIcon.Widget)

	// Right side: hidden count (clickable)
	p.hiddenCount = gtk.NewLabel("")
	p.hiddenCount.AddCssClass("hidden-count")
	p.hiddenCount.SetCursorFromName("pointer")
	p.hiddenCount.SetVisible(false)
	hiddenClick := gtk.NewGestureClick()
	hiddenClick.ConnectReleased(p.getHiddenIndicatorClickCb())
	p.hiddenCount.AddController(&hiddenClick.EventController)
	p.statusBar.Append(&p.hiddenCount.Widget)

	p.content.Append(&p.statusBar.Widget)
}

// buildHeader creates the header section.
func (p *Popup) buildHeader() *gtk.Box {
	header := gtk.NewBox(gtk.OrientationHorizontalValue, 0)
	header.AddCssClass("popup-header")

	// Calendar icon
	icon := gtk.NewImageFromIconName("x-office-calendar-symbolic")
	icon.AddCssClass("header-icon")
	icon.SetPixelSize(20)
	header.Append(&icon.Widget)

	// Title
	title := gtk.NewLabel("Upcoming Events")
	title.AddCssClass("header-title")
	title.SetXalign(0)
	header.Append(&title.Widget)

	p.searchButton = gtk.NewButton()
	p.searchButton.AddCssClass("search-button")
	p.searchButton.SetTooltipText("Search events")
	searchIcon := gtk.NewImageFromIconName("edit-find-symbolic")
	searchIcon.SetPixelSize(16)
	setOwnedChild(p.searchButton, &searchIcon.Widget, searchIcon)
	p.searchButton.ConnectClicked(p.getSearchClickCb())
	header.Append(&p.searchButton.Widget)

	spacer := gtk.NewBox(gtk.OrientationHorizontalValue, 0)
	spacer.SetHexpand(true)
	header.Append(&spacer.Widget)

	// Manual sync button
	p.syncIndicator = gtk.NewBox(gtk.OrientationHorizontalValue, 0)
	p.syncIndicator.AddCssClass("sync-indicator")
	p.syncIndicator.SetVisible(false)
	header.Append(&p.syncIndicator.Widget)

	p.syncButton = gtk.NewButton()
	p.syncButton.AddCssClass("sync-button")
	p.syncButton.SetTooltipText("Sync now")
	refreshIcon := gtk.NewImageFromIconName("view-refresh-symbolic")
	refreshIcon.SetPixelSize(16)
	setOwnedChild(p.syncButton, &refreshIcon.Widget, refreshIcon)
	p.syncButton.ConnectClicked(p.getSyncClickCb())
	header.Append(&p.syncButton.Widget)

	return header
}

// buildSearchBox creates the expandable search row below the header.
func (p *Popup) buildSearchBox() *gtk.Box {
	p.searchBox = gtk.NewBox(gtk.OrientationHorizontalValue, 8)
	p.searchBox.AddCssClass("search-box")
	p.searchBox.SetVisible(false)

	p.searchEntry = gtk.NewSearchEntry()
	p.searchEntry.SetPlaceholderText("Search events...")
	p.searchEntry.SetSearchDelay(120)
	p.searchEntry.SetHexpand(true)
	p.searchEntry.SetValign(gtk.AlignCenterValue)
	p.searchEntry.ConnectSearchChanged(p.getSearchChangedCb())
	p.searchEntry.ConnectStopSearch(p.getSearchStopCb())
	p.searchBox.Append(&p.searchEntry.Widget)

	closeButton := gtk.NewButton()
	closeButton.AddCssClass("search-close-button")
	closeButton.SetTooltipText("Close search")
	closeButton.SetValign(gtk.AlignCenterValue)
	closeIcon := gtk.NewImageFromIconName("window-close-symbolic")
	closeIcon.SetPixelSize(16)
	setOwnedChild(closeButton, &closeIcon.Widget, closeIcon)
	closeButton.ConnectClicked(p.getSearchCloseClickCb())
	p.searchBox.Append(&closeButton.Widget)

	return p.searchBox
}

func (p *Popup) showSearch() {
	if p.searchBox == nil {
		return
	}
	p.searchBox.SetVisible(true)
	if p.searchEntry != nil {
		p.searchEntry.GrabFocus()
	}
	if p.searchButton != nil {
		p.searchButton.SetSensitive(false)
	}
}

func (p *Popup) hideSearch() {
	if p.searchBox == nil {
		return
	}
	p.searchBox.SetVisible(false)
	if p.searchEntry != nil {
		p.searchEntry.SetText("")
	}
	p.mu.Lock()
	changed := p.searchQuery != ""
	p.searchQuery = ""
	p.mu.Unlock()
	if p.searchButton != nil {
		p.searchButton.SetSensitive(true)
	}
	if changed {
		p.updateList()
	}
}

// applyCSS applies custom styling with libadwaita color variables.
func (p *Popup) applyCSS() {
	css := `
		/* Fullscreen overlay: transparent background, no decoration */
		window {
			background: transparent;
		}

		.popup-overlay {
			background: transparent;
		}

		/* Main container (the visible popup in the top-right corner) */
		.popup-container {
			background: @window_bg_color;
			border-radius: 12px;
			border: 1px solid alpha(@borders, 0.5);
		}

		/* Header */
		.popup-header {
			padding: 16px 16px 12px 16px;
			border-bottom: 1px solid alpha(@borders, 0.3);
		}

		.header-icon {
			margin-right: 10px;
			color: @accent_color;
		}

		.header-title {
			font-size: 15px;
			font-weight: 600;
			letter-spacing: 0.3px;
		}

		.sync-button {
			min-width: 32px;
			min-height: 32px;
			padding: 0;
		}

		.search-button {
			min-width: 32px;
			min-height: 32px;
			padding: 0;
			margin-left: 8px;
		}

		.search-box {
			padding: 6px 16px 8px 16px;
			border-bottom: 1px solid alpha(@borders, 0.3);
		}

		.search-box entry {
			min-height: 28px;
		}

		.search-close-button {
			min-width: 28px;
			min-height: 28px;
			padding: 0;
		}

		.sync-indicator {
			min-width: 8px;
			min-height: 8px;
			margin-right: 6px;
			margin-top: 12px;
			margin-bottom: 12px;
			border-radius: 10px;
			background: @accent_color;
		}

		/* Event list */
		.event-scroll {
			background: transparent;
		}

		.event-list {
			background: transparent;
		}

		.event-list > row {
			padding: 0;
			background: transparent;
			border: none;
		}

		.event-list > row:hover {
			background: alpha(@accent_color, 0.08);
		}

		/* Event card */
		.event-card {
			padding: 12px 16px;
			border-bottom: 1px solid alpha(@borders, 0.2);
		}

		/* Time indicator on the left */
		.time-indicator {
			min-width: 52px;
			margin-right: 12px;
		}

		.time-primary {
			font-size: 14px;
			font-weight: 600;
			color: @view_fg_color;
		}

		.time-secondary {
			font-size: 11px;
			color: alpha(@view_fg_color, 0.6);
		}

		.time-indicator.imminent .time-primary {
			color: @warning_color;
		}

		.time-indicator.now .time-primary {
			color: @accent_color;
		}

		/* Event details */
		.event-details {
			min-width: 0;
		}

		.event-title {
			font-size: 14px;
			font-weight: 500;
			color: @view_fg_color;
		}

		.event-title.ongoing {
			color: @accent_color;
		}

		.event-meta {
			font-size: 12px;
			color: alpha(@view_fg_color, 0.6);
			margin-top: 2px;
		}

		.event-source {
			font-size: 11px;
			color: alpha(@view_fg_color, 0.5);
			margin-top: 4px;
		}

		/* Join button */
		button.join-btn {
			min-height: 24px;
			min-width: 0;
			padding: 0 8px;
			border-radius: 10px;
			font-size: 11px;
			font-weight: 500;
			margin-left: 8px;
			background: @accent_bg_color;
			background-color: @accent_bg_color;
			background-image: none;
			color: @accent_fg_color;
			border: none;
			box-shadow: none;
			outline: none;
		}

		button.join-btn:hover {
			background: shade(@accent_bg_color, 1.08);
			background-color: shade(@accent_bg_color, 1.08);
			background-image: none;
			box-shadow: none;
		}

		button.join-btn image,
		button.join-btn label {
			background: transparent;
			background-color: transparent;
			background-image: none;
			color: inherit;
		}

		/* Status bar */
		.status-bar {
			padding: 8px 16px;
			font-size: 11px;
			color: alpha(@view_fg_color, 0.5);
			border-top: 1px solid alpha(@borders, 0.2);
			background: alpha(@view_bg_color, 0.5);
			border-radius: 0 0 12px 12px;
		}

		.status-bar.stale {
			color: @warning_color;
		}

		/* Empty state */
		.empty-state {
			padding: 48px 24px;
		}

		.empty-icon {
			opacity: 0.3;
			margin-bottom: 16px;
		}

		.empty-title {
			font-size: 16px;
			font-weight: 600;
			color: alpha(@view_fg_color, 0.6);
			margin-bottom: 4px;
		}

		.empty-subtitle {
			font-size: 13px;
			color: alpha(@view_fg_color, 0.4);
		}

		/* Loading state */
		.loading-state {
			padding: 48px 24px;
		}

		.loading-text {
			font-size: 13px;
			color: alpha(@view_fg_color, 0.6);
			margin-top: 12px;
		}

		/* Day separator */
		.day-separator {
			padding: 8px 16px 6px 16px;
			font-size: 11px;
			font-weight: 600;
			color: alpha(@view_fg_color, 0.5);
			text-transform: uppercase;
			letter-spacing: 0.5px;
			background: alpha(@view_bg_color, 0.3);
			border-bottom: 1px solid alpha(@borders, 0.2);
		}

		/* No events indicator for empty days */
		.no-events-row {
			padding: 12px 16px;
			font-size: 13px;
			font-style: italic;
			color: alpha(@view_fg_color, 0.4);
			border-bottom: 1px solid alpha(@borders, 0.2);
		}

		/* All-day section */
		.all-day-section {
			background: alpha(@view_bg_color, 0.3);
			border-top: 1px solid alpha(@borders, 0.3);
		}

		.all-day-toggle {
			padding: 6px 14px;
		}

		.all-day-toggle:hover {
			background: alpha(@accent_color, 0.06);
		}

		.all-day-header {
			font-size: 11px;
			font-weight: 600;
			color: alpha(@view_fg_color, 0.5);
			text-transform: uppercase;
			letter-spacing: 0.5px;
		}

		.all-day-preview {
			font-size: 12px;
			color: alpha(@view_fg_color, 0.55);
		}

		.all-day-chevron {
			font-size: 11px;
			color: alpha(@view_fg_color, 0.45);
		}

		.all-day-scroll {
			background: transparent;
		}

		.all-day-row {
			padding: 5px 14px;
			border-top: 1px solid alpha(@borders, 0.12);
		}

		.all-day-title {
			font-size: 12px;
			font-weight: 500;
			color: alpha(@view_fg_color, 0.78);
		}

		.all-day-meta {
			font-size: 11px;
			color: alpha(@view_fg_color, 0.45);
		}

		/* Details panel */
		.details-header {
			padding: 12px 16px;
			border-bottom: 1px solid alpha(@borders, 0.3);
		}

		.details-back-btn {
			min-width: 32px;
			min-height: 32px;
			padding: 0;
			border-radius: 8px;
			background: transparent;
		}

		.details-back-btn:hover {
			background: alpha(@view_fg_color, 0.1);
		}

		.details-content {
			padding: 16px;
		}

		.details-title {
			font-size: 18px;
			font-weight: 600;
			color: @view_fg_color;
			margin-bottom: 16px;
		}

		.details-row {
			margin-bottom: 8px;
		}

		.details-icon {
			min-width: 24px;
			font-size: 14px;
		}

		.details-text {
			font-size: 14px;
			color: @view_fg_color;
		}

		.details-description-section {
			margin-top: 16px;
			padding-top: 16px;
			border-top: 1px solid alpha(@borders, 0.2);
		}

		.details-section-label {
			font-size: 12px;
			font-weight: 600;
			color: alpha(@view_fg_color, 0.5);
			text-transform: uppercase;
			letter-spacing: 0.5px;
			margin-bottom: 8px;
		}

		.details-description {
			font-size: 13px;
			color: alpha(@view_fg_color, 0.8);
			line-height: 1.5;
		}

		.details-join-box {
			margin-top: 24px;
			padding-top: 16px;
			border-top: 1px solid alpha(@borders, 0.2);
		}

		.details-join-btn {
			min-width: 120px;
			min-height: 32px;
			padding: 0 16px;
			font-size: 12px;
		}

		/* Hide/Unhide button */
		.details-action-box {
			margin-top: 16px;
			padding-top: 16px;
			border-top: 1px solid alpha(@borders, 0.2);
		}

		.hide-btn {
			min-height: 28px;
			min-width: 80px;
			padding: 0 12px;
			border-radius: 8px;
			font-size: 12px;
			font-weight: 500;
			background: alpha(@error_color, 0.1);
			color: @error_color;
		}

		.hide-btn:hover {
			background: alpha(@error_color, 0.2);
		}

		button.unhide-btn {
			min-height: 28px;
			min-width: 80px;
			padding: 0 12px;
			border-radius: 8px;
			font-size: 12px;
			font-weight: 500;
			background: alpha(@success_color, 0.1);
			color: @success_color;
		}

		button.unhide-btn:hover {
			background: alpha(@success_color, 0.2);
		}

		.all-day-row:hover {
			background: alpha(@accent_color, 0.08);
		}

		/* Hidden count in status bar */
		.hidden-count {
			color: alpha(@view_fg_color, 0.6);
			padding: 2px 6px;
			border-radius: 4px;
		}

		.hidden-count:hover {
			background: alpha(@view_fg_color, 0.1);
			color: @view_fg_color;
		}

		.sync-error-indicator {
			color: @warning_color;
			font-weight: 700;
			padding: 2px 6px;
			border-radius: 4px;
		}

		.sync-error-indicator:hover {
			background: alpha(@warning_color, 0.15);
			color: @warning_color;
		}

		.sync-errors-list {
			background: transparent;
		}

		.sync-errors-instruction {
			padding: 10px 16px;
			font-size: 12px;
			color: alpha(@view_fg_color, 0.6);
			border-bottom: 1px solid alpha(@borders, 0.2);
		}

		.sync-error-row {
			padding: 12px 16px;
			border-bottom: 1px solid alpha(@borders, 0.2);
		}

		.sync-error-row-icon {
			min-width: 20px;
			color: @warning_color;
		}

		.sync-error-row-text {
			font-size: 13px;
			color: @view_fg_color;
		}

		/* Hidden events view */
		.hidden-events-list {
			background: transparent;
		}

		.hidden-instruction {
			padding: 8px 16px;
			font-size: 11px;
			color: alpha(@view_fg_color, 0.5);
			font-style: italic;
		}

		.hidden-event-row {
			padding: 12px 16px;
			border-bottom: 1px solid alpha(@borders, 0.2);
		}

		.hidden-event-row:hover {
			background: alpha(@accent_color, 0.08);
		}

		.hidden-event-title {
			font-size: 14px;
			font-weight: 500;
			color: @view_fg_color;
		}

		.hidden-event-meta {
			font-size: 12px;
			color: alpha(@view_fg_color, 0.6);
		}

		/* Unhide icon button in hidden events list */
		.unhide-icon-btn {
			min-width: 32px;
			min-height: 32px;
			padding: 4px;
			border-radius: 4px;
			background: transparent;
			color: alpha(@view_fg_color, 0.5);
		}

		.unhide-icon-btn:hover {
			background: alpha(@success_color, 0.15);
			color: @success_color;
		}
	`

	provider := gtk.NewCssProvider()
	provider.LoadFromString(css)

	if display := gdk.DisplayGetDefault(); display != nil {
		gtk.StyleContextAddProviderForDisplay(display, provider, uint(gtk.STYLE_PROVIDER_PRIORITY_APPLICATION))
		if path, ok := p.userCSSPath(); ok {
			userProvider := gtk.NewCssProvider()
			userProvider.LoadFromPath(path)
			gtk.StyleContextAddProviderForDisplay(display, userProvider, uint(gtk.STYLE_PROVIDER_PRIORITY_USER))
			slog.Info("loaded custom GTK CSS", "path", path)
		}
	}
}

func (p *Popup) userCSSPath() (string, bool) {
	path := p.cssFile
	if path == "" {
		configDir, err := os.UserConfigDir()
		if err != nil {
			slog.Debug("unable to determine user config dir for CSS", "error", err)
			return "", false
		}
		path = filepath.Join(configDir, "calbar", "style.css")
	}

	if _, err := os.Stat(path); err != nil {
		if !os.IsNotExist(err) {
			slog.Warn("unable to stat custom GTK CSS", "path", path, "error", err)
		}
		return "", false
	}
	return path, true
}

// Show shows the popup window.
func (p *Popup) Show() {
	if p.window == nil {
		return
	}
	glib.IdleAdd(p.getShowCb(), 0)
}

// Search shows the popup window and focuses the search field.
func (p *Popup) Search() {
	if p.window == nil {
		return
	}
	glib.IdleAdd(p.getSearchShowCb(), 0)
}

// Hide hides the popup window.
func (p *Popup) Hide() {
	if p.window == nil {
		return
	}
	glib.IdleAdd(p.getHideCb(), 0)
}

func (p *Popup) hideAll() {
	p.window.SetVisible(false)
	p.allDayExpanded = false
	if p.stack != nil {
		p.stack.SetVisibleChildName("list")
	}
	if p.dismissTimer != 0 {
		glib.SourceRemove(p.dismissTimer)
		p.dismissTimer = 0
	}
}

// startDismissTimer starts a timer to dismiss the popup after a configurable delay.
// If hoverDismissDelay is 0, auto-dismiss is disabled and no timer is started.
func (p *Popup) startDismissTimer() {
	if p.hoverDismissDelay == 0 || p.dismissTimer != 0 {
		return
	}
	p.dismissTimer = glib.TimeoutAdd(uint(p.hoverDismissDelay.Milliseconds()), p.getDismissTimerCb(), 0)
}

// Toggle shows or hides the popup.
func (p *Popup) Toggle() {
	if p.window == nil {
		return
	}
	glib.IdleAdd(p.getToggleCb(), 0)
}

// SetEvents updates the event list.
func (p *Popup) SetEvents(events []calendar.Event) {
	p.mu.Lock()
	p.events = events
	p.lastSync = time.Now()
	p.stale = false
	p.loading = false
	p.mu.Unlock()

	glib.IdleAdd(p.getUpdateListCb(), 0)
}

// SetStale marks the data as potentially stale.
func (p *Popup) SetStale(stale bool) {
	p.mu.Lock()
	p.stale = stale
	p.mu.Unlock()

	glib.IdleAdd(p.getUpdateStatusCb(), 0)
}

// SetLoading marks the popup as actively syncing.
func (p *Popup) SetLoading(loading bool) {
	p.mu.Lock()
	p.loading = loading
	p.mu.Unlock()

	glib.IdleAdd(p.getUpdateListCb(), 0)
	glib.IdleAdd(p.getUpdateStatusCb(), 0)
}

// SetSyncErrors updates the visible sync failure messages.
func (p *Popup) SetSyncErrors(messages []string) {
	p.mu.Lock()
	p.syncErrors = slices.Clone(messages)
	p.mu.Unlock()

	glib.IdleAdd(p.getUpdateStatusCb(), 0)
}

// OnJoin sets the callback for when a join button is clicked.
func (p *Popup) OnJoin(fn func(url string)) {
	p.onJoin = fn
}

// OnSync sets the callback for when the user requests a manual sync.
func (p *Popup) OnSync(fn func()) {
	p.onSync = fn
}

// OnHide sets the callback for when the user hides an event.
func (p *Popup) OnHide(fn func(uid string)) {
	p.onHide = fn
}

// OnUnhide sets the callback for when the user unhides an event.
func (p *Popup) OnUnhide(fn func(uid string)) {
	p.onUnhide = fn
}

// SetHiddenEvents updates the list of hidden events.
func (p *Popup) SetHiddenEvents(events []calendar.Event) {
	p.mu.Lock()
	p.hiddenEvents = events
	p.mu.Unlock()

	glib.IdleAdd(p.getUpdateListCb(), 0)
	glib.IdleAdd(p.getUpdateHiddenViewCb(), 0)
}

// updateList refreshes the event list UI.
func (p *Popup) updateList() {
	if p.listBox == nil {
		return
	}

	// Clear widget -> data lookup maps before rebuilding
	p.widgetEvents = make(map[uintptr]*calendar.Event)
	p.widgetLinks = make(map[uintptr]string)
	p.detailsLookupPtrs = nil
	p.hiddenLookupPtrs = nil

	// Clear existing timed events
	clearChildren(p.listBox)

	// Clear existing all-day events
	clearChildren(p.allDaySection)
	p.allDaySection.SetVisible(false)

	p.mu.RLock()
	events := p.events
	hiddenCount := len(p.hiddenEvents)
	timeRange := p.timeRange
	eventEndGrace := p.eventEndGrace
	loading := p.loading
	searchQuery := strings.ToLower(strings.TrimSpace(p.searchQuery))
	p.mu.RUnlock()

	if loading && len(events) == 0 {
		p.showLoadingState()
		p.updateStatusBar()
		return
	}

	now := time.Now()
	cutoff := now.Add(timeRange)
	// Get today in local time for all-day event filtering
	localNow := now.Local()
	today := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, time.Local)

	// Separate timed events and all-day events
	var timedEvents []calendar.Event
	var allDayEvents []calendar.Event

	for _, e := range events {
		if searchQuery != "" && !eventMatchesSearch(e, searchQuery) {
			continue
		}

		// Keep events visible for a grace period after they end
		if e.End.Add(eventEndGrace).Before(now) {
			continue
		}
		if e.Start.After(cutoff) {
			continue
		}

		if e.AllDay || e.Duration() >= 24*time.Hour {
			// Only include all-day events that span today (compare in local time)
			localStart := e.Start.Local()
			localEnd := e.End.Local()
			eventStart := time.Date(localStart.Year(), localStart.Month(), localStart.Day(), 0, 0, 0, 0, time.Local)
			eventEnd := time.Date(localEnd.Year(), localEnd.Month(), localEnd.Day(), 0, 0, 0, 0, time.Local)
			if localEnd.Hour() != 0 || localEnd.Minute() != 0 || localEnd.Second() != 0 {
				// End time is not midnight, so it extends into the next day
				eventEnd = eventEnd.Add(24 * time.Hour)
			}
			if !today.Before(eventStart) && today.Before(eventEnd) {
				allDayEvents = append(allDayEvents, e)
			}
		} else {
			timedEvents = append(timedEvents, e)
		}
	}

	// Sort timed events by start time
	sort.Slice(timedEvents, func(i, j int) bool {
		return timedEvents[i].Start.Before(timedEvents[j].Start)
	})

	// Sort all-day events alphabetically
	sort.Slice(allDayEvents, func(i, j int) bool {
		return allDayEvents[i].Summary < allDayEvents[j].Summary
	})

	if len(timedEvents) == 0 && len(allDayEvents) == 0 {
		if searchQuery != "" {
			p.showNoSearchResultsState()
		} else {
			p.showEmptyState()
		}
	} else {
		if len(timedEvents) > 0 {
			p.populateTimedEvents(timedEvents, now)
		} else {
			// Show minimal empty state for timed events when only all-day exist
			p.showNoTimedEventsState()
		}
		if len(allDayEvents) > 0 {
			autoExpand := searchQuery != "" || len(timedEvents) == 0
			p.populateAllDayEvents(allDayEvents, now, autoExpand)
		}
	}

	// Update hidden indicator
	p.updateHiddenIndicator(hiddenCount)

	p.updateStatusBar()
}

// showLoadingState displays the loading indicator.
func (p *Popup) showLoadingState() {
	box := gtk.NewBox(gtk.OrientationVerticalValue, 0)
	box.AddCssClass("loading-state")
	box.SetHalign(gtk.AlignCenterValue)
	box.SetValign(gtk.AlignCenterValue)
	box.SetVexpand(true)

	spinner := gtk.NewSpinner()
	spinner.SetSizeRequest(32, 32)
	spinner.Start()
	appendOwned(box, &spinner.Widget, spinner)

	label := gtk.NewLabel("Loading calendars...")
	label.AddCssClass("loading-text")
	appendOwned(box, &label.Widget, label)

	appendOwned(p.listBox, &box.Widget, box)
}

// showEmptyState displays the empty state.
func (p *Popup) showEmptyState() {
	box := gtk.NewBox(gtk.OrientationVerticalValue, 0)
	box.AddCssClass("empty-state")
	box.SetHalign(gtk.AlignCenterValue)
	box.SetValign(gtk.AlignCenterValue)
	box.SetVexpand(true)

	icon := gtk.NewImageFromIconName("weather-clear-symbolic")
	icon.AddCssClass("empty-icon")
	icon.SetPixelSize(48)
	appendOwned(box, &icon.Widget, icon)

	title := gtk.NewLabel("All Clear")
	title.AddCssClass("empty-title")
	appendOwned(box, &title.Widget, title)

	subtitle := gtk.NewLabel("No upcoming events")
	subtitle.AddCssClass("empty-subtitle")
	appendOwned(box, &subtitle.Widget, subtitle)

	appendOwned(p.listBox, &box.Widget, box)
}

// showNoSearchResultsState displays the empty state for an active search.
func (p *Popup) showNoSearchResultsState() {
	box := gtk.NewBox(gtk.OrientationVerticalValue, 0)
	box.AddCssClass("empty-state")
	box.SetHalign(gtk.AlignCenterValue)
	box.SetValign(gtk.AlignCenterValue)
	box.SetVexpand(true)

	icon := gtk.NewImageFromIconName("edit-find-symbolic")
	icon.AddCssClass("empty-icon")
	icon.SetPixelSize(48)
	appendOwned(box, &icon.Widget, icon)

	title := gtk.NewLabel("No Matching Events")
	title.AddCssClass("empty-title")
	appendOwned(box, &title.Widget, title)

	subtitle := gtk.NewLabel("Try a different search")
	subtitle.AddCssClass("empty-subtitle")
	appendOwned(box, &subtitle.Widget, subtitle)

	appendOwned(p.listBox, &box.Widget, box)
}

// showNoTimedEventsState displays a minimal state when only all-day events exist.
func (p *Popup) showNoTimedEventsState() {
	box := gtk.NewBox(gtk.OrientationVerticalValue, 0)
	box.AddCssClass("empty-state")
	box.SetHalign(gtk.AlignCenterValue)
	box.SetValign(gtk.AlignCenterValue)
	box.SetVexpand(true)

	icon := gtk.NewImageFromIconName("weather-clear-symbolic")
	icon.AddCssClass("empty-icon")
	icon.SetPixelSize(32)
	appendOwned(box, &icon.Widget, icon)

	subtitle := gtk.NewLabel("No timed events today")
	subtitle.AddCssClass("empty-subtitle")
	appendOwned(box, &subtitle.Widget, subtitle)

	appendOwned(p.listBox, &box.Widget, box)
}

func eventMatchesSearch(event calendar.Event, query string) bool {
	if query == "" {
		return true
	}

	fields := [...]string{
		event.Summary,
		event.Description,
		event.Location,
		event.Organizer,
		event.Source,
		event.URL,
	}
	for _, field := range fields {
		if strings.Contains(strings.ToLower(field), query) {
			return true
		}
	}

	return false
}

// populateTimedEvents adds timed event rows grouped by day.
func (p *Popup) populateTimedEvents(events []calendar.Event, now time.Time) {
	// Build a set of days that have events
	daysWithEvents := make(map[string]bool)
	for _, event := range events {
		day := p.getDayLabel(event.Start, now)
		daysWithEvents[day] = true
	}

	// Always show "Today" first, even if no events
	if !daysWithEvents["Today"] && len(events) > 0 {
		p.addDaySeparator("Today")
		p.addNoEventsRow("No more events today")
	}

	var lastDay string
	for _, event := range events {
		// Day separator
		day := p.getDayLabel(event.Start, now)
		if day != lastDay {
			p.addDaySeparator(day)
			lastDay = day
		}

		row := p.createTimedEventRow(event, now)
		appendOwned(p.listBox, &row.Widget, row)
	}
}

// addDaySeparator adds a day separator label.
func (p *Popup) addDaySeparator(day string) {
	sep := gtk.NewLabel(day)
	sep.AddCssClass("day-separator")
	sep.SetXalign(0)
	appendOwned(p.listBox, &sep.Widget, sep)
}

// addNoEventsRow adds a subtle "no events" indicator row.
func (p *Popup) addNoEventsRow(text string) {
	label := gtk.NewLabel(text)
	label.AddCssClass("no-events-row")
	label.SetXalign(0)
	appendOwned(p.listBox, &label.Widget, label)
}

// populateAllDayEvents adds the collapsible all-day bar and optional compact rows
// to the fixed bottom section.
func (p *Popup) populateAllDayEvents(events []calendar.Event, now time.Time, autoExpand bool) {
	expanded := p.allDayExpanded || autoExpand

	// Clickable toggle bar
	toggleBar := gtk.NewBox(gtk.OrientationHorizontalValue, 8)
	toggleBar.AddCssClass("all-day-toggle")
	toggleBar.SetCursorFromName("pointer")
	toggleClick := gtk.NewGestureClick()
	toggleClick.SetButton(1)
	toggleClick.ConnectReleased(p.getAllDayToggleClickCb())
	toggleBar.AddController(&toggleClick.EventController)

	header := gtk.NewLabel(fmt.Sprintf("All Day (%d)", len(events)))
	header.AddCssClass("all-day-header")
	header.SetXalign(0)
	appendOwned(toggleBar, &header.Widget, header)

	if !expanded {
		titles := make([]string, 0, len(events))
		for _, ev := range events {
			if ev.Summary != "" {
				titles = append(titles, ev.Summary)
			}
		}
		preview := gtk.NewLabel(strings.Join(titles, ", "))
		preview.AddCssClass("all-day-preview")
		preview.SetXalign(0)
		preview.SetHexpand(true)
		preview.SetEllipsize(pango.EllipsizeEndValue)
		// Fill the available space without determining the popup width.
		preview.SetMaxWidthChars(1)
		appendOwned(toggleBar, &preview.Widget, preview)
	} else {
		spacer := gtk.NewBox(gtk.OrientationHorizontalValue, 0)
		spacer.SetHexpand(true)
		appendOwned(toggleBar, &spacer.Widget, spacer)
	}

	chevronText := "▸"
	if expanded {
		chevronText = "▾"
	}
	chevron := gtk.NewLabel(chevronText)
	chevron.AddCssClass("all-day-chevron")
	appendOwned(toggleBar, &chevron.Widget, chevron)

	appendOwned(p.allDaySection, &toggleBar.Widget, toggleBar)

	if expanded {
		scrolled := gtk.NewScrolledWindow()
		scrolled.AddCssClass("all-day-scroll")
		scrolled.SetPolicy(gtk.PolicyNeverValue, gtk.PolicyAutomaticValue)
		scrolled.SetPropagateNaturalHeight(true)
		scrolled.SetMaxContentHeight(120)

		listBox := gtk.NewBox(gtk.OrientationVerticalValue, 0)
		for _, event := range events {
			row := p.createAllDayEventRow(event, now)
			appendOwned(listBox, &row.Widget, row)
		}
		setOwnedChild(scrolled, &listBox.Widget, listBox)
		appendOwned(p.allDaySection, &scrolled.Widget, scrolled)
	}

	p.allDaySection.SetVisible(true)
}

// getDayLabel returns a human-readable day label.
func (p *Popup) getDayLabel(t time.Time, now time.Time) string {
	// Convert to local time for day comparison
	localTime := t.Local()
	localNow := now.Local()

	today := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, time.Local)
	eventDay := time.Date(localTime.Year(), localTime.Month(), localTime.Day(), 0, 0, 0, 0, time.Local)

	switch {
	case eventDay.Equal(today):
		return "Today"
	case eventDay.Equal(today.Add(24 * time.Hour)):
		return "Tomorrow"
	default:
		return localTime.Format("Monday, Jan 2")
	}
}

// createTimedEventRow creates a styled row for a timed event.
func (p *Popup) createTimedEventRow(event calendar.Event, now time.Time) *gtk.Box {
	row := gtk.NewBox(gtk.OrientationHorizontalValue, 0)
	row.AddCssClass("event-card")
	row.SetCursorFromName("pointer")
	if event.IsOngoing(now) {
		row.AddCssClass("ongoing")
	} else if startsIn := event.Start.Sub(now); startsIn <= 15*time.Minute && startsIn > 0 {
		row.AddCssClass("imminent")
	}

	// Store event for lookup
	eventCopy := event
	p.widgetEvents[row.GoPointer()] = &eventCopy

	// Make row clickable to show details (left-click)
	clickGesture := gtk.NewGestureClick()
	clickGesture.SetButton(1) // Left button
	clickGesture.ConnectReleased(p.getEventRowClickCb())
	row.AddController(&clickGesture.EventController)

	// Right-click to hide event
	rightClickGesture := gtk.NewGestureClick()
	rightClickGesture.SetButton(3) // Right button
	rightClickGesture.ConnectReleased(p.getEventRowRightClickCb())
	row.AddController(&rightClickGesture.EventController)

	// Time indicator
	timeBox := p.createTimeIndicator(event, now)
	appendOwned(row, &timeBox.Widget, timeBox)

	// Event details
	details := gtk.NewBox(gtk.OrientationVerticalValue, 0)
	details.AddCssClass("event-details")
	details.SetHexpand(true)
	appendOwned(row, &details.Widget, details)

	// Title
	titleText := event.Summary
	if event.Stale {
		titleText = "⚠ " + titleText
	}
	title := gtk.NewLabel(titleText)
	title.AddCssClass("event-title")
	title.SetXalign(0)
	title.SetEllipsize(pango.EllipsizeEndValue)
	title.SetMaxWidthChars(35)
	if event.IsOngoing(now) {
		title.AddCssClass("ongoing")
	}
	if event.Stale {
		title.AddCssClass("stale")
	}
	appendOwned(details, &title.Widget, title)

	// Meta info (duration)
	meta := p.getEventDuration(event)
	if meta != "" {
		metaLabel := gtk.NewLabel(meta)
		metaLabel.AddCssClass("event-meta")
		metaLabel.SetXalign(0)
		metaLabel.SetEllipsize(pango.EllipsizeEndValue)
		appendOwned(details, &metaLabel.Widget, metaLabel)
	}

	// Source
	if event.Source != "" {
		source := gtk.NewLabel(event.Source)
		source.AddCssClass("event-source")
		source.SetXalign(0)
		appendOwned(details, &source.Widget, source)
	}

	// Join button
	meetingLink := event.Meeting.URL
	if meetingLink == "" {
		meetingLink = links.DetectFromEvent(event.Location, event.Description, event.URL)
	}
	if meetingLink != "" {
		btn := p.createJoinButton(meetingLink, nil)
		appendOwned(row, &btn.Widget, btn)
	}

	return row
}

// createAllDayEventRow creates a compact single-line row for an all-day event.
func (p *Popup) createAllDayEventRow(event calendar.Event, now time.Time) *gtk.Box {
	row := gtk.NewBox(gtk.OrientationHorizontalValue, 8)
	row.AddCssClass("all-day-row")
	row.SetCursorFromName("pointer")

	// Store event for lookup
	eventCopy := event
	p.widgetEvents[row.GoPointer()] = &eventCopy

	// Make row clickable to show details (left-click)
	clickGesture := gtk.NewGestureClick()
	clickGesture.SetButton(1) // Left button
	clickGesture.ConnectReleased(p.getEventRowClickCb())
	row.AddController(&clickGesture.EventController)

	// Right-click to hide event
	rightClickGesture := gtk.NewGestureClick()
	rightClickGesture.SetButton(3) // Right button
	rightClickGesture.ConnectReleased(p.getEventRowRightClickCb())
	row.AddController(&rightClickGesture.EventController)

	// Title
	titleText := event.Summary
	if event.Stale {
		titleText = "⚠ " + titleText
	}
	title := gtk.NewLabel(titleText)
	title.AddCssClass("all-day-title")
	title.SetXalign(0)
	title.SetHexpand(true)
	title.SetEllipsize(pango.EllipsizeEndValue)
	if event.Stale {
		title.AddCssClass("stale")
	}
	appendOwned(row, &title.Widget, title)

	// Meta: date range + source (compact right-aligned)
	var metaParts []string
	if event.AllDay {
		dateRange := p.formatDateRange(event, now)
		if dateRange != "" && dateRange != "Today" {
			metaParts = append(metaParts, dateRange)
		}
	} else {
		// Long-duration timed event in all-day section — show actual time range
		startDay := p.getDayLabel(event.Start, now)
		endDay := p.getDayLabel(event.End, now)
		localStart := event.Start.Local()
		localEnd := event.End.Local()
		metaParts = append(metaParts, fmt.Sprintf("%s %s – %s %s", startDay, localStart.Format("3:04 PM"), endDay, localEnd.Format("3:04 PM")))
	}
	if event.Source != "" {
		metaParts = append(metaParts, event.Source)
	}

	if len(metaParts) > 0 {
		meta := gtk.NewLabel(strings.Join(metaParts, " • "))
		meta.AddCssClass("all-day-meta")
		meta.SetXalign(1)
		meta.SetEllipsize(pango.EllipsizeMiddleValue)
		appendOwned(row, &meta.Widget, meta)
	}

	return row
}

// createTimeIndicator creates the time display on the left.
func (p *Popup) createTimeIndicator(event calendar.Event, now time.Time) *gtk.Box {
	box := gtk.NewBox(gtk.OrientationVerticalValue, 0)
	box.AddCssClass("time-indicator")
	box.SetValign(gtk.AlignCenterValue)

	var primary, secondary string

	// Convert to local time for display
	localStart := event.Start.Local()
	localNow := now.Local()

	if event.IsOngoing(now) {
		box.AddCssClass("now")
		primary = "Now"
		remaining := event.End.Sub(now)
		if remaining < time.Hour {
			secondary = fmt.Sprintf("%dm left", int(remaining.Minutes()))
		} else {
			secondary = fmt.Sprintf("%.1fh left", remaining.Hours())
		}
	} else {
		startsIn := event.Start.Sub(now)
		primary = localStart.Format("3:04")

		if now.After(event.End) {
			endedAgo := now.Sub(event.End)
			if endedAgo < time.Hour {
				secondary = fmt.Sprintf("%dm ago", int(endedAgo.Minutes()))
			} else {
				secondary = fmt.Sprintf("%.1fh ago", endedAgo.Hours())
			}
		} else if startsIn <= 15*time.Minute && startsIn > 0 {
			box.AddCssClass("imminent")
			primary = fmt.Sprintf("%dm", int(startsIn.Minutes()))
			secondary = "away"
		} else if localStart.YearDay() == localNow.YearDay() && localStart.Year() == localNow.Year() {
			// Same day: show "in Xm" or "in Xh"
			if startsIn < time.Hour {
				secondary = fmt.Sprintf("in %dm", int(startsIn.Minutes()))
			} else {
				hours := int(startsIn.Hours())
				secondary = fmt.Sprintf("in %dh", hours)
			}
		} else {
			// Future day: just show AM/PM
			secondary = localStart.Format("PM")
		}
	}

	primaryLabel := gtk.NewLabel(primary)
	primaryLabel.AddCssClass("time-primary")
	appendOwned(box, &primaryLabel.Widget, primaryLabel)

	secondaryLabel := gtk.NewLabel(secondary)
	secondaryLabel.AddCssClass("time-secondary")
	appendOwned(box, &secondaryLabel.Widget, secondaryLabel)

	return box
}

// getEventDuration returns the event duration as a string.
func (p *Popup) getEventDuration(event calendar.Event) string {
	duration := event.End.Sub(event.Start)
	if duration < time.Hour {
		return fmt.Sprintf("%d min", int(duration.Minutes()))
	}
	if duration == time.Hour {
		return "1 hour"
	}
	hours := duration.Hours()
	if hours == float64(int(hours)) {
		return fmt.Sprintf("%d hours", int(hours))
	}
	return fmt.Sprintf("%.1f hours", hours)
}

// formatDateRange returns the date range for an all-day event.
func (p *Popup) formatDateRange(event calendar.Event, now time.Time) string {
	// Convert to local for display
	localStart := event.Start.Local()
	localEnd := event.End.Local()
	localNow := now.Local()

	startDay := time.Date(localStart.Year(), localStart.Month(), localStart.Day(), 0, 0, 0, 0, time.Local)
	// All-day events have exclusive end dates, so subtract a day
	endDay := time.Date(localEnd.Year(), localEnd.Month(), localEnd.Day(), 0, 0, 0, 0, time.Local).Add(-24 * time.Hour)
	today := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, time.Local)

	// Single day event
	if startDay.Equal(endDay) {
		if startDay.Equal(today) {
			return "Today"
		}
		return startDay.Format("Jan 2")
	}

	// Multi-day event
	startStr := startDay.Format("Jan 2")
	endStr := endDay.Format("Jan 2")

	// Use relative names where possible
	if startDay.Equal(today) {
		startStr = "Today"
	} else if startDay.Equal(today.Add(-24 * time.Hour)) {
		startStr = "Yesterday"
	}

	if endDay.Equal(today) {
		endStr = "Today"
	} else if endDay.Equal(today.Add(24 * time.Hour)) {
		endStr = "Tomorrow"
	}

	return fmt.Sprintf("%s – %s", startStr, endStr)
}

// createJoinButton creates a meeting join button.
func (p *Popup) createJoinButton(meetingLink string, lookupPtrs *[]uintptr) *gtk.Button {
	service := links.Service(meetingLink)

	btn := gtk.NewButton()
	btn.AddCssClass("join-btn")
	btn.SetValign(gtk.AlignCenterValue)

	// Use icon + label for known services
	box := gtk.NewBox(gtk.OrientationHorizontalValue, 4)

	var iconName string
	switch service {
	case "Teams":
		iconName = "video-display-symbolic"
	case "Zoom":
		iconName = "camera-video-symbolic"
	case "Meet":
		iconName = "camera-web-symbolic"
	default:
		iconName = "video-joined-displays-symbolic"
	}

	icon := gtk.NewImageFromIconName(iconName)
	icon.SetPixelSize(14)
	appendOwned(box, &icon.Widget, icon)

	label := gtk.NewLabel("Join")
	appendOwned(box, &label.Widget, label)

	setOwnedChild(btn, &box.Widget, box)

	// Store link for lookup and use stable callback
	p.widgetLinks[btn.GoPointer()] = meetingLink
	if lookupPtrs != nil {
		*lookupPtrs = append(*lookupPtrs, btn.GoPointer())
	}
	btn.ConnectClicked(p.getJoinClickCb())

	return btn
}

// updateStatusBar updates the status bar text.
func (p *Popup) updateStatusBar() {
	if p.statusText == nil {
		return
	}

	p.mu.RLock()
	stale := p.stale
	lastSync := p.lastSync
	eventCount := len(p.events)
	loading := p.loading
	syncErrors := slices.Clone(p.syncErrors)
	p.mu.RUnlock()
	if p.syncIndicator != nil {
		p.syncIndicator.SetVisible(loading)
	}
	if p.syncButton != nil {
		if loading {
			p.syncButton.SetTooltipText("Syncing...")
		} else {
			p.syncButton.SetTooltipText("Sync now")
		}
		p.syncButton.SetSensitive(!loading)
	}

	p.statusBar.RemoveCssClass("stale")
	if len(syncErrors) == 0 && p.stack != nil && p.stack.GetVisibleChildName() == "sync-errors" {
		p.hideSyncErrorsView()
	}
	if p.syncErrorIcon != nil {
		if len(syncErrors) == 0 {
			p.syncErrorIcon.SetVisible(false)
			p.syncErrorIcon.SetTooltipText("")
		} else {
			tooltip := formatSyncErrorsTooltip(syncErrors)
			p.syncErrorIcon.SetTooltipText(tooltip)
			p.syncErrorIcon.SetVisible(true)
		}
	}

	var text string
	switch {
	case loading:
		text = "Syncing..."
	case len(syncErrors) > 0:
		if len(syncErrors) == 1 {
			text = "1 calendar failed • Last sync: " + lastSync.Format("3:04 PM")
		} else {
			text = fmt.Sprintf("%d calendars failed • Last sync: %s", len(syncErrors), lastSync.Format("3:04 PM"))
		}
		p.statusBar.AddCssClass("stale")
	case stale:
		text = fmt.Sprintf("⚠ Data may be stale • Last sync: %s", lastSync.Format("3:04 PM"))
		p.statusBar.AddCssClass("stale")
	case lastSync.IsZero():
		text = "Waiting for sync..."
	default:
		text = fmt.Sprintf("%d events • Synced %s", eventCount, lastSync.Format("3:04 PM"))
	}

	p.statusText.SetText(text)
	p.statusText.SetTooltipText(text)
}

// updateHiddenIndicator updates the hidden events indicator in the status bar.
func (p *Popup) updateHiddenIndicator(count int) {
	if p.hiddenCount == nil {
		return
	}

	if count == 0 {
		p.hiddenCount.SetVisible(false)
		return
	}

	var text string
	if count == 1 {
		text = "👁 1 hidden"
	} else {
		text = fmt.Sprintf("👁 %d hidden", count)
	}
	p.hiddenCount.SetText(text)
	p.hiddenCount.SetVisible(true)
}

func formatSyncErrorsTooltip(messages []string) string {
	if len(messages) == 0 {
		return ""
	}
	if len(messages) == 1 {
		return "Sync failure: " + messages[0]
	}
	return fmt.Sprintf("%d sync failures:\n%s", len(messages), strings.Join(messages, "\n"))
}

// showDetails displays the event details panel.
func (p *Popup) showDetails(event calendar.Event) {
	p.detailsEvent = &event
	p.clearDetailsLookup()

	// Clear previous details content
	clearChildren(p.detailsView)

	// Build details header with back button
	detailsHeader := gtk.NewBox(gtk.OrientationHorizontalValue, 8)
	detailsHeader.AddCssClass("details-header")

	backBtn := gtk.NewButton()
	backBtn.SetIconName("go-previous-symbolic")
	backBtn.AddCssClass("details-back-btn")
	backBtn.ConnectClicked(p.getBackBtnClickCb())
	appendOwned(detailsHeader, &backBtn.Widget, backBtn)

	headerTitle := gtk.NewLabel("Event Details")
	headerTitle.AddCssClass("header-title")
	headerTitle.SetHexpand(true)
	headerTitle.SetXalign(0)
	appendOwned(detailsHeader, &headerTitle.Widget, headerTitle)

	appendOwned(p.detailsView, &detailsHeader.Widget, detailsHeader)

	// Scrollable content
	scrolled := gtk.NewScrolledWindow()
	scrolled.SetVexpand(true)
	scrolled.SetPolicy(gtk.PolicyNeverValue, gtk.PolicyAutomaticValue)
	appendOwned(p.detailsView, &scrolled.Widget, scrolled)

	content := gtk.NewBox(gtk.OrientationVerticalValue, 0)
	content.AddCssClass("details-content")
	setOwnedChild(scrolled, &content.Widget, content)

	// Event title
	title := gtk.NewLabel(event.Summary)
	title.AddCssClass("details-title")
	title.SetXalign(0)
	title.SetWrap(true)
	title.SetWrapMode(pango.WrapWordCharValue)
	appendOwned(content, &title.Widget, title)

	// Time and date
	now := time.Now()
	localStart := event.Start.Local()
	localEnd := event.End.Local()

	var timeStr string
	if event.AllDay {
		timeStr = p.formatDateRange(event, now)
	} else if event.Duration() >= 24*time.Hour {
		// Long-duration event shown in all-day section
		startDay := p.getDayLabel(event.Start, now)
		endDay := p.getDayLabel(event.End, now)
		timeStr = fmt.Sprintf("%s %s – %s %s", startDay, localStart.Format("3:04 PM"), endDay, localEnd.Format("3:04 PM"))
	} else {
		dayLabel := p.getDayLabel(event.Start, now)
		timeStr = fmt.Sprintf("%s • %s – %s", dayLabel, localStart.Format("3:04 PM"), localEnd.Format("3:04 PM"))
	}
	p.addDetailRow(content, "📅", timeStr)

	// Duration (for non-all-day events)
	if !event.AllDay && event.Duration() < 24*time.Hour {
		duration := p.getEventDuration(event)
		p.addDetailRow(content, "⏱", duration)
	}

	if reminderText := formatReminderDetails(event, p.notificationBefore); reminderText != "" {
		p.addDetailRow(content, "🔔", reminderText)
	}

	// Location
	if event.Location != "" {
		p.addDetailRow(content, "📍", event.Location)
	}
	if event.Meeting.Service != "" && event.Meeting.Service != event.Location {
		p.addDetailRow(content, "💻", event.Meeting.Service)
	}
	if event.Meeting.ID != "" {
		p.addDetailRow(content, "🔢", "Meeting ID: "+event.Meeting.ID)
	}
	if event.Meeting.Passcode != "" {
		p.addDetailRow(content, "🔑", "Passcode: "+event.Meeting.Passcode)
	}
	if event.Meeting.DialIn != "" {
		p.addDetailRow(content, "☎", "Dial-in: "+event.Meeting.DialIn)
	}
	if event.Meeting.PhoneConferenceID != "" {
		p.addDetailRow(content, "☎", "Phone conference ID: "+event.Meeting.PhoneConferenceID)
	}

	// Organizer
	if event.Organizer != "" {
		p.addDetailRow(content, "👤", event.Organizer)
	}

	// Source
	if event.Source != "" {
		p.addDetailRow(content, "📁", event.Source)
	}

	// Description
	if event.Description != "" {
		descSection := gtk.NewBox(gtk.OrientationVerticalValue, 4)
		descSection.AddCssClass("details-description-section")

		descLabel := gtk.NewLabel("Description")
		descLabel.AddCssClass("details-section-label")
		descLabel.SetXalign(0)
		appendOwned(descSection, &descLabel.Widget, descLabel)

		// Strip HTML and clean up description
		cleanDesc := stripHTML(event.Description)
		descText := gtk.NewLabel(cleanDesc)
		descText.AddCssClass("details-description")
		descText.SetXalign(0)
		descText.SetWrap(true)
		descText.SetWrapMode(pango.WrapWordCharValue)
		descText.SetSelectable(true)
		appendOwned(descSection, &descText.Widget, descText)

		appendOwned(content, &descSection.Widget, descSection)
	}

	// Join button (if meeting link exists)
	meetingLink := event.Meeting.URL
	if meetingLink == "" {
		meetingLink = links.DetectFromEvent(event.Location, event.Description, event.URL)
	}
	if meetingLink != "" {
		btnBox := gtk.NewBox(gtk.OrientationHorizontalValue, 0)
		btnBox.AddCssClass("details-join-box")
		btnBox.SetHalign(gtk.AlignCenterValue)

		joinBtn := p.createJoinButton(meetingLink, &p.detailsLookupPtrs)
		joinBtn.AddCssClass("details-join-btn")
		appendOwned(btnBox, &joinBtn.Widget, joinBtn)

		appendOwned(content, &btnBox.Widget, btnBox)
	}

	// Hide/Unhide button (depends on whether we're viewing a hidden event)
	actionBtnBox := gtk.NewBox(gtk.OrientationHorizontalValue, 0)
	actionBtnBox.AddCssClass("details-action-box")
	actionBtnBox.SetHalign(gtk.AlignCenterValue)

	actionBtn := gtk.NewButton()
	actionBtnContent := gtk.NewBox(gtk.OrientationHorizontalValue, 4)

	if p.detailsFromHidden {
		// Show Unhide button for hidden events
		actionBtn.AddCssClass("unhide-btn")
		unhideIcon := gtk.NewImageFromIconName("view-reveal-symbolic")
		unhideIcon.SetPixelSize(14)
		appendOwned(actionBtnContent, &unhideIcon.Widget, unhideIcon)
		unhideLabel := gtk.NewLabel("Unhide")
		appendOwned(actionBtnContent, &unhideLabel.Widget, unhideLabel)
		setOwnedChild(actionBtn, &actionBtnContent.Widget, actionBtnContent)
		actionBtn.ConnectClicked(p.getUnhideClickCb())
	} else {
		// Show Hide button for normal events
		actionBtn.AddCssClass("hide-btn")
		hideIcon := gtk.NewImageFromIconName("view-conceal-symbolic")
		hideIcon.SetPixelSize(14)
		appendOwned(actionBtnContent, &hideIcon.Widget, hideIcon)
		hideLabel := gtk.NewLabel("Hide")
		appendOwned(actionBtnContent, &hideLabel.Widget, hideLabel)
		setOwnedChild(actionBtn, &actionBtnContent.Widget, actionBtnContent)
		actionBtn.ConnectClicked(p.getHideClickCb())
	}

	appendOwned(actionBtnBox, &actionBtn.Widget, actionBtn)
	appendOwned(content, &actionBtnBox.Widget, actionBtnBox)

	// Switch to details view
	p.stack.SetVisibleChildName("details")
}

// hideDetails returns to the event list view.
func (p *Popup) hideDetails() {
	if p.detailsFromHidden {
		p.detailsFromHidden = false
		p.stack.SetVisibleChildName("hidden")
		// Refresh the hidden view to reflect any changes
		p.showHiddenView()
	} else {
		p.stack.SetVisibleChildName("list")
	}
	p.detailsEvent = nil
}

// showHiddenView displays the hidden events view.
func (p *Popup) showHiddenView() {
	p.clearHiddenLookup()
	p.clearDetailsLookup()

	// Clear previous hidden view content
	clearChildren(p.hiddenView)

	// Build header with back button
	header := gtk.NewBox(gtk.OrientationHorizontalValue, 8)
	header.AddCssClass("details-header")

	backBtn := gtk.NewButton()
	backBtn.SetIconName("go-previous-symbolic")
	backBtn.AddCssClass("details-back-btn")
	backBtn.ConnectClicked(p.getHiddenBackBtnClickCb())
	appendOwned(header, &backBtn.Widget, backBtn)

	headerTitle := gtk.NewLabel("Hidden Events")
	headerTitle.AddCssClass("header-title")
	headerTitle.SetHexpand(true)
	headerTitle.SetXalign(0)
	appendOwned(header, &headerTitle.Widget, headerTitle)

	appendOwned(p.hiddenView, &header.Widget, header)

	// Scrollable content
	scrolled := gtk.NewScrolledWindow()
	scrolled.SetVexpand(true)
	scrolled.SetPolicy(gtk.PolicyNeverValue, gtk.PolicyAutomaticValue)
	appendOwned(p.hiddenView, &scrolled.Widget, scrolled)

	content := gtk.NewBox(gtk.OrientationVerticalValue, 0)
	content.AddCssClass("hidden-events-list")
	setOwnedChild(scrolled, &content.Widget, content)

	p.mu.RLock()
	hiddenEvents := p.hiddenEvents
	p.mu.RUnlock()

	if len(hiddenEvents) == 0 {
		// Empty state
		emptyLabel := gtk.NewLabel("No hidden events")
		emptyLabel.AddCssClass("empty-subtitle")
		emptyLabel.SetVexpand(true)
		emptyLabel.SetValign(gtk.AlignCenterValue)
		appendOwned(content, &emptyLabel.Widget, emptyLabel)
	} else {
		// Instruction label
		instructionLabel := gtk.NewLabel("Click an event to unhide it")
		instructionLabel.AddCssClass("hidden-instruction")
		appendOwned(content, &instructionLabel.Widget, instructionLabel)

		// List hidden events
		for _, event := range hiddenEvents {
			row := p.createHiddenEventRow(event)
			appendOwned(content, &row.Widget, row)
		}
	}

	p.stack.SetVisibleChildName("hidden")
}

// hideHiddenView returns to the list view.
func (p *Popup) hideHiddenView() {
	p.stack.SetVisibleChildName("list")
}

// showSyncErrorsView displays the sync failure details view.
func (p *Popup) showSyncErrorsView() {
	if p.syncErrorsView == nil {
		return
	}
	p.clearDetailsLookup()
	p.clearHiddenLookup()
	clearChildren(p.syncErrorsView)

	header := gtk.NewBox(gtk.OrientationHorizontalValue, 8)
	header.AddCssClass("details-header")

	backBtn := gtk.NewButton()
	backBtn.SetIconName("go-previous-symbolic")
	backBtn.AddCssClass("details-back-btn")
	backBtn.ConnectClicked(p.getSyncErrorsBackBtnClickCb())
	appendOwned(header, &backBtn.Widget, backBtn)

	headerTitle := gtk.NewLabel("Sync Failures")
	headerTitle.AddCssClass("header-title")
	headerTitle.SetHexpand(true)
	headerTitle.SetXalign(0)
	appendOwned(header, &headerTitle.Widget, headerTitle)

	appendOwned(p.syncErrorsView, &header.Widget, header)

	scrolled := gtk.NewScrolledWindow()
	scrolled.SetVexpand(true)
	scrolled.SetPolicy(gtk.PolicyNeverValue, gtk.PolicyAutomaticValue)
	appendOwned(p.syncErrorsView, &scrolled.Widget, scrolled)

	content := gtk.NewBox(gtk.OrientationVerticalValue, 0)
	content.AddCssClass("sync-errors-list")
	setOwnedChild(scrolled, &content.Widget, content)

	p.mu.RLock()
	messages := slices.Clone(p.syncErrors)
	p.mu.RUnlock()

	if len(messages) == 0 {
		emptyLabel := gtk.NewLabel("No sync failures")
		emptyLabel.AddCssClass("empty-subtitle")
		emptyLabel.SetVexpand(true)
		emptyLabel.SetValign(gtk.AlignCenterValue)
		appendOwned(content, &emptyLabel.Widget, emptyLabel)
	} else {
		instructionLabel := gtk.NewLabel("The latest sync could not refresh these calendar sources.")
		instructionLabel.AddCssClass("sync-errors-instruction")
		instructionLabel.SetXalign(0)
		instructionLabel.SetWrap(true)
		instructionLabel.SetWrapMode(pango.WrapWordCharValue)
		appendOwned(content, &instructionLabel.Widget, instructionLabel)

		for _, message := range messages {
			row := createSyncErrorRow(message)
			appendOwned(content, &row.Widget, row)
		}
	}

	p.stack.SetVisibleChildName("sync-errors")
}

// hideSyncErrorsView returns to the list view.
func (p *Popup) hideSyncErrorsView() {
	p.stack.SetVisibleChildName("list")
}

func createSyncErrorRow(message string) *gtk.Box {
	row := gtk.NewBox(gtk.OrientationHorizontalValue, 8)
	row.AddCssClass("sync-error-row")

	icon := gtk.NewLabel("⚠")
	icon.AddCssClass("sync-error-row-icon")
	appendOwned(row, &icon.Widget, icon)

	text := gtk.NewLabel(message)
	text.AddCssClass("sync-error-row-text")
	text.SetXalign(0)
	text.SetWrap(true)
	text.SetWrapMode(pango.WrapWordCharValue)
	text.SetSelectable(true)
	appendOwned(row, &text.Widget, text)

	return row
}

// createHiddenEventRow creates a row for a hidden event.
func (p *Popup) createHiddenEventRow(event calendar.Event) *gtk.Box {
	row := gtk.NewBox(gtk.OrientationHorizontalValue, 8)
	row.AddCssClass("hidden-event-row")
	row.SetCursorFromName("pointer")

	// Store event for lookup on row
	eventCopy := event
	p.widgetEvents[row.GoPointer()] = &eventCopy
	p.hiddenLookupPtrs = append(p.hiddenLookupPtrs, row.GoPointer())

	// Make row clickable to show details
	clickGesture := gtk.NewGestureClick()
	clickGesture.SetButton(1)
	clickGesture.ConnectReleased(p.getUnhideRowClickCb())
	row.AddController(&clickGesture.EventController)

	// Event info
	infoBox := gtk.NewBox(gtk.OrientationVerticalValue, 2)
	infoBox.SetHexpand(true)
	appendOwned(row, &infoBox.Widget, infoBox)

	// Title
	title := gtk.NewLabel(event.Summary)
	title.AddCssClass("hidden-event-title")
	title.SetXalign(0)
	title.SetEllipsize(pango.EllipsizeEndValue)
	title.SetMaxWidthChars(35)
	appendOwned(infoBox, &title.Widget, title)

	// Time info
	now := time.Now()
	var timeStr string
	if event.AllDay {
		timeStr = "All day"
	} else {
		localStart := event.Start.Local()
		dayLabel := p.getDayLabel(event.Start, now)
		timeStr = fmt.Sprintf("%s, %s", dayLabel, localStart.Format("3:04 PM"))
	}
	timeLabel := gtk.NewLabel(timeStr)
	timeLabel.AddCssClass("hidden-event-meta")
	timeLabel.SetXalign(0)
	appendOwned(infoBox, &timeLabel.Widget, timeLabel)

	// Unhide button (icon that indicates hidden state, clickable to unhide)
	unhideBtn := gtk.NewButton()
	unhideBtn.AddCssClass("unhide-icon-btn")
	unhideBtn.SetIconName("view-conceal-symbolic")

	// Store event on the button for lookup
	p.widgetEvents[unhideBtn.GoPointer()] = &eventCopy
	p.hiddenLookupPtrs = append(p.hiddenLookupPtrs, unhideBtn.GoPointer())

	// Connect button click to unhide
	unhideBtn.ConnectClicked(p.getUnhideBtnClickCb())

	appendOwned(row, &unhideBtn.Widget, unhideBtn)

	return row
}

// addDetailRow adds a row with icon and text to the details panel.
func (p *Popup) addDetailRow(container *gtk.Box, icon string, text string) {
	row := gtk.NewBox(gtk.OrientationHorizontalValue, 8)
	row.AddCssClass("details-row")

	iconLabel := gtk.NewLabel(icon)
	iconLabel.AddCssClass("details-icon")
	appendOwned(row, &iconLabel.Widget, iconLabel)

	textLabel := gtk.NewLabel(text)
	textLabel.AddCssClass("details-text")
	textLabel.SetXalign(0)
	textLabel.SetWrap(true)
	textLabel.SetWrapMode(pango.WrapWordCharValue)
	textLabel.SetSelectable(true)
	appendOwned(row, &textLabel.Widget, textLabel)

	appendOwned(container, &row.Widget, row)
}

// stripHTML removes HTML tags and converts to readable plain text.
func stripHTML(s string) string {
	s = htmlLineEndingReplacer.Replace(s)
	if !strings.Contains(s, "<") {
		return cleanDecodedHTMLText(s)
	}

	var result strings.Builder
	result.Grow(len(s))
	lastWasSpace := false
	trailingNewlines := 0

	// Helper to add newline(s)
	addNewline := func(count int) {
		// Don't add newlines at the start
		if result.Len() == 0 {
			return
		}
		// Add only what's needed up to count
		for trailingNewlines < count {
			result.WriteByte('\n')
			trailingNewlines++
		}
		lastWasSpace = true
	}

	for i := 0; i < len(s); i++ {
		c := s[i]

		if c == '<' {
			end := strings.IndexByte(s[i+1:], '>')
			if end == -1 {
				result.WriteByte(c)
				lastWasSpace = false
				trailingNewlines = 0
				continue
			}
			processHTMLTag(s[i+1:i+1+end], addNewline, func(text string) {
				result.WriteString(text)
				lastWasSpace = strings.HasSuffix(text, " ")
				trailingNewlines = 0
			})
			i += end + 1
			continue
		}

		// Handle whitespace
		if c == '\n' {
			addNewline(1)
			continue
		}
		if c == '\t' || c == ' ' {
			if !lastWasSpace {
				result.WriteByte(' ')
				lastWasSpace = true
				trailingNewlines = 0
			}
			continue
		}

		// Regular character
		result.WriteByte(c)
		lastWasSpace = false
		trailingNewlines = 0
	}

	// Trim leading/trailing whitespace
	return cleanDecodedHTMLText(result.String())
}

func cleanDecodedHTMLText(s string) string {
	s = html.UnescapeString(s)
	s = strings.ReplaceAll(s, "\u00a0", " ")
	return strings.TrimSpace(s)
}

func processHTMLTag(tag string, addNewline func(int), writeText func(string)) {
	tag = strings.TrimSpace(tag)
	if tag == "" || strings.HasPrefix(tag, "!") || strings.HasPrefix(tag, "?") {
		return
	}

	isClosing := strings.HasPrefix(tag, "/")
	if isClosing {
		tag = strings.TrimSpace(tag[1:])
	}

	if idx := strings.IndexAny(tag, " \t\n/"); idx >= 0 {
		tag = tag[:idx]
	}
	tag = strings.ToLower(tag)

	switch tag {
	case "br":
		addNewline(1)
	case "p", "div", "h1", "h2", "h3", "h4", "h5", "h6":
		if isClosing {
			addNewline(2)
		}
	case "li":
		if !isClosing {
			addNewline(1)
			writeText("• ")
		}
	case "tr":
		if isClosing {
			addNewline(1)
		}
	case "ul", "ol":
		if isClosing {
			addNewline(1)
		}
	}
}
