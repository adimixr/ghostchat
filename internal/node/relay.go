package node

import (
	"time"

	"github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/host"
	relayv2 "github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/relay"

	"ghostchat/internal/identity"
)

// StartRelay runs a circuit-relay-v2 server for peers that cannot reach each
// other directly (CGNAT, symmetric NAT, strict firewalls). It only forwards
// bytes that are already end-to-end encrypted twice (libp2p Noise/TLS, then
// the room key). It keeps no state beyond live reservations and has no
// accounts or logs.
func StartRelay(id *identity.Identity, port int) (host.Host, error) {
	res := relayv2.DefaultResources()
	// Public IPFS relays cut circuits after 2 min / 128 KiB. A dedicated
	// relay can afford chat-friendly limits.
	res.Limit = &relayv2.RelayLimit{Duration: 30 * time.Minute, Data: 32 << 20}
	res.MaxCircuits = 64
	res.MaxReservations = 512
	res.MaxReservationsPerIP = 16
	return libp2p.New(
		libp2p.Identity(id.P2P),
		libp2p.ListenAddrStrings(listenAddrs(port)...),
		libp2p.UserAgent(userAgent),
		libp2p.EnableRelayService(relayv2.WithResources(res)),
		libp2p.ForceReachabilityPublic(),
		libp2p.EnableNATService(),
	)
}
