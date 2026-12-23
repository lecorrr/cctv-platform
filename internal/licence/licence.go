// Package licence says what an installation may do. It asks nobody: the vendor signs a file, and every build knows the
// vendor's public keys.
package licence

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Feature is a part of the platform that is sold on its own. An older version ignores a feature that it does not know.
type Feature string

const (
	AppearanceSearch Feature = "appearance-search"
	Video            Feature = "video"
	// Exchange is for a centre and for each of its sites.
	Exchange Feature = "exchange"
)

func Features() []Feature { return []Feature{AppearanceSearch, Video, Exchange} }

const format = 1

// Terms are what the vendor grants to one installation.
type Terms struct {
	Format       int       `json:"format"`
	ID           uuid.UUID `json:"id"`
	Installation uuid.UUID `json:"installation"`
	Customer     string    `json:"customer"`
	Issued       time.Time `json:"issued"`
	// The first moment that is not covered.
	Until    time.Time `json:"until"`
	Cameras  int       `json:"cameras"`
	Features []Feature `json:"features"`
}

// NewTerms refuses what could only be a mistake.
func NewTerms(installation uuid.UUID, customer string, issued, until time.Time, cameras int, features []Feature) (Terms, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return Terms{}, err
	}
	for _, f := range features {
		if !slices.Contains(Features(), f) {
			return Terms{}, fmt.Errorf("there is no feature %q, only %q", f, Features())
		}
	}
	t := Terms{
		Format: format, ID: id, Installation: installation, Customer: strings.TrimSpace(customer),
		Issued: issued.UTC().Truncate(time.Second), Until: until.UTC().Truncate(time.Second),
		Cameras: cameras, Features: slices.Compact(slices.Sorted(slices.Values(features))),
	}
	return t, t.check()
}

func (t Terms) check() error {
	switch {
	case t.Format != format:
		return fmt.Errorf("the licence has the format %d and this version reads %d: update the platform first", t.Format, format)
	case t.ID == uuid.Nil || t.Installation == uuid.Nil:
		return errors.New("the licence names no installation")
	case t.Customer == "":
		return errors.New("the licence names no customer")
	case t.Cameras < 1:
		return errors.New("the licence covers no cameras")
	case !t.Until.After(t.Issued):
		return errors.New("the licence ends before it starts")
	}
	return nil
}

func (t Terms) Covers(f Feature) bool { return slices.Contains(t.Features, f) }

// LastDay is the last one that is covered.
func (t Terms) LastDay() string { return t.Until.Add(-1).Format(time.DateOnly) }

func (t Terms) String() string {
	return fmt.Sprintf("%s, %d cameras, until %s, features: %s", t.Customer, t.Cameras, t.LastDay(), Names(t.Features))
}

func Names(features []Feature) string {
	if len(features) == 0 {
		return "none"
	}
	names := make([]string, len(features))
	for i, f := range features {
		names[i] = string(f)
	}
	return strings.Join(names, ", ")
}

// ErrInvalid is a file that no vendor signed in this form.
var ErrInvalid = errors.New("this is not a valid licence")

var signatureLine = regexp.MustCompile(`(?m)^--- signed with ([a-zA-Z0-9.-]+) ---$`)

// What is signed starts with this, so that no other signature of the same key can pass for a licence.
const purpose = "cctv-platform licence\n"

// Sign writes the terms as people can read them, and the signature below.
func (t Terms) Sign(key SigningKey) (string, error) {
	if err := t.check(); err != nil {
		return "", err
	}
	text, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return "", err
	}
	text = append(text, '\n')
	signature := ed25519.Sign(key.Private, append([]byte(purpose), text...))
	return fmt.Sprintf("%s--- signed with %s ---\n%s\n", text, key.ID, base64.StdEncoding.EncodeToString(signature)), nil
}

// Parse returns the terms only if one of the vendor's keys signed exactly this text. Line ends may have changed on the
// way, because licences travel by mail and on memory sticks.
func Parse(text string, vendor Keys) (Terms, error) {
	text = strings.TrimPrefix(strings.ReplaceAll(text, "\r\n", "\n"), "\ufeff")
	line := signatureLine.FindStringSubmatchIndex(text)
	if line == nil {
		return Terms{}, fmt.Errorf("%w: it has no signature", ErrInvalid)
	}
	terms, id := text[:line[0]], text[line[2]:line[3]]
	key, known := vendor[id]
	if !known {
		return Terms{}, fmt.Errorf("%w: this version does not know the vendor's key %s", ErrInvalid, id)
	}
	signature, err := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(text[line[1]:]))
	if err != nil || !ed25519.Verify(key, []byte(purpose+terms), signature) {
		return Terms{}, fmt.Errorf("%w: the signature does not fit the text", ErrInvalid)
	}
	var t Terms
	decoder := json.NewDecoder(bytes.NewReader([]byte(terms)))
	// A field that this version does not know may be a restriction, so it is not passed over.
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&t); err != nil {
		return Terms{}, fmt.Errorf("%w: it was made for another version: %w", ErrInvalid, err)
	}
	if err := t.check(); err != nil {
		return Terms{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return t, nil
}

// Request is what the vendor needs to know. The administrator of a site sends it, and it holds nothing secret.
type Request struct {
	Installation uuid.UUID `json:"installation"`
	Version      string    `json:"version"`
	Usage
}
