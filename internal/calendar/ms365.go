package calendar

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/cpuguy83/calbar/internal/auth"
	"github.com/cpuguy83/calbar/internal/links"
)

const (
	// MS Graph API endpoint for calendar events
	graphCalendarEndpoint = "https://graph.microsoft.com/v1.0/me/calendarView"

	// Required scope for reading calendars
	calendarReadScope = "Calendars.Read"
)

var errGraphUnauthorized = errors.New("graph unauthorized")

// tokenProvider can acquire access tokens.
type tokenProvider interface {
	GetToken(ctx context.Context) (*auth.Token, error)
	Close() error
}

// tokenRefresher is an optional interface implemented by token providers that
// can force-refresh a rejected access token.
type tokenRefresher interface {
	ForceRefresh(ctx context.Context) (*auth.Token, error)
}

func refreshAuthToken(ctx context.Context, tp tokenProvider) (*auth.Token, error) {
	if r, ok := tp.(tokenRefresher); ok {
		return r.ForceRefresh(ctx)
	}
	return tp.GetToken(ctx)
}

// MS365Source fetches events from Microsoft 365 calendar via Graph API.
type MS365Source struct {
	name     string
	browser  string
	auth     tokenProvider
	client   *http.Client
	initOnce sync.Once
	initErr  error
}

// NewMS365Source creates a new MS365 calendar source.
func NewMS365Source(name, browser string) *MS365Source {
	return &MS365Source{
		name:    name,
		browser: browser,
		client: &http.Client{
			Timeout: 30 * time.Second,
		},
	}
}

// initAuth initializes the authentication provider.
// Tries broker first, falls back to interactive browser auth.
func (s *MS365Source) initAuth(ctx context.Context) error {
	s.initOnce.Do(func() {
		scopes := []string{calendarReadScope}

		// Try broker first
		broker := auth.NewBroker("", scopes)
		if broker.IsAvailable(ctx) {
			slog.Info("using Microsoft Identity Broker for authentication")
			s.auth = broker
			return
		}

		// Fall back to interactive browser auth.
		// The default Microsoft Office public client requests its configured
		// Microsoft Graph permissions via the .default scope.
		slog.Info("broker not available, using interactive browser auth")
		var browserOpts []auth.BrowserAuthOption
		if s.browser != "" {
			browser := s.browser
			browserOpts = append(browserOpts, auth.WithOpenURL(func(url string) error {
				return links.OpenWithBrowser(url, browser)
			}))
		}
		browserAuth, err := auth.NewBrowserAuth("", []string{auth.DefaultGraphScope}, browserOpts...)
		if err != nil {
			s.initErr = fmt.Errorf("initialize browser auth: %w", err)
			return
		}
		s.auth = browserAuth
	})
	return s.initErr
}

// Name returns the display name of this calendar source.
func (s *MS365Source) Name() string {
	return s.name
}

// Fetch retrieves events from Microsoft 365 calendar.
func (s *MS365Source) Fetch(ctx context.Context, end time.Time) ([]Event, error) {
	// Initialize auth on first fetch
	if err := s.initAuth(ctx); err != nil {
		return nil, err
	}

	// Get access token
	token, err := s.auth.GetToken(ctx)
	if err != nil {
		return nil, fmt.Errorf("get token: %w", err)
	}

	// Fetch events from Graph API
	// Include a small lookback so live syncs don't drop events that started
	// earlier today but should still be visible in the UI.
	start := time.Now().Add(-24 * time.Hour)

	events, err := s.fetchCalendarView(ctx, token.AccessToken, start, end)
	if errors.Is(err, errGraphUnauthorized) {
		slog.Info("ms365 graph returned 401, refreshing token", "source", s.name)
		refreshed, refreshErr := refreshAuthToken(ctx, s.auth)
		if refreshErr != nil {
			return nil, fmt.Errorf("refresh token after 401: %w", refreshErr)
		}
		events, err = s.fetchCalendarView(ctx, refreshed.AccessToken, start, end)
	}
	if err != nil {
		return nil, fmt.Errorf("fetch calendar: %w", err)
	}

	return events, nil
}

// Close cleans up resources.
func (s *MS365Source) Close() error {
	if s.auth != nil {
		return s.auth.Close()
	}
	return nil
}

// graphCalendarResponse is the MS Graph API response for calendar events.
type graphCalendarResponse struct {
	Value    []graphEvent `json:"value"`
	NextLink string       `json:"@odata.nextLink,omitempty"`
}

// graphEvent represents an event from MS Graph API.
type graphEvent struct {
	ID               string               `json:"id"`
	Subject          string               `json:"subject"`
	BodyPreview      string               `json:"bodyPreview"`
	Body             *graphBody           `json:"body,omitempty"`
	Start            graphDateTime        `json:"start"`
	End              graphDateTime        `json:"end"`
	Location         *graphLocation       `json:"location,omitempty"`
	IsAllDay         bool                 `json:"isAllDay"`
	IsCancelled      bool                 `json:"isCancelled"`
	Organizer        *graphOrganizer      `json:"organizer,omitempty"`
	WebLink          string               `json:"webLink"`
	OnlineMeetingURL string               `json:"onlineMeetingUrl,omitempty"`
	OnlineMeeting    *graphOnlineMeeting  `json:"onlineMeeting,omitempty"`
	Recurrence       *graphRecurrence     `json:"recurrence,omitempty"`
	SeriesMasterID   string               `json:"seriesMasterId,omitempty"`
	IsReminderOn     bool                 `json:"isReminderOn"`
	ReminderMinutes  int                  `json:"reminderMinutesBeforeStart"`
	ShowAs           string               `json:"showAs"`
	ResponseStatus   *graphResponseStatus `json:"responseStatus,omitempty"`
}

type graphBody struct {
	ContentType string `json:"contentType"`
	Content     string `json:"content"`
}

type graphDateTime struct {
	DateTime string `json:"dateTime"`
	TimeZone string `json:"timeZone"`
}

type graphLocation struct {
	DisplayName string `json:"displayName"`
}

type graphOrganizer struct {
	EmailAddress graphEmailAddress `json:"emailAddress"`
}

type graphEmailAddress struct {
	Name    string `json:"name"`
	Address string `json:"address"`
}

type graphOnlineMeeting struct {
	JoinURL string `json:"joinUrl"`
}

type graphRecurrence struct {
	Pattern graphRecurrencePattern `json:"pattern"`
	Range   graphRecurrenceRange   `json:"range"`
}

type graphRecurrencePattern struct {
	Type           string   `json:"type"`
	Interval       int      `json:"interval"`
	DaysOfWeek     []string `json:"daysOfWeek,omitempty"`
	DayOfMonth     int      `json:"dayOfMonth,omitempty"`
	FirstDayOfWeek string   `json:"firstDayOfWeek,omitempty"`
}

type graphRecurrenceRange struct {
	Type      string `json:"type"`
	StartDate string `json:"startDate"`
	EndDate   string `json:"endDate,omitempty"`
}

type graphResponseStatus struct {
	Response string `json:"response"`
	Time     string `json:"time"`
}

// fetchCalendarView fetches events using the calendarView endpoint (handles recurrence expansion).
func (s *MS365Source) fetchCalendarView(ctx context.Context, accessToken string, start, end time.Time) ([]Event, error) {
	// Build URL with time range
	params := url.Values{}
	params.Set("startDateTime", start.UTC().Format(time.RFC3339))
	params.Set("endDateTime", end.UTC().Format(time.RFC3339))
	params.Set("$orderby", "start/dateTime")
	params.Set("$top", "500") // Fetch up to 500 events
	// Request specific fields to get full details including body
	params.Set("$select", "id,subject,bodyPreview,body,start,end,location,isAllDay,isCancelled,organizer,webLink,onlineMeetingUrl,onlineMeeting,showAs,responseStatus,seriesMasterId,recurrence,isReminderOn,reminderMinutesBeforeStart")

	reqURL := graphCalendarEndpoint + "?" + params.Encode()

	var allEvents []Event

	// Handle pagination
	for reqURL != "" {
		events, nextLink, err := s.fetchPage(ctx, accessToken, reqURL)
		if err != nil {
			return nil, err
		}
		allEvents = append(allEvents, events...)
		reqURL = nextLink
	}

	slog.Debug("fetched MS365 events", "count", len(allEvents))
	return allEvents, nil
}

// fetchPage fetches a single page of events.
func (s *MS365Source) fetchPage(ctx context.Context, accessToken, reqURL string) ([]Event, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, "", fmt.Errorf("create request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	// Request times in UTC (always works) and body as plain text
	// We'll convert to local time when parsing
	req.Header.Set("Prefer", `outlook.timezone="UTC", outlook.body-content-type="text"`)

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("fetch: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized {
		body, _ := io.ReadAll(resp.Body)
		return nil, "", fmt.Errorf("%w: graph API error: status 401: %s", errGraphUnauthorized, string(body))
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, "", fmt.Errorf("graph API error: status %d: %s", resp.StatusCode, string(body))
	}

	var graphResp graphCalendarResponse
	if err := json.NewDecoder(resp.Body).Decode(&graphResp); err != nil {
		return nil, "", fmt.Errorf("decode response: %w", err)
	}

	events := make([]Event, 0, len(graphResp.Value))
	for _, ge := range graphResp.Value {
		// Skip cancelled events
		if ge.IsCancelled {
			continue
		}

		event, err := s.convertEvent(ge)
		if err != nil {
			slog.Warn("skip event conversion error", "id", ge.ID, "error", err)
			continue
		}
		events = append(events, event)
	}

	return events, graphResp.NextLink, nil
}

// convertEvent converts a Graph API event to our Event type.
func (s *MS365Source) convertEvent(ge graphEvent) (Event, error) {
	return convertGraphEvent(s.name, ge)
}

// convertGraphEvent converts a Microsoft Graph calendar event into a CalBar Event.
func convertGraphEvent(sourceName string, ge graphEvent) (Event, error) {
	event := Event{
		Summary: ge.Subject,
		Source:  sourceName,
		AllDay:  ge.IsAllDay,
		URL:     ge.WebLink,
	}

	// Parse start time first - needed for UID
	start, err := parseGraphDateTime(ge.Start)
	if err != nil {
		return event, fmt.Errorf("parse start: %w", err)
	}
	event.Start = start

	// Build a stable UID for the event instance.
	// For recurring events, use seriesMasterId + start time (seriesMasterId is stable).
	// For non-recurring, use subject + source + start time as a stable key.
	// The Graph API 'id' and 'iCalUId' both change between fetches for recurring instances.
	if ge.SeriesMasterID != "" {
		// Recurring event instance
		event.UID = fmt.Sprintf("%s_%d", ge.SeriesMasterID, start.Unix())
	} else if ge.Recurrence != nil {
		// Series master (the recurring event definition itself)
		event.UID = fmt.Sprintf("%s_%d", ge.ID, start.Unix())
	} else {
		// Non-recurring event - use subject + start as stable identifier
		event.UID = fmt.Sprintf("%s_%s_%d", sourceName, ge.Subject, start.Unix())
	}

	// Parse end time
	end, err := parseGraphDateTime(ge.End)
	if err != nil {
		return event, fmt.Errorf("parse end: %w", err)
	}
	event.End = end

	// Location
	if ge.Location != nil && ge.Location.DisplayName != "" {
		event.Location = ge.Location.DisplayName
	}

	// Description - prefer body content over preview
	var description, contentType string
	if ge.Body != nil && ge.Body.Content != "" {
		description = ge.Body.Content
		contentType = ge.Body.ContentType
	} else {
		description = ge.BodyPreview
	}
	event.Meeting, event.Description = parseMS365MeetingDetailsWithType(description, contentType)

	// Organizer
	if ge.Organizer != nil {
		event.Organizer = ge.Organizer.EmailAddress.Address
	}

	// Online meeting URL (Teams, etc.)
	if ge.OnlineMeeting != nil && ge.OnlineMeeting.JoinURL != "" {
		event.Meeting.URL = ge.OnlineMeeting.JoinURL
	} else if ge.OnlineMeetingURL != "" {
		event.Meeting.URL = ge.OnlineMeetingURL
	}
	if event.Meeting.Service == "" && strings.Contains(strings.ToLower(event.Meeting.URL), "teams.microsoft.com") {
		event.Meeting.Service = "Microsoft Teams Meeting"
	}
	if event.Location == "" && event.Meeting.Service != "" {
		event.Location = event.Meeting.Service
	}

	// Detect effectively all-day events (midnight-to-midnight datetime encoding)
	if !event.AllDay && isEffectivelyAllDay(event.Start, event.End) {
		event.AllDay = true
	}

	if ge.IsReminderOn && ge.ReminderMinutes >= 0 {
		event.NotifyAt = append(event.NotifyAt, event.Start.Add(-time.Duration(ge.ReminderMinutes)*time.Minute))
	}

	return event, nil
}

// parseGraphDateTime parses a Graph API datetime value.
// Times are stored in UTC; conversion to local happens at display time.
func parseGraphDateTime(gdt graphDateTime) (time.Time, error) {
	// First handle timestamps that already include an explicit offset or Z.
	for _, format := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(format, gdt.DateTime); err == nil {
			return t.UTC(), nil
		}
	}

	loc := time.UTC
	if tz := normalizeTZID(gdt.TimeZone); tz != "" && !strings.EqualFold(tz, "UTC") {
		if loaded, err := time.LoadLocation(tz); err == nil {
			loc = loaded
		}
	}

	formats := []string{
		"2006-01-02T15:04:05.0000000",
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02",
	}

	for _, format := range formats {
		t, err := time.ParseInLocation(format, gdt.DateTime, loc)
		if err == nil {
			return t.UTC(), nil
		}
	}

	return time.Time{}, fmt.Errorf("cannot parse datetime: %s", gdt.DateTime)
}
