package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/AzureAD/microsoft-authentication-library-for-go/apps/cache"
	"github.com/AzureAD/microsoft-authentication-library-for-go/apps/public"
)

// BrowserAuth provides authentication via MSAL interactive browser auth.
// This is used as a fallback when the broker is not available.
type BrowserAuth struct {
	client      public.Client
	clientID    string
	authority   string
	redirectURI string
	scopes      []string
	openURL     func(string) error

	mu          sync.Mutex
	cachedToken *Token
	account     public.Account
}

// BrowserAuthOption configures a BrowserAuth client.
type BrowserAuthOption func(*BrowserAuth)

// WithOpenURL overrides how interactive browser authentication opens URLs.
func WithOpenURL(fn func(string) error) BrowserAuthOption {
	return func(b *BrowserAuth) {
		b.openURL = fn
	}
}

// WithAuthority overrides the Entra authority URL (for example, a tenant-specific authority).
func WithAuthority(authority string) BrowserAuthOption {
	return func(b *BrowserAuth) {
		if authority != "" {
			b.authority = authority
		}
	}
}

// WithRedirectURI sets the loopback redirect URI (for example, http://localhost:8400/).
func WithRedirectURI(redirectURI string) BrowserAuthOption {
	return func(b *BrowserAuth) {
		if redirectURI != "" {
			b.redirectURI = redirectURI
		}
	}
}

// NewBrowserAuth creates a new interactive browser auth client.
func NewBrowserAuth(clientID string, scopes []string, opts ...BrowserAuthOption) (*BrowserAuth, error) {
	if clientID == "" {
		clientID = DefaultBrowserClientID
	}
	if len(scopes) == 0 {
		scopes = []string{DefaultGraphScope}
	}

	b := &BrowserAuth{
		clientID:  clientID,
		authority: DefaultAuthority,
		scopes:    scopes,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(b)
		}
	}

	// Set up cache file
	cacheFile, err := getCacheFilePath()
	if err != nil {
		slog.Warn("could not determine cache file path", "error", err)
	}

	var msalOpts []public.Option
	msalOpts = append(msalOpts, public.WithAuthority(b.authority))

	if cacheFile != "" {
		accessor := &tokenCacheAccessor{path: cacheFile}
		msalOpts = append(msalOpts, public.WithCache(accessor))
	}

	client, err := public.New(clientID, msalOpts...)
	if err != nil {
		return nil, fmt.Errorf("create MSAL client: %w", err)
	}
	b.client = client

	return b, nil
}

// GetToken acquires an access token, using cached token if valid.
func (b *BrowserAuth) GetToken(ctx context.Context) (*Token, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	// Return cached token if still valid
	if b.cachedToken != nil && time.Now().Add(5*time.Minute).Before(b.cachedToken.ExpiresOn) {
		return b.cachedToken, nil
	}

	// Try to get accounts from cache
	accounts, err := b.client.Accounts(ctx)
	if err != nil {
		slog.Debug("could not get cached accounts", "error", err)
	}

	// Try silent auth with cached accounts
	for _, acct := range accounts {
		result, err := b.client.AcquireTokenSilent(ctx, b.scopes, public.WithSilentAccount(acct))
		if err == nil {
			b.account = acct
			b.cachedToken = &Token{
				AccessToken: result.AccessToken,
				ExpiresOn:   result.ExpiresOn,
				AccountID:   acct.HomeAccountID,
			}
			return b.cachedToken, nil
		}
		slog.Debug("silent auth failed for account", "account", acct.PreferredUsername, "error", err)
	}

	// Fall back to interactive browser auth.
	slog.Info("no cached credentials, starting interactive browser auth")
	token, err := b.acquireTokenInteractive(ctx)
	if err != nil {
		return nil, err
	}

	b.cachedToken = token
	return token, nil
}

// acquireTokenInteractive performs browser-based interactive auth.
func (b *BrowserAuth) acquireTokenInteractive(ctx context.Context) (*Token, error) {
	var opts []public.AcquireInteractiveOption
	if b.redirectURI != "" {
		opts = append(opts, public.WithRedirectURI(b.redirectURI))
	}
	if b.openURL != nil {
		opts = append(opts, public.WithOpenURL(b.openURL))
	}
	result, err := b.client.AcquireTokenInteractive(ctx, b.scopes, opts...)
	if err != nil {
		return nil, fmt.Errorf("interactive browser auth: %w", err)
	}

	b.account = result.Account

	return &Token{
		AccessToken: result.AccessToken,
		ExpiresOn:   result.ExpiresOn,
		AccountID:   result.Account.HomeAccountID,
	}, nil
}

// Close is a no-op for browser auth.
func (b *BrowserAuth) Close() error {
	return nil
}

// tokenCacheAccessor implements cache.ExportReplace for MSAL token caching.
type tokenCacheAccessor struct {
	path string
}

func (t *tokenCacheAccessor) Replace(ctx context.Context, cache cache.Unmarshaler, hints cache.ReplaceHints) error {
	data, err := os.ReadFile(t.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return cache.Unmarshal(data)
}

func (t *tokenCacheAccessor) Export(ctx context.Context, cache cache.Marshaler, hints cache.ExportHints) error {
	data, err := cache.Marshal()
	if err != nil {
		return err
	}

	// Ensure directory exists
	dir := filepath.Dir(t.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	return os.WriteFile(t.path, data, 0o600)
}

// getCacheFilePath returns the path for the token cache file.
func getCacheFilePath() (string, error) {
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cacheDir, "calbar", "msal_token_cache.json"), nil
}
