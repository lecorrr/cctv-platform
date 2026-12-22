package licence

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
)

// vendorKeys is set when the program is built, see the Dockerfile. A build without it knows no vendor and takes no
// licence.
var vendorKeys string

// Keys are the vendor's public keys by name. There can be several, so that a key can be replaced.
type Keys map[string]ed25519.PublicKey

func VendorKeys() (Keys, error) { return ParseKeys(vendorKeys) }

// ParseKeys reads what SigningKey.Public writes, separated by commas.
func ParseKeys(text string) (Keys, error) {
	keys := Keys{}
	for part := range strings.SplitSeq(text, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		id, encoded, _ := strings.Cut(part, ":")
		key, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil || len(key) != ed25519.PublicKeySize || id == "" {
			return nil, fmt.Errorf("%q is not a public key of the vendor", part)
		}
		keys[id] = key
	}
	return keys, nil
}

// SigningKey is the vendor's secret. No installation ever sees it.
type SigningKey struct {
	ID      string
	Private ed25519.PrivateKey
}

func NewSigningKey(id string) (SigningKey, error) {
	if !signatureLine.MatchString("--- signed with " + id + " ---") {
		return SigningKey{}, fmt.Errorf("the name of the key %q may have letters, digits, dots and dashes", id)
	}
	_, private, err := ed25519.GenerateKey(rand.Reader)
	return SigningKey{ID: id, Private: private}, err
}

func (k SigningKey) Public() string {
	return k.ID + ":" + base64.StdEncoding.EncodeToString(k.Private.Public().(ed25519.PublicKey))
}

const keyName = "Key-Name"

func (k SigningKey) PEM() ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(k.Private)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Headers: map[string]string{keyName: k.ID}, Bytes: der}), nil
}

func ParseSigningKey(data []byte) (SigningKey, error) {
	block, _ := pem.Decode(data)
	if block == nil || block.Headers[keyName] == "" {
		return SigningKey{}, errors.New("this is not a key of the vendor")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return SigningKey{}, fmt.Errorf("read the vendor's key: %w", err)
	}
	private, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return SigningKey{}, fmt.Errorf("the vendor's key is a %T and not an Ed25519 key", parsed)
	}
	return SigningKey{ID: block.Headers[keyName], Private: private}, nil
}
