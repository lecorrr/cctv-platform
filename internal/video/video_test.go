package video_test

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/video"
)

var seen = time.Date(2026, 12, 22, 20, 0, 0, 0, time.UTC)

// span is given in seconds from the sighting.
func span(from, to float64) video.Span {
	at := func(s float64) time.Time { return seen.Add(time.Duration(s * float64(time.Second))) }
	return video.Span{From: at(from), To: at(to)}
}

func TestAVideoShowsTheTimeAroundTheSighting(t *testing.T) {
	around := video.Around(seen)
	assert.Equal(t, span(-10, 20), around)
	assert.True(t, around.ReadyAt().After(around.To), "the end has to be recorded before it can be cut")
	assert.False(t, around.Settled(around.ReadyAt()))
	assert.True(t, around.Settled(around.To.Add(time.Minute)))
}

func TestPick(t *testing.T) {
	for name, tc := range map[string]struct {
		recorded []video.Span
		want     video.Span
		found    bool
		complete bool
	}{
		"nothing was recorded":                   {nil, video.Span{}, false, false},
		"all of it":                              {[]video.Span{span(-600, 600)}, span(-10, 20), true, true},
		"the end is not recorded yet":            {[]video.Span{span(-600, 19.3)}, span(-10, 19.3), true, false},
		"a rounding error at both ends":          {[]video.Span{span(-9.99, 19.99)}, span(-9.99, 19.99), true, true},
		"the camera came back during it":         {[]video.Span{span(-4, 300)}, span(-4, 20), true, false},
		"the camera went away during it":         {[]video.Span{span(-300, 6)}, span(-10, 6), true, false},
		"a gap after the sighting":               {[]video.Span{span(-300, 5), span(8, 300)}, span(-10, 5), true, false},
		"a gap over the sighting, nearer before": {[]video.Span{span(-300, -1), span(4, 300)}, span(-10, -1), true, false},
		"a gap over the sighting, nearer after":  {[]video.Span{span(-300, -4), span(1, 300)}, span(1, 20), true, false},
		"only other times":                       {[]video.Span{span(-300, -30), span(60, 90)}, video.Span{}, false, false},
		"less than a second":                     {[]video.Span{span(19.5, 300)}, video.Span{}, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			got, found := video.Pick(tc.recorded, span(-10, 20))
			assert.Equal(t, tc.found, found)
			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.complete, found && got.Covers(span(-10, 20)))
		})
	}
}

func TestAnOldWordAboutACameraIsNotBelieved(t *testing.T) {
	since, now := seen.Add(-time.Hour), seen
	fresh, stale := now.Add(-time.Minute), now.Add(-10*time.Minute)
	for name, tc := range map[string]struct {
		online  bool
		checked *time.Time
		state   video.CameraState
		since   time.Time
	}{
		"it sends":                           {true, &fresh, video.Recording, since},
		"it does not":                        {false, &fresh, video.Offline, since},
		"it sent ten minutes ago":            {true, &stale, video.Unknown, stale},
		"it was offline ten minutes ago":     {false, &stale, video.Unknown, stale},
		"the recorder has not looked at all": {false, nil, video.Unknown, since},
	} {
		t.Run(name, func(t *testing.T) {
			state, from := video.Judge(tc.online, since, tc.checked, now)
			assert.Equal(t, tc.state, state)
			assert.Equal(t, tc.since, from)
		})
	}
}

func box(kind string, contents ...[]byte) []byte {
	body := bytes.Join(contents, nil)
	return append(append(binary.BigEndian.AppendUint32(nil, uint32(8+len(body))), kind...), body...)
}

func largeBox(kind string, body []byte) []byte {
	return append(binary.BigEndian.AppendUint64(append(binary.BigEndian.AppendUint32(nil, 1), kind...), uint64(16+len(body))), body...)
}

func mvhd(perSecond, length uint32) []byte {
	b := make([]byte, 100)
	binary.BigEndian.PutUint32(b[12:], perSecond)
	binary.BigEndian.PutUint32(b[16:], length)
	return box("mvhd", b)
}

func longMvhd(perSecond uint32, length uint64) []byte {
	b := make([]byte, 112)
	b[0] = 1
	binary.BigEndian.PutUint32(b[20:], perSecond)
	binary.BigEndian.PutUint64(b[24:], length)
	return box("mvhd", b)
}

func TestCheckMP4(t *testing.T) {
	ftyp, pictures := box("ftyp", []byte("isom0000")), box("mdat", make([]byte, 5000))
	whole := bytes.Join([][]byte{ftyp, box("moov", mvhd(1000, 30_100), box("trak")), pictures}, nil)
	for name, tc := range map[string]struct {
		file []byte
		want time.Duration
	}{
		"whole":                {whole, 30_100 * time.Millisecond},
		"with 64-bit sizes":    {bytes.Join([][]byte{ftyp, box("moov", longMvhd(90_000, 2_700_000)), largeBox("mdat", make([]byte, 5000))}, nil), 30 * time.Second},
		"index at the end":     {bytes.Join([][]byte{ftyp, pictures, box("moov", mvhd(1, 7))}, nil), 7 * time.Second},
		"cut in the pictures":  {whole[:len(whole)-1], 0},
		"cut in the index":     {whole[:60], 0},
		"cut between":          {whole[:len(ftyp)], 0},
		"text behind it":       {append(bytes.Clone(whole), `{"status":"error"}`...), 0},
		"empty":                {nil, 0},
		"an error message":     {[]byte(`{"status":"error","error":"no recording segments found"}`), 0},
		"no pictures":          {bytes.Join([][]byte{ftyp, box("moov", mvhd(1000, 1000)), box("mdat")}, nil), 0},
		"no length":            {bytes.Join([][]byte{ftyp, box("moov", mvhd(1000, 0)), pictures}, nil), 0},
		"no time scale":        {bytes.Join([][]byte{ftyp, box("moov", mvhd(0, 1000)), pictures}, nil), 0},
		"a part without size":  {bytes.Join([][]byte{ftyp, make([]byte, 64)}, nil), 0},
		"a size below zero":    {append(bytes.Clone(ftyp), largeBox("mdat", nil)[:8]...), 0},
		"a header in the last": {append(bytes.Clone(whole), 0, 0, 0), 0},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := video.CheckMP4(bytes.NewReader(tc.file), int64(len(tc.file)))
			if tc.want == 0 {
				require.ErrorIs(t, err, video.ErrDamaged)
				return
			}
			require.NoError(t, err)
			assert.InDelta(t, tc.want.Seconds(), got.Seconds(), 0.001)
		})
	}
}

func FuzzCheckMP4(f *testing.F) {
	f.Add(bytes.Join([][]byte{box("ftyp"), box("moov", mvhd(1000, 1)), box("mdat", []byte{1})}, nil))
	f.Add(largeBox("moov", longMvhd(1, 1)))
	f.Fuzz(func(t *testing.T, file []byte) {
		if length, err := video.CheckMP4(bytes.NewReader(file), int64(len(file))); err == nil && length <= 0 {
			t.Errorf("a length of %s", length)
		}
	})
}
