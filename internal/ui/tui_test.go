package ui

import (
	"context"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"ghostchat/internal/identity"
	"ghostchat/internal/node"
	"ghostchat/internal/roomkey"
)

func testNode(t *testing.T) *node.Node {
	t.Helper()
	k, err := roomkey.Derive("midnight-crew", "render test passphrase")
	if err != nil {
		t.Fatal(err)
	}
	id, _ := identity.Ephemeral()
	n, err := node.New(context.Background(), node.Config{
		Keys: k, Identity: id, Nick: "alice", LANOnly: true, NoLAN: true,
		ListenAddrs: []string{"/ip4/127.0.0.1/tcp/0"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.Close() })
	return n
}

func TestTUIRenders(t *testing.T) {
	n := testNode(t)
	n.Notice("You are in #midnight-crew as alice.")
	n.Send("a message that is long enough to need wrapping across more than one line of the chat pane")

	m := newModel(n, Options{Creator: true})
	for _, size := range [][2]int{{110, 30}, {60, 24}, {30, 10}} {
		mm, _ := m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		m = mm.(*model)
		m.refresh()
		m.vp.GotoTop()
		view := m.View()
		t.Logf("%dx%d:\n%s", size[0], size[1], view)
		plain := ansi.Strip(view)
		wants := []string{"GhostChat", "› "}
		if size[0] >= 60 {
			wants = append(wants, "Waiting for others to join", "waiting to send")
			if size[0] >= 90 {
				wants = append(wants, n.Invite()) // whole invite on one line
			}
		}
		for _, want := range wants {
			if !strings.Contains(strings.Join(strings.Fields(plain), " "), want) && !strings.Contains(plain, want) {
				t.Errorf("%dx%d view missing %q", size[0], size[1], want)
			}
		}
		lines := strings.Split(view, "\n")
		if len(lines) > size[1] {
			t.Errorf("%dx%d view is %d lines tall", size[0], size[1], len(lines))
		}
		for i, l := range lines {
			if w := ansi.StringWidth(l); w > size[0] {
				t.Errorf("%dx%d line %d is %d columns wide", size[0], size[1], i, w)
			}
		}
	}
}

func TestLeavingNeedsTwoCtrlC(t *testing.T) {
	m := newModel(testNode(t), Options{})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	isQuit := func(cmd tea.Cmd) bool {
		if cmd == nil {
			return false
		}
		_, ok := cmd().(tea.QuitMsg)
		return ok
	}
	if _, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEsc}); isQuit(cmd) {
		t.Fatal("Esc must not leave (it would erase the chat)")
	}
	if _, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC}); isQuit(cmd) {
		t.Fatal("one Ctrl+C must not leave")
	}
	if !strings.Contains(ansi.Strip(m.View()), "Press Ctrl+C again") {
		t.Fatal("no warning after the first Ctrl+C")
	}
	if _, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC}); !isQuit(cmd) {
		t.Fatal("second Ctrl+C should leave")
	}
}

func TestCommands(t *testing.T) {
	n := testNode(t)
	if out, quit := runCommand(n, "/name Sam"); quit || n.Nick() != "Sam" || !strings.Contains(out[0], "Sam") {
		t.Fatalf("/name failed: %v", out)
	}
	if out, _ := runCommand(n, "/name"); !strings.Contains(out[0], "/name") {
		t.Fatalf("/name without a name should explain usage: %v", out)
	}
	if out, _ := runCommand(n, "/people"); !strings.Contains(out[0], "Nobody") {
		t.Fatalf("/people: %v", out)
	}
	if out, _ := runCommand(n, "/status"); !strings.Contains(strings.Join(out, "\n"), "local-network-only") {
		t.Fatalf("/status: %v", out)
	}
	if out, _ := runCommand(n, "/bogus"); !strings.Contains(out[0], "/help") {
		t.Fatalf("unknown command: %v", out)
	}
	if _, quit := runCommand(n, "/quit"); !quit {
		t.Fatal("/quit did not quit")
	}
}
