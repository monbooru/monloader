package manifest

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"testing"
	"time"
)

func signed(t *testing.T, priv ed25519.PrivateKey, body string) Signed {
	t.Helper()
	return Signed{Manifest: []byte(body), Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(body)))}
}

func TestAManifestIsReadOnlyWithItsSignature(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	other, _, _ := ed25519.GenerateKey(rand.Reader)
	sum := sha256.Sum256([]byte("{}\n"))
	body := `{"format":1,"at":"2026-12-11T00:00:00Z","files":{"plugins/a.json":"` + hex.EncodeToString(sum[:]) + `"},"withdrawn":[{"kind":"plugins","name":"b"}]}`
	s := signed(t, priv, body)

	m, err := Verify(pub, s)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if err := m.Check("plugins/a.json", []byte("{}\n")); err != nil {
		t.Errorf("listed file: %v", err)
	}
	if err := m.Check("plugins/a.json", []byte("{} \n")); !errors.Is(err, ErrNotListed) {
		t.Errorf("changed bytes: %v", err)
	}
	if err := m.Check("plugins/c.json", []byte("{}\n")); !errors.Is(err, ErrNotListed) {
		t.Errorf("unlisted file: %v", err)
	}
	if !m.IsWithdrawn("plugins", "b") || m.IsWithdrawn("plugins", "a") {
		t.Error("withdrawn list")
	}

	if _, err := Verify(other, s); !errors.Is(err, ErrSignature) {
		t.Errorf("another key: %v", err)
	}
	tampered := s
	tampered.Manifest = []byte(body[:len(body)-2] + ` ]}`)
	if _, err := Verify(pub, tampered); !errors.Is(err, ErrSignature) {
		t.Errorf("tampered: %v", err)
	}
	if _, err := Verify(pub, signed(t, priv, `{"format":2,"at":"2026-12-11T00:00:00Z"}`)); !errors.Is(err, ErrFormat) {
		t.Errorf("format 2: %v", err)
	}
}

func TestAnOlderManifestIsRefused(t *testing.T) {
	m := Manifest{At: time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)}
	if m.NotOlder(m.At) != nil || m.NotOlder(m.At.Add(-time.Hour)) != nil {
		t.Error("the same or a newer manifest is refused")
	}
	if !errors.Is(m.NotOlder(m.At.Add(time.Hour)), ErrOlder) {
		t.Error("an older manifest is taken")
	}
}

func TestParseKey(t *testing.T) {
	if _, err := ParseKey("MFwQDrv9fFtXgZUZsYIWfeKOB/9APklpxthFSBcMDhI="); err != nil {
		t.Errorf("a key: %v", err)
	}
	if _, err := ParseKey("c2hvcnQ="); err == nil {
		t.Error("a short key is taken")
	}
}

func TestABundleChecksEveryFile(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	sum := sha256.Sum256([]byte("a"))
	s := signed(t, priv, `{"format":1,"at":"2026-12-11T00:00:00Z","files":{"taggers/x/model.json":"`+hex.EncodeToString(sum[:])+`"}}`)
	if _, err := (Bundle{Signed: s, Files: map[string][]byte{"taggers/x/model.json": []byte("a")}}).Verify(pub); err != nil {
		t.Errorf("a listed file: %v", err)
	}
	if _, err := (Bundle{Signed: s, Files: map[string][]byte{"taggers/x/model.json": []byte("a"), "taggers/x/extra.json": []byte("b")}}).Verify(pub); !errors.Is(err, ErrNotListed) {
		t.Errorf("an unlisted file: %v", err)
	}
}

func TestTheRegistryKeyReads(t *testing.T) {
	if len(Key()) != ed25519.PublicKeySize {
		t.Error("the key")
	}
}

func TestAManifestOlderThanAWeekIsStale(t *testing.T) {
	m := Manifest{At: time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)}
	if m.Fresh(m.At.Add(MaxAge)) != nil {
		t.Error("a manifest exactly a week old is refused")
	}
	if !errors.Is(m.Fresh(m.At.Add(MaxAge+time.Second)), ErrStale) {
		t.Error("a manifest past a week is taken")
	}
}
