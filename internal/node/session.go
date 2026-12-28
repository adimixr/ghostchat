package node

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/multiformats/go-multiaddr"
	manet "github.com/multiformats/go-multiaddr/net"

	"ghostchat/internal/identity"
	"ghostchat/internal/roomkey"
	"ghostchat/internal/wire"
)

const (
	handshakeTimeout = 25 * time.Second
	writeTimeout     = 30 * time.Second
	sendQueue        = 1024
	maxSealedFrame   = wire.MaxFrameLen + roomkey.Overhead
)

// session is one authenticated stream to one room member.
type session struct {
	n         *Node
	peer      peer.ID
	stream    network.Stream
	transport Transport
	outbound  bool
	started   time.Time

	out       chan []byte
	done      chan struct{}
	closeOnce sync.Once
}

func (s *session) send(frame []byte) {
	select {
	case s.out <- frame:
	case <-s.done:
	default:
		s.close() // peer is not draining; drop the session and resync later
	}
}

func (s *session) close() {
	s.closeOnce.Do(func() {
		close(s.done)
		_ = s.stream.Reset()
	})
}

func writeFrame(w io.Writer, frame []byte) error {
	var hdr [binary.MaxVarintLen64]byte
	k := binary.PutUvarint(hdr[:], uint64(len(frame)))
	if _, err := w.Write(append(hdr[:k:k], frame...)); err != nil {
		return err
	}
	return nil
}

func readFrame(r *bufio.Reader) ([]byte, error) {
	l, err := binary.ReadUvarint(r)
	if err != nil {
		return nil, err
	}
	if l == 0 || l > maxSealedFrame {
		return nil, fmt.Errorf("bad frame length %d", l)
	}
	buf := make([]byte, l)
	_, err = io.ReadFull(r, buf)
	return buf, err
}

func (n *Node) hello(to peer.ID) ([]byte, error) {
	toPub, err := identity.PubKeyFromPeerID(to)
	if err != nil {
		return nil, err
	}
	n.mu.Lock()
	h := &wire.Hello{From: n.selfPub, To: toPub, TS: time.Now(), Nick: n.nick}
	start := len(n.seenOrder) - wire.MaxHaveIDs
	if start < 0 {
		start = 0
	}
	h.Have = append(h.Have, n.seenOrder[start:]...)
	n.mu.Unlock()
	return n.keys.Seal(h.Encode()), nil
}

var errNotMember = errors.New("peer could not prove room membership")

// runSession performs the handshake and then pumps frames until the stream
// dies. The dialer speaks first; the listener stays silent until the dialer
// has proven it knows the passphrase, so strangers learn nothing.
func (n *Node) runSession(st network.Stream, outbound bool, ready chan<- struct{}) {
	signal := func() {
		if ready != nil {
			close(ready)
			ready = nil
		}
	}
	defer signal()
	remote := st.Conn().RemotePeer()
	remotePub, err := identity.PubKeyFromPeerID(remote)
	if err != nil {
		_ = st.Reset()
		return
	}
	br := bufio.NewReader(st)
	_ = st.SetDeadline(time.Now().Add(handshakeTimeout))

	sendHello := func() error {
		f, err := n.hello(remote)
		if err != nil {
			return err
		}
		return writeFrame(st, f)
	}
	if outbound {
		if err := sendHello(); err != nil {
			n.dialFailed(remote, false)
			_ = st.Reset()
			return
		}
	}
	theirs, err := n.readHello(br, remote, remotePub)
	if err != nil {
		n.dialFailed(remote, errors.Is(err, errNotMember))
		_ = st.Reset()
		return
	}
	if !outbound {
		if err := sendHello(); err != nil {
			_ = st.Reset()
			return
		}
	}
	_ = st.SetDeadline(time.Time{})

	s := &session{
		n: n, peer: remote, stream: st, outbound: outbound, started: time.Now(),
		transport: classifyConn(st.Conn()),
		out:       make(chan []byte, sendQueue),
		done:      make(chan struct{}),
	}
	first := n.register(s, theirs.Nick)
	signal()

	// Sync: send recent messages the peer does not list in its Have set.
	have := make(map[wire.MsgID]bool, len(theirs.Have))
	for _, id := range theirs.Have {
		have[id] = true
	}
	n.mu.Lock()
	cutoff := time.Now().Add(-syncWindow)
	var backlog [][]byte
	for _, e := range n.hist {
		if e.line.System || e.plain == nil || have[e.line.ID] || e.line.TS.Before(cutoff) {
			continue
		}
		backlog = append(backlog, e.plain)
	}
	if len(backlog) > wire.MaxHaveIDs {
		backlog = backlog[len(backlog)-wire.MaxHaveIDs:]
	}
	n.mu.Unlock()
	for _, p := range backlog {
		s.send(n.keys.Seal(p))
	}

	if first {
		n.sys(fmt.Sprintf("%s joined (%s).", theirs.Nick, s.transport.Label()))
	}
	go s.writeLoop()
	s.readLoop(br)
	n.unregister(s)
}

func (n *Node) readHello(br *bufio.Reader, remote peer.ID, remotePub []byte) (*wire.Hello, error) {
	f, err := readFrame(br)
	if err != nil {
		return nil, err
	}
	plain, err := n.keys.Open(f)
	if err != nil {
		return nil, errNotMember
	}
	v, err := wire.Decode(plain)
	if err != nil {
		return nil, errNotMember
	}
	h, ok := v.(*wire.Hello)
	if !ok || !bytes.Equal(h.From, remotePub) || !bytes.Equal(h.To, n.selfPub) {
		return nil, errNotMember
	}
	if h.Nick == "" {
		h.Nick = "peer-" + identity.Short(remote)
	}
	return h, nil
}

func (s *session) writeLoop() {
	for {
		select {
		case <-s.done:
			return
		case f := <-s.out:
			_ = s.stream.SetWriteDeadline(time.Now().Add(writeTimeout))
			if err := writeFrame(s.stream, f); err != nil {
				s.close()
				return
			}
		}
	}
}

func (s *session) readLoop(br *bufio.Reader) {
	defer s.close()
	n := s.n
	for {
		f, err := readFrame(br)
		if err != nil {
			return
		}
		plain, err := n.keys.Open(f)
		if err != nil {
			return // a member never sends undecryptable frames
		}
		v, err := wire.Decode(plain)
		if err != nil {
			continue
		}
		switch m := v.(type) {
		case *wire.Message:
			ack := &wire.Ack{ID: m.ID}
			s.send(n.keys.Seal(ack.Encode()))
			n.receive(m, plain, f, s.peer, s.transport)
		case *wire.Ack:
			n.receiveAck(m.ID, s.peer)
		}
	}
}

// register adds a live session; it reports whether it is the peer's first.
func (n *Node) register(s *session, nick string) bool {
	n.mu.Lock()
	p := n.peerLocked(s.peer)
	first := len(p.sessions) == 0
	p.sessions[s] = struct{}{}
	p.member, p.dialable = true, true
	p.nick = nick
	p.lastSeen = time.Now()
	p.backoff = dialMinWait
	n.mu.Unlock()
	n.host.ConnManager().Protect(s.peer, "ghostchat")
	n.notify()
	return first
}

func (n *Node) unregister(s *session) {
	n.mu.Lock()
	p := n.peers[s.peer]
	last := false
	nick := ""
	if p != nil {
		delete(p.sessions, s)
		last = len(p.sessions) == 0
		nick = p.nick
		p.lastSeen = time.Now()
		p.nextDial = time.Now().Add(time.Second)
	}
	n.mu.Unlock()
	if last {
		n.host.ConnManager().Unprotect(s.peer, "ghostchat")
		if n.ctx.Err() == nil {
			n.sys(fmt.Sprintf("%s left or lost connection. If they come back, they reconnect automatically.", nick))
		}
	}
	n.notify()
}

// dialFailed backs off redialing; peers that fail the membership check are
// probably in another room (or stale DHT records), so wait much longer.
func (n *Node) dialFailed(id peer.ID, notMember bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	p := n.peers[id]
	if p == nil {
		return
	}
	if notMember {
		p.backoff = notMemberWait
	} else {
		p.backoff *= 2
		if p.backoff > dialMaxWait {
			p.backoff = dialMaxWait
		}
	}
	p.nextDial = time.Now().Add(p.backoff)
}

// maintainLoop dials known peers that have no session and moves relayed
// sessions onto direct connections once hole punching succeeds.
func (n *Node) maintainLoop() {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-n.ctx.Done():
			return
		case <-t.C:
		}
		now := time.Now()
		var dial, upgrade []peer.ID
		n.mu.Lock()
		for id, p := range n.peers {
			if p.dialing || !p.dialable {
				continue
			}
			if len(p.sessions) == 0 {
				if now.After(p.nextDial) {
					p.dialing = true
					dial = append(dial, id)
				}
				continue
			}
			if bestTransport(p) == TRelay && now.Sub(p.upgradedAt) > 20*time.Second && n.hasUnlimitedConn(id) {
				p.dialing, p.upgradedAt = true, now
				upgrade = append(upgrade, id)
			}
		}
		n.mu.Unlock()
		for _, id := range dial {
			go n.dial(id, false)
		}
		for _, id := range upgrade {
			go n.dial(id, true)
		}
	}
}

func (n *Node) hasUnlimitedConn(id peer.ID) bool {
	for _, c := range n.host.Network().ConnsToPeer(id) {
		if t := classifyConn(c); t == TDirect || t == TLAN {
			return true
		}
	}
	return false
}

func (n *Node) dial(id peer.ID, upgrade bool) {
	defer func() {
		n.mu.Lock()
		if p := n.peers[id]; p != nil {
			p.dialing = false
		}
		n.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(n.ctx, 45*time.Second)
	defer cancel()
	if !upgrade {
		if err := n.host.Connect(ctx, peer.AddrInfo{ID: id}); err != nil {
			n.dialFailed(id, false)
			return
		}
	}
	// On an upgrade, NewStream prefers the direct connection that hole
	// punching just opened; the relayed session is closed once this one is up.
	st, err := n.host.NewStream(network.WithAllowLimitedConn(ctx, "ghostchat"), id, ProtocolID)
	if err != nil {
		n.dialFailed(id, false)
		return
	}
	if upgrade && classifyConn(st.Conn()) == TRelay {
		_ = st.Reset()
		return
	}
	if upgrade {
		go n.closeRelayedAfter(id, 5*time.Second)
	}
	ready := make(chan struct{})
	go n.runSession(st, true, ready)
	select {
	case <-ready:
	case <-ctx.Done():
	}
}

func (n *Node) closeRelayedAfter(id peer.ID, d time.Duration) {
	select {
	case <-n.ctx.Done():
		return
	case <-time.After(d):
	}
	n.mu.Lock()
	var old []*session
	if p := n.peers[id]; p != nil && bestTransport(p) != TRelay {
		for s := range p.sessions {
			if s.transport == TRelay {
				old = append(old, s)
			}
		}
	}
	n.mu.Unlock()
	for _, s := range old {
		s.close()
	}
	if len(old) > 0 {
		n.sys(fmt.Sprintf("Your connection to %s is now direct (faster).", n.nickOf(id)))
	}
}

// classifyConn labels a connection RELAY, LAN or DIRECT.
func classifyConn(c network.Conn) Transport {
	if c == nil {
		return TNone
	}
	ra := c.RemoteMultiaddr()
	if c.Stat().Limited || isRelayAddr(ra) {
		return TRelay
	}
	if manet.IsPrivateAddr(ra) || manet.IsIPLoopback(ra) || isLinkLocal(ra) {
		return TLAN
	}
	return TDirect
}

func isRelayAddr(a multiaddr.Multiaddr) bool {
	_, err := a.ValueForProtocol(multiaddr.P_CIRCUIT)
	return err == nil
}

func isLinkLocal(a multiaddr.Multiaddr) bool {
	ip, err := manet.ToIP(a)
	return err == nil && (ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast())
}
