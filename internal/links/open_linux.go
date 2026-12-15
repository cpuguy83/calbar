//go:build linux

package links

import (
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Open opens a URL in the default browser using xdg-open.
func Open(url string) error {
	return exec.Command("xdg-open", url).Start()
}

// OpenWithBrowser opens a URL using the configured browser command,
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

	path, err := exec.LookPath(browser)
	if err != nil {
		slog.Warn("configured browser unavailable, falling back to default", "browser", browser, "error", err)
		return Open(url)
	}
	if err := exec.Command(path, url).Start(); err != nil {
		slog.Warn("configured browser failed to start, falling back to default", "browser", browser, "error", err)
		return Open(url)
	}
	return nil
}

// OpenPath opens a local path using the desktop's default handler.
func OpenPath(path string) error {
	return exec.Command("xdg-open", path).Start()
}
