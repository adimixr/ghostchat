// Package lora bridges GhostChat frames onto a Meshtastic LoRa radio over its
// USB-serial "phone API".
//
// GhostChat frames are already encrypted with the room key, so they travel as
// opaque bytes in a Meshtastic Data packet on PRIVATE_APP (port 256). Stock
// Meshtastic nodes relay them without being able to read them.
//
// Serial framing (meshtastic/python stream_interface.py):
//
//	0x94 0xC3 <len hi> <len lo> <protobuf bytes, len <= 512>
//
// Only the handful of protobuf fields needed are hand-encoded here (field
// numbers from meshtastic/protobufs mesh.proto), which keeps the dependency
// footprint small.
package lora

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"go.bug.st/serial"
	"google.golang.org/protobuf/encoding/protowire"
)

const (
	start1        = 0x94
	start2        = 0xC3
	maxRadioFrame = 512

	// MaxPayload is Meshtastic's DATA_PAYLOAD_LEN: the largest Data.payload
	// one LoRa packet can carry.
	MaxPayload = 233

	// PortPrivateApp is PortNum.PRIVATE_APP.
	PortPrivateApp = 256

	// Broadcast is the "to" address for "everyone on this channel".
	Broadcast = 0xFFFFFFFF

	heartbeatEvery = 5 * time.Minute
)

// Options configure the radio bridge.
type Options struct {
	Channel  uint32 // Meshtastic channel index (0 = primary)
	HopLimit uint32 // mesh hops; 0 means 3
}

// Packet is a received Meshtastic packet that carried decoded Data.
type Packet struct {
	From    uint32
	Channel uint32
	Port    uint32
	Payload []byte
}

// Radio is a connected Meshtastic device.
type Radio struct {
	rw   io.ReadWriteCloser
	opts Options

	wmu    sync.Mutex
	recv   chan Packet
	done   chan struct{}
	once   sync.Once
	errMu  sync.Mutex
	err    error
	Device string
}

// Open opens a serial port (e.g. COM5 or /dev/ttyUSB0) at 115200 baud.
func Open(path string, opts Options) (*Radio, error) {
	p, err := serial.Open(path, &serial.Mode{BaudRate: 115200})
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	r := New(p, opts)
	r.Device = path
	return r, nil
}

// New wraps any byte stream that speaks the Meshtastic serial protocol.
func New(rw io.ReadWriteCloser, opts Options) *Radio {
	if opts.HopLimit == 0 {
		opts.HopLimit = 3
	}
	return &Radio{rw: rw, opts: opts, recv: make(chan Packet, 64), done: make(chan struct{})}
}

// Packets delivers received PRIVATE_APP packets on our channel.
func (r *Radio) Packets() <-chan Packet { return r.recv }

// Done is closed when the radio link fails or is closed.
func (r *Radio) Done() <-chan struct{} { return r.done }

// Err reports why the link stopped.
func (r *Radio) Err() error {
	r.errMu.Lock()
	defer r.errMu.Unlock()
	return r.err
}

// Start wakes the device, asks it to start streaming, and runs the reader and
// heartbeat loops until ctx ends or the port fails.
func (r *Radio) Start(ctx context.Context) error {
	// Wake-up: 32 x START2, as the official client does.
	wake := make([]byte, 32)
	for i := range wake {
		wake[i] = start2
	}
	if _, err := r.rw.Write(wake); err != nil {
		return err
	}
	time.Sleep(100 * time.Millisecond)
	if err := r.write(encodeWantConfig(randU32())); err != nil {
		return err
	}
	go r.readLoop()
	go r.heartbeatLoop(ctx)
	go func() {
		select {
		case <-ctx.Done():
			r.Close()
		case <-r.done:
		}
	}()
	return nil
}

// Send broadcasts payload on the configured channel.
func (r *Radio) Send(payload []byte) error {
	if len(payload) > MaxPayload {
		return fmt.Errorf("lora: %d-byte frame exceeds the %d-byte LoRa limit", len(payload), MaxPayload)
	}
	return r.write(EncodeToRadioPacket(Broadcast, randU32(), r.opts.Channel, r.opts.HopLimit, PortPrivateApp, payload))
}

// Close shuts the port.
func (r *Radio) Close() error {
	r.fail(errors.New("closed"))
	return r.rw.Close()
}

func (r *Radio) fail(err error) {
	r.once.Do(func() {
		r.errMu.Lock()
		r.err = err
		r.errMu.Unlock()
		close(r.done)
	})
}

func (r *Radio) write(pb []byte) error {
	r.wmu.Lock()
	defer r.wmu.Unlock()
	_, err := r.rw.Write(Frame(pb))
	if err != nil {
		r.fail(err)
	}
	return err
}

func (r *Radio) heartbeatLoop(ctx context.Context) {
	t := time.NewTicker(heartbeatEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.done:
			return
		case <-t.C:
			_ = r.write(encodeHeartbeat())
		}
	}
}

func (r *Radio) readLoop() {
	d := NewDeframer(r.rw)
	for {
		pb, err := d.Next()
		if err != nil {
			r.fail(err)
			return
		}
		pkt, err := ParseFromRadio(pb)
		if err != nil || pkt == nil || pkt.Port != PortPrivateApp || pkt.Channel != r.opts.Channel {
			continue
		}
		select {
		case r.recv <- *pkt:
		default: // drop if the app is not keeping up; chat will resync over IP
		}
	}
}

func randU32() uint32 {
	var b [4]byte
	_, _ = rand.Read(b[:])
	v := binary.LittleEndian.Uint32(b[:])
	if v == 0 {
		v = 1
	}
	return v
}

// ---------------------------------------------------------------- framing

// Frame prepends the 4-byte serial header.
func Frame(pb []byte) []byte {
	out := make([]byte, 4, 4+len(pb))
	out[0], out[1] = start1, start2
	binary.BigEndian.PutUint16(out[2:], uint16(len(pb)))
	return append(out, pb...)
}

// Deframer extracts protobuf frames from the serial byte stream, skipping the
// device's plain-text debug output between them.
type Deframer struct{ r *bufio.Reader }

func NewDeframer(r io.Reader) *Deframer { return &Deframer{r: bufio.NewReader(r)} }

// Next returns the next frame's protobuf bytes.
func (d *Deframer) Next() ([]byte, error) {
	for {
		b, err := d.r.ReadByte()
		if err != nil {
			return nil, err
		}
		if b != start1 {
			continue
		}
		b, err = d.r.ReadByte()
		if err != nil {
			return nil, err
		}
		if b != start2 {
			if b == start1 {
				_ = d.r.UnreadByte()
			}
			continue
		}
		var hdr [2]byte
		if _, err := io.ReadFull(d.r, hdr[:]); err != nil {
			return nil, err
		}
		n := int(binary.BigEndian.Uint16(hdr[:]))
		if n > maxRadioFrame {
			continue // corrupt header; resync on the next START1
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(d.r, buf); err != nil {
			return nil, err
		}
		return buf, nil
	}
}

// ---------------------------------------------------------------- protobuf

// ToRadio fields.
const (
	toRadioPacket       = 1
	toRadioWantConfigID = 3
	toRadioHeartbeat    = 7
)

// FromRadio fields.
const fromRadioPacket = 2

// MeshPacket fields.
const (
	mpFrom     = 1 // fixed32
	mpTo       = 2 // fixed32
	mpChannel  = 3 // uint32
	mpDecoded  = 4 // Data
	mpID       = 6 // fixed32
	mpHopLimit = 9 // uint32
)

// Data fields.
const (
	dataPortnum = 1 // enum
	dataPayload = 2 // bytes
)

// EncodeToRadioPacket builds ToRadio{packet: MeshPacket{...decoded: Data{...}}}.
func EncodeToRadioPacket(to, id, channel, hopLimit, port uint32, payload []byte) []byte {
	var data []byte
	data = protowire.AppendTag(data, dataPortnum, protowire.VarintType)
	data = protowire.AppendVarint(data, uint64(port))
	data = protowire.AppendTag(data, dataPayload, protowire.BytesType)
	data = protowire.AppendBytes(data, payload)

	var mp []byte
	mp = protowire.AppendTag(mp, mpTo, protowire.Fixed32Type)
	mp = protowire.AppendFixed32(mp, to)
	if channel != 0 {
		mp = protowire.AppendTag(mp, mpChannel, protowire.VarintType)
		mp = protowire.AppendVarint(mp, uint64(channel))
	}
	mp = protowire.AppendTag(mp, mpDecoded, protowire.BytesType)
	mp = protowire.AppendBytes(mp, data)
	mp = protowire.AppendTag(mp, mpID, protowire.Fixed32Type)
	mp = protowire.AppendFixed32(mp, id)
	mp = protowire.AppendTag(mp, mpHopLimit, protowire.VarintType)
	mp = protowire.AppendVarint(mp, uint64(hopLimit))

	var out []byte
	out = protowire.AppendTag(out, toRadioPacket, protowire.BytesType)
	return protowire.AppendBytes(out, mp)
}

func encodeWantConfig(id uint32) []byte {
	out := protowire.AppendTag(nil, toRadioWantConfigID, protowire.VarintType)
	return protowire.AppendVarint(out, uint64(id))
}

func encodeHeartbeat() []byte {
	out := protowire.AppendTag(nil, toRadioHeartbeat, protowire.BytesType)
	return protowire.AppendBytes(out, nil) // empty Heartbeat{}
}

// ParseFromRadio returns the decoded packet in a FromRadio message, or nil if
// the message is something else (config, node info, logs, ...) or the packet
// is still encrypted (i.e. not on a channel this radio has the PSK for).
func ParseFromRadio(b []byte) (*Packet, error) {
	var mp []byte
	err := eachField(b, func(num protowire.Number, typ protowire.Type, v []byte, _ uint64) {
		if num == fromRadioPacket && typ == protowire.BytesType {
			mp = v
		}
	})
	if err != nil || mp == nil {
		return nil, err
	}
	pkt := &Packet{}
	var data []byte
	err = eachField(mp, func(num protowire.Number, typ protowire.Type, v []byte, n uint64) {
		switch {
		case num == mpFrom && typ == protowire.Fixed32Type:
			pkt.From = uint32(n)
		case num == mpChannel && typ == protowire.VarintType:
			pkt.Channel = uint32(n)
		case num == mpDecoded && typ == protowire.BytesType:
			data = v
		}
	})
	if err != nil || data == nil {
		return nil, err
	}
	err = eachField(data, func(num protowire.Number, typ protowire.Type, v []byte, n uint64) {
		switch {
		case num == dataPortnum && typ == protowire.VarintType:
			pkt.Port = uint32(n)
		case num == dataPayload && typ == protowire.BytesType:
			pkt.Payload = append([]byte(nil), v...)
		}
	})
	if err != nil {
		return nil, err
	}
	return pkt, nil
}

// eachField walks one protobuf message. Bytes fields arrive in v; varint and
// fixed fields arrive in n.
func eachField(b []byte, fn func(num protowire.Number, typ protowire.Type, v []byte, n uint64)) error {
	for len(b) > 0 {
		num, typ, l := protowire.ConsumeTag(b)
		if l < 0 {
			return protowire.ParseError(l)
		}
		b = b[l:]
		switch typ {
		case protowire.VarintType:
			v, l := protowire.ConsumeVarint(b)
			if l < 0 {
				return protowire.ParseError(l)
			}
			fn(num, typ, nil, v)
			b = b[l:]
		case protowire.Fixed32Type:
			v, l := protowire.ConsumeFixed32(b)
			if l < 0 {
				return protowire.ParseError(l)
			}
			fn(num, typ, nil, uint64(v))
			b = b[l:]
		case protowire.Fixed64Type:
			v, l := protowire.ConsumeFixed64(b)
			if l < 0 {
				return protowire.ParseError(l)
			}
			fn(num, typ, nil, v)
			b = b[l:]
		case protowire.BytesType:
			v, l := protowire.ConsumeBytes(b)
			if l < 0 {
				return protowire.ParseError(l)
			}
			fn(num, typ, v, 0)
			b = b[l:]
		default:
			l := protowire.ConsumeFieldValue(num, typ, b)
			if l < 0 {
				return protowire.ParseError(l)
			}
			b = b[l:]
		}
	}
	return nil
}
