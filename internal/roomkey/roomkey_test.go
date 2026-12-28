package roomkey

import (
	"bytes"
	"testing"
)

func TestDeriveIsDeterministicAndRoomBound(t *testing.T) {
	a1, err := Derive("Midnight-Crew", "correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	a2, _ := Derive("midnight-crew", "correct horse battery staple")
	other, _ := Derive("midnight-crew", "wrong passphrase")
	otherRoom, _ := Derive("day-crew", "correct horse battery staple")

	if a1.Room != "midnight-crew" {
		t.Fatalf("room not normalized: %q", a1.Room)
	}
	if a1.RoomID != a2.RoomID || a1.Rendezvous != a2.Rendezvous {
		t.Fatal("same inputs must derive the same keys")
	}
	if a1.RoomID == other.RoomID || a1.Rendezvous == other.Rendezvous || a1.RoomID == otherRoom.RoomID {
		t.Fatal("different passphrase or room must derive different keys")
	}

	msg := []byte("meet at the north gate")
	f := a1.Seal(msg)
	if bytes.Contains(f, msg) {
		t.Fatal("plaintext visible in sealed frame")
	}
	if got, err := a2.Open(f); err != nil || !bytes.Equal(got, msg) {
		t.Fatalf("member could not open: %v", err)
	}
	if _, err := other.Open(f); err == nil {
		t.Fatal("wrong passphrase opened the frame")
	}
	if _, err := otherRoom.Open(f); err == nil {
		t.Fatal("other room opened the frame")
	}
	f[len(f)-1] ^= 1
	if _, err := a2.Open(f); err == nil {
		t.Fatal("tampered frame accepted")
	}
	if len(a1.Seal(nil)) != Overhead {
		t.Fatal("Overhead constant is wrong")
	}
	// Beacon and message keys are separate.
	if _, err := a1.Open(a1.SealBeacon(msg)); err == nil {
		t.Fatal("beacon frame opened as a chat frame")
	}
	// Nonces are random: sealing twice differs.
	if bytes.Equal(a1.Seal(msg), a1.Seal(msg)) {
		t.Fatal("nonce reuse")
	}
}

func TestNormalizeRoom(t *testing.T) {
	for _, bad := range []string{"", "has space", "-lead", "a/b", string(make([]byte, 65))} {
		if _, err := NormalizeRoom(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if r, err := NormalizeRoom("  Ops.Team_2 "); err != nil || r != "ops.team_2" {
		t.Errorf("got %q %v", r, err)
	}
}
