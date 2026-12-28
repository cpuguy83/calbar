//go:build darwin

package main

import (
	"bufio"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type controlServer struct {
	listener net.Listener
	path     string
}

func controlSocketPath() (string, error) {
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("get cache dir: %w", err)
	}
	return filepath.Join(cacheDir, "calbar", "control.sock"), nil
}

func startControlServer(app *App) (*controlServer, error) {
	sockPath, err := controlSocketPath()
	if err != nil {
		return nil, err
	}
	return startControlServerAt(app, sockPath)
}

func startControlServerAt(app *App, sockPath string) (*controlServer, error) {
	if err := os.MkdirAll(filepath.Dir(sockPath), 0o700); err != nil {
		return nil, fmt.Errorf("create control socket dir: %w", err)
	}

	// If an existing socket responds, another CalBar instance is already running.
	if conn, err := net.DialTimeout("unix", sockPath, 200*time.Millisecond); err == nil {
		conn.Close()
		return nil, fmt.Errorf("calbar is already running (%s)", sockPath)
	}
	_ = os.Remove(sockPath)

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return nil, fmt.Errorf("listen control socket: %w", err)
	}
	_ = os.Chmod(sockPath, 0o600)

	srv := &controlServer{listener: ln, path: sockPath}
	go srv.serve(app)
	return srv, nil
}

func (s *controlServer) serve(app *App) {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			slog.Debug("control socket accept failed", "error", err)
			continue
		}
		go s.handleConn(app, conn)
	}
}

func (s *controlServer) handleConn(app *App, conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))

	reader := bufio.NewReader(conn)
	line, err := reader.ReadString('\n')
	if err != nil && line == "" {
		return
	}
	cmd := strings.TrimSpace(line)
	switch cmd {
	case "show":
		app.ui.Show()
	case "hide":
		app.ui.Hide()
	case "toggle":
		app.ui.Toggle()
	case "search":
		app.ui.Search()
	case "sync":
		app.triggerSync()
	case "reload":
		app.Reload()
	case "quit":
		app.Quit()
	default:
		_, _ = fmt.Fprintf(conn, "err unknown command %q\n", cmd)
		return
	}
	_, _ = fmt.Fprintln(conn, "ok")
}

func (s *controlServer) Close() {
	if s == nil {
		return
	}
	if s.listener != nil {
		_ = s.listener.Close()
	}
	if s.path != "" {
		_ = os.Remove(s.path)
	}
}

func sendControlCommand(command string) error {
	if _, ok := controlCommandMethods[command]; !ok {
		return fmt.Errorf("unknown command %q", command)
	}
	sockPath, err := controlSocketPath()
	if err != nil {
		return err
	}
	return sendControlCommandAt(sockPath, command)
}

func sendControlCommandAt(sockPath, command string) error {
	conn, err := net.DialTimeout("unix", sockPath, time.Second)
	if err != nil {
		return fmt.Errorf("connect to running calbar: %w", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))

	if _, err := fmt.Fprintf(conn, "%s\n", command); err != nil {
		return fmt.Errorf("send %s command: %w", command, err)
	}
	resp, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return fmt.Errorf("read %s response: %w", command, err)
	}
	resp = strings.TrimSpace(resp)
	if resp != "ok" {
		return fmt.Errorf("command %s failed: %s", command, resp)
	}
	return nil
}

// activateExistingInstance checks if CalBar is already running and asks it to
// show its UI (for example when launching CalBar.app from Spotlight/Finder).
func activateExistingInstance() bool {
	sockPath, err := controlSocketPath()
	if err != nil {
		return false
	}
	if err := sendControlCommandAt(sockPath, "show"); err != nil {
		return false
	}
	slog.Info("calbar already running, showed existing instance")
	return true
}
