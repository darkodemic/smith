package main

import (
	"bytes"
	"io"
	"net"
	"strconv"
	"testing"
	"time"
)

func TestRejectsNonLoopback(t *testing.T) {
	var errOut bytes.Buffer
	if code := run([]string{"10.0.0.5", "2222"}, bytes.NewReader(nil), io.Discard, &errOut); code != 2 {
		t.Fatalf("exit %d, want 2: %s", code, errOut.String())
	}
	if code := run([]string{"127.0.0.1", "70000"}, bytes.NewReader(nil), io.Discard, &errOut); code != 2 {
		t.Fatalf("bad port exit %d", code)
	}
	if code := run([]string{"127.0.0.1"}, bytes.NewReader(nil), io.Discard, &errOut); code != 2 {
		t.Fatalf("usage exit %d", code)
	}
}

func TestRelayEchoesAndHalfCloses(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		// Echo until the client half-closes, then reply with a trailer.
		data, _ := io.ReadAll(c)
		_, _ = c.Write(append(data, []byte("|done")...))
	}()
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	var out bytes.Buffer
	done := make(chan int, 1)
	go func() { done <- run([]string{"127.0.0.1", port}, bytes.NewReader([]byte("hello")), &out, io.Discard) }()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("relay did not finish")
	}
	if out.String() != "hello|done" {
		t.Fatalf("out = %q", out.String())
	}
}

func TestDialFailure(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	_ = l.Close()
	var errOut bytes.Buffer
	if code := run([]string{"127.0.0.1", port}, bytes.NewReader(nil), io.Discard, &errOut); code != 1 {
		t.Fatalf("exit %d, want 1: %s", code, errOut.String())
	}
}
