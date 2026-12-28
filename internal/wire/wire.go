// Package wire defines GhostChat's plaintext frame formats. Every frame is
// sealed with the room key (see package roomkey) before it leaves the process,
// so none of these bytes are ever visible on the network.
//
// Plaintext layout: [1 byte type][payload]
package wire

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"
)

// Frame types.
const (
	TypeMsg   byte = 0x01 // a signed chat message
	TypeHello byte = 0x02 // first frame on every session: proves room membership
	TypeAck   byte = 0x03 // "I have message X"
)

// Limits.
const (
	MaxNick     = 32
	MaxBody     = 4000
	MaxHaveIDs  = 256
	MaxFrameLen = 64 * 1024
)

// MsgID identifies a message; 64 random bits is plenty for chat-sized rooms.
type MsgID [8]byte

func (id MsgID) String() string { return hex.EncodeToString(id[:]) }

// NewMsgID returns a random message ID.
func NewMsgID() MsgID {
	var id MsgID
	if _, err := rand.Read(id[:]); err != nil {
		panic(err)
	}
	return id
}

var errShort = errors.New("wire: truncated frame")

// ---------------------------------------------------------------- Message

// Message is a chat line. It is signed by its author's identity key, so other
// room members can relay it but cannot alter it or forge someone else's.
type Message struct {
	ID   MsgID
	TS   time.Time
	From ed25519.PublicKey // author's identity key (32 bytes)
	Nick string
	Body string
	Sig  []byte
}

const msgDomain = "ghostchat/v1/msg\x00"

func (m *Message) unsignedBytes() []byte {
	b := make([]byte, 0, 8+8+32+2+len(m.Nick)+3+len(m.Body))
	b = append(b, m.ID[:]...)
	b = binary.BigEndian.AppendUint64(b, uint64(m.TS.UnixMilli()))
	b = append(b, m.From...)
	b = binary.AppendUvarint(b, uint64(len(m.Nick)))
	b = append(b, m.Nick...)
	b = binary.AppendUvarint(b, uint64(len(m.Body)))
	b = append(b, m.Body...)
	return b
}

func signedData(roomID [32]byte, unsigned []byte) []byte {
	d := make([]byte, 0, len(msgDomain)+32+len(unsigned))
	d = append(d, msgDomain...)
	d = append(d, roomID[:]...)
	return append(d, unsigned...)
}

// NewMessage builds and signs a message from priv for the given room.
func NewMessage(priv ed25519.PrivateKey, roomID [32]byte, nick, body string) (*Message, error) {
	if err := checkText(nick, body); err != nil {
		return nil, err
	}
	m := &Message{
		ID:   NewMsgID(),
		TS:   time.UnixMilli(time.Now().UnixMilli()),
		From: priv.Public().(ed25519.PublicKey),
		Nick: nick,
		Body: body,
	}
	m.Sig = ed25519.Sign(priv, signedData(roomID, m.unsignedBytes()))
	return m, nil
}

func checkText(nick, body string) error {
	if len(nick) > MaxNick {
		return fmt.Errorf("nickname longer than %d bytes", MaxNick)
	}
	if len(body) > MaxBody {
		return fmt.Errorf("message longer than %d bytes", MaxBody)
	}
	if !utf8.ValidString(nick) || !utf8.ValidString(body) {
		return errors.New("text is not valid UTF-8")
	}
	return nil
}

// Encode returns the plaintext frame (type byte included).
func (m *Message) Encode() []byte {
	u := m.unsignedBytes()
	b := make([]byte, 0, 1+len(u)+ed25519.SignatureSize)
	b = append(b, TypeMsg)
	b = append(b, u...)
	return append(b, m.Sig...)
}

// Verify checks the author's signature for this room.
func (m *Message) Verify(roomID [32]byte) bool {
	return len(m.From) == ed25519.PublicKeySize &&
		len(m.Sig) == ed25519.SignatureSize &&
		ed25519.Verify(m.From, signedData(roomID, m.unsignedBytes()), m.Sig)
}

func decodeMessage(p []byte) (*Message, error) {
	r := reader{b: p}
	m := &Message{}
	copy(m.ID[:], r.next(8))
	ts := r.u64()
	m.From = ed25519.PublicKey(append([]byte(nil), r.next(32)...))
	m.Nick = string(r.lv(MaxNick))
	m.Body = string(r.lv(MaxBody))
	m.Sig = append([]byte(nil), r.next(ed25519.SignatureSize)...)
	if r.err != nil {
		return nil, r.err
	}
	if len(r.b) != 0 {
		return nil, errors.New("wire: trailing bytes after message")
	}
	if err := checkText(m.Nick, m.Body); err != nil {
		return nil, err
	}
	m.TS = time.UnixMilli(int64(ts))
	return m, nil
}

// ---------------------------------------------------------------- Hello

// Hello opens every session. Being able to seal it proves the sender knows the
// room passphrase; From/To bind it to this exact pair of libp2p identities so
// it cannot be replayed to anyone else. Have lists recent message IDs so the
// other side can send what we missed (this is how queued messages get flushed).
type Hello struct {
	From ed25519.PublicKey
	To   ed25519.PublicKey
	TS   time.Time
	Nick string
	Have []MsgID
}

func (h *Hello) Encode() []byte {
	n := len(h.Have)
	if n > MaxHaveIDs {
		n = MaxHaveIDs
	}
	b := make([]byte, 0, 1+64+8+1+len(h.Nick)+2+8*n)
	b = append(b, TypeHello)
	b = append(b, h.From...)
	b = append(b, h.To...)
	b = binary.BigEndian.AppendUint64(b, uint64(h.TS.UnixMilli()))
	b = binary.AppendUvarint(b, uint64(len(h.Nick)))
	b = append(b, h.Nick...)
	b = binary.AppendUvarint(b, uint64(n))
	for _, id := range h.Have[len(h.Have)-n:] {
		b = append(b, id[:]...)
	}
	return b
}

func decodeHello(p []byte) (*Hello, error) {
	r := reader{b: p}
	h := &Hello{}
	h.From = ed25519.PublicKey(append([]byte(nil), r.next(32)...))
	h.To = ed25519.PublicKey(append([]byte(nil), r.next(32)...))
	h.TS = time.UnixMilli(int64(r.u64()))
	h.Nick = string(r.lv(MaxNick))
	n := r.uvarint()
	if n > MaxHaveIDs {
		return nil, errors.New("wire: hello lists too many IDs")
	}
	for i := uint64(0); i < n && r.err == nil; i++ {
		var id MsgID
		copy(id[:], r.next(8))
		h.Have = append(h.Have, id)
	}
	if r.err != nil {
		return nil, r.err
	}
	if !utf8.ValidString(h.Nick) {
		return nil, errors.New("wire: nickname is not UTF-8")
	}
	return h, nil
}

// ---------------------------------------------------------------- Ack

type Ack struct{ ID MsgID }

func (a *Ack) Encode() []byte { return append([]byte{TypeAck}, a.ID[:]...) }

// ---------------------------------------------------------------- Decode

// Decode parses a plaintext frame into *Message, *Hello or *Ack.
func Decode(p []byte) (any, error) {
	if len(p) == 0 {
		return nil, errShort
	}
	switch p[0] {
	case TypeMsg:
		return decodeMessage(p[1:])
	case TypeHello:
		return decodeHello(p[1:])
	case TypeAck:
		if len(p) != 1+8 {
			return nil, errShort
		}
		var a Ack
		copy(a.ID[:], p[1:])
		return &a, nil
	}
	return nil, fmt.Errorf("wire: unknown frame type 0x%02x", p[0])
}

// ---------------------------------------------------------------- reader

type reader struct {
	b   []byte
	err error
}

func (r *reader) next(n int) []byte {
	if r.err != nil {
		return make([]byte, n)
	}
	if len(r.b) < n {
		r.err = errShort
		return make([]byte, n)
	}
	out := r.b[:n]
	r.b = r.b[n:]
	return out
}

func (r *reader) u64() uint64 { return binary.BigEndian.Uint64(r.next(8)) }

func (r *reader) uvarint() uint64 {
	if r.err != nil {
		return 0
	}
	v, n := binary.Uvarint(r.b)
	if n <= 0 {
		r.err = errShort
		return 0
	}
	r.b = r.b[n:]
	return v
}

// lv reads a uvarint length then that many bytes, enforcing max.
func (r *reader) lv(max int) []byte {
	n := r.uvarint()
	if r.err == nil && n > uint64(max) {
		r.err = fmt.Errorf("wire: field longer than %d bytes", max)
	}
	if r.err != nil {
		return nil
	}
	return append([]byte(nil), r.next(int(n))...)
}
