package pii

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func key(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

func newCipher(t *testing.T, active string) *Cipher {
	t.Helper()
	c, err := New(map[string][]byte{"k1": key(1), "k2": key(2)}, active, key(9))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSealOpenRoundTrip(t *testing.T) {
	c := newCipher(t, "k1")
	blob, err := c.Seal("+94771234567", "identity.users.phone")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(blob, []byte("4567")) {
		t.Fatal("ciphertext contains plaintext")
	}
	got, err := c.Open(blob, "identity.users.phone")
	if err != nil || got != "+94771234567" {
		t.Fatalf("Open = %q, %v", got, err)
	}
}

func TestSealIsRandomised(t *testing.T) {
	c := newCipher(t, "k1")
	a, _ := c.Seal("same", "col")
	b, _ := c.Seal("same", "col")
	if bytes.Equal(a, b) {
		t.Fatal("two seals of the same value must differ (random nonce)")
	}
}

func TestCiphertextIsBoundToItsColumn(t *testing.T) {
	c := newCipher(t, "k1")
	blob, _ := c.Seal("+94771234567", "identity.users.phone")
	if _, err := c.Open(blob, "profile.emergency_contacts.phone"); !errors.Is(err, ErrUndecryptable) {
		t.Fatalf("opening under another column must fail, got %v", err)
	}
}

func TestTamperingIsDetected(t *testing.T) {
	c := newCipher(t, "k1")
	blob, _ := c.Seal("199012345678", "profile.driver_documents.document_number")
	blob[len(blob)-1] ^= 0xFF
	if _, err := c.Open(blob, "profile.driver_documents.document_number"); !errors.Is(err, ErrUndecryptable) {
		t.Fatalf("tampered value must fail, got %v", err)
	}
	for _, bad := range [][]byte{nil, {1}, {2, 0}, {1, 9, 'k'}} {
		if _, err := c.Open(bad, "c"); !errors.Is(err, ErrUndecryptable) {
			t.Fatalf("malformed %v must fail, got %v", bad, err)
		}
	}
}

func TestOldKeysStillDecryptAfterRotation(t *testing.T) {
	old := newCipher(t, "k1")
	blob, _ := old.Seal("ishan.f@mail.com", "identity.users.email")
	rotated := newCipher(t, "k2")
	if got, err := rotated.Open(blob, "identity.users.email"); err != nil || got != "ishan.f@mail.com" {
		t.Fatalf("rotated cipher must open k1 values: %q, %v", got, err)
	}
	if fresh, _ := rotated.Seal("x", "c"); string(fresh[2:4]) != "k2" {
		t.Fatal("new values must use the active key")
	}
}

func TestBlindIndexIsDeterministicAndDomainSeparated(t *testing.T) {
	c := newCipher(t, "k1")
	a := c.BlindIndex(DomainPhone, "+94771234567")
	if !bytes.Equal(a, c.BlindIndex(DomainPhone, "+94771234567")) {
		t.Fatal("same input must give the same index")
	}
	if bytes.Equal(a, c.BlindIndex(DomainDocument, "+94771234567")) {
		t.Fatal("domains must not collide")
	}
	other, _ := New(map[string][]byte{"k1": key(1)}, "k1", key(8))
	if bytes.Equal(a, other.BlindIndex(DomainPhone, "+94771234567")) {
		t.Fatal("a different key must give a different index")
	}
}

func TestNewRejectsBadKeys(t *testing.T) {
	if _, err := New(map[string][]byte{"k1": key(1)}, "k9", key(9)); err == nil || !strings.Contains(err.Error(), "active key") {
		t.Fatalf("want missing active key error, got %v", err)
	}
	if _, err := New(map[string][]byte{"k1": []byte("short")}, "k1", key(9)); err == nil {
		t.Fatal("want bad key size error")
	}
}

func TestHints(t *testing.T) {
	cases := map[string]string{
		PhoneHint("+94771234567"):     "+94 77 ••• 4567",
		PhoneHint("0771234567"):       "•••",
		EmailHint("ishan.f@mail.com"): "ish•••@mail.com",
		EmailHint("ab@mail.com"):      "a•••@mail.com",
		NumberHint("199012345678"):    "••••5678",
		NumberHint("123"):             "••••",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
