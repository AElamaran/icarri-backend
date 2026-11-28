// Package pii protects personal data at rest: phone numbers, emails, NIC and licence numbers, and
// bank account numbers are stored only as
//
//   - *_enc: AES-256-GCM ciphertext, bound to its column so a value copied into another column
//     fails to decrypt;
//   - *_bidx: an HMAC-SHA256 blind index, for exact-match lookups without decrypting;
//   - *_hint: a masked form safe to show, such as "+94 77 ••• 4567".
//
// Keys come from config (Secret Manager in the cloud). Several keys can be loaded so old
// ciphertexts still decrypt after the active key rotates.
package pii

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const version = 1

// Domains separate blind indexes, so a phone index never equals an NIC index of the same digits.
const (
	DomainPhone    = "phone"
	DomainEmail    = "email"
	DomainDocument = "document-number"
	DomainAccount  = "bank-account"
)

// Cipher encrypts and indexes personal data.
type Cipher struct {
	active string
	aeads  map[string]cipher.AEAD
	bidx   []byte
}

// New builds a Cipher from the key ring, the id of the key used for new values, and the
// blind-index key.
func New(keys map[string][]byte, active string, blindIndexKey []byte) (*Cipher, error) {
	if len(blindIndexKey) != 32 {
		return nil, errors.New("pii: blind index key must be 32 bytes")
	}
	c := &Cipher{active: active, aeads: map[string]cipher.AEAD{}, bidx: blindIndexKey}
	for id, k := range keys {
		if id == "" || len(id) > 255 {
			return nil, fmt.Errorf("pii: invalid key id %q", id)
		}
		block, err := aes.NewCipher(k)
		if err != nil {
			return nil, fmt.Errorf("pii: key %s: %w", id, err)
		}
		aead, err := cipher.NewGCM(block)
		if err != nil {
			return nil, err
		}
		c.aeads[id] = aead
	}
	if _, ok := c.aeads[active]; !ok {
		return nil, fmt.Errorf("pii: active key %q is not in the key ring", active)
	}
	return c, nil
}

// Seal encrypts value for one column, e.g. Seal("+94771234567", "identity.users.phone").
// Layout: version | key id length | key id | nonce | ciphertext+tag.
func (c *Cipher) Seal(value, column string) ([]byte, error) {
	aead := c.aeads[c.active]
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	out := make([]byte, 0, 2+len(c.active)+len(nonce)+len(value)+aead.Overhead())
	out = append(out, version, byte(len(c.active)))
	out = append(out, c.active...)
	out = append(out, nonce...)
	return aead.Seal(out, nonce, []byte(value), []byte(column)), nil
}

// ErrUndecryptable means the blob is malformed, uses an unknown key, was altered, or belongs to
// a different column.
var ErrUndecryptable = errors.New("pii: value cannot be decrypted")

// Open decrypts a value sealed for column.
func (c *Cipher) Open(blob []byte, column string) (string, error) {
	if len(blob) < 2 || blob[0] != version {
		return "", ErrUndecryptable
	}
	idLen := int(blob[1])
	if len(blob) < 2+idLen {
		return "", ErrUndecryptable
	}
	aead, ok := c.aeads[string(blob[2:2+idLen])]
	if !ok {
		return "", ErrUndecryptable
	}
	rest := blob[2+idLen:]
	if len(rest) < aead.NonceSize()+aead.Overhead() {
		return "", ErrUndecryptable
	}
	plain, err := aead.Open(nil, rest[:aead.NonceSize()], rest[aead.NonceSize():], []byte(column))
	if err != nil {
		return "", ErrUndecryptable
	}
	return string(plain), nil
}

// BlindIndex returns the lookup index of a normalised value within a domain.
func (c *Cipher) BlindIndex(domain, value string) []byte {
	m := hmac.New(sha256.New, c.bidx)
	m.Write([]byte(domain))
	m.Write([]byte{0})
	m.Write([]byte(value))
	return m.Sum(nil)
}

// PhoneHint masks an E.164 Sri Lankan mobile: +94771234567 → "+94 77 ••• 4567".
func PhoneHint(e164 string) string {
	if len(e164) != 12 || !strings.HasPrefix(e164, "+94") {
		return "•••"
	}
	return "+94 " + e164[3:5] + " ••• " + e164[8:]
}

// EmailHint masks an email: ishan.f@mail.com → "ish•••@mail.com".
func EmailHint(email string) string {
	local, domain, ok := strings.Cut(email, "@")
	if !ok || local == "" {
		return "•••"
	}
	keep := 3
	if n := utf8.RuneCountInString(local); n <= 3 {
		keep = 1
	}
	return string([]rune(local)[:keep]) + "•••@" + domain
}

// NumberHint keeps the last four characters: 199012345678 → "••••5678".
func NumberHint(s string) string {
	r := []rune(s)
	if len(r) <= 4 {
		return "••••"
	}
	return "••••" + string(r[len(r)-4:])
}
