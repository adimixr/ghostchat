package main

import (
	"bufio"
	"regexp"
	"strings"
	"testing"

	"ghostchat/internal/identity"
	"ghostchat/internal/node"
	"ghostchat/internal/roomkey"
)

// script feeds answers to the guided questions, visible and hidden alike.
func script(t *testing.T, answers ...string) {
	t.Helper()
	oldIn, oldHidden := stdin, askHidden
	stdin = bufio.NewReader(strings.NewReader(strings.Join(answers, "\n") + "\n"))
	askHidden = func(string) (string, error) { return readLine() }
	t.Cleanup(func() { stdin, askHidden = oldIn, oldHidden })
}

func TestJoinCatchesWrongPassphrase(t *testing.T) {
	k, _ := roomkey.Derive("family", "the right passphrase")
	id, _ := identity.Ephemeral()
	invite := node.FormatInvite(k.Room, id.PeerID, k.Check)

	script(t,
		"not an invite at all!", // rejected, asked again
		`"`+invite+`".`,         // pasted with quotes and a period
		"the wrong passphrase",  // caught by the invite check
		"the right passphrase",
		"Bob",
	)
	o := chatOpts{interactive: true}
	if err := fillIn(&o, false); err != nil {
		t.Fatal(err)
	}
	if o.keys == nil || o.keys.Check != k.Check || o.secret != "the right passphrase" || o.nick != "Bob" || o.invite.Peer != id.PeerID {
		t.Fatalf("got %+v", o)
	}
}

func TestStartWithAllDefaults(t *testing.T) {
	script(t, "", "", "") // room, name, accept suggested passphrase
	o := chatOpts{interactive: true}
	if err := fillIn(&o, true); err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[a-z]+-[a-z]+$`).MatchString(o.room) {
		t.Fatalf("default room %q", o.room)
	}
	if !o.suggestedSecret || o.keys == nil || o.nick == "" {
		t.Fatalf("got %+v", o)
	}
}

func TestStartWithOwnPassphrase(t *testing.T) {
	script(t,
		"Our Room!",  // invalid character: asked again
		"Our Room",   // spaces become dashes
		"Al",         // name
		"2",          // make up my own
		"first try",  // ...
		"second try", // mismatch: asked again
		"a long and memorable phrase",
		"a long and memorable phrase",
	)
	o := chatOpts{interactive: true}
	if err := fillIn(&o, true); err != nil {
		t.Fatal(err)
	}
	if o.room != "our-room" || o.nick != "Al" || o.secret != "a long and memorable phrase" || o.suggestedSecret {
		t.Fatalf("got %+v", o)
	}
}

func TestNonInteractiveExplainsWhatIsMissing(t *testing.T) {
	o := chatOpts{}
	err := fillIn(&o, false)
	if err == nil || !strings.Contains(err.Error(), "ghostchat join INVITE") {
		t.Fatalf("got %v", err)
	}
	k, _ := roomkey.Derive("family", "right")
	id, _ := identity.Ephemeral()
	inv, _ := node.ParseInvite(node.FormatInvite(k.Room, id.PeerID, k.Check))
	o = chatOpts{invite: inv, secret: "wrong", nick: "x"}
	if err := fillIn(&o, false); err == nil || !strings.Contains(err.Error(), "doesn't match") {
		t.Fatalf("wrong passphrase not caught: %v", err)
	}
}
