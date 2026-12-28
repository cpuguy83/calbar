package calendar

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cpuguy83/calbar/internal/auth"
	"github.com/cpuguy83/calbar/internal/links"
)

const (
	// DefaultA365ClientID is the Work IQ public client ID preauthorized for Agent 365 Tools.
	DefaultA365ClientID = "ba081686-5d24-4bc6-a0d6-d034ecffed87"

	// DefaultA365CalendarEndpoint is the Agent 365 Outlook Calendar MCP server URL.
	DefaultA365CalendarEndpoint = "https://agent365.svc.cloud.microsoft/agents/servers/mcp_CalendarTools"

	// DefaultA365Scope requests delegated calendar tool access on Agent 365 Tools.
	DefaultA365Scope = "ea9ffc3e-8a23-4a7d-836d-234d7c7565c1/McpServers.Calendar.All"

	a365MCPProtocolVersion = "2025-03-26"
)

// A365Config configures an Agent 365 Calendar MCP source.
type A365Config struct {
	Name        string
	Endpoint    string
	ClientID    string
	TenantID    string
	Scopes      []string
	RedirectURI string
	Browser     string
}

// A365Source fetches calendar events from Microsoft Agent 365's Calendar MCP server.
type A365Source struct {
	cfg    A365Config
	auth   tokenProvider
	client *http.Client

	initOnce sync.Once
	initErr  error

	mcpMu        sync.Mutex
	sessionID    string
	sessionToken string
	toolName     string
	toolProps    map[string]struct{}
	initialized  bool
	reqID        atomic.Int64
}

// NewA365Source creates a new Agent 365 Calendar MCP source.
func NewA365Source(cfg A365Config) *A365Source {
	if strings.TrimSpace(cfg.ClientID) == "" {
		cfg.ClientID = DefaultA365ClientID
	}
	if cfg.Endpoint == "" {
		cfg.Endpoint = DefaultA365CalendarEndpoint
	}
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = []string{DefaultA365Scope}
	} else {
		cfg.Scopes = slices.Clone(cfg.Scopes)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// Syncs run minutes apart; expire idle pooled connections quickly so we
	// reuse HTTP/2 within a single sync without hitting zombie sockets later.
	transport.IdleConnTimeout = 30 * time.Second
	transport.ResponseHeaderTimeout = 20 * time.Second
	transport.TLSHandshakeTimeout = 10 * time.Second

	return &A365Source{
		cfg: cfg,
		client: &http.Client{
			Timeout:   45 * time.Second,
			Transport: transport,
		},
	}
}

// Name returns the display name of this calendar source.
func (s *A365Source) Name() string {
	return s.cfg.Name
}

// Close cleans up resources.
func (s *A365Source) Close() error {
	if s.auth != nil {
		return s.auth.Close()
	}
	return nil
}

func (s *A365Source) initAuth() error {
	s.initOnce.Do(func() {
		if s.auth != nil {
			return
		}
		if strings.TrimSpace(s.cfg.ClientID) == "" {
			s.initErr = fmt.Errorf("a365 source %q requires client_id", s.cfg.Name)
			return
		}

		authority := "https://login.microsoftonline.com/organizations"
		if tenant := strings.TrimSpace(s.cfg.TenantID); tenant != "" {
			authority = "https://login.microsoftonline.com/" + tenant
		}

		opts := []auth.BrowserAuthOption{
			auth.WithAuthority(authority),
		}
		if redirectURI := strings.TrimSpace(s.cfg.RedirectURI); redirectURI != "" {
			opts = append(opts, auth.WithRedirectURI(redirectURI))
		}
		if browser := strings.TrimSpace(s.cfg.Browser); browser != "" {
			opts = append(opts, auth.WithOpenURL(func(u string) error {
				return links.OpenWithBrowser(u, browser)
			}))
		}

		browserAuth, err := auth.NewBrowserAuth(s.cfg.ClientID, s.cfg.Scopes, opts...)
		if err != nil {
			s.initErr = fmt.Errorf("initialize a365 browser auth: %w", err)
			return
		}
		s.auth = browserAuth
	})
	return s.initErr
}

// Fetch retrieves calendar events from the Agent 365 Calendar MCP server.
func (s *A365Source) Fetch(ctx context.Context, end time.Time) ([]Event, error) {
	if err := s.initAuth(); err != nil {
		return nil, err
	}

	token, err := s.auth.GetToken(ctx)
	if err != nil {
		return nil, fmt.Errorf("get token: %w", err)
	}

	// Agent 365 binds an MCP session to the access token presented during
	// initialize; reset the session whenever MSAL rotates the access token.
	s.resetSessionIfTokenChanged(token.AccessToken)

	start := time.Now().Add(-24 * time.Hour)
	events, err := s.fetchCalendarView(ctx, token.AccessToken, start, end)
	if errors.Is(err, errMCPUnauthorized) {
		slog.Info("a365 auth/session expired, resetting MCP session and refreshing token", "source", s.cfg.Name)
		s.resetSession()
		s.client.CloseIdleConnections()
		refreshed, refreshErr := refreshAuthToken(ctx, s.auth)
		if refreshErr != nil {
			return nil, fmt.Errorf("refresh token after auth error: %w", refreshErr)
		}
		events, err = s.fetchCalendarView(ctx, refreshed.AccessToken, start, end)
	} else if errors.Is(err, errMCPSessionExpired) || (ctx.Err() == nil && isTransientMCPTransportErr(err)) {
		slog.Info("a365 transient MCP/network error, resetting session and retrying", "source", s.cfg.Name, "error", err)
		s.resetSession()
		s.client.CloseIdleConnections()
		events, err = s.fetchCalendarView(ctx, token.AccessToken, start, end)
	}
	if err != nil {
		return nil, fmt.Errorf("fetch a365 calendar: %w", err)
	}
	return events, nil
}

var (
	errMCPSessionExpired = errors.New("mcp session expired")
	errMCPUnauthorized   = errors.New("mcp unauthorized")
)

func (s *A365Source) resetSessionIfTokenChanged(accessToken string) {
	s.mcpMu.Lock()
	changed := s.sessionToken != "" && s.sessionToken != accessToken
	if changed {
		s.sessionID = ""
		s.sessionToken = ""
		s.toolName = ""
		s.toolProps = nil
		s.initialized = false
	}
	s.mcpMu.Unlock()
	if changed {
		slog.Debug("a365 access token rotated, resetting MCP session", "source", s.cfg.Name)
	}
}

func (s *A365Source) resetSession() {
	s.mcpMu.Lock()
	s.sessionID = ""
	s.sessionToken = ""
	s.toolName = ""
	s.toolProps = nil
	s.initialized = false
	s.mcpMu.Unlock()
}

func isTransientMCPTransportErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	return false
}

func isA365AuthToolError(msg string) bool {
	lower := strings.ToLower(msg)
	return strings.Contains(lower, "aadsts500133") ||
		strings.Contains(lower, "aadsts70008") ||
		strings.Contains(lower, "aadsts50173") ||
		strings.Contains(lower, "assertion is not within its valid time range") ||
		strings.Contains(lower, "failed to acquire standard obo token") ||
		strings.Contains(lower, "token is expired")
}

func (s *A365Source) ensureInitialized(ctx context.Context, accessToken string) (string, map[string]struct{}, error) {
	s.mcpMu.Lock()
	if s.initialized && s.toolName != "" {
		name := s.toolName
		props := s.toolProps
		s.mcpMu.Unlock()
		return name, props, nil
	}
	s.mcpMu.Unlock()

	initParams := map[string]any{
		"protocolVersion": a365MCPProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo": map[string]any{
			"name":    "calbar",
			"version": "1.0",
		},
	}
	if _, err := s.callMCP(ctx, accessToken, "initialize", initParams); err != nil {
		return "", nil, fmt.Errorf("mcp initialize: %w", err)
	}

	// Best-effort MCP initialized notification.
	_ = s.notifyMCP(ctx, accessToken, "notifications/initialized", map[string]any{})

	rawTools, err := s.callMCP(ctx, accessToken, "tools/list", map[string]any{})
	if err != nil {
		return "", nil, fmt.Errorf("mcp tools/list: %w", err)
	}

	var listResp struct {
		Tools []mcpToolDefinition `json:"tools"`
	}
	if err := json.Unmarshal(rawTools, &listResp); err != nil {
		return "", nil, fmt.Errorf("decode mcp tools/list: %w", err)
	}

	tool, ok := selectA365CalendarTool(listResp.Tools)
	if !ok {
		return "", nil, fmt.Errorf("no calendar view tool found in a365 MCP server (%d tools listed)", len(listResp.Tools))
	}

	props := make(map[string]struct{}, len(tool.InputSchema.Properties))
	for k := range tool.InputSchema.Properties {
		props[k] = struct{}{}
	}

	s.mcpMu.Lock()
	s.sessionToken = accessToken
	s.toolName = tool.Name
	s.toolProps = props
	s.initialized = true
	s.mcpMu.Unlock()

	slog.Debug("initialized a365 MCP calendar tool", "tool", tool.Name)
	return tool.Name, props, nil
}

func (s *A365Source) fetchCalendarView(ctx context.Context, accessToken string, start, end time.Time) ([]Event, error) {
	toolName, props, err := s.ensureInitialized(ctx, accessToken)
	if err != nil {
		return nil, err
	}

	args := buildA365CalendarArgs(props, start, end)
	rawResult, err := s.callMCP(ctx, accessToken, "tools/call", map[string]any{
		"name":      toolName,
		"arguments": args,
	})
	if err != nil {
		return nil, err
	}

	graphEvents, err := parseA365ToolResult(rawResult)
	if err != nil {
		return nil, err
	}

	events := make([]Event, 0, len(graphEvents))
	for _, ge := range graphEvents {
		if ge.IsCancelled {
			continue
		}
		ev, err := convertGraphEvent(s.cfg.Name, ge)
		if err != nil {
			slog.Warn("skip a365 event conversion error", "id", ge.ID, "error", err)
			continue
		}
		events = append(events, ev)
	}

	slog.Debug("fetched a365 events", "source", s.cfg.Name, "count", len(events))
	return events, nil
}

type mcpToolDefinition struct {
	Name        string `json:"name"`
	InputSchema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	} `json:"inputSchema"`
}

func selectA365CalendarTool(tools []mcpToolDefinition) (mcpToolDefinition, bool) {
	for _, t := range tools {
		if strings.EqualFold(t.Name, "ListCalendarView") || strings.EqualFold(t.Name, "mcp_CalendarTools_graph_listCalendarView") {
			return t, true
		}
	}
	for _, t := range tools {
		if strings.Contains(strings.ToLower(t.Name), "listcalendarview") {
			return t, true
		}
	}
	for _, t := range tools {
		if strings.Contains(strings.ToLower(t.Name), "listevents") {
			return t, true
		}
	}
	return mcpToolDefinition{}, false
}

func buildA365CalendarArgs(props map[string]struct{}, start, end time.Time) map[string]any {
	args := map[string]any{
		"startDateTime": start.UTC().Format(time.RFC3339),
		"endDateTime":   end.UTC().Format(time.RFC3339),
	}
	if _, ok := props["userIdentifier"]; ok {
		args["userIdentifier"] = "me"
	}
	if _, ok := props["timeZone"]; ok {
		args["timeZone"] = "UTC"
	}
	if _, ok := props["orderby"]; ok {
		args["orderby"] = "start/dateTime"
	}
	if _, ok := props["select"]; ok {
		args["select"] = "id,subject,bodyPreview,body,start,end,location,isAllDay,isCancelled,organizer,webLink,onlineMeetingUrl,onlineMeeting,showAs,responseStatus,seriesMasterId,recurrence,isReminderOn,reminderMinutesBeforeStart"
	}
	if _, ok := props["top"]; ok {
		args["top"] = 500
	}
	return args
}

type mcpRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func (s *A365Source) callMCP(ctx context.Context, accessToken, method string, params any) (json.RawMessage, error) {
	id := s.reqID.Add(1)
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal mcp request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.Endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("create mcp request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")

	s.mcpMu.Lock()
	sid := s.sessionID
	s.mcpMu.Unlock()
	if sid != "" {
		req.Header.Set("Mcp-Session-Id", sid)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("mcp post %s: %w", method, err)
	}
	defer resp.Body.Close()

	if newSID := resp.Header.Get("Mcp-Session-Id"); newSID != "" {
		s.mcpMu.Lock()
		s.sessionID = newSID
		s.mcpMu.Unlock()
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read mcp response: %w", err)
	}

	if resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("%w: mcp %s HTTP 401: %s", errMCPUnauthorized, method, strings.TrimSpace(string(body)))
	}
	if resp.StatusCode == http.StatusNotFound && sid != "" {
		return nil, errMCPSessionExpired
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("mcp %s HTTP %d: %s", method, resp.StatusCode, strings.TrimSpace(string(body)))
	}

	rpcResp, err := decodeMCPRPCResponse(resp.Header.Get("Content-Type"), body)
	if err != nil {
		return nil, fmt.Errorf("decode mcp %s response: %w", method, err)
	}
	if rpcResp.Error != nil {
		return nil, fmt.Errorf("mcp %s error %d: %s", method, rpcResp.Error.Code, rpcResp.Error.Message)
	}
	return rpcResp.Result, nil
}

func (s *A365Source) notifyMCP(ctx context.Context, accessToken, method string, params any) error {
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.Endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")

	s.mcpMu.Lock()
	sid := s.sessionID
	s.mcpMu.Unlock()
	if sid != "" {
		req.Header.Set("Mcp-Session-Id", sid)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

func decodeMCPRPCResponse(contentType string, body []byte) (*mcpRPCResponse, error) {
	if strings.Contains(strings.ToLower(contentType), "text/event-stream") || bytes.Contains(body, []byte("\ndata:")) || bytes.HasPrefix(bytes.TrimSpace(body), []byte("event:")) || bytes.HasPrefix(bytes.TrimSpace(body), []byte("data:")) {
		var last *mcpRPCResponse
		var dataLines []string
		flush := func() {
			if len(dataLines) == 0 {
				return
			}
			joined := strings.Join(dataLines, "\n")
			dataLines = nil
			var r mcpRPCResponse
			if err := json.Unmarshal([]byte(joined), &r); err == nil && (len(r.Result) > 0 || r.Error != nil) {
				last = &r
			}
		}
		for _, line := range strings.Split(string(body), "\n") {
			line = strings.TrimRight(line, "\r")
			if line == "" {
				flush()
				continue
			}
			if strings.HasPrefix(line, "data:") {
				dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
			}
		}
		flush()
		if last != nil {
			return last, nil
		}
		return nil, fmt.Errorf("no JSON-RPC payload in SSE stream")
	}

	var r mcpRPCResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

func parseA365ToolResult(raw json.RawMessage) ([]graphEvent, error) {
	var toolResult struct {
		IsError           bool            `json:"isError"`
		StructuredContent json.RawMessage `json:"structuredContent"`
		Content           []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &toolResult); err != nil {
		return nil, fmt.Errorf("decode tool result: %w", err)
	}

	if toolResult.IsError {
		var msgs []string
		for _, c := range toolResult.Content {
			if c.Text != "" {
				msgs = append(msgs, c.Text)
			}
		}
		joined := strings.Join(msgs, "; ")
		if isA365AuthToolError(joined) {
			return nil, fmt.Errorf("%w: a365 tool error: %s", errMCPUnauthorized, joined)
		}
		return nil, fmt.Errorf("a365 tool error: %s", joined)
	}

	if len(toolResult.StructuredContent) > 0 && string(toolResult.StructuredContent) != "null" {
		if events, ok := decodeGraphEventsPayload(toolResult.StructuredContent); ok {
			return events, nil
		}
	}

	var all []graphEvent
	var decodedAny bool
	for _, c := range toolResult.Content {
		if c.Type != "" && c.Type != "text" {
			continue
		}
		text := stripMarkdownCodeFence(strings.TrimSpace(c.Text))
		if text == "" {
			continue
		}
		if events, ok := decodeGraphEventsPayload([]byte(text)); ok {
			all = append(all, events...)
			decodedAny = true
		}
	}
	if decodedAny {
		return all, nil
	}
	if len(toolResult.Content) == 0 {
		return nil, nil
	}
	return nil, fmt.Errorf("unexpected a365 calendar tool payload")
}

func decodeGraphEventsPayload(data []byte) ([]graphEvent, bool) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, false
	}

	if events, ok := decodeGraphEventsJSON(trimmed); ok {
		return events, true
	}

	// Agent 365 MCP tools often prefix JSON with status prose such as
	// "Calendar view retrieved successfully.\n{...}".
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] != '{' && trimmed[i] != '[' {
			continue
		}
		if events, ok := decodeGraphEventsJSON(trimmed[i:]); ok {
			return events, true
		}
	}
	return nil, false
}

func decodeGraphEventsJSON(trimmed []byte) ([]graphEvent, bool) {
	if len(trimmed) == 0 {
		return nil, false
	}

	if trimmed[0] == '[' {
		var events []graphEvent
		if err := json.NewDecoder(bytes.NewReader(trimmed)).Decode(&events); err == nil {
			return events, true
		}
		return nil, false
	}

	if trimmed[0] != '{' {
		return nil, false
	}

	var wrapped struct {
		Value  []graphEvent `json:"value"`
		Events []graphEvent `json:"events"`
		Items  []graphEvent `json:"items"`
	}
	if err := json.NewDecoder(bytes.NewReader(trimmed)).Decode(&wrapped); err == nil {
		if wrapped.Value != nil {
			return wrapped.Value, true
		}
		if wrapped.Events != nil {
			return wrapped.Events, true
		}
		if wrapped.Items != nil {
			return wrapped.Items, true
		}
	}

	// Single event object fallback.
	var single graphEvent
	if err := json.NewDecoder(bytes.NewReader(trimmed)).Decode(&single); err == nil && (single.ID != "" || single.Subject != "") {
		return []graphEvent{single}, true
	}

	return nil, false
}

func stripMarkdownCodeFence(s string) string {
	if !strings.HasPrefix(s, "```") {
		return s
	}
	lines := strings.Split(s, "\n")
	if len(lines) >= 2 && strings.HasPrefix(strings.TrimSpace(lines[len(lines)-1]), "```") {
		return strings.TrimSpace(strings.Join(lines[1:len(lines)-1], "\n"))
	}
	return s
}
