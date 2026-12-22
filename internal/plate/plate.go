// Package plate normalises and compares vehicle licence plates.
package plate

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
)

const (
	minLength = 2
	maxLength = 12
	// A pattern with fewer known characters matches a large part of all plates.
	minPatternCharacters = 2
)

var ErrInvalid = errors.New("not a licence plate")

// Plates use the letters that look the same in both alphabets, and people type either one.
var latinLookalikes = map[rune]rune{
	'А': 'A', 'В': 'B', 'Е': 'E', 'І': 'I', 'К': 'K', 'М': 'M', 'Н': 'H',
	'О': 'O', 'Р': 'P', 'С': 'C', 'Т': 'T', 'У': 'Y', 'Х': 'X',
}

// Characters that plate readers take for one another: each one above stands under its representative below.
const (
	confusable     = "OQDILZSGB"
	representative = "000112568"
)

// Normalise returns the plate in upper case Latin letters and digits without separators.
func Normalise(text string) (string, error) {
	out, err := clean(text, "")
	if err != nil {
		return "", err
	}
	if len(out) < minLength || len(out) > maxLength {
		return "", fmt.Errorf("%w: %d characters, expected %d to %d", ErrInvalid, len(out), minLength, maxLength)
	}
	return out, nil
}

// Skeleton maps characters that readers confuse to one, so that AA1234BO and AA12348O are equal.
func Skeleton(normalised string) string {
	return strings.Map(func(r rune) rune {
		if i := strings.IndexRune(confusable, r); i >= 0 {
			return rune(representative[i])
		}
		return r
	}, normalised)
}

// Confusable returns the two halves of the mapping behind Skeleton, for a database that applies it itself.
func Confusable() (from, to string) { return confusable, representative }

// Parts returns pieces of the plate of which every text up to so many edits away contains at least one, so that a
// quick search for them can come before the slow comparison. There is one piece more than edits, and a character
// between each two: no edit damages two pieces, not even a swap of neighbours. Nil means that the plate is too short.
func Parts(normalised string, edits int) []string {
	count, total := edits+1, len(normalised)-edits
	if total < count {
		return nil
	}
	parts := make([]string, count)
	start := 0
	for i := range parts {
		size := total*(i+1)/count - total*i/count
		parts[i] = normalised[start : start+size]
		start += size + 1
	}
	return parts
}

// LikePattern turns a pattern with * for any characters and ? for one into an SQL LIKE pattern.
func LikePattern(text string) (string, error) {
	out, err := clean(text, "*?")
	if err != nil {
		return "", err
	}
	if len(out) > maxLength+2 {
		return "", fmt.Errorf("%w: the pattern is longer than any plate", ErrInvalid)
	}
	if known := len(out) - strings.Count(out, "*") - strings.Count(out, "?"); known < minPatternCharacters {
		return "", fmt.Errorf("%w: the pattern needs at least %d known characters", ErrInvalid, minPatternCharacters)
	}
	return strings.NewReplacer("*", "%", "?", "_").Replace(out), nil
}

func clean(text, wildcards string) (string, error) {
	var out strings.Builder
	for _, r := range text {
		r = unicode.ToUpper(r)
		if latin, ok := latinLookalikes[r]; ok {
			r = latin
		}
		switch {
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9', strings.ContainsRune(wildcards, r):
			out.WriteRune(r)
		case unicode.IsSpace(r), r == '-', r == '.':
		default:
			return "", fmt.Errorf("%w: unexpected character %q", ErrInvalid, r)
		}
	}
	return out.String(), nil
}
