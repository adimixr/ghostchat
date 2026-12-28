// Package identity manages the node's long-term Ed25519 key. The libp2p peer
// ID (the shareable "Your ID") is derived from its public half.
package identity

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/peer"
)

// Identity is an Ed25519 key in both stdlib and libp2p form.
type Identity struct {
	Priv   ed25519.PrivateKey
	P2P    crypto.PrivKey
	PeerID peer.ID
}

func fromSeed(seed []byte) (*Identity, error) {
	priv := ed25519.NewKeyFromSeed(seed)
	pk, err := crypto.UnmarshalEd25519PrivateKey(priv)
	if err != nil {
		return nil, err
	}
	id, err := peer.IDFromPrivateKey(pk)
	if err != nil {
		return nil, err
	}
	return &Identity{Priv: priv, P2P: pk, PeerID: id}, nil
}

// Ephemeral returns a fresh identity that is never written to disk.
func Ephemeral() (*Identity, error) {
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		return nil, err
	}
	return fromSeed(seed)
}

// DefaultPath is <user config dir>/ghostchat/identity.key.
func DefaultPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "ghostchat", "identity.key"), nil
}

// LoadOrCreate reads the 32-byte seed at path, creating it (mode 0600) if
// missing. Only the key lives on disk; messages never do.
func LoadOrCreate(path string) (*Identity, bool, error) {
	seed, err := os.ReadFile(path)
	if err == nil {
		if len(seed) != ed25519.SeedSize {
			return nil, false, fmt.Errorf("%s: expected %d bytes, found %d", path, ed25519.SeedSize, len(seed))
		}
		id, err := fromSeed(seed)
		return id, false, err
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, false, err
	}
	seed = make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		return nil, false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, false, err
	}
	if err := os.WriteFile(path, seed, 0o600); err != nil {
		return nil, false, err
	}
	id, err := fromSeed(seed)
	return id, true, err
}

// PubKeyFromPeerID extracts the Ed25519 key embedded in a peer ID.
func PubKeyFromPeerID(id peer.ID) (ed25519.PublicKey, error) {
	pk, err := id.ExtractPublicKey()
	if err != nil {
		return nil, err
	}
	raw, err := pk.Raw()
	if err != nil {
		return nil, err
	}
	if pk.Type() != crypto.Ed25519 || len(raw) != ed25519.PublicKeySize {
		return nil, errors.New("peer ID does not hold an Ed25519 key")
	}
	return ed25519.PublicKey(raw), nil
}

// PeerIDFromPubKey is the inverse of PubKeyFromPeerID.
func PeerIDFromPubKey(pub ed25519.PublicKey) (peer.ID, error) {
	pk, err := crypto.UnmarshalEd25519PublicKey(pub)
	if err != nil {
		return "", err
	}
	return peer.IDFromPublicKey(pk)
}

// Short returns the last 6 characters of a peer ID, used as a visible
// fingerprint next to nicknames so two people can't pass as each other.
func Short(id peer.ID) string {
	s := id.String()
	if len(s) <= 6 {
		return s
	}
	return s[len(s)-6:]
}
