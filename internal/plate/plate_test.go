package plate_test

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/plate"
)

func TestNormalise(t *testing.T) {
	for text, want := range map[string]string{
		"AA1234BB":    "AA1234BB",
		"aa 1234 bb":  "AA1234BB",
		"АА-1234-ВВ":  "AA1234BB", // Cyrillic
		"вх 0007 іо":  "BX0007IO",
		"WX.12345":    "WX12345",
		"\tKA9999CT ": "KA9999CT",
	} {
		got, err := plate.Normalise(text)
		require.NoError(t, err, text)
		assert.Equal(t, want, got, text)
	}
}

func TestNormaliseRefusesWhatIsNotAPlate(t *testing.T) {
	for _, text := range []string{"", " - ", "A", "ABCDEFG123456", "AA1234Б", "AA%1234", "AA1234BB\x00", "AA12*"} {
		_, err := plate.Normalise(text)
		assert.ErrorIs(t, err, plate.ErrInvalid, "%q", text)
	}
}

func TestSkeletonJoinsConfusableCharacters(t *testing.T) {
	assert.Equal(t, plate.Skeleton("AA1234BO"), plate.Skeleton("AA1234B0"))
	assert.Equal(t, plate.Skeleton("AI1234BB"), plate.Skeleton("A112348B"))
	assert.NotEqual(t, plate.Skeleton("AA1234BB"), plate.Skeleton("AA1235BB"), "another digit is another car")
}

func TestLikePattern(t *testing.T) {
	for text, want := range map[string]string{
		"*1234*":  "%1234%",
		"аа??34*": "AA__34%",
		"AA1234":  "AA1234",
	} {
		got, err := plate.LikePattern(text)
		require.NoError(t, err, text)
		assert.Equal(t, want, got, text)
	}
	for _, text := range []string{"*", "", "A*", "???", "AA_1234", "*123456789012345*"} {
		_, err := plate.LikePattern(text)
		assert.ErrorIs(t, err, plate.ErrInvalid, "%q", text)
	}
}

func FuzzNormaliseIsStable(f *testing.F) {
	for _, seed := range []string{"AA1234BB", "аа 1234 вв", "ı1", "ß12", "AA\u0000", "ﬀ12"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, text string) {
		once, err := plate.Normalise(text)
		if err != nil {
			return
		}
		twice, err := plate.Normalise(once)
		require.NoError(t, err)
		require.Equal(t, once, twice)
		require.Equal(t, plate.Skeleton(once), plate.Skeleton(plate.Skeleton(once)))
	})
}

func TestParts(t *testing.T) {
	assert.Equal(t, []string{"AA1", "34BB"}, plate.Parts("AA1234BB", 1))
	assert.Equal(t, []string{"AA", "23", "BB"}, plate.Parts("AA1234BB", 2))
	assert.Equal(t, []string{"A", "3"}, plate.Parts("A13", 1))
	assert.Nil(t, plate.Parts("A1", 1))
	assert.Nil(t, plate.Parts("A123", 2))
}

func TestEditsLeaveOneOfThePartsWhole(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 1))
	character := func() string { return string("ABCEHIKMOPTX0123456789"[random.IntN(22)]) }
	edit := func(text string) string {
		at := random.IntN(len(text))
		switch kind := random.IntN(4); {
		case kind == 0:
			return text[:at] + character() + text[at:]
		case kind == 1 && len(text) > 1:
			return text[:at] + text[at+1:]
		case kind == 2 && at > 0:
			return text[:at-1] + text[at:at+1] + text[at-1:at] + text[at+1:]
		default:
			return text[:at] + character() + text[at+1:]
		}
	}
	for range 200_000 {
		original := ""
		for range 3 + random.IntN(10) {
			original += character()
		}
		edited := original
		for edits := 1; edits <= 2; edits++ {
			edited = edit(edited)
			parts := plate.Parts(original, edits)
			if parts != nil && !slices.ContainsFunc(parts, func(part string) bool { return strings.Contains(edited, part) }) {
				t.Fatalf("%s became %s after %d edits and contains none of %v", original, edited, edits, parts)
			}
		}
	}
}
