package node

import (
	"context"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/multiformats/go-multiaddr"
	"google.golang.org/protobuf/encoding/protowire"

	"ghostchat/internal/identity"
	"ghostchat/internal/lora"
	"ghostchat/internal/roomkey"
	"ghostchat/internal/wire"
)

var (
	keysOnce          sync.Once
	roomKeys, badKeys *roomkey.Keys
)

func keys(t *testing.T) (*roomkey.Keys, *roomkey.Keys) {
	keysOnce.Do(func() {
		roomKeys, _ = roomkey.Derive("test-room", "four random words here")
		badKeys, _ = roomkey.Derive("test-room", "a guessed passphrase")
	})
	return roomKeys, badKeys
}

func newTestNode(t *testing.T, k *roomkey.Keys, nick string, radio *lora.Radio) *Node {
	t.Helper()
	id, err := identity.Ephemeral()
	if err != nil {
		t.Fatal(err)
	}
	n, err := New(context.Background(), Config{
		Keys: k, Identity: id, Nick: nick, LANOnly: true, NoLAN: true, LoRa: radio,
		// Loopback only: no firewall prompts, nothing leaves the machine.
		ListenAddrs: []string{"/ip4/127.0.0.1/tcp/0", "/ip4/127.0.0.1/udp/0/quic-v1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.Close() })
	return n
}

// link tells a about b's addresses, as a LAN beacon or DHT lookup would.
func link(a, b *Node) { a.discovered(b.ID(), b.host.Addrs(), true) }

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func find(n *Node, body string) (Line, bool) {
	for _, l := range n.History() {
		if !l.System && l.Body == body {
			return l, true
		}
	}
	return Line{}, false
}

func online(n *Node, id interface{ String() string }) bool {
	for _, p := range n.Peers() {
		if p.ID.String() == id.String() && p.Online {
			return true
		}
	}
	return false
}

func TestDeliveryAckAndMultiHopForwarding(t *testing.T) {
	k, _ := keys(t)
	a := newTestNode(t, k, "alice", nil)
	b := newTestNode(t, k, "bob", nil)
	c := newTestNode(t, k, "carol", nil)
	// Topology a — b — c: alice and carol never connect directly.
	link(b, a)
	link(b, c)
	waitFor(t, "b online with a and c", func() bool { return online(b, a.ID()) && online(b, c.ID()) })
	waitFor(t, "a sees b", func() bool { return online(a, b.ID()) })

	if _, err := a.Send("hello from alice"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "carol receives via bob", func() bool { _, ok := find(c, "hello from alice"); return ok })
	l, _ := find(c, "hello from alice")
	if l.Nick != "alice" || l.From != a.ID() || l.Mine {
		t.Fatalf("bad attribution: %+v", l)
	}
	if l.Via != TLAN {
		t.Fatalf("loopback should classify as LAN, got %q", l.Via)
	}
	waitFor(t, "alice gets an ack", func() bool { l, _ := find(a, "hello from alice"); return l.Acks >= 1 })

	c.Send("hi alice, carol here")
	waitFor(t, "alice receives carol's reply", func() bool { _, ok := find(a, "hi alice, carol here"); return ok })

	// Exactly one copy despite flooding.
	count := 0
	for _, l := range c.History() {
		if l.Body == "hello from alice" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("duplicate delivery: %d copies", count)
	}
}

func TestOfflineQueueFlushesOnReconnect(t *testing.T) {
	k, _ := keys(t)
	a := newTestNode(t, k, "alice", nil)
	a.Send("written while alone")
	if q := a.Status().Queued; q != 1 {
		t.Fatalf("queued = %d, want 1", q)
	}

	b := newTestNode(t, k, "bob", nil)
	link(b, a)
	waitFor(t, "queued message reaches bob", func() bool { _, ok := find(b, "written while alone"); return ok })
	waitFor(t, "queue drains", func() bool { return a.Status().Queued == 0 })

	// Bob drops off, alice writes, bob comes back: delivered by sync.
	b.Close()
	waitFor(t, "alice notices bob left", func() bool { return !online(a, b.ID()) })
	a.Send("second while bob is away")
	b2 := newTestNode(t, k, "bob", nil)
	link(b2, a)
	waitFor(t, "second message synced", func() bool { _, ok := find(b2, "second while bob is away"); return ok })
}

func TestWrongPassphraseCannotJoinOrRead(t *testing.T) {
	k, bad := keys(t)
	a := newTestNode(t, k, "alice", nil)
	m := newTestNode(t, bad, "mallory", nil)
	a.Send("the secret plan")
	link(m, a) // mallory knows alice's address and dials her
	link(a, m) // and alice even dials mallory back
	time.Sleep(4 * time.Second)

	if _, ok := find(m, "the secret plan"); ok {
		t.Fatal("wrong passphrase read a message")
	}
	if len(a.Peers()) != 0 || len(m.Peers()) != 0 {
		t.Fatalf("non-member accepted: a=%v m=%v", a.Peers(), m.Peers())
	}
	a.mu.Lock()
	ps := a.peers[m.ID()]
	backoff := ps != nil && ps.backoff == notMemberWait
	a.mu.Unlock()
	if !backoff {
		t.Fatal("alice should stop redialing a non-member")
	}
}

func TestBeaconOnlyOpensForRoomMembers(t *testing.T) {
	k, bad := keys(t)
	a := newTestNode(t, k, "alice", nil)
	b := newTestNode(t, k, "bob", nil)
	m := newTestNode(t, bad, "mallory", nil)
	pkt := a.beaconPacket()
	pub, q, tcp, err := b.parseBeacon(pkt)
	if err != nil || !pub.Equal(a.selfPub) || q == 0 || tcp == 0 {
		t.Fatalf("member could not read beacon: %v q=%d tcp=%d", err, q, tcp)
	}
	if _, _, _, err := m.parseBeacon(pkt); err == nil {
		t.Fatal("outsider read a beacon")
	}
	if strings.Contains(string(pkt), a.ID().String()) {
		t.Fatal("peer ID visible in beacon")
	}
}

// ---------------------------------------------------------------- LoRa

// air simulates a LoRa mesh: whatever one fake device transmits, every other
// device receives, wrapped the way Meshtastic firmware delivers it.
func air(t *testing.T, count int) []*lora.Radio {
	t.Helper()
	radios := make([]*lora.Radio, count)
	devs := make([]net.Conn, count)
	locks := make([]sync.Mutex, count)
	for i := range radios {
		host, dev := net.Pipe()
		radios[i], devs[i] = lora.New(host, lora.Options{}), dev
	}
	for i := range devs {
		go func(i int) {
			wake := make([]byte, 32)
			if _, err := io.ReadFull(devs[i], wake); err != nil {
				return
			}
			d := lora.NewDeframer(devs[i])
			for {
				pb, err := d.Next()
				if err != nil {
					return
				}
				num, _, l := protowire.ConsumeTag(pb)
				if num != 1 { // want_config / heartbeat
					continue
				}
				mp, _ := protowire.ConsumeBytes(pb[l:])
				from := protowire.AppendBytes(protowire.AppendTag(nil, 2, protowire.BytesType), mp)
				for j := range devs {
					if j != i {
						go func(j int) {
							locks[j].Lock()
							defer locks[j].Unlock()
							devs[j].Write(lora.Frame(from))
						}(j)
					}
				}
			}
		}(i)
	}
	for _, r := range radios {
		if err := r.Start(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	return radios
}

func TestLoRaOnlyAndBridge(t *testing.T) {
	k, _ := keys(t)
	radios := air(t, 2)
	ipOnly := newTestNode(t, k, "ipalice", nil)
	bridge := newTestNode(t, k, "gateway", radios[0])
	field := newTestNode(t, k, "fieldbob", radios[1]) // radio only, never on IP
	link(bridge, ipOnly)
	waitFor(t, "bridge online with ipalice", func() bool { return online(bridge, ipOnly.ID()) })

	// Radio-only member -> LoRa -> bridge -> IP.
	field.Send("radio check")
	waitFor(t, "bridge hears radio", func() bool { _, ok := find(bridge, "radio check"); return ok })
	if l, _ := find(bridge, "radio check"); l.Via != TLoRa || l.Nick != "fieldbob" {
		t.Fatalf("bad LoRa line: %+v", l)
	}
	waitFor(t, "IP member gets radio message", func() bool { _, ok := find(ipOnly, "radio check"); return ok })
	waitFor(t, "bridge lists fieldbob as LORA", func() bool {
		for _, p := range bridge.Peers() {
			if p.ID == field.ID() && p.Transport == TLoRa {
				return true
			}
		}
		return false
	})

	// IP member -> bridge -> LoRa -> radio-only member.
	ipOnly.Send("copy that")
	waitFor(t, "radio member gets IP message", func() bool { _, ok := find(field, "copy that"); return ok })

	// Too long for one LoRa packet: sent over IP only, with a notice.
	long := strings.Repeat("x", 150)
	bridge.Send(long)
	waitFor(t, "long message over IP", func() bool { _, ok := find(ipOnly, long); return ok })
	notice := false
	for _, l := range bridge.History() {
		if l.System && strings.Contains(l.Body, "too long for radio") {
			notice = true
		}
	}
	if !notice {
		t.Fatal("no notice for oversize LoRa message")
	}
	time.Sleep(500 * time.Millisecond)
	if _, ok := find(field, long); ok {
		t.Fatal("oversize message should not reach LoRa")
	}
}

// Two members who cannot reach each other directly meet through a relay,
// the fallback for CGNAT / symmetric NAT / phone hotspots.
func TestRelayedSession(t *testing.T) {
	k, _ := keys(t)
	rid, _ := identity.Ephemeral()
	relayHost, err := libp2p.New(
		libp2p.Identity(rid.P2P),
		libp2p.ListenAddrStrings("/ip4/127.0.0.1/tcp/0"),
		libp2p.EnableRelayService(),
		libp2p.ForceReachabilityPublic(),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { relayHost.Close() })
	relayInfo := peer.AddrInfo{ID: relayHost.ID(), Addrs: relayHost.Addrs()}

	mk := func(nick string) *Node {
		id, _ := identity.Ephemeral()
		n, err := New(context.Background(), Config{
			Keys: k, Identity: id, Nick: nick, NoLAN: true, NoUPnP: true, ForceRelay: true,
			Relays:      []peer.AddrInfo{relayInfo},
			Bootstrap:   []peer.AddrInfo{}, // no public DHT in tests
			ListenAddrs: []string{"/ip4/127.0.0.1/tcp/0"},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { n.Close() })
		return n
	}
	a, b := mk("alice"), mk("bob")

	// go-libp2p only advertises circuit addresses for relays with public IPs,
	// so on loopback build alice's relayed address by hand. The relay still
	// refuses to connect bob unless alice holds a reservation.
	circuit, err := multiaddr.NewMultiaddr(relayHost.Addrs()[0].String() + "/p2p/" + relayHost.ID().String() + "/p2p-circuit")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "bob reaches alice via relay", func() bool {
		b.discovered(a.ID(), []multiaddr.Multiaddr{circuit}, true) // bob knows only the relayed address
		return online(b, a.ID())
	})
	for _, p := range b.Peers() {
		if p.ID == a.ID() && p.Transport != TRelay {
			t.Fatalf("expected RELAY, got %s", p.Transport)
		}
	}
	a.Send("through the relay")
	waitFor(t, "message crosses the relay", func() bool { _, ok := find(b, "through the relay"); return ok })
	waitFor(t, "ack crosses back", func() bool { l, _ := find(a, "through the relay"); return l.Acks == 1 })
}

func TestInvite(t *testing.T) {
	k, bad := keys(t)
	id, _ := identity.Ephemeral()
	s := FormatInvite(k.Room, id.PeerID, k.Check)
	if !strings.HasSuffix(s, "/"+k.Check) || len(k.Check) != 3 {
		t.Fatalf("invite %q lacks the passphrase check", s)
	}
	// Pasted from a chat app: quotes, spaces, trailing period.
	for _, pasted := range []string{s, "  " + s + "  ", `"` + s + `"`, s + ".", "<" + s + ">", `"` + s + `".`, "(" + s + ")!"} {
		inv, err := ParseInvite(pasted)
		if err != nil || inv.Room != k.Room || inv.Peer != id.PeerID || inv.Check != k.Check {
			t.Fatalf("%q -> %+v %v", pasted, inv, err)
		}
	}
	if k.Check == bad.Check {
		t.Skip("1-in-4096 check collision between the two test passphrases")
	}
	if inv, _ := ParseInvite(s); inv.Check == bad.Check {
		t.Fatal("wrong passphrase would pass the invite check")
	}
	// Older invites without a check, and bare room names, still work.
	if inv, err := ParseInvite(k.Room + "@" + id.PeerID.String()); err != nil || inv.Check != "" || inv.Peer != id.PeerID {
		t.Fatalf("invite without check: %+v %v", inv, err)
	}
	if inv, err := ParseInvite("Just-A-Room"); err != nil || inv.Room != "just-a-room" || inv.Peer != "" {
		t.Fatalf("bare room: %+v %v", inv, err)
	}
	for _, broken := range []string{"room@not-a-peer-id", "", "room@" + id.PeerID.String() + "/zz9", "has space@x"} {
		if _, err := ParseInvite(broken); err == nil {
			t.Fatalf("accepted broken invite %q", broken)
		}
	}
}

// The README promises nickname+message up to 89 bytes fit one LoRa packet.
func TestLoRaBudget(t *testing.T) {
	k, _ := keys(t)
	id, _ := identity.Ephemeral()
	size := func(nick, body string) int {
		m, err := wire.NewMessage(id.Priv, k.RoomID, nick, body)
		if err != nil {
			t.Fatal(err)
		}
		return len(k.Seal(m.Encode()))
	}
	if s := size("alice", strings.Repeat("x", 89-5)); s > lora.MaxPayload {
		t.Fatalf("89 bytes of text sealed to %d > %d", s, lora.MaxPayload)
	}
	if s := size("alice", strings.Repeat("x", 90-5)); s <= lora.MaxPayload {
		t.Fatalf("90 bytes of text should not fit, sealed to %d", s)
	}
}
