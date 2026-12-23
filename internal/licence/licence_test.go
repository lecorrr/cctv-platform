package licence_test

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/licence"
)

var (
	issued = time.Date(2026, 12, 23, 9, 30, 0, 0, time.UTC)
	until  = time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC)
	site   = uuid.MustParse("01a2a000-0000-7000-8000-000000000001")
)

func newKey(t testing.TB) (licence.SigningKey, licence.Keys) {
	t.Helper()
	key, err := licence.NewSigningKey("vendor-2026")
	require.NoError(t, err)
	keys, err := licence.ParseKeys(key.Public())
	require.NoError(t, err)
	return key, keys
}

func sign(t testing.TB, key licence.SigningKey) (licence.Terms, string) {
	t.Helper()
	terms, err := licence.NewTerms(site, "Міст і станція", issued, until, 50, []licence.Feature{licence.Video, licence.AppearanceSearch, licence.Video})
	require.NoError(t, err)
	text, err := terms.Sign(key)
	require.NoError(t, err)
	return terms, text
}

func TestALicenceIsReadBack(t *testing.T) {
	key, keys := newKey(t)
	terms, text := sign(t, key)
	assert.Equal(t, []licence.Feature{licence.AppearanceSearch, licence.Video}, terms.Features)
	for name, travelled := range map[string]string{
		"as it was written": text, "from Windows": "\ufeff" + strings.ReplaceAll(text, "\n", "\r\n"), "with empty lines at the end": text + "\n\n",
	} {
		got, err := licence.Parse(travelled, keys)
		require.NoError(t, err, name)
		assert.Equal(t, terms, got, name)
	}
	assert.Contains(t, text, `"customer": "Міст і станція"`, "people can read it")
}

func TestNoByteCanBeChanged(t *testing.T) {
	key, keys := newKey(t)
	_, text := sign(t, key)
	end := len(strings.TrimRight(text, "\n"))
	for i := range end {
		for _, change := range []byte{text[i] + 1, text[i] ^ 1, text[i] ^ 32} {
			changed := text[:i] + string(change) + text[i+1:]
			_, err := licence.Parse(changed, keys)
			require.ErrorIs(t, err, licence.ErrInvalid, "byte %d is %q instead of %q", i, change, text[i])
		}
		_, err := licence.Parse(text[:i]+text[i+1:], keys)
		require.ErrorIs(t, err, licence.ErrInvalid, "byte %d is gone", i)
	}
	_, err := licence.Parse(strings.Replace(text, "{\n", "{\n  \"cameras\": 9999,\n", 1), keys)
	require.ErrorIs(t, err, licence.ErrInvalid)
}

func TestWhoeverSignedIt(t *testing.T) {
	key, keys := newKey(t)
	_, text := sign(t, key)
	stranger, _ := newKey(t)
	_, forged := sign(t, stranger)
	_, err := licence.Parse(forged, keys)
	require.ErrorIs(t, err, licence.ErrInvalid, "another key with the same name")
	_, err = licence.Parse(text, licence.Keys{})
	require.ErrorContains(t, err, "does not know the vendor's key vendor-2026")

	next, err := licence.NewSigningKey("vendor-2027")
	require.NoError(t, err)
	both, err := licence.ParseKeys(key.Public() + ", " + next.Public())
	require.NoError(t, err)
	_, renewed := sign(t, next)
	for _, signed := range []string{text, renewed} {
		_, err := licence.Parse(signed, both)
		require.NoError(t, err, "while the vendor changes its key, both are good")
	}
}

// rewrite signs terms that NewTerms would not make.
func rewrite(t *testing.T, key licence.SigningKey, old, replacement string) string {
	t.Helper()
	terms, _ := sign(t, key)
	text, err := terms.Sign(key)
	require.NoError(t, err)
	body, _, _ := strings.Cut(text, "--- signed")
	require.Contains(t, body, old)
	return signText(t, key, strings.Replace(body, old, replacement, 1))
}

func TestTermsFromAnotherVersion(t *testing.T) {
	key, keys := newKey(t)
	_, err := licence.Parse(rewrite(t, key, `"format": 1`, `"format": 2`), keys)
	require.ErrorContains(t, err, "update the platform first")
	_, err = licence.Parse(rewrite(t, key, `"cameras": 50`, `"cameras": 50, "weekdays_only": true`), keys)
	require.ErrorContains(t, err, "made for another version", "it may be a restriction")
	terms, err := licence.Parse(rewrite(t, key, `"video"`, `"video", "teleport"`), keys)
	require.NoError(t, err, "a feature that this version does not have does no harm")
	assert.True(t, terms.Covers(licence.Video))
	for _, broken := range [][2]string{{`"cameras": 50`, `"cameras": 0`}, {`"cameras": 50`, `"cameras": -1`}, {`2028-01-01`, `2020-01-01`}, {site.String(), uuid.Nil.String()}, {`"Міст і станція"`, `""`}} {
		_, err := licence.Parse(rewrite(t, key, broken[0], broken[1]), keys)
		require.ErrorIs(t, err, licence.ErrInvalid, broken[1])
	}
}

func TestTheVendorDoesNotIssueNonsense(t *testing.T) {
	for name, make := range map[string]func() (licence.Terms, error){
		"no customer":        func() (licence.Terms, error) { return licence.NewTerms(site, " ", issued, until, 1, nil) },
		"no installation":    func() (licence.Terms, error) { return licence.NewTerms(uuid.Nil, "x", issued, until, 1, nil) },
		"no cameras":         func() (licence.Terms, error) { return licence.NewTerms(site, "x", issued, until, 0, nil) },
		"it is over already": func() (licence.Terms, error) { return licence.NewTerms(site, "x", until, issued, 1, nil) },
		"a typing mistake": func() (licence.Terms, error) {
			return licence.NewTerms(site, "x", issued, until, 1, []licence.Feature{"vidoe"})
		},
	} {
		_, err := make()
		require.Error(t, err, name)
	}
}

func TestTheVendorsKeyIsReadBack(t *testing.T) {
	key, _ := newKey(t)
	data, err := key.PEM()
	require.NoError(t, err)
	got, err := licence.ParseSigningKey(data)
	require.NoError(t, err)
	assert.Equal(t, key, got)
	for _, bad := range []string{"", "x", strings.Replace(string(data), "Key-Name: vendor-2026\n\n", "", 1)} {
		_, err := licence.ParseSigningKey([]byte(bad))
		require.Error(t, err)
	}
	_, err = licence.NewSigningKey("two words")
	require.Error(t, err)
	for _, bad := range []string{"x", "x:", ":" + base64.StdEncoding.EncodeToString(make([]byte, 32)), "x:AAAA"} {
		_, err := licence.ParseKeys(bad)
		require.Error(t, err, bad)
	}
	none, err := licence.ParseKeys("")
	require.NoError(t, err, "a build for development")
	assert.Empty(t, none)
}

func TestStanding(t *testing.T) {
	const day = 24 * time.Hour
	setUp := issued.Add(-10 * day)
	terms, err := licence.NewTerms(site, "x", issued, until, 50, []licence.Feature{licence.Video})
	require.NoError(t, err)
	for name, tc := range map[string]struct {
		terms    *licence.Terms
		now      time.Time
		state    licence.State
		until    time.Time
		search   bool
		features []licence.Feature
		cameras  int
		grows    bool
	}{
		"the first day":               {nil, setUp, licence.Trial, setUp.Add(30 * day), true, licence.Features(), 16, true},
		"the last moment of a trial":  {nil, setUp.Add(30*day - 1), licence.Trial, setUp.Add(30 * day), true, licence.Features(), 16, true},
		"after the trial":             {nil, setUp.Add(30 * day), licence.Ended, time.Time{}, false, nil, 16, false},
		"licensed":                    {&terms, issued, licence.Valid, until, true, []licence.Feature{licence.Video}, 50, true},
		"the last moment of the time": {&terms, until.Add(-1), licence.Valid, until, true, []licence.Feature{licence.Video}, 50, true},
		"the invoice is late":         {&terms, until, licence.Grace, until.Add(30 * day), true, []licence.Feature{licence.Video}, 50, false},
		"a month later":               {&terms, until.Add(30 * day), licence.Ended, time.Time{}, false, nil, 50, false},
		"a licence after the trial":   {&terms, setUp.Add(300 * day), licence.Valid, until, true, []licence.Feature{licence.Video}, 50, true},
	} {
		t.Run(name, func(t *testing.T) {
			s := licence.Judge(tc.terms, setUp, tc.now)
			assert.Equal(t, tc.state, s.State)
			assert.Equal(t, tc.until, s.Until)
			assert.Equal(t, tc.features, s.Features())
			assert.Equal(t, tc.cameras, s.Cameras())
			assert.Equal(t, tc.grows, s.AllowsMoreCameras() == nil)
			if tc.search {
				require.NoError(t, s.AllowsSearch())
			} else {
				require.ErrorIs(t, s.AllowsSearch(), licence.ErrNotCovered)
			}
		})
	}
}

func TestAssess(t *testing.T) {
	const day = 24 * time.Hour
	key, keys := newKey(t)
	terms, text := sign(t, key)
	setUp := issued.Add(-10 * day)
	mine := licence.Record{Installation: site, SetUpAt: setUp, Text: text, LatestAt: issued}
	other := mine
	other.Installation = uuid.New()
	for name, tc := range map[string]struct {
		record  licence.Record
		now     time.Time
		state   licence.State
		problem string
	}{
		"licensed":                            {mine, issued.Add(day), licence.Valid, ""},
		"no licence":                          {licence.Record{Installation: site, SetUpAt: setUp}, issued, licence.Trial, ""},
		"copied from another installation":    {other, issued, licence.Trial, "another installation"},
		"copied, and the trial is over":       {other, issued.Add(300 * day), licence.Ended, "another installation"},
		"changed in the database":             {licence.Record{Installation: site, SetUpAt: setUp, Text: strings.Replace(text, "50", "99", 1)}, issued, licence.Trial, "signature"},
		"the clock was set back":              {licence.Record{Installation: site, SetUpAt: setUp, Text: text, LatestAt: until.Add(100 * day)}, issued, licence.Ended, ""},
		"set back before the licence":         {licence.Record{Installation: site, SetUpAt: setUp, Text: text}, issued.Add(-999 * day), licence.Valid, ""},
		"the clock was set back in the trial": {licence.Record{Installation: site, SetUpAt: setUp, LatestAt: setUp.Add(31 * day)}, setUp, licence.Ended, ""},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := licence.Assess(tc.record, keys, tc.now)
			assert.Equal(t, tc.state, s.State)
			if tc.problem == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.problem)
			}
			if tc.state == licence.Valid {
				assert.Equal(t, &terms, s.Terms)
			}
		})
	}
}

func TestALicenceHasToCoverWhatIsInUse(t *testing.T) {
	with, err := licence.NewTerms(site, "x", issued, until, 12, []licence.Feature{licence.Video})
	require.NoError(t, err)
	without, err := licence.NewTerms(site, "x", issued, until, 12, nil)
	require.NoError(t, err)
	require.NoError(t, with.Fits(licence.Usage{Cameras: 12, WithVideo: 4}))
	require.NoError(t, without.Fits(licence.Usage{Cameras: 12}))
	require.ErrorIs(t, with.Fits(licence.Usage{Cameras: 13}), licence.ErrNotCovered)
	require.ErrorIs(t, without.Fits(licence.Usage{Cameras: 1, WithVideo: 1}), licence.ErrNotCovered)
	require.ErrorIs(t, with.Fits(licence.Usage{Cameras: 1, Exchange: true}), licence.ErrNotCovered)
}

func FuzzParse(f *testing.F) {
	key, keys := newKey(f)
	_, text := sign(f, key)
	f.Add(text)
	f.Add("--- signed with vendor-2026 ---")
	f.Add("{}\n--- signed with vendor-2026 ---\nAAAA")
	f.Fuzz(func(t *testing.T, changed string) {
		terms, err := licence.Parse(changed, keys)
		if err == nil && terms.Cameras != 50 {
			t.Fatalf("somebody else's terms: %q", changed)
		}
	})
}
