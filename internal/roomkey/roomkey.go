// Package roomkey derives all of a room's secrets from its name and passphrase
// and seals/opens frames with ChaCha20-Poly1305.
//
// Nothing here is sent to a server: two people who type the same room name and
// passphrase derive the same keys independently.
package roomkey

import (
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/hkdf"
)

// Argon2id parameters. 64 MiB / 3 passes makes each passphrase guess cost a
// noticeable fraction of a second, which is what protects a room whose
// ciphertext (or DHT rendezvous key) an attacker has captured.
const (
	argonTime    = 3
	argonMemory  = 64 * 1024 // KiB
	argonThreads = 4
)

// FrameVersion is the first byte of every sealed frame.
const FrameVersion byte = 0x01

// Overhead is the number of bytes Seal adds to a plaintext.
const Overhead = 1 + chacha20poly1305.NonceSize + chacha20poly1305.Overhead

var roomNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// NormalizeRoom lower-cases and validates a room name.
func NormalizeRoom(name string) (string, error) {
	n := strings.ToLower(strings.TrimSpace(name))
	if !roomNameRE.MatchString(n) {
		return "", fmt.Errorf("invalid room name %q: use 1-64 characters from a-z 0-9 . _ - (starting with a letter or digit)", name)
	}
	return n, nil
}

// Keys holds everything derived from (room, passphrase).
type Keys struct {
	Room string

	msg    cipher.AEAD // chat, hello and ack frames
	beacon cipher.AEAD // LAN discovery beacons

	// RoomID binds signatures to this room; it is never sent in clear.
	RoomID [32]byte
	// Rendezvous is the public DHT namespace. It is a one-way hash of the
	// room key, so it reveals nothing about the room name or passphrase.
	Rendezvous string
	// Check is 3 hex digits (12 bits) carried in invites so a joiner who
	// mistypes the passphrase is told at once instead of silently finding
	// nobody. It is too short to confirm a guess on its own (1 in 4096 wrong
	// passphrases also match), and each guess still costs a full Argon2id run.
	Check string
}

// Derive runs Argon2id once and expands the result with HKDF into
// independent sub-keys.
func Derive(room, passphrase string) (*Keys, error) {
	room, err := NormalizeRoom(room)
	if err != nil {
		return nil, err
	}
	if passphrase == "" {
		return nil, errors.New("passphrase must not be empty")
	}
	salt := sha256.Sum256([]byte("ghostchat/v1/room-salt:" + room))
	master := argon2.IDKey([]byte(passphrase), salt[:], argonTime, argonMemory, argonThreads, 32)

	expand := func(label string) []byte {
		out := make([]byte, 32)
		r := hkdf.New(sha256.New, master, nil, []byte("ghostchat/v1/"+label))
		if _, err := io.ReadFull(r, out); err != nil {
			panic(err) // cannot happen for 32 bytes of HKDF-SHA256
		}
		return out
	}

	k := &Keys{Room: room}
	if k.msg, err = chacha20poly1305.New(expand("message-key")); err != nil {
		return nil, err
	}
	if k.beacon, err = chacha20poly1305.New(expand("beacon-key")); err != nil {
		return nil, err
	}
	copy(k.RoomID[:], expand("room-id"))
	rv := expand("rendezvous")
	k.Rendezvous = "ghostchat-rv-" + hex.EncodeToString(rv[:16])
	k.Check = hex.EncodeToString(expand("invite-check")[:2])[:3]
	return k, nil
}

// Associated data binds each ciphertext to its purpose and frame version.
// These slices are read-only after init and never appended to.
var (
	msgAD    = []byte("ghostchat/v1/frame\x01")
	beaconAD = []byte("ghostchat/v1/beacon\x01")
)

// ErrOpen means a frame failed authentication: wrong room, wrong passphrase,
// or tampering. Callers treat all three the same way: drop it.
var ErrOpen = errors.New("frame did not decrypt with this room's key")

// Seal encrypts a frame for the room: version || nonce || ciphertext+tag.
func (k *Keys) Seal(plaintext []byte) []byte { return seal(k.msg, msgAD, plaintext) }

// Open reverses Seal.
func (k *Keys) Open(frame []byte) ([]byte, error) { return open(k.msg, msgAD, frame) }

// SealBeacon / OpenBeacon use a separate key so a beacon can never be
// replayed as a chat frame or vice versa.
func (k *Keys) SealBeacon(plaintext []byte) []byte { return seal(k.beacon, beaconAD, plaintext) }
func (k *Keys) OpenBeacon(frame []byte) ([]byte, error) {
	return open(k.beacon, beaconAD, frame)
}

func seal(a cipher.AEAD, ad, plaintext []byte) []byte {
	out := make([]byte, 1+a.NonceSize(), Overhead+len(plaintext))
	out[0] = FrameVersion
	if _, err := rand.Read(out[1:]); err != nil {
		panic(err)
	}
	nonce := out[1 : 1+a.NonceSize()]
	return a.Seal(out, nonce, plaintext, ad)
}

func open(a cipher.AEAD, ad, frame []byte) ([]byte, error) {
	if len(frame) < Overhead || frame[0] != FrameVersion {
		return nil, ErrOpen
	}
	nonce := frame[1 : 1+a.NonceSize()]
	pt, err := a.Open(nil, nonce, frame[1+a.NonceSize():], ad)
	if err != nil {
		return nil, ErrOpen
	}
	return pt, nil
}
