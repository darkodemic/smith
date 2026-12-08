package sandbox

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"strconv"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/darkodemic/smith/internal/ops"
)

// startSSHServer runs a minimal SSH server that accepts no authentication
// method, like the sandbox sshd does for an unknown key.
func startSSHServer(t *testing.T) (port int, hostKey ssh.PublicKey) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) {
			return nil, ops.New(ops.CategoryUnauthorized, "no keys accepted")
		},
	}
	cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				if sc, chans, reqs, err := ssh.NewServerConn(c, cfg); err == nil {
					go ssh.DiscardRequests(reqs)
					for ch := range chans {
						_ = ch.Reject(ssh.Prohibited, "test server")
					}
					_ = sc.Close()
				}
			}()
		}
	}()
	_, p, _ := net.SplitHostPort(ln.Addr().String())
	port, _ = strconv.Atoi(p)
	return port, signer.PublicKey()
}

func TestSSHHandshakeDecidesByPinnedKeyNotByErrorText(t *testing.T) {
	port, hostKey := startSSHServer(t)
	if err := sshHandshake(context.Background(), port, hostKey); err != nil {
		t.Fatalf("pinned key must verify even though authentication is refused: %v", err)
	}
	other, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherPub, _ := ssh.NewPublicKey(other)
	err = sshHandshake(context.Background(), port, otherPub)
	if ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("foreign host key must be a policy error, got %v", err)
	}
	// Nothing listening: a plain transport error, retried by the caller.
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, p, _ := net.SplitHostPort(free.Addr().String())
	_ = free.Close()
	closed, _ := strconv.Atoi(p)
	if err := sshHandshake(context.Background(), closed, hostKey); err == nil || ops.CategoryOf(err) == ops.CategoryPolicy {
		t.Fatalf("closed port must be a retryable error, got %v", err)
	}
}
