//go:build darwin

package links

import (
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Open opens a URL in the default browser.
func Open(url string) error {
	return exec.Command("open", url).Start()
}

// OpenWithBrowser opens a URL using the configured browser app or command,
// falling back to the default browser if the configured browser is unavailable.
func OpenWithBrowser(url, browser string) error {
	browser = strings.TrimSpace(browser)
	if browser == "" {
		return Open(url)
	}
	if strings.HasPrefix(browser, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			browser = filepath.Join(home, browser[2:])
		}
	}

	if err := openWithConfiguredBrowser(url, browser); err != nil {
		slog.Warn("configured browser unavailable, falling back to default", "browser", browser, "error", err)
		return Open(url)
	}
	return nil
}

func openWithConfiguredBrowser(url, browser string) error {
	// Direct executable path (non-.app bundle).
	if filepath.IsAbs(browser) && !strings.HasSuffix(browser, ".app") {
		if info, err := os.Stat(browser); err == nil && !info.IsDir() {
			return exec.Command(browser, url).Start()
		}
	}

	// Standard macOS app name or .app bundle path.
	if err := exec.Command("open", "-a", browser, url).Run(); err == nil {
		return nil
	} else if path, lookErr := exec.LookPath(browser); lookErr == nil {
		return exec.Command(path, url).Start()
	} else {
		return err
	}
}

// OpenPath opens a local path using the desktop's default handler.
func OpenPath(path string) error {
	return exec.Command("open", path).Start()
}
