// Package secretbox encrypts small secrets (API tokens) for storage at rest
// using AES-256-GCM with a single server-held master key. The key comes from
// the ENCRYPTION_KEY env var (see internal/config); ciphertext is what lands
// in the database, so a leaked DB file alone does not expose the tokens.
//
// Format: Encrypt returns base64(nonce || ciphertext||tag). Each call uses a
// fresh random 12-byte nonce, so encrypting the same plaintext twice yields
// different output — that's expected and fine for at-rest storage.
package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
)

// Box holds an initialized AES-GCM AEAD. Construct one with New; a nil *Box is
// never valid (callers gate on the presence of an ENCRYPTION_KEY before
// building one).
type Box struct {
	aead cipher.AEAD
}

// New decodes a base64-encoded 32-byte key and returns a Box. The key must be
// exactly 32 bytes after decoding (AES-256); anything else is an error so a
// misconfigured key fails loudly at startup rather than silently weakening
// encryption.
func New(base64Key string) (*Box, error) {
	key, err := base64.StdEncoding.DecodeString(base64Key)
	if err != nil {
		return nil, fmt.Errorf("secretbox: ENCRYPTION_KEY is not valid base64: %w", err)
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("secretbox: ENCRYPTION_KEY must decode to 32 bytes, got %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("secretbox: new cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("secretbox: new gcm: %w", err)
	}
	return &Box{aead: aead}, nil
}

// Encrypt seals plaintext and returns base64(nonce || ciphertext). A fresh
// random nonce is prepended so Open can recover it.
func (b *Box) Encrypt(plaintext string) (string, error) {
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("secretbox: read nonce: %w", err)
	}
	sealed := b.aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return base64.StdEncoding.EncodeToString(sealed), nil
}

// Decrypt reverses Encrypt. It returns an error if the input is malformed or
// fails authentication (wrong key or tampered ciphertext).
func (b *Box) Decrypt(token string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(token)
	if err != nil {
		return "", fmt.Errorf("secretbox: ciphertext is not valid base64: %w", err)
	}
	ns := b.aead.NonceSize()
	if len(raw) < ns {
		return "", errors.New("secretbox: ciphertext too short")
	}
	nonce, ct := raw[:ns], raw[ns:]
	plaintext, err := b.aead.Open(nil, nonce, ct, nil)
	if err != nil {
		return "", fmt.Errorf("secretbox: decrypt: %w", err)
	}
	return string(plaintext), nil
}
