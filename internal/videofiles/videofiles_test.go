package videofiles_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"testing/iotest"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/video"
	"github.com/lecorrr/cctv-platform/internal/videofiles"
)

// clip is the smallest file that passes for a video of some seconds.
func clip(seconds uint32, pictures string) []byte {
	box := func(kind string, body []byte) []byte {
		return append(append(binary.BigEndian.AppendUint32(nil, uint32(8+len(body))), kind...), body...)
	}
	header := make([]byte, 100)
	binary.BigEndian.PutUint32(header[12:], 1)
	binary.BigEndian.PutUint32(header[16:], seconds)
	return append(box("moov", box("mvhd", header)), box("mdat", []byte(pictures))...)
}

func files(t *testing.T, folder string) []string {
	t.Helper()
	var found []string
	require.NoError(t, filepath.WalkDir(folder, func(name string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			found = append(found, filepath.Base(name))
		}
		return err
	}))
	return found
}

func TestSave(t *testing.T) {
	folder := t.TempDir()
	dir, err := videofiles.Open(folder)
	require.NoError(t, err)
	id := uuid.MustParse("01a29f84-e84e-7a5a-824f-d232653b2016")
	name := videofiles.Name(id, time.Date(2026, 12, 23, 1, 0, 0, 0, time.FixedZone("Kyiv", 2*3600)))
	assert.Equal(t, "2026-12-22/01a29f84-e84e-7a5a-824f-d232653b2016.mp4", name, "the day is the one in UTC")

	for _, data := range [][]byte{clip(30, "first"), clip(12, "again, after a crash")} {
		saved, err := dir.Save(name, iotest.OneByteReader(bytes.NewReader(data)))
		require.NoError(t, err)
		hash := sha256.Sum256(data)
		assert.Equal(t, hash[:], saved.SHA256)
		assert.EqualValues(t, len(data), saved.Size)
		again, err := dir.Hash(name)
		require.NoError(t, err)
		assert.Equal(t, hash[:], again)
	}
	assert.Equal(t, []string{id.String() + ".mp4"}, files(t, folder))
	assert.Positive(t, dir.Free())
	assert.Greater(t, dir.Size(), dir.Free())
}

func TestWhatIsNotWholeGetsNoName(t *testing.T) {
	whole := clip(30, "pictures")
	broken := errors.New("connection reset")
	for name, tc := range map[string]struct {
		from io.Reader
		want error
	}{
		"the connection breaks":            {io.MultiReader(bytes.NewReader(whole[:80]), iotest.ErrReader(broken)), broken},
		"it ends early without complaints": {bytes.NewReader(whole[:len(whole)-1]), video.ErrDamaged},
	} {
		t.Run(name, func(t *testing.T) {
			folder := t.TempDir()
			dir, err := videofiles.Open(folder)
			require.NoError(t, err)
			_, err = dir.Save("day/alert.mp4", tc.from)
			require.ErrorIs(t, err, tc.want)
			assert.Empty(t, files(t, folder))
			_, err = dir.Open("day/alert.mp4")
			require.ErrorIs(t, err, fs.ErrNotExist)
		})
	}
}

func TestNoNameLeavesTheFolder(t *testing.T) {
	parent := t.TempDir()
	secret := filepath.Join(parent, "secret")
	require.NoError(t, os.WriteFile(secret, []byte("x"), 0o600))
	folder := filepath.Join(parent, "videos")
	require.NoError(t, os.Mkdir(folder, 0o700))
	require.NoError(t, os.Symlink(secret, filepath.Join(folder, "link.mp4")))
	dir, err := videofiles.Open(folder)
	require.NoError(t, err)
	for _, name := range []string{"../secret", "link.mp4", secret} {
		_, err := dir.Open(name)
		require.Error(t, err, name)
	}
	_, err = dir.Save("../new.mp4", bytes.NewReader(clip(1, "x")))
	require.Error(t, err)
	assert.NoFileExists(t, filepath.Join(parent, "new.mp4"))
}
