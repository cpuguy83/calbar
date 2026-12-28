//go:build !linux && !darwin

package links

import "fmt"

// Open opens a URL in the default browser.
func Open(url string) error {
	return fmt.Errorf("opening URLs is not implemented on this platform")
}

// OpenWithBrowser opens a URL in the configured browser.
func OpenWithBrowser(url, browser string) error {
	return Open(url)
}

// OpenPath opens a local path using the desktop's default handler.
func OpenPath(path string) error {
	return fmt.Errorf("opening paths is not implemented on this platform")
}
