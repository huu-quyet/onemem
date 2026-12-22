// Package crypto implements optional envelope encryption for blobs that are
// stored for completeness but never indexed. Indexed content (event text, FTS
// columns) must stay plaintext so search keeps working.
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

// Prefix marks a value produced by Seal. Values without it are returned
// unchanged by Open, which keeps existing rows readable after enabling
// encryption.
const Prefix = "enc:v1:"

// Keyring derives one data key per (tenant, field) from the master key. The
// derivation is deterministic, so no wrapped key needs its own table: the
// master key alone can open every tenant's blobs, and a leaked tenant key would
// only cover that tenant's field.
type Keyring struct {
	master []byte
}

// NewKeyring validates and copies the master key. 32 bytes is the AES-256 size.
func NewKeyring(master []byte) (*Keyring, error) {
	if len(master) != 32 {
		return nil, fmt.Errorf("encryption key must be 32 bytes, got %d", len(master))
	}
	key := make([]byte, len(master))
	copy(key, master)
	return &Keyring{master: key}, nil
}

// ParseKey accepts standard or URL-safe base64 and returns the raw bytes.
func ParseKey(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("encryption key is empty")
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.RawURLEncoding.DecodeString(s)
}

func (k *Keyring) dataKey(tenantID, field string) ([]byte, error) {
	key, err := hkdf.Key(sha256.New, k.master, []byte(tenantID), "onemem-envelope:"+field, 32)
	if err != nil {
		return nil, fmt.Errorf("derive data key: %w", err)
	}
	return key, nil
}

func aad(tenantID, field string) []byte {
	return []byte("onemem:" + tenantID + ":" + field)
}

// Seal encrypts plaintext for one tenant field and returns a printable value.
func (k *Keyring) Seal(tenantID, field string, plaintext []byte) (string, error) {
	key, err := k.dataKey(tenantID, field)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, plaintext, aad(tenantID, field))
	return Prefix + base64.RawURLEncoding.EncodeToString(sealed), nil
}

// Open decrypts a value produced by Seal. A value without the prefix is
// returned as-is (nil, false, nil) so callers can fall back to plaintext.
func (k *Keyring) Open(tenantID, field, value string) ([]byte, bool, error) {
	if !strings.HasPrefix(value, Prefix) {
		return nil, false, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(value, Prefix))
	if err != nil {
		return nil, true, fmt.Errorf("decode envelope: %w", err)
	}
	key, err := k.dataKey(tenantID, field)
	if err != nil {
		return nil, true, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, true, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, true, err
	}
	if len(raw) < gcm.NonceSize() {
		return nil, true, errors.New("envelope is truncated")
	}
	nonce, body := raw[:gcm.NonceSize()], raw[gcm.NonceSize():]
	out, err := gcm.Open(nil, nonce, body, aad(tenantID, field))
	if err != nil {
		return nil, true, fmt.Errorf("open envelope: %w", err)
	}
	return out, true, nil
}
