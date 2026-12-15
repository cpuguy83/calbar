package calendar

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cpuguy83/calbar/internal/auth"
)

type staticTokenProvider struct {
	token string
}

func (p staticTokenProvider) GetToken(context.Context) (*auth.Token, error) {
	return &auth.Token{AccessToken: p.token, ExpiresOn: time.Now().Add(time.Hour)}, nil
}

func (p staticTokenProvider) Close() error { return nil }

func TestA365SourceFetch_JSONAndSSEResponses(t *testing.T) {
	for _, useSSE := range []bool{false, true} {
		name := "json"
		if useSSE {
			name = "sse"
		}
		t.Run(name, func(t *testing.T) {
			var toolCalled atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get("Authorization"); got != "Bearer test-token" {
					t.Errorf("Authorization = %q, want Bearer test-token", got)
				}
				var req struct {
					ID     any            `json:"id"`
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Fatalf("decode request: %v", err)
				}

				writeRPC := func(result any) {
					respJSON, _ := json.Marshal(map[string]any{
						"jsonrpc": "2.0",
						"id":      req.ID,
						"result":  result,
					})
					if useSSE {
						w.Header().Set("Content-Type", "text/event-stream")
						fmt.Fprintf(w, "event: message\ndata: %s\n\n", respJSON)
					} else {
						w.Header().Set("Content-Type", "application/json")
						_, _ = w.Write(respJSON)
					}
				}

				switch req.Method {
				case "initialize":
					w.Header().Set("Mcp-Session-Id", "sess-123")
					writeRPC(map[string]any{"protocolVersion": a365MCPProtocolVersion})
				case "notifications/initialized":
					w.WriteHeader(http.StatusAccepted)
				case "tools/list":
					if got := r.Header.Get("Mcp-Session-Id"); got != "sess-123" {
						t.Errorf("Mcp-Session-Id = %q, want sess-123", got)
					}
					writeRPC(map[string]any{
						"tools": []map[string]any{
							{"name": "CreateEvent"},
							{
								"name": "ListCalendarView",
								"inputSchema": map[string]any{
									"properties": map[string]any{
										"userIdentifier": map[string]any{"type": "string"},
										"startDateTime":  map[string]any{"type": "string"},
										"endDateTime":    map[string]any{"type": "string"},
										"timeZone":       map[string]any{"type": "string"},
										"orderby":        map[string]any{"type": "string"},
									},
								},
							},
						},
					})
				case "tools/call":
					toolCalled.Store(true)
					if req.Params["name"] != "ListCalendarView" {
						t.Errorf("tool name = %v, want ListCalendarView", req.Params["name"])
					}
					args, _ := req.Params["arguments"].(map[string]any)
					if args["userIdentifier"] != "me" {
						t.Errorf("userIdentifier = %v, want me", args["userIdentifier"])
					}
					eventsJSON := "Calendar view retrieved successfully.\n" + `{"value":[
						{"id":"e1","subject":"Standup","start":{"dateTime":"2026-12-15T09:00:00","timeZone":"Pacific Standard Time"},"end":{"dateTime":"2026-12-15T09:30:00","timeZone":"Pacific Standard Time"},"onlineMeeting":{"joinUrl":"https://teams.microsoft.com/l/meetup-join/abc"},"isReminderOn":true,"reminderMinutesBeforeStart":10},
						{"id":"e2","subject":"Cancelled","isCancelled":true,"start":{"dateTime":"2026-12-15T10:00:00","timeZone":"UTC"},"end":{"dateTime":"2026-12-15T11:00:00","timeZone":"UTC"}}
					]}`
					writeRPC(map[string]any{
						"content": []map[string]any{
							{"type": "text", "text": eventsJSON},
							{"type": "text", "text": "CorrelationId: 00000000-0000-0000-0000-000000000000"},
						},
					})
				default:
					t.Errorf("unexpected method: %s", req.Method)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer srv.Close()

			src := NewA365Source(A365Config{
				Name:     "Work (A365)",
				Endpoint: srv.URL,
				ClientID: "test-client",
			})
			src.auth = staticTokenProvider{token: "test-token"}

			events, err := src.Fetch(context.Background(), time.Now().Add(48*time.Hour))
			if err != nil {
				t.Fatalf("Fetch() error = %v", err)
			}
			if !toolCalled.Load() {
				t.Fatal("expected ListCalendarView tool to be called")
			}
			if len(events) != 1 {
				t.Fatalf("len(events) = %d, want 1", len(events))
			}
			ev := events[0]
			if ev.Summary != "Standup" {
				t.Fatalf("Summary = %q, want Standup", ev.Summary)
			}
			// 2026-12-15 09:00 PST == 17:00 UTC
			wantStart := time.Date(2026, 12, 15, 17, 0, 0, 0, time.UTC)
			if !ev.Start.Equal(wantStart) {
				t.Fatalf("Start = %s, want %s", ev.Start, wantStart)
			}
			if ev.Meeting.URL != "https://teams.microsoft.com/l/meetup-join/abc" {
				t.Fatalf("Meeting.URL = %q", ev.Meeting.URL)
			}
		})
	}
}

func TestA365SourceDefaults(t *testing.T) {
	src := NewA365Source(A365Config{Name: "Work"})
	if src.cfg.ClientID != DefaultA365ClientID {
		t.Fatalf("ClientID = %q, want %q", src.cfg.ClientID, DefaultA365ClientID)
	}
	if src.cfg.Endpoint != DefaultA365CalendarEndpoint {
		t.Fatalf("Endpoint = %q, want %q", src.cfg.Endpoint, DefaultA365CalendarEndpoint)
	}
	if len(src.cfg.Scopes) != 1 || src.cfg.Scopes[0] != DefaultA365Scope {
		t.Fatalf("Scopes = %v, want [%s]", src.cfg.Scopes, DefaultA365Scope)
	}
}

func TestParseGraphDateTime_HandlesOffsetsAndWindowsTZ(t *testing.T) {
	got, err := parseGraphDateTime(graphDateTime{DateTime: "2026-12-15T09:00:00-08:00"})
	if err != nil {
		t.Fatalf("parse RFC3339 error: %v", err)
	}
	want := time.Date(2026, 12, 15, 17, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("got %s, want %s", got, want)
	}

	gotWin, err := parseGraphDateTime(graphDateTime{DateTime: "2026-12-15T09:00:00.0000000", TimeZone: "Pacific Standard Time"})
	if err != nil {
		t.Fatalf("parse Windows TZ error: %v", err)
	}
	if !gotWin.Equal(want) {
		t.Fatalf("got %s, want %s", gotWin, want)
	}
}
