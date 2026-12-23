// Package sealed encrypts what the database keeps but must not know, such as the passwords of cameras.
package sealed

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"errors"
	"fmt"
)

// What a key is for.
const (
	Cameras  = "cctv-platform camera addresses"
	Exchange = "cctv-platform keys between sites"
)

const shortestSecret = 32

var ErrOpen = errors.New("it was sealed with another key or for something else")

// Key seals with AES-256-GCM.
type Key struct{ aead cipher.AEAD }

// NewKey takes a random secret, not a password that somebody made up. The purpose keeps two uses of one secret apart.
func NewKey(secret, purpose string) (*Key, error) {
	if len(secret) < shortestSecret {
		return nil, fmt.Errorf("the secret for %s has %d characters and needs %d", purpose, len(secret), shortestSecret)
	}
	key, err := hkdf.Key(sha256.New, []byte(secret), nil, purpose, 32)
	if err != nil {
		return nil, fmt.Errorf("derive the key for %s: %w", purpose, err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &Key{aead}, nil
}

// Seal binds the text to its owner, such as the id of a camera. It cannot be opened for another one, so that nobody
// can move the secret of one camera to another by changing the database.
func (k *Key) Seal(text, owner string) []byte {
	return k.aead.Seal(nil, nil, []byte(text), []byte(owner)) //nolint:gosec // this mode makes a random nonce itself
}

func (k *Key) Open(sealed []byte, owner string) (string, error) {
	text, err := k.aead.Open(nil, nil, sealed, []byte(owner))
	if err != nil {
		return "", ErrOpen
	}
	return string(text), nil
}
