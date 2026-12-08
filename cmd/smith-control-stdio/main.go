// Command smith-control-stdio is the fixed SSH forced command for the
// smith-operator account. It accepts exactly one literal request
// (SSH_ORIGINAL_COMMAND must equal the configured literal), connects to the
// smithd control socket and relays framed lines between the SSH stdio pair
// and the socket. It never evaluates a shell, never parses the requests it
// relays, and bounds line size and idle time. smithd authorizes the relay
// through SO_PEERCRED, so the relay's own account is the remote principal.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// DefaultConfigPath is the root-owned relay configuration.
const DefaultConfigPath = "/etc/smith/control-relay.json"

// Config is the relay configuration.
type Config struct {
	RequestLiteral     string `json:"request_literal"`
	ControlSocket      string `json:"control_socket"`
	MaxLineBytes       int    `json:"max_line_bytes"`
	IdleTimeoutSeconds int    `json:"idle_timeout_seconds"`
}

func defaults() Config {
	return Config{RequestLiteral: "smith-rpc", ControlSocket: "/run/smith/control.sock", MaxLineBytes: 1 << 20, IdleTimeoutSeconds: 300}
}

func loadConfig(path string) (Config, error) {
	cfg := defaults()
	if path == "" {
		return cfg, nil
	}
	data, err := os.ReadFile(filepath.Clean(path)) //nolint:gosec // G703: the path is built from validated components, not taken from the request as given
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && path == DefaultConfigPath {
			return cfg, nil
		}
		return cfg, fmt.Errorf("relay config unreadable: %w", err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("relay config does not parse: %w", err)
	}
	if cfg.RequestLiteral == "" || !filepath.IsAbs(cfg.ControlSocket) || cfg.MaxLineBytes <= 0 || cfg.IdleTimeoutSeconds <= 0 {
		return cfg, errors.New("relay config is incomplete")
	}
	return cfg, nil
}

func main() {
	cfgPath := os.Getenv("SMITH_CONTROL_RELAY_CONFIG")
	if cfgPath == "" {
		cfgPath = DefaultConfigPath
	}
	os.Exit(run(cfgPath, os.Getenv("SSH_ORIGINAL_COMMAND"), os.Stdin, os.Stdout, os.Stderr))
}

func run(cfgPath, original string, stdin io.Reader, stdout io.Writer, stderr io.Writer) int {
	cfg, err := loadConfig(cfgPath)
	if err != nil {
		fmt.Fprintf(stderr, "smith-control-stdio: %v\n", err)
		return 1
	}
	if original != cfg.RequestLiteral {
		fmt.Fprintf(stderr, "smith-control-stdio: this account accepts only the %q request\n", cfg.RequestLiteral)
		return 1
	}
	conn, err := net.DialTimeout("unix", cfg.ControlSocket, 5*time.Second)
	if err != nil {
		fmt.Fprintf(stderr, "smith-control-stdio: smithd is not reachable: %v\n", err)
		return 1
	}
	defer func() { _ = conn.Close() }()
	return relay(conn, stdin, stdout, stderr, cfg.MaxLineBytes, time.Duration(cfg.IdleTimeoutSeconds)*time.Second)
}

// relay pumps lines in both directions, enforcing the size bound on the
// client side (server responses are trusted to respect the same bound).
func relay(conn net.Conn, stdin io.Reader, stdout io.Writer, stderr io.Writer, maxLine int, idle time.Duration) int {
	var wg sync.WaitGroup
	wg.Add(2)
	status := 0
	var statusMu sync.Mutex
	fail := func(code int, msg string) {
		statusMu.Lock()
		if status == 0 {
			status = code
			fmt.Fprintf(stderr, "smith-control-stdio: %s\n", msg)
		}
		statusMu.Unlock()
	}
	go func() {
		defer wg.Done()
		reader := bufio.NewReaderSize(stdin, 64<<10)
		for {
			line, err := readBounded(reader, maxLine)
			if err != nil {
				if !errors.Is(err, io.EOF) {
					fail(1, err.Error())
				}
				break
			}
			_ = conn.SetWriteDeadline(time.Now().Add(idle))
			if _, err := conn.Write(append(line, '\n')); err != nil {
				fail(1, "control socket write failed")
				break
			}
		}
		if uc, ok := conn.(*net.UnixConn); ok {
			_ = uc.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		reader := bufio.NewReaderSize(conn, 64<<10)
		for {
			_ = conn.SetReadDeadline(time.Now().Add(idle))
			line, err := readBounded(reader, maxLine)
			if err != nil {
				if !errors.Is(err, io.EOF) {
					fail(1, "control socket read failed: "+err.Error())
				}
				break
			}
			if _, err := stdout.Write(append(line, '\n')); err != nil {
				break
			}
		}
		_ = conn.Close()
		// The daemon side is gone (smithd restarted, or the idle timeout
		// hit). Closing stdout gives the remote client its EOF at once;
		// without it the client would wait on a stream nobody writes to
		// until the SSH session itself ended. sshd then closes stdin, which
		// ends the other goroutine.
		if c, ok := stdout.(io.Closer); ok {
			_ = c.Close()
		}
	}()
	wg.Wait()
	return status
}

func readBounded(r *bufio.Reader, maxLine int) ([]byte, error) {
	var buf []byte
	for {
		chunk, isPrefix, err := r.ReadLine()
		if err != nil {
			return nil, err
		}
		buf = append(buf, chunk...)
		if len(buf) > maxLine {
			return nil, fmt.Errorf("line exceeds %d bytes", maxLine)
		}
		if !isPrefix {
			return buf, nil
		}
	}
}
