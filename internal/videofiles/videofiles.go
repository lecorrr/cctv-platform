// Package videofiles keeps the videos of alerts on a disk.
package videofiles

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/lecorrr/cctv-platform/internal/video"
)

// More than any camera sends in the time around an alert.
const largest = 512 << 20

// Dir is the only folder that this package reads and writes, whatever a name says.
type Dir struct{ root *os.Root }

func Open(folder string) (*Dir, error) {
	root, err := os.OpenRoot(folder)
	if err != nil {
		return nil, fmt.Errorf("video folder: %w", err)
	}
	return &Dir{root}, nil
}

// Name is where the video of an alert is kept. The day keeps the folders small.
func Name(alertID uuid.UUID, seen time.Time) string {
	return seen.UTC().Format(time.DateOnly) + "/" + alertID.String() + ".mp4"
}

type Saved struct {
	Size   int64
	SHA256 []byte
	Length time.Duration
}

// Save lets a video have its name only when it is whole and on the disk. Saving it again replaces it.
func (d *Dir) Save(name string, from io.Reader) (Saved, error) {
	if err := d.root.MkdirAll(path.Dir(name), 0o750); err != nil {
		return Saved{}, fmt.Errorf("save video: %w", err)
	}
	partial := name + ".partial"
	saved, err := d.write(partial, from)
	if err == nil {
		err = d.root.Rename(partial, name)
	}
	if err == nil {
		err = d.syncFolder(path.Dir(name))
	}
	if err != nil {
		return Saved{}, errors.Join(fmt.Errorf("save video: %w", err), d.remove(partial))
	}
	return saved, nil
}

func (d *Dir) write(name string, from io.Reader) (Saved, error) {
	file, err := d.root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o640)
	if err != nil {
		return Saved{}, err
	}
	defer file.Close()
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(from, largest+1))
	if err != nil {
		return Saved{}, err
	}
	if size > largest {
		return Saved{}, fmt.Errorf("it is larger than %d bytes", int64(largest))
	}
	length, err := video.CheckMP4(file, size)
	if err != nil {
		return Saved{}, err
	}
	return Saved{Size: size, SHA256: hash.Sum(nil), Length: length}, file.Sync()
}

// syncFolder makes a new name survive a power cut.
func (d *Dir) syncFolder(name string) error {
	folder, err := d.root.Open(name)
	if err != nil {
		return err
	}
	defer folder.Close()
	return folder.Sync()
}

func (d *Dir) remove(name string) error {
	if err := d.root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (d *Dir) Open(name string) (*os.File, error) {
	file, err := d.root.Open(name)
	if err != nil {
		return nil, fmt.Errorf("open video: %w", err)
	}
	return file, nil
}

func (d *Dir) Hash(name string) ([]byte, error) {
	file, err := d.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return nil, fmt.Errorf("read video: %w", err)
	}
	return hash.Sum(nil), nil
}

// Free returns the room on the disk in bytes, or -1 when it cannot be told.
func (d *Dir) Free() float64 {
	free, _ := d.disk()
	return free
}

// Size returns how much the disk holds in bytes, or -1 when it cannot be told.
func (d *Dir) Size() float64 {
	_, size := d.disk()
	return size
}

func (d *Dir) disk() (free, size float64) {
	var disk syscall.Statfs_t
	if err := syscall.Statfs(d.root.Name(), &disk); err != nil {
		return -1, -1
	}
	return float64(disk.Bavail) * float64(disk.Bsize), float64(disk.Blocks) * float64(disk.Bsize)
}
