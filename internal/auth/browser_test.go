package auth

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestNewBrowserAuthDefaults(t *testing.T) {
	b, err := NewBrowserAuth("", nil)
	if err != nil {
		t.Fatalf("NewBrowserAuth() error = %v", err)
	}

	if b.clientID != DefaultBrowserClientID {
		t.Fatalf("NewBrowserAuth() clientID = %q, want %q", b.clientID, DefaultBrowserClientID)
	}
	wantScopes := []string{DefaultGraphScope}
	if !slices.Equal(b.scopes, wantScopes) {
		t.Fatalf("NewBrowserAuth() scopes = %v, want %v", b.scopes, wantScopes)
	}
}

func TestNewBrowserAuthExplicitScopes(t *testing.T) {
	wantScopes := []string{"Calendars.Read"}
	b, err := NewBrowserAuth("", wantScopes)
	if err != nil {
		t.Fatalf("NewBrowserAuth() error = %v", err)
	}

	if !slices.Equal(b.scopes, wantScopes) {
		t.Fatalf("NewBrowserAuth() scopes = %v, want %v", b.scopes, wantScopes)
	}
}

func TestNewBrowserAuthWithOpenURL(t *testing.T) {
	var calledURL string
	b, err := NewBrowserAuth("", nil,
		WithAuthority("https://login.microsoftonline.com/organizations"),
		WithRedirectURI("http://localhost:8400/"),
		WithOpenURL(func(url string) error {
			calledURL = url
			return nil
		}),
	)
	if err != nil {
		t.Fatalf("NewBrowserAuth() error = %v", err)
	}
	if b.authority != "https://login.microsoftonline.com/organizations" {
		t.Fatalf("NewBrowserAuth() authority = %q", b.authority)
	}
	if b.redirectURI != "http://localhost:8400/" {
		t.Fatalf("NewBrowserAuth() redirectURI = %q", b.redirectURI)
	}
	if b.openURL == nil {
		t.Fatal("NewBrowserAuth() openURL = nil, want non-nil")
	}
	if err := b.openURL("https://example.com"); err != nil {
		t.Fatalf("openURL() error = %v", err)
	}
	if calledURL != "https://example.com" {
		t.Fatalf("openURL() called with %q, want %q", calledURL, "https://example.com")
	}
}

func TestStripClientAccessTokens(t *testing.T) {
	input := []byte(`{
		"AccessToken": {
			"k1": {"client_id": "client-a", "secret": "old-a"},
			"k2": {"client_id": "client-b", "secret": "keep-b"}
		},
		"RefreshToken": {
			"r1": {"client_id": "client-a", "secret": "rt-a"}
		},
		"Account": {
			"a1": {"home_account_id": "acct-1"}
		}
	}`)

	out, err := stripClientAccessTokens(input, "CLIENT-A")
	if err != nil {
		t.Fatalf("stripClientAccessTokens() error = %v", err)
	}

	var parsed struct {
		AccessToken  map[string]map[string]string `json:"AccessToken"`
		RefreshToken map[string]map[string]string `json:"RefreshToken"`
		Account      map[string]map[string]string `json:"Account"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("unmarshal stripped cache: %v", err)
	}

	if _, ok := parsed.AccessToken["k1"]; ok {
		t.Fatal("expected client-a access token to be stripped")
	}
	if _, ok := parsed.AccessToken["k2"]; !ok {
		t.Fatal("expected client-b access token to be preserved")
	}
	if _, ok := parsed.RefreshToken["r1"]; !ok {
		t.Fatal("expected refresh token to be preserved")
	}
	if _, ok := parsed.Account["a1"]; !ok {
		t.Fatal("expected account entry to be preserved")
	}
}
