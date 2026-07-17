package secretbox

import (
	"crypto/rand"
	"encoding/base64"
	"testing"
)

func key32() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.StdEncoding.EncodeToString(b)
}

func TestRoundTrip(t *testing.T) {
	box, err := New(key32())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, pt := range []string{"", "hello", "ghp_abc123", "example:token-with-:colons"} {
		ct, err := box.Encrypt(pt)
		if err != nil {
			t.Fatalf("Encrypt(%q): %v", pt, err)
		}
		if ct == pt && pt != "" {
			t.Fatalf("ciphertext equals plaintext for %q", pt)
		}
		got, err := box.Decrypt(ct)
		if err != nil {
			t.Fatalf("Decrypt: %v", err)
		}
		if got != pt {
			t.Fatalf("round-trip mismatch: got %q want %q", got, pt)
		}
	}
}

func TestNonceIsRandom(t *testing.T) {
	box, _ := New(key32())
	a, _ := box.Encrypt("same")
	b, _ := box.Encrypt("same")
	if a == b {
		t.Fatal("expected different ciphertext for same plaintext (random nonce)")
	}
}

func TestWrongKeyFails(t *testing.T) {
	a, _ := New(key32())
	b, _ := New(key32())
	ct, _ := a.Encrypt("secret")
	if _, err := b.Decrypt(ct); err == nil {
		t.Fatal("expected decrypt with wrong key to fail")
	}
}

func TestBadKeyLength(t *testing.T) {
	short := base64.StdEncoding.EncodeToString(make([]byte, 16))
	if _, err := New(short); err == nil {
		t.Fatal("expected error for 16-byte key")
	}
	if _, err := New("not-base64!!!"); err == nil {
		t.Fatal("expected error for non-base64 key")
	}
}

func TestDecryptGarbage(t *testing.T) {
	box, _ := New(key32())
	if _, err := box.Decrypt("!!!not base64"); err == nil {
		t.Fatal("expected error for non-base64 ciphertext")
	}
	if _, err := box.Decrypt(base64.StdEncoding.EncodeToString([]byte("short"))); err == nil {
		t.Fatal("expected error for too-short ciphertext")
	}
}
