package plate_test

import (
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
