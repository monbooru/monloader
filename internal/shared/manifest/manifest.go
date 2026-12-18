// Package manifest reads the registry's signed manifest: the sha256 of
// every file under plugins/, taggers/ and upscalers/, and what the registry
// withdraws. An app installs a plugin or a model the manifest lists
// without a release of its own listing it.
package manifest

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// RegistryKey is the public half of the key the registry signs with.
const RegistryKey = "EZgCR32+ZAs/QZF7nsy1qDDscuwr+ik+ZfmPEFCJihA="

var (
	ErrSignature = errors.New("the registry's signature does not match")
	ErrFormat    = errors.New("the registry's manifest is not one this version reads")
	ErrNotListed = errors.New("the registry's manifest does not list this file")
	ErrWithdrawn = errors.New("the registry withdrew it")
	ErrOlder     = errors.New("the registry's manifest is older than one already seen")
	ErrStale     = errors.New("the registry's manifest is more than 7 days old")
)

// MaxAge is how old a manifest may be: the registry signs one every day, so
// an older one is a replay or a registry that stopped signing.
const MaxAge = 7 * 24 * time.Hour

type Withdrawn struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

type Manifest struct {
	Format    int               `json:"format"`
	At        time.Time         `json:"at"`
	Files     map[string]string `json:"files"`
	Withdrawn []Withdrawn       `json:"withdrawn"`
}

// Signed is the manifest as the registry publishes it, passed along whole:
// its bytes and their signature, base64.
type Signed struct {
	Manifest  []byte `json:"manifest"`
	Signature string `json:"signature"`
}

// ParseKey reads a raw ed25519 public key, base64.
func ParseKey(s string) (ed25519.PublicKey, error) {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("not an ed25519 public key")
	}
	return ed25519.PublicKey(b), nil
}

// Verify checks the signature with key, then reads the manifest.
func Verify(key ed25519.PublicKey, s Signed) (Manifest, error) {
	sig, err := base64.StdEncoding.DecodeString(s.Signature)
	if err != nil || len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, s.Manifest, sig) {
		return Manifest{}, ErrSignature
	}
	var m Manifest
	if err := json.Unmarshal(s.Manifest, &m); err != nil || m.Format != 1 || m.At.IsZero() {
		return Manifest{}, ErrFormat
	}
	return m, nil
}

// Check is nil when the manifest lists the file at path with these bytes.
func (m Manifest) Check(path string, data []byte) error {
	want, ok := m.Files[path]
	sum := sha256.Sum256(data)
	if !ok || want != hex.EncodeToString(sum[:]) {
		return fmt.Errorf("%s: %w", path, ErrNotListed)
	}
	return nil
}

// IsWithdrawn reports whether the registry withdrew kind/name.
func (m Manifest) IsWithdrawn(kind, name string) bool {
	for _, w := range m.Withdrawn {
		if w.Kind == kind && w.Name == name {
			return true
		}
	}
	return false
}

// Fresh is nil unless the manifest is more than MaxAge old at now.
func (m Manifest) Fresh(now time.Time) error {
	if now.Sub(m.At) > MaxAge {
		return ErrStale
	}
	return nil
}

// NotOlder is nil unless the manifest is older than seen, the newest one
// an app accepted before: an old manifest could list what was withdrawn.
func (m Manifest) NotOlder(seen time.Time) error {
	if m.At.Before(seen) {
		return ErrOlder
	}
	return nil
}

// Bundle is what an app passes along with an install: the signed manifest
// and the registry files of the entry, by their path in the registry.
type Bundle struct {
	Signed
	Files map[string][]byte `json:"files"`
}

// Verify checks the signature, then every file of the bundle.
func (b Bundle) Verify(key ed25519.PublicKey) (Manifest, error) {
	m, err := Verify(key, b.Signed)
	if err != nil {
		return Manifest{}, err
	}
	for path, data := range b.Files {
		if err := m.Check(path, data); err != nil {
			return Manifest{}, err
		}
	}
	return m, nil
}

// Key is RegistryKey, read.
func Key() ed25519.PublicKey {
	k, err := ParseKey(RegistryKey)
	if err != nil {
		panic(err)
	}
	return k
}
