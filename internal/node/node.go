// Package node is GhostChat's engine: one libp2p host, a room, and the
// transports that carry it (direct/relayed internet, LAN, LoRa).
//
// Delivery model: every message is flooded to every room peer this node has a
// session with; peers dedupe by message ID. History lives only in RAM. When a
// session opens, both sides swap the IDs they have and send what the other is
// missing, which is how messages written while offline get delivered later.
package node

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	dht "github.com/libp2p/go-libp2p-kad-dht"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"
	"github.com/multiformats/go-multiaddr"

	"ghostchat/internal/identity"
	"ghostchat/internal/lora"
	"ghostchat/internal/roomkey"
	"ghostchat/internal/wire"
)

// ProtocolID is the libp2p stream protocol for room sessions.
const ProtocolID = protocol.ID("/ghostchat/1.0.0")

const (
	maxHistory    = 1000
	maxSeen       = 4096
	syncWindow    = 24 * time.Hour
	loraFresh     = 15 * time.Minute
	dialMinWait   = 2 * time.Second
	dialMaxWait   = 60 * time.Second
	notMemberWait = 10 * time.Minute
)

// Transport says how a peer is currently reached.
type Transport string

const (
	TDirect Transport = "DIRECT"
	TRelay  Transport = "RELAY"
	TLAN    Transport = "LAN"
	TLoRa   Transport = "LORA"
	TNone   Transport = ""
)

// Label is how the transport is described to people.
func (t Transport) Label() string {
	switch t {
	case TDirect:
		return "direct"
	case TRelay:
		return "via relay"
	case TLAN:
		return "same network"
	case TLoRa:
		return "radio"
	}
	return "offline"
}

// loraOverhead is what encryption, IDs and the signature add to the
// nickname and text of a message: a LoRa packet has room for
// lora.MaxPayload - loraOverhead bytes of nickname plus message.
const loraOverhead = 144

// Config describes one node.
type Config struct {
	Keys     *roomkey.Keys
	Identity *identity.Identity
	Nick     string

	// InvitePeer, if set, is dialed straight away (from "room@peerID").
	InvitePeer peer.ID

	ListenPort  int      // 0 picks random ports
	ListenAddrs []string // overrides ListenPort entirely (tests)

	LANOnly    bool // never touch the internet: no DHT, no relays
	NoLAN      bool // disable LAN beacons
	BeaconPort int  // UDP port for LAN beacons (default 47474)
	ForceRelay bool // assume we are behind NAT and get relay addresses at once
	NoUPnP     bool // never ask the router to open ports

	Relays    []peer.AddrInfo // static relays (see "ghostchat relay")
	Bootstrap []peer.AddrInfo // DHT bootstrap peers; nil = public IPFS bootstrappers

	LoRa *lora.Radio // optional Meshtastic radio
}

// Line is one entry in the chat log as the UI sees it.
type Line struct {
	Seq    uint64 // arrival order
	ID     wire.MsgID
	TS     time.Time
	From   peer.ID
	Nick   string
	Body   string
	Mine   bool
	System bool

	Acks   int       // own messages: distinct direct peers that confirmed receipt
	OnLoRa bool      // sent or received over LoRa
	Via    Transport // received messages: first transport it arrived on
}

// PeerInfo is a room member as the UI sees it.
type PeerInfo struct {
	ID        peer.ID
	Nick      string
	Online    bool
	Transport Transport
	LastSeen  time.Time
}

// Status summarises connectivity for the header bar.
type Status struct {
	ID           peer.ID
	Room         string
	Nick         string
	LANOnly      bool
	Online       bool // connected to the public internet (DHT peers)
	DHTPeers     int
	Reachability string // Public / Private / Unknown
	RelayAddrs   int
	LAN          string // "on", "off", or an error
	LoRa         string // "", device name, or an error
	Queued       int    // own messages nobody has confirmed yet
	Counts       map[Transport]int
}

type entry struct {
	line  Line
	plain []byte // encoded plaintext, re-sealed when syncing
	acks  map[peer.ID]struct{}
}

type peerState struct {
	id         peer.ID
	nick       string
	sessions   map[*session]struct{}
	member     bool // completed a handshake or spoke on LoRa: knows the passphrase
	dialable   bool // we have a network route hint for it
	lastSeen   time.Time
	lastLoRa   time.Time
	nextDial   time.Time
	backoff    time.Duration
	dialing    bool
	upgradedAt time.Time
}

// Node is a running GhostChat participant.
type Node struct {
	cfg     Config
	keys    *roomkey.Keys
	priv    ed25519.PrivateKey
	selfPub ed25519.PublicKey
	self    peer.ID

	host host.Host
	kad  *dht.IpfsDHT

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu        sync.Mutex
	nick      string
	hist      []*entry // sorted by TS
	byID      map[wire.MsgID]*entry
	seen      map[wire.MsgID]struct{}
	seenOrder []wire.MsgID
	seq       uint64
	peers     map[peer.ID]*peerState
	reach     network.Reachability
	lanState  string
	loraState string

	changed chan struct{}
}

// New builds the libp2p host and starts every enabled transport.
func New(ctx context.Context, cfg Config) (*Node, error) {
	if cfg.Keys == nil || cfg.Identity == nil {
		return nil, errors.New("node: Keys and Identity are required")
	}
	if cfg.BeaconPort == 0 {
		cfg.BeaconPort = DefaultBeaconPort
	}
	ctx, cancel := context.WithCancel(ctx)
	n := &Node{
		cfg:     cfg,
		keys:    cfg.Keys,
		priv:    cfg.Identity.Priv,
		selfPub: cfg.Identity.Priv.Public().(ed25519.PublicKey),
		self:    cfg.Identity.PeerID,
		ctx:     ctx,
		cancel:  cancel,
		nick:    cfg.Nick,
		byID:    map[wire.MsgID]*entry{},
		seen:    map[wire.MsgID]struct{}{},
		peers:   map[peer.ID]*peerState{},
		changed: make(chan struct{}, 1),
	}
	if n.nick == "" {
		n.nick = "anon-" + identity.Short(n.self)
	}

	h, kad, err := n.buildHost()
	if err != nil {
		cancel()
		return nil, err
	}
	n.host, n.kad = h, kad
	h.SetStreamHandler(ProtocolID, func(s network.Stream) { n.runSession(s, false, nil) })

	n.goLoop(n.maintainLoop)
	n.goLoop(n.eventLoop)
	if kad != nil {
		n.goLoop(n.bootstrapLoop)
		n.goLoop(n.advertiseLoop)
		n.goLoop(n.findLoop)
	}
	lan := "off"
	if !cfg.NoLAN {
		if err := n.startBeacon(); err != nil {
			lan = "error: " + err.Error()
			n.sys("Can't search the local network, so only internet connections will work (" + err.Error() + ").")
		} else {
			lan = "on"
		}
	}
	radio := ""
	if cfg.LoRa != nil {
		if radio = cfg.LoRa.Device; radio == "" {
			radio = "radio"
		}
	}
	n.mu.Lock() // background loops already read these via Status()
	n.lanState, n.loraState = lan, radio
	n.mu.Unlock()
	if cfg.LoRa != nil {
		n.goLoop(n.loraLoop)
	}
	if cfg.InvitePeer != "" && cfg.InvitePeer != n.self {
		n.discovered(cfg.InvitePeer, nil, true)
	}
	return n, nil
}

func (n *Node) goLoop(f func()) {
	n.wg.Add(1)
	go func() { defer n.wg.Done(); f() }()
}

// Close stops everything and drops the in-memory history.
func (n *Node) Close() error {
	n.cancel()
	n.mu.Lock()
	var all []*session
	for _, p := range n.peers {
		for s := range p.sessions {
			all = append(all, s)
		}
	}
	n.mu.Unlock()
	for _, s := range all {
		s.close()
	}
	if n.cfg.LoRa != nil {
		n.cfg.LoRa.Close()
	}
	var err error
	if n.kad != nil {
		err = n.kad.Close()
	}
	if e := n.host.Close(); e != nil {
		err = e
	}
	n.wg.Wait()
	n.ClearHistory()
	return err
}

// ---------------------------------------------------------------- public API

func (n *Node) ID() peer.ID              { return n.self }
func (n *Node) Host() host.Host          { return n.host }
func (n *Node) Changed() <-chan struct{} { return n.changed }
func (n *Node) Invite() string           { return FormatInvite(n.keys.Room, n.self, n.keys.Check) }

// Addrs returns this node's dialable addresses including /p2p/<id>.
func (n *Node) Addrs() []multiaddr.Multiaddr {
	info := peer.AddrInfo{ID: n.self, Addrs: n.host.Addrs()}
	out, _ := peer.AddrInfoToP2pAddrs(&info)
	return out
}

func (n *Node) Nick() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.nick
}

// SetNick changes the name shown on future messages.
func (n *Node) SetNick(nick string) error {
	if nick == "" || len(nick) > wire.MaxNick {
		return fmt.Errorf("nickname must be 1-%d bytes", wire.MaxNick)
	}
	n.mu.Lock()
	n.nick = nick
	n.mu.Unlock()
	n.notify()
	return nil
}

// Send signs, encrypts and floods a message. With no peers it stays queued in
// memory and is delivered by the next session's sync.
func (n *Node) Send(body string) (Line, error) {
	n.mu.Lock()
	nick := n.nick
	n.mu.Unlock()
	m, err := wire.NewMessage(n.priv, n.keys.RoomID, nick, body)
	if err != nil {
		return Line{}, err
	}
	plain := m.Encode()
	sealed := n.keys.Seal(plain)

	n.mu.Lock()
	e := n.addLocked(m, plain, n.self, true, TNone)
	targets := n.sessionsLocked("")
	n.mu.Unlock()

	for _, s := range targets {
		s.send(sealed)
	}
	if r := n.cfg.LoRa; r != nil {
		if len(sealed) > lora.MaxPayload {
			n.sys(fmt.Sprintf("That message is too long for radio (keep it under about %d characters with your name), so it was sent over the internet and Wi-Fi only.", LoRaTextLimit()))
		} else if err := r.Send(sealed); err != nil {
			n.sys("Couldn't send over radio: " + err.Error())
		} else {
			n.mu.Lock()
			e.line.OnLoRa = true
			n.mu.Unlock()
		}
	}
	n.notify()
	n.mu.Lock()
	defer n.mu.Unlock()
	return e.line, nil
}

// History returns the log sorted by timestamp.
func (n *Node) History() []Line {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make([]Line, len(n.hist))
	for i, e := range n.hist {
		out[i] = e.line
	}
	return out
}

// ClearHistory forgets all message contents. IDs are kept so peers cannot
// sync the same messages straight back.
func (n *Node) ClearHistory() {
	n.mu.Lock()
	for _, e := range n.hist {
		e.plain, e.line.Body = nil, ""
	}
	n.hist = nil
	n.byID = map[wire.MsgID]*entry{}
	n.mu.Unlock()
	n.notify()
}

// Peers lists room members, online first.
func (n *Node) Peers() []PeerInfo {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []PeerInfo
	now := time.Now()
	for _, p := range n.peers {
		if !p.member {
			continue
		}
		pi := PeerInfo{ID: p.id, Nick: p.nick, LastSeen: p.lastSeen}
		if t := bestTransport(p); t != TNone {
			pi.Online, pi.Transport = true, t
		} else if !p.lastLoRa.IsZero() && now.Sub(p.lastLoRa) < loraFresh {
			pi.Online, pi.Transport = true, TLoRa
		}
		out = append(out, pi)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Online != out[j].Online {
			return out[i].Online
		}
		return out[i].Nick < out[j].Nick
	})
	return out
}

// Status reports connectivity.
func (n *Node) Status() Status {
	st := Status{ID: n.self, Room: n.keys.Room, LANOnly: n.cfg.LANOnly, Counts: map[Transport]int{}}
	for _, p := range n.Peers() {
		if p.Online {
			st.Counts[p.Transport]++
		}
	}
	roomPeers := map[peer.ID]bool{}
	n.mu.Lock()
	st.Nick = n.nick
	st.LAN, st.LoRa = n.lanState, n.loraState
	st.Reachability = n.reach.String()
	for _, e := range n.hist {
		if e.line.Mine && e.line.Acks == 0 && !e.line.OnLoRa {
			st.Queued++
		}
	}
	for id, p := range n.peers {
		if len(p.sessions) > 0 {
			roomPeers[id] = true
		}
	}
	n.mu.Unlock()

	if n.kad != nil {
		st.DHTPeers = n.kad.RoutingTable().Size()
	}
	for _, c := range n.host.Network().Conns() {
		if roomPeers[c.RemotePeer()] {
			continue
		}
		if t := classifyConn(c); t == TDirect || t == TRelay {
			st.Online = true
			break
		}
	}
	for _, a := range n.host.Addrs() {
		if isRelayAddr(a) {
			st.RelayAddrs++
		}
	}
	return st
}

// Notice adds a local-only line to the log (never sent to anyone).
func (n *Node) Notice(text string) { n.sys(text) }

// LoRaTextLimit is how many bytes of nickname plus message fit one radio packet.
func LoRaTextLimit() int { return lora.MaxPayload - loraOverhead }

func (n *Node) nickOf(id peer.ID) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if p := n.peers[id]; p != nil {
		return p.nick
	}
	return "peer-" + identity.Short(id)
}

// ---------------------------------------------------------------- internals

func (n *Node) notify() {
	select {
	case n.changed <- struct{}{}:
	default:
	}
}

// sys appends a local, never-transmitted notice to the log.
func (n *Node) sys(text string) {
	n.mu.Lock()
	n.seq++
	// Millisecond precision, like message timestamps, so ties keep arrival order.
	e := &entry{line: Line{Seq: n.seq, TS: time.UnixMilli(time.Now().UnixMilli()), System: true, Body: text}}
	n.insertLocked(e)
	n.mu.Unlock()
	n.notify()
}

func (n *Node) insertLocked(e *entry) {
	i := sort.Search(len(n.hist), func(i int) bool { return n.hist[i].line.TS.After(e.line.TS) })
	n.hist = append(n.hist, nil)
	copy(n.hist[i+1:], n.hist[i:])
	n.hist[i] = e
	for len(n.hist) > maxHistory {
		old := n.hist[0]
		n.hist = n.hist[1:]
		if !old.line.System {
			delete(n.byID, old.line.ID)
		}
	}
}

func (n *Node) markSeenLocked(id wire.MsgID) {
	n.seen[id] = struct{}{}
	n.seenOrder = append(n.seenOrder, id)
	for len(n.seenOrder) > maxSeen {
		delete(n.seen, n.seenOrder[0])
		n.seenOrder = n.seenOrder[1:]
	}
}

func (n *Node) addLocked(m *wire.Message, plain []byte, from peer.ID, mine bool, via Transport) *entry {
	n.seq++
	e := &entry{
		line: Line{
			Seq: n.seq, ID: m.ID, TS: m.TS, From: from, Nick: m.Nick, Body: m.Body,
			Mine: mine, Via: via, OnLoRa: via == TLoRa,
		},
		plain: plain,
	}
	if mine {
		e.acks = map[peer.ID]struct{}{}
	}
	n.byID[m.ID] = e
	n.markSeenLocked(m.ID)
	n.insertLocked(e)
	return e
}

// sessionsLocked returns one live session per peer, skipping except.
func (n *Node) sessionsLocked(except peer.ID) []*session {
	var out []*session
	for id, p := range n.peers {
		if id == except {
			continue
		}
		var best *session
		for s := range p.sessions {
			if best == nil || rank(s.transport) > rank(best.transport) || (rank(s.transport) == rank(best.transport) && s.started.After(best.started)) {
				best = s
			}
		}
		if best != nil {
			out = append(out, best)
		}
	}
	return out
}

func rank(t Transport) int {
	switch t {
	case TLAN:
		return 3
	case TDirect:
		return 2
	case TRelay:
		return 1
	}
	return 0
}

func bestTransport(p *peerState) Transport {
	best := TNone
	for s := range p.sessions {
		if rank(s.transport) > rank(best) {
			best = s.transport
		}
	}
	return best
}

// receive handles a verified-decryptable message from any transport.
// sealed is forwarded as-is; src is the session peer ("" for LoRa).
func (n *Node) receive(m *wire.Message, plain, sealed []byte, src peer.ID, via Transport) {
	if !m.Verify(n.keys.RoomID) {
		return
	}
	author, err := identity.PeerIDFromPubKey(m.From)
	if err != nil {
		return
	}
	n.mu.Lock()
	if via == TLoRa && author != n.self {
		p := n.peerLocked(author)
		p.member, p.nick, p.lastLoRa, p.lastSeen = true, m.Nick, time.Now(), time.Now()
	}
	if src != "" {
		if p := n.peers[src]; p != nil {
			p.lastSeen = time.Now()
		}
	}
	if _, dup := n.seen[m.ID]; dup || author == n.self {
		n.mu.Unlock()
		n.notify()
		return
	}
	n.addLocked(m, plain, author, false, via)
	targets := n.sessionsLocked(src)
	n.mu.Unlock()

	for _, s := range targets {
		if s.peer != author {
			s.send(sealed)
		}
	}
	if r := n.cfg.LoRa; r != nil && via != TLoRa && len(sealed) <= lora.MaxPayload {
		_ = r.Send(sealed) // bridge IP -> LoRa for radio-only members
	}
	n.notify()
}

func (n *Node) receiveAck(id wire.MsgID, from peer.ID) {
	n.mu.Lock()
	e := n.byID[id]
	if e != nil && e.line.Mine {
		if _, ok := e.acks[from]; !ok {
			e.acks[from] = struct{}{}
			e.line.Acks = len(e.acks)
		}
	}
	n.mu.Unlock()
	n.notify()
}

// peerLocked returns (creating if needed) the state for id.
func (n *Node) peerLocked(id peer.ID) *peerState {
	p := n.peers[id]
	if p == nil {
		p = &peerState{id: id, sessions: map[*session]struct{}{}, backoff: dialMinWait}
		p.nick = "peer-" + identity.Short(id)
		n.peers[id] = p
	}
	return p
}

// discovered records a possible room member found by LAN beacon, DHT
// rendezvous, or invite. fresh means "try now even if backing off".
func (n *Node) discovered(id peer.ID, addrs []multiaddr.Multiaddr, fresh bool) {
	if id == n.self || id == "" {
		return
	}
	if len(addrs) > 0 {
		n.host.Peerstore().AddAddrs(id, addrs, 10*time.Minute)
	}
	n.mu.Lock()
	p := n.peerLocked(id)
	p.dialable = true
	if fresh && len(p.sessions) == 0 && !p.dialing && p.backoff < notMemberWait {
		p.nextDial = time.Time{}
	}
	n.mu.Unlock()
}

// lineCount is used by tests.
func (n *Node) lineCount() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.hist)
}

func (n *Node) loraLoop() {
	r := n.cfg.LoRa
	for {
		select {
		case <-n.ctx.Done():
			return
		case <-r.Done():
			n.mu.Lock()
			n.loraState = "error: " + fmt.Sprint(r.Err())
			n.mu.Unlock()
			n.sys(fmt.Sprintf("Radio disconnected (%v). Internet and Wi-Fi still work.", r.Err()))
			return
		case pkt := <-r.Packets():
			plain, err := n.keys.Open(pkt.Payload)
			if err != nil {
				continue // someone else's traffic on the same port
			}
			v, err := wire.Decode(plain)
			if err != nil {
				continue
			}
			if m, ok := v.(*wire.Message); ok {
				n.receive(m, plain, pkt.Payload, "", TLoRa)
			}
		}
	}
}
