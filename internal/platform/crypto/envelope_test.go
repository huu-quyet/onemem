package crypto

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"
)

func testKeyring(t *testing.T) *Keyring {
	t.Helper()
	master := make([]byte, 32)
	if _, err := rand.Read(master); err != nil {
		t.Fatal(err)
	}
	k, err := NewKeyring(master)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestSealRoundTrip(t *testing.T) {
	k := testKeyring(t)
	plain := []byte(`{"tool":"shell","output":"secret"}`)
	sealed, err := k.Seal("tenant-a", "events.extra", plain)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sealed, Prefix) {
		t.Fatalf("sealed value lacks prefix: %q", sealed)
	}
	if strings.Contains(sealed, "secret") {
		t.Fatal("ciphertext leaks plaintext")
	}
	out, ok, err := k.Open("tenant-a", "events.extra", sealed)
	if err != nil || !ok {
		t.Fatalf("open: ok=%v err=%v", ok, err)
	}
	if !bytes.Equal(out, plain) {
		t.Fatalf("round trip mismatch: %q", out)
	}
}

func TestSealRandomized(t *testing.T) {
	k := testKeyring(t)
	a, _ := k.Seal("t", "events.extra", []byte("x"))
	b, _ := k.Seal("t", "events.extra", []byte("x"))
	if a == b {
		t.Fatal("two seals produced identical ciphertext")
	}
}

func TestOpenBindsTenantAndField(t *testing.T) {
	k := testKeyring(t)
	sealed, err := k.Seal("tenant-a", "events.extra", []byte("payload"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := k.Open("tenant-b", "events.extra", sealed); err == nil {
		t.Fatal("ciphertext opened under a different tenant")
	}
	if _, _, err := k.Open("tenant-a", "events.tool", sealed); err == nil {
		t.Fatal("ciphertext opened under a different field")
	}
}

func TestOpenDetectsTampering(t *testing.T) {
	k := testKeyring(t)
	sealed, err := k.Seal("t", "events.extra", []byte("payload"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(sealed, Prefix))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) < 8 {
		t.Fatalf("unexpected envelope length %d", len(raw))
	}
	// Flip a ciphertext byte rather than the last base64 character: the final
	// character of a RawURLEncoding group carries padding bits, so flipping it
	// can decode to the same plaintext and make this test flaky.
	raw[0] ^= 0x01
	tampered := Prefix + base64.RawURLEncoding.EncodeToString(raw)
	if _, _, err := k.Open("t", "events.extra", tampered); err == nil {
		t.Fatal("tampered envelope opened")
	}
}

func TestOpenPassesPlaintextThrough(t *testing.T) {
	k := testKeyring(t)
	out, ok, err := k.Open("t", "events.extra", `{"legacy":true}`)
	if err != nil || ok || out != nil {
		t.Fatalf("unprefixed value was not passed through: out=%v ok=%v err=%v", out, ok, err)
	}
}

func TestNewKeyringRejectsWrongSize(t *testing.T) {
	if _, err := NewKeyring(make([]byte, 16)); err == nil {
		t.Fatal("16-byte key accepted")
	}
}

func TestParseKey(t *testing.T) {
	raw := make([]byte, 32)
	raw[0] = 0xfb
	for _, enc := range []string{
		"eyJhIjoxfQ==", // valid std base64, 8 bytes
	} {
		if _, err := ParseKey(enc); err != nil {
			t.Fatalf("ParseKey(%q): %v", enc, err)
		}
	}
	if _, err := ParseKey(""); err == nil {
		t.Fatal("empty key accepted")
	}
}
