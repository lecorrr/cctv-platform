package video

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"
)

var ErrDamaged = errors.New("the video is damaged")

// CheckMP4 returns the length of a video. It looks at the file's boxes and not at the pictures: a transfer that broke
// off looks like a complete one to the receiver, and only the sizes written in the file give it away.
func CheckMP4(file io.ReaderAt, size int64) (time.Duration, error) {
	var length time.Duration
	pictures := false
	err := eachBox(file, 0, size, func(kind string, from, to int64) error {
		switch kind {
		case "moov":
			return eachBox(file, from, to, func(kind string, from, _ int64) (err error) {
				if kind == "mvhd" {
					length, err = readLength(file, from)
				}
				return err
			})
		case "mdat":
			pictures = to > from
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if length <= 0 || !pictures {
		return 0, fmt.Errorf("%w: it shows nothing", ErrDamaged)
	}
	return length, nil
}

// eachBox passes the contents of every box between from and to. They have to fill it exactly.
func eachBox(file io.ReaderAt, from, to int64, do func(kind string, from, to int64) error) error {
	for from < to {
		var header [16]byte
		if err := readAt(file, header[:8], from); err != nil {
			return err
		}
		size, start := int64(binary.BigEndian.Uint32(header[:4])), from+8
		if size == 1 { // the size did not fit and follows as 64 bits
			if err := readAt(file, header[8:], start); err != nil {
				return err
			}
			size, start = int64(binary.BigEndian.Uint64(header[8:])), start+8
		}
		kind := string(header[4:8])
		if size < start-from || size > to-from {
			return fmt.Errorf("%w: a part of type %q has %d bytes where %d are left", ErrDamaged, kind, size, to-from)
		}
		if err := do(kind, start, from+size); err != nil {
			return err
		}
		from += size
	}
	return nil
}

func readLength(file io.ReaderAt, at int64) (time.Duration, error) {
	var header [32]byte
	if err := readAt(file, header[:], at); err != nil {
		return 0, err
	}
	perSecond, length := uint64(binary.BigEndian.Uint32(header[12:])), uint64(binary.BigEndian.Uint32(header[16:]))
	if header[0] == 1 { // the version with 64-bit times
		perSecond, length = uint64(binary.BigEndian.Uint32(header[20:])), binary.BigEndian.Uint64(header[24:])
	}
	if perSecond == 0 {
		return 0, fmt.Errorf("%w: it has no time scale", ErrDamaged)
	}
	return time.Duration(float64(length) / float64(perSecond) * float64(time.Second)), nil
}

func readAt(file io.ReaderAt, into []byte, at int64) error {
	if n, err := file.ReadAt(into, at); n < len(into) {
		return fmt.Errorf("%w: %w", ErrDamaged, err)
	}
	return nil
}
