package wire

import (
	"crypto/ed25519"
	"strings"
	"testing"
)

func TestMessageRoundTripAndSignature(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(nil)
	var room, otherRoom [32]byte
	room[0], otherRoom[0] = 1, 2

	m, err := NewMessage(priv, room, "alice", "héllo 👻")
	if err != nil {
		t.Fatal(err)
	}
	v, err := Decode(m.Encode())
	if err != nil {
		t.Fatal(err)
	}
	got := v.(*Message)
	if got.ID != m.ID || got.Nick != "alice" || got.Body != "héllo 👻" || !got.TS.Equal(m.TS) {
		t.Fatalf("round trip mismatch: %+v", got)
	}
	if !got.Verify(room) {
		t.Fatal("valid signature rejected")
	}
	if got.Verify(otherRoom) {
		t.Fatal("signature replayed into another room")
	}
	got.Body = "hello (edited by relay)"
	if got.Verify(room) {
		t.Fatal("altered body accepted")
	}
	_, mallory, _ := ed25519.GenerateKey(nil)
	forged, _ := NewMessage(mallory, room, "alice", "hi")
	forged.From = m.From // claim to be alice
	if forged.Verify(room) {
		t.Fatal("forged author accepted")
	}
}

func TestLimitsAndTruncation(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(nil)
	if _, err := NewMessage(priv, [32]byte{}, strings.Repeat("n", MaxNick+1), "x"); err == nil {
		t.Fatal("long nick accepted")
	}
	if _, err := NewMessage(priv, [32]byte{}, "n", strings.Repeat("b", MaxBody+1)); err == nil {
		t.Fatal("long body accepted")
	}
	m, _ := NewMessage(priv, [32]byte{}, "n", "body")
	enc := m.Encode()
	for i := 1; i < len(enc); i++ {
		if _, err := Decode(enc[:i]); err == nil {
			t.Fatalf("truncated frame (%d bytes) decoded", i)
		}
	}
}

func TestHelloAndAck(t *testing.T) {
	a, _, _ := ed25519.GenerateKey(nil)
	b, _, _ := ed25519.GenerateKey(nil)
	h := &Hello{From: a, To: b, Nick: "bob"}
	for i := 0; i < MaxHaveIDs+10; i++ {
		h.Have = append(h.Have, NewMsgID())
	}
	v, err := Decode(h.Encode())
	if err != nil {
		t.Fatal(err)
	}
	got := v.(*Hello)
	if !got.From.Equal(a) || !got.To.Equal(b) || got.Nick != "bob" || len(got.Have) != MaxHaveIDs {
		t.Fatalf("hello mismatch: %d ids", len(got.Have))
	}
	if got.Have[MaxHaveIDs-1] != h.Have[len(h.Have)-1] {
		t.Fatal("hello should keep the most recent IDs")
	}
	id := NewMsgID()
	v, err = Decode((&Ack{ID: id}).Encode())
	if err != nil || v.(*Ack).ID != id {
		t.Fatal("ack round trip failed")
	}
}
