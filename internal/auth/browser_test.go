package auth

import (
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
