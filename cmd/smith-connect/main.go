// Command smith-connect is the in-image half of the ingress relay
// (ADR-0001). The host-side relay execs it inside the sandbox runtime as the
// sandbox user; it connects to the sandbox sshd on the container loopback
// and pipes bytes between the connection and its stdio. It refuses any
// destination that is not loopback so it can never be turned into a generic
// tunnel out of the runtime.
package main

import (
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"sync"
	"time"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout io.Writer, stderr io.Writer) int {
	if len(args) != 2 {
		fmt.Fprintln(stderr, "usage: smith-connect HOST PORT")
		return 2
	}
	host, portStr := args[0], args[1]
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		fmt.Fprintf(stderr, "smith-connect: destination %q is not a loopback address\n", host)
		return 2
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		fmt.Fprintf(stderr, "smith-connect: invalid port %q\n", portStr)
		return 2
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, portStr), 5*time.Second) //nolint:gosec // G704: the URL is a configured or discovered endpoint, validated before use
	if err != nil {
		fmt.Fprintf(stderr, "smith-connect: dial failed: %v\n", err)
		return 1
	}
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		_ = conn.Close()
		fmt.Fprintln(stderr, "smith-connect: unexpected connection type")
		return 1
	}
	return relay(tcp, stdin, stdout)
}

// relay copies stdin to the connection and the connection to stdout. EOF on
// stdin becomes a TCP half-close so that sshd sees a clean shutdown; EOF from
// the connection ends the process.
func relay(conn *net.TCPConn, stdin io.Reader, stdout io.Writer) int {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(conn, stdin)
		_ = conn.CloseWrite()
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(stdout, conn)
		if c, ok := stdout.(io.Closer); ok {
			_ = c.Close()
		}
		// Once the server side is done, stop reading stdin as well.
		_ = conn.SetReadDeadline(time.Now())
	}()
	wg.Wait()
	_ = conn.Close()
	return 0
}
