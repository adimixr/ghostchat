package ui

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"ghostchat/internal/identity"
	"ghostchat/internal/node"
	"ghostchat/internal/roomkey"
)

// Ctrl+C must end plain mode even while stdin is still open.
func TestPlainExitsOnCancel(t *testing.T) {
	k, _ := roomkey.Derive("plain-room", "plain test passphrase")
	id, _ := identity.Ephemeral()
	n, err := node.New(context.Background(), node.Config{
		Keys: k, Identity: id, Nick: "alice", LANOnly: true, NoLAN: true,
		ListenAddrs: []string{"/ip4/127.0.0.1/tcp/0"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()

	stdin, w := io.Pipe() // never closed
	defer w.Close()
	var out bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- RunPlain(ctx, n, stdin, &out) }()

	w.Write([]byte("hello plain\n/nick ghost\n"))
	time.Sleep(300 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("RunPlain ignored cancellation")
	}
	if s := out.String(); !strings.Contains(s, "you: hello plain") || !strings.Contains(s, "You are now called ghost") {
		t.Fatalf("unexpected output:\n%s", s)
	}
}
