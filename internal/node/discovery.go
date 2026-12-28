package node

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/libp2p/go-libp2p"
	dht "github.com/libp2p/go-libp2p-kad-dht"
	"github.com/libp2p/go-libp2p/core/discovery"
	"github.com/libp2p/go-libp2p/core/event"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/routing"
	drouting "github.com/libp2p/go-libp2p/p2p/discovery/routing"
	"github.com/libp2p/go-libp2p/p2p/host/autorelay"
	"github.com/libp2p/go-libp2p/p2p/net/connmgr"
)

// A generic user agent: the default would announce "ghostchat" to every DHT
// peer we touch.
const userAgent = "go-libp2p"

func listenAddrs(port int) []string {
	return []string{
		fmt.Sprintf("/ip4/0.0.0.0/udp/%d/quic-v1", port),
		fmt.Sprintf("/ip4/0.0.0.0/tcp/%d", port),
		fmt.Sprintf("/ip6/::/udp/%d/quic-v1", port),
		fmt.Sprintf("/ip6/::/tcp/%d", port),
	}
}

func (n *Node) buildHost() (host.Host, *dht.IpfsDHT, error) {
	cfg := n.cfg
	listen := cfg.ListenAddrs
	if len(listen) == 0 {
		listen = listenAddrs(cfg.ListenPort)
	}
	cm, err := connmgr.NewConnManager(64, 192, connmgr.WithGracePeriod(time.Minute))
	if err != nil {
		return nil, nil, err
	}
	opts := []libp2p.Option{
		libp2p.Identity(cfg.Identity.P2P),
		libp2p.ListenAddrStrings(listen...),
		libp2p.ConnectionManager(cm),
		libp2p.UserAgent(userAgent),
	}
	if cfg.LANOnly {
		h, err := libp2p.New(append(opts, libp2p.DisableRelay())...)
		return h, nil, err
	}

	var kadRef atomic.Pointer[dht.IpfsDHT]
	var hostRef atomic.Pointer[host.Host]
	bootstrap := cfg.Bootstrap
	if bootstrap == nil {
		bootstrap = dht.GetDefaultBootstrapPeerAddrInfos()
	}

	if !cfg.NoUPnP {
		opts = append(opts, libp2p.NATPortMap()) // UPnP / NAT-PMP when the router allows it
	}
	opts = append(opts,
		libp2p.EnableHolePunching(), // DCUtR: upgrade relayed connections to direct
		libp2p.Routing(func(h host.Host) (routing.PeerRouting, error) {
			k, err := dht.New(h,
				dht.Mode(dht.ModeClient),
				dht.BootstrapPeers(bootstrap...),
			)
			if err == nil {
				kadRef.Store(k)
			}
			return k, err
		}),
	)
	if len(cfg.Relays) > 0 {
		opts = append(opts, libp2p.EnableAutoRelayWithStaticRelays(cfg.Relays))
	} else {
		// Relay candidates: public DHT peers that offer circuit-relay-v2.
		opts = append(opts, libp2p.EnableAutoRelayWithPeerSource(
			func(ctx context.Context, num int) <-chan peer.AddrInfo {
				out := make(chan peer.AddrInfo, num)
				go func() {
					defer close(out)
					k, hp := kadRef.Load(), hostRef.Load()
					if k == nil || hp == nil {
						return
					}
					for _, p := range k.RoutingTable().ListPeers() {
						if num <= 0 {
							return
						}
						addrs := (*hp).Peerstore().Addrs(p)
						if len(addrs) == 0 {
							continue
						}
						select {
						case out <- peer.AddrInfo{ID: p, Addrs: addrs}:
							num--
						case <-ctx.Done():
							return
						}
					}
				}()
				return out
			},
			autorelay.WithMinInterval(10*time.Second),
			autorelay.WithBootDelay(5*time.Second),
		))
	}
	if cfg.ForceRelay {
		opts = append(opts, libp2p.ForceReachabilityPrivate())
	}

	h, err := libp2p.New(opts...)
	if err != nil {
		return nil, nil, err
	}
	hostRef.Store(&h)
	return h, kadRef.Load(), nil
}

// bootstrapLoop keeps us attached to the public DHT, reconnecting after the
// internet comes back.
func (n *Node) bootstrapLoop() {
	bootstrap := n.cfg.Bootstrap
	if bootstrap == nil {
		bootstrap = dht.GetDefaultBootstrapPeerAddrInfos()
	}
	wasOnline := false
	for {
		if n.kad.RoutingTable().Size() == 0 {
			var wg sync.WaitGroup
			for _, ai := range bootstrap {
				wg.Add(1)
				go func(ai peer.AddrInfo) {
					defer wg.Done()
					ctx, cancel := context.WithTimeout(n.ctx, 15*time.Second)
					defer cancel()
					_ = n.host.Connect(ctx, ai)
				}(ai)
			}
			wg.Wait()
			_ = n.kad.Bootstrap(n.ctx)
		}
		online := n.Status().Online
		if online != wasOnline {
			if online {
				n.sys("Connected to the internet.")
			} else if wasOnline {
				n.sys("Internet connection lost. Your messages will wait and send when it is back. People on the same Wi-Fi can still chat.")
			}
			wasOnline = online
			n.notify()
		}
		select {
		case <-n.ctx.Done():
			return
		case <-time.After(10 * time.Second):
		}
	}
}

func (n *Node) rendezvous() *drouting.RoutingDiscovery {
	return drouting.NewRoutingDiscovery(n.kad)
}

// advertiseLoop announces "I am in this room" under the room's secret-derived
// rendezvous key, and again whenever our addresses change (e.g. after we get
// a relay reservation).
func (n *Node) advertiseLoop() {
	sub, err := n.host.EventBus().Subscribe(new(event.EvtLocalAddressesUpdated))
	if err != nil {
		return
	}
	defer sub.Close()
	rd := n.rendezvous()
	next := time.Now().Add(3 * time.Second)
	for {
		wait := time.Until(next)
		if wait < 0 {
			wait = 0
		}
		select {
		case <-n.ctx.Done():
			return
		case <-sub.Out():
			// coalesce bursts of address changes
			if d := time.Until(next); d > 15*time.Second {
				next = time.Now().Add(15 * time.Second)
			}
			continue
		case <-time.After(wait):
		}
		if n.kad.RoutingTable().Size() == 0 {
			next = time.Now().Add(5 * time.Second)
			continue
		}
		ctx, cancel := context.WithTimeout(n.ctx, 90*time.Second)
		_, err := rd.Advertise(ctx, n.keys.Rendezvous, discovery.TTL(time.Hour))
		cancel()
		if err != nil {
			next = time.Now().Add(20 * time.Second)
		} else {
			next = time.Now().Add(10 * time.Minute)
		}
	}
}

// findLoop looks up other members under the rendezvous key: often at first,
// then every half minute.
func (n *Node) findLoop() {
	rd := n.rendezvous()
	start := time.Now()
	for {
		if n.kad.RoutingTable().Size() > 0 {
			ctx, cancel := context.WithTimeout(n.ctx, 60*time.Second)
			ch, err := rd.FindPeers(ctx, n.keys.Rendezvous, discovery.Limit(64))
			if err == nil {
				for ai := range ch {
					if ai.ID == n.self {
						continue
					}
					n.discovered(ai.ID, ai.Addrs, false)
				}
			}
			cancel()
		}
		every := 30 * time.Second
		if time.Since(start) < 2*time.Minute {
			every = 8 * time.Second
		}
		select {
		case <-n.ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// eventLoop tracks NAT reachability for the status bar.
func (n *Node) eventLoop() {
	sub, err := n.host.EventBus().Subscribe(new(event.EvtLocalReachabilityChanged))
	if err != nil {
		return
	}
	defer sub.Close()
	for {
		select {
		case <-n.ctx.Done():
			return
		case ev, ok := <-sub.Out():
			if !ok {
				return
			}
			r := ev.(event.EvtLocalReachabilityChanged).Reachability
			n.mu.Lock()
			n.reach = r
			n.mu.Unlock()
			n.notify()
		}
	}
}
