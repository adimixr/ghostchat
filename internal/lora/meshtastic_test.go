package lora

import (
	"bytes"
	"context"
	"encoding/hex"
	"io"
	"net"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
)

// Golden bytes written by hand from mesh.proto, independent of the encoder:
//
//	Data       { portnum(1,varint)=256 ; payload(2,bytes)="hi" }   08 80 02 12 02 68 69
//	MeshPacket { to(2,fixed32)=0xFFFFFFFF ; decoded(4,bytes)=Data ;
//	             id(6,fixed32)=1 ; hop_limit(9,varint)=3 }
//	ToRadio    { packet(1,bytes)=MeshPacket }
func TestToRadioGolden(t *testing.T) {
	want := "0a" + "15" + // ToRadio.packet, 21 bytes (5 + 9 + 5 + 2)
		"15ffffffff" + // to = broadcast
		"2207" + "088002" + "12026869" + // decoded = Data{256, "hi"}
		"3501000000" + // id = 1
		"4803" // hop_limit = 3
	got := hex.EncodeToString(EncodeToRadioPacket(Broadcast, 1, 0, 3, PortPrivateApp, []byte("hi")))
	if got != want {
		t.Fatalf("ToRadio encoding\n got %s\nwant %s", got, want)
	}
	if f := hex.EncodeToString(Frame([]byte{0xAA, 0xBB})); f != "94c30002aabb" {
		t.Fatalf("frame header: %s", f)
	}
	if w := hex.EncodeToString(encodeWantConfig(5)); w != "1805" {
		t.Fatalf("want_config_id: %s", w)
	}
	if h := hex.EncodeToString(encodeHeartbeat()); h != "3a00" {
		t.Fatalf("heartbeat: %s", h)
	}
}

// fromRadio wraps a MeshPacket the way the device does: FromRadio{id(1), packet(2)}.
func fromRadio(from, channel, port uint32, payload []byte) []byte {
	var data []byte
	data = protowire.AppendTag(data, 1, protowire.VarintType)
	data = protowire.AppendVarint(data, uint64(port))
	data = protowire.AppendTag(data, 2, protowire.BytesType)
	data = protowire.AppendBytes(data, payload)
	var mp []byte
	mp = protowire.AppendTag(mp, 1, protowire.Fixed32Type)
	mp = protowire.AppendFixed32(mp, from)
	mp = protowire.AppendTag(mp, 2, protowire.Fixed32Type)
	mp = protowire.AppendFixed32(mp, Broadcast)
	if channel != 0 {
		mp = protowire.AppendTag(mp, 3, protowire.VarintType)
		mp = protowire.AppendVarint(mp, uint64(channel))
	}
	mp = protowire.AppendTag(mp, 4, protowire.BytesType)
	mp = protowire.AppendBytes(mp, data)
	mp = protowire.AppendTag(mp, 8, protowire.Fixed32Type) // rx_snr (float), ignored
	mp = protowire.AppendFixed32(mp, 0)
	var out []byte
	out = protowire.AppendTag(out, 1, protowire.VarintType)
	out = protowire.AppendVarint(out, 77)
	out = protowire.AppendTag(out, 2, protowire.BytesType)
	return protowire.AppendBytes(out, mp)
}

func TestParseFromRadio(t *testing.T) {
	pkt, err := ParseFromRadio(fromRadio(0x1234, 2, PortPrivateApp, []byte("sealed")))
	if err != nil || pkt == nil {
		t.Fatalf("parse: %v", err)
	}
	if pkt.From != 0x1234 || pkt.Channel != 2 || pkt.Port != PortPrivateApp || string(pkt.Payload) != "sealed" {
		t.Fatalf("got %+v", pkt)
	}
	// FromRadio{config_complete_id: 9} is not a packet.
	other := protowire.AppendVarint(protowire.AppendTag(nil, 7, protowire.VarintType), 9)
	if pkt, err := ParseFromRadio(other); err != nil || pkt != nil {
		t.Fatalf("non-packet: %v %v", pkt, err)
	}
}

func TestDeframerSkipsDebugText(t *testing.T) {
	var stream bytes.Buffer
	stream.WriteString("INFO | boot ok\r\n\x94") // stray START1
	stream.Write(Frame([]byte("one")))           // valid
	stream.Write([]byte{0x94, 0xC3, 0xFF, 0xFF}) // oversize header: skipped
	stream.WriteString("DEBUG noise")
	stream.Write(Frame([]byte("two")))
	d := NewDeframer(&stream)
	for _, want := range []string{"one", "two"} {
		got, err := d.Next()
		if err != nil || string(got) != want {
			t.Fatalf("got %q %v, want %q", got, err, want)
		}
	}
	if _, err := d.Next(); err != io.EOF {
		t.Fatalf("expected EOF, got %v", err)
	}
}

// A fake device on the far side of a pipe: checks the startup handshake,
// delivers one packet, and captures what the radio transmits.
func TestRadioAgainstFakeDevice(t *testing.T) {
	host, dev := net.Pipe()
	r := New(host, Options{Channel: 0})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	started := make(chan error, 1)
	go func() { started <- r.Start(ctx) }()

	wake := make([]byte, 32)
	if _, err := io.ReadFull(dev, wake); err != nil || !bytes.Equal(wake, bytes.Repeat([]byte{0xC3}, 32)) {
		t.Fatalf("wake bytes: %x %v", wake, err)
	}
	d := NewDeframer(dev)
	cfg, err := d.Next()
	if err != nil {
		t.Fatal(err)
	}
	if num, typ, _ := protowire.ConsumeTag(cfg); num != 3 || typ != protowire.VarintType {
		t.Fatalf("expected want_config_id, got field %d", num)
	}
	if err := <-started; err != nil {
		t.Fatal(err)
	}

	// Device -> app: one packet for us, one on another channel, one other port.
	go func() {
		dev.Write(Frame(fromRadio(1, 1, PortPrivateApp, []byte("wrong channel"))))
		dev.Write(Frame(fromRadio(1, 0, 1, []byte("plain text app"))))
		dev.Write(Frame(fromRadio(42, 0, PortPrivateApp, []byte("for us"))))
	}()
	select {
	case p := <-r.Packets():
		if p.From != 42 || string(p.Payload) != "for us" {
			t.Fatalf("got %+v", p)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no packet delivered")
	}

	// App -> device.
	go r.Send([]byte("frame-bytes"))
	pb, err := d.Next()
	if err != nil {
		t.Fatal(err)
	}
	num, typ, l := protowire.ConsumeTag(pb)
	if num != 1 {
		t.Fatalf("expected ToRadio.packet (field 1), got field %d", num)
	}
	mp, _ := protowire.ConsumeBytes(pb[l:])
	if typ != protowire.BytesType {
		t.Fatal("ToRadio.packet not bytes")
	}
	// Re-wrap as FromRadio and parse with our own parser to check payload.
	wrapped := protowire.AppendBytes(protowire.AppendTag(nil, 2, protowire.BytesType), mp)
	p, err := ParseFromRadio(wrapped)
	if err != nil || p == nil || string(p.Payload) != "frame-bytes" || p.Port != PortPrivateApp {
		t.Fatalf("sent packet: %+v %v", p, err)
	}

	if err := r.Send(make([]byte, MaxPayload+1)); err == nil {
		t.Fatal("oversize payload accepted")
	}
	r.Close()
	select {
	case <-r.Done():
	case <-time.After(time.Second):
		t.Fatal("Done not closed")
	}
}
