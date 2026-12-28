package node

import (
	"crypto/ed25519"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/multiformats/go-multiaddr"
	"golang.org/x/net/ipv4"

	"ghostchat/internal/identity"
)

// LAN discovery works with no internet: on a shared Wi-Fi network or a phone
// hotspot, members find each other with UDP broadcast and multicast beacons.
//
// Unlike plain mDNS, which tells everyone on the network your peer ID and
// addresses, every beacon is sealed with a key derived from the room
// passphrase. Other people on the network see random bytes on UDP 47474;
// only room members can read who is announcing and where to connect.

const (
	DefaultBeaconPort = 47474
	beaconGroup       = "239.255.71.71"
	beaconEvery       = 4 * time.Second
	beaconMaxSkew     = 10 * time.Minute
	beaconPlainLen    = 32 + 8 + 2 + 2
)

func (n *Node) startBeacon() error {
	group := net.ParseIP(beaconGroup)
	recv, err := net.ListenMulticastUDP("udp4", nil, &net.UDPAddr{IP: group, Port: n.cfg.BeaconPort})
	if err != nil {
		return fmt.Errorf("listen udp %d: %w", n.cfg.BeaconPort, err)
	}
	rpc := ipv4.NewPacketConn(recv)
	ifaces := multicastIfaces()
	for i := range ifaces {
		_ = rpc.JoinGroup(&ifaces[i], &net.UDPAddr{IP: group}) // best effort per interface
	}
	send, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		recv.Close()
		return err
	}
	spc := ipv4.NewPacketConn(send)
	_ = spc.SetMulticastLoopback(true) // lets two instances on one machine meet
	_ = spc.SetMulticastTTL(1)

	go func() {
		<-n.ctx.Done()
		recv.Close()
		send.Close()
	}()
	n.goLoop(func() { n.beaconRecvLoop(recv) })
	n.goLoop(func() { n.beaconSendLoop(send, spc) })
	return nil
}

func multicastIfaces() []net.Interface {
	all, _ := net.Interfaces()
	var out []net.Interface
	for _, ifi := range all {
		if ifi.Flags&net.FlagUp != 0 && ifi.Flags&net.FlagMulticast != 0 {
			out = append(out, ifi)
		}
	}
	return out
}

// listenPorts finds our IPv4 QUIC and TCP listening ports.
func (n *Node) listenPorts() (quic, tcp uint16) {
	for _, a := range n.host.Network().ListenAddresses() {
		if _, err := a.ValueForProtocol(multiaddr.P_IP4); err != nil {
			continue
		}
		if _, err := a.ValueForProtocol(multiaddr.P_QUIC_V1); err == nil {
			if p, err := a.ValueForProtocol(multiaddr.P_UDP); err == nil {
				fmt.Sscan(p, &quic)
			}
		} else if p, err := a.ValueForProtocol(multiaddr.P_TCP); err == nil {
			fmt.Sscan(p, &tcp)
		}
	}
	return
}

func (n *Node) beaconPacket() []byte {
	q, t := n.listenPorts()
	b := make([]byte, 0, beaconPlainLen)
	b = append(b, n.selfPub...)
	b = binary.BigEndian.AppendUint64(b, uint64(time.Now().Unix()))
	b = binary.BigEndian.AppendUint16(b, q)
	b = binary.BigEndian.AppendUint16(b, t)
	return n.keys.SealBeacon(b)
}

// parseBeacon opens a beacon and returns the sender's peer ID and the ports it
// listens on. Only members of the same room can open it.
func (n *Node) parseBeacon(pkt []byte) (pub ed25519.PublicKey, quic, tcp uint16, err error) {
	plain, err := n.keys.OpenBeacon(pkt)
	if err != nil {
		return nil, 0, 0, err
	}
	if len(plain) != beaconPlainLen {
		return nil, 0, 0, errors.New("bad beacon length")
	}
	ts := time.Unix(int64(binary.BigEndian.Uint64(plain[32:40])), 0)
	if d := time.Since(ts); d > beaconMaxSkew || d < -beaconMaxSkew {
		return nil, 0, 0, errors.New("stale beacon")
	}
	return ed25519.PublicKey(plain[:32]), binary.BigEndian.Uint16(plain[40:42]), binary.BigEndian.Uint16(plain[42:44]), nil
}

func (n *Node) beaconSendLoop(send *net.UDPConn, spc *ipv4.PacketConn) {
	group := &net.UDPAddr{IP: net.ParseIP(beaconGroup), Port: n.cfg.BeaconPort}
	for {
		pkt := n.beaconPacket()
		_, _ = send.WriteToUDP(pkt, &net.UDPAddr{IP: net.IPv4bcast, Port: n.cfg.BeaconPort})
		for _, ifi := range multicastIfaces() {
			ifi := ifi
			if spc.SetMulticastInterface(&ifi) == nil {
				_, _ = spc.WriteTo(pkt, nil, group)
			}
			addrs, _ := ifi.Addrs()
			for _, a := range addrs {
				if ipn, ok := a.(*net.IPNet); ok {
					if b := directedBroadcast(ipn); b != nil {
						_, _ = send.WriteToUDP(pkt, &net.UDPAddr{IP: b, Port: n.cfg.BeaconPort})
					}
				}
			}
		}
		select {
		case <-n.ctx.Done():
			return
		case <-time.After(beaconEvery):
		}
	}
}

func directedBroadcast(ipn *net.IPNet) net.IP {
	ip4 := ipn.IP.To4()
	if ip4 == nil || ip4.IsLoopback() || len(ipn.Mask) != net.IPv4len {
		return nil
	}
	b := make(net.IP, net.IPv4len)
	for i := range ip4 {
		b[i] = ip4[i] | ^ipn.Mask[i]
	}
	return b
}

func (n *Node) beaconRecvLoop(conn *net.UDPConn) {
	buf := make([]byte, 512)
	for {
		k, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			if n.ctx.Err() != nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
			continue
		}
		pub, quic, tcp, err := n.parseBeacon(buf[:k])
		if err != nil || pub.Equal(n.selfPub) {
			continue
		}
		id, err := identity.PeerIDFromPubKey(pub)
		if err != nil {
			continue
		}
		ip := src.IP.To4()
		if ip == nil {
			continue
		}
		var addrs []multiaddr.Multiaddr
		if quic != 0 {
			if a, err := multiaddr.NewMultiaddr(fmt.Sprintf("/ip4/%s/udp/%d/quic-v1", ip, quic)); err == nil {
				addrs = append(addrs, a)
			}
		}
		if tcp != 0 {
			if a, err := multiaddr.NewMultiaddr(fmt.Sprintf("/ip4/%s/tcp/%d", ip, tcp)); err == nil {
				addrs = append(addrs, a)
			}
		}
		n.discovered(id, addrs, true)
	}
}
