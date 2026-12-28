package node

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/libp2p/go-libp2p/core/peer"

	"ghostchat/internal/roomkey"
)

// Invite is what one member sends another: "room@peerID/check".
//
//   - room:   the room name
//   - peerID: the inviter, dialed first as a shortcut
//   - check:  3 hex digits derived from the passphrase, so a typo in the
//     passphrase is caught immediately
//
// It holds no secret: the passphrase is still needed, and should be sent
// through a different channel.
type Invite struct {
	Room  string
	Peer  peer.ID // may be empty
	Check string  // may be empty
}

func (i Invite) String() string {
	s := i.Room
	if i.Peer != "" {
		s += "@" + i.Peer.String()
		if i.Check != "" {
			s += "/" + i.Check
		}
	}
	return s
}

// FormatInvite renders an invite for this room and inviter.
func FormatInvite(room string, id peer.ID, check string) string {
	return Invite{Room: room, Peer: id, Check: check}.String()
}

var checkRE = regexp.MustCompile(`^[0-9a-f]{3}$`)

// ParseInvite accepts "room@peerID/check", "room@peerID", or a bare room
// name. It forgives the things that happen when text is pasted from a chat
// app: surrounding spaces, quotes, angle brackets, and a trailing period.
func ParseInvite(s string) (Invite, error) {
	// Peel off quotes, brackets and punctuation in any order, e.g. `"…".`
	for {
		t := strings.TrimRight(strings.Trim(strings.TrimSpace(s), "\"'`<>“”‘’()[] "), ".,;:!?")
		if t == s {
			break
		}
		s = t
	}
	if s == "" {
		return Invite{}, fmt.Errorf("the invite is empty")
	}
	r, rest, hasPeer := strings.Cut(s, "@")
	room, err := roomkey.NormalizeRoom(r)
	if err != nil {
		return Invite{}, fmt.Errorf("that doesn't look like a GhostChat invite (expected something like family@12D3KooW…/a3f)")
	}
	inv := Invite{Room: room}
	if !hasPeer {
		return inv, nil
	}
	p, check, _ := strings.Cut(strings.TrimSpace(rest), "/")
	if inv.Peer, err = peer.Decode(p); err != nil {
		return Invite{}, fmt.Errorf("the invite looks cut off or mistyped; ask for it again and paste the whole thing")
	}
	check = strings.ToLower(strings.TrimSpace(check))
	if check != "" && !checkRE.MatchString(check) {
		return Invite{}, fmt.Errorf("the invite's ending %q looks mistyped; paste the whole invite again", check)
	}
	inv.Check = check
	return inv, nil
}
