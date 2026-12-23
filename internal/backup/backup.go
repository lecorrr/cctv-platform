// Package backup keeps the detections in files, one for each day, and puts them back.
//
// A file has the detections in the form of the event stream, with their vectors. So putting them back is what the
// indexer does with the stream, and it does not matter which versions of ClickHouse and Qdrant they came from.
package backup

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/encoding/protodelim"

	"github.com/lecorrr/cctv-platform/internal/detection"
	"github.com/lecorrr/cctv-platform/internal/gen/eventsv1"
	"github.com/lecorrr/cctv-platform/internal/qdrant"
	"github.com/lecorrr/cctv-platform/internal/search"
)

type Events interface {
	CountByDay(ctx context.Context) (map[time.Time]uint64, error)
	// Day returns the detections in the order of their ids.
	Day(ctx context.Context, start time.Time) iter.Seq2[detection.Detection, error]
	Insert(ctx context.Context, detections []detection.Detection) error
}

type Vectors interface {
	CountDay(ctx context.Context, start time.Time) (uint64, error)
	// Day returns the vectors in the order of the ids of their detections.
	Day(ctx context.Context, start time.Time) iter.Seq2[qdrant.Vector, error]
	Upsert(ctx context.Context, detections []detection.Detection) error
}

// Files is the folder with the days, and the databases that they come from and go to.
type Files struct {
	Folder  string
	Events  Events
	Vectors Vectors
	// Report hears about every day that was written or put back.
	Report func(Day)
}

// Day is what one file has. The numbers are in its name, so the next backup leaves a day alone that has not changed.
type Day struct {
	Start               time.Time
	Detections, Vectors uint64
}

const extension = ".events"

func (d Day) name() string {
	return fmt.Sprintf("%s_%d_%d%s", d.Start.Format(time.DateOnly), d.Detections, d.Vectors, extension)
}

func dayOf(name string) (Day, error) {
	var d Day
	start, numbers, _ := strings.Cut(name, "_")
	_, err := fmt.Sscanf(numbers, "%d_%d"+extension, &d.Detections, &d.Vectors)
	if err == nil {
		d.Start, err = time.Parse(time.DateOnly, start)
	}
	if err != nil || d.name() != name {
		return Day{}, fmt.Errorf("%s is not the name of a day", name)
	}
	return d, nil
}

// Days lists the files, the newest day first.
func (f Files) Days() ([]Day, error) {
	paths, err := filepath.Glob(filepath.Join(f.Folder, "*"+extension))
	if err != nil {
		return nil, err
	}
	days := make([]Day, len(paths))
	for i, path := range paths {
		if days[i], err = dayOf(filepath.Base(path)); err != nil {
			return nil, err
		}
	}
	slices.SortFunc(days, func(a, b Day) int { return b.Start.Compare(a.Start) })
	return days, nil
}

// Write brings the folder up to date: it writes the days that have changed and removes those that have expired.
func (f Files) Write(ctx context.Context) error {
	if err := os.MkdirAll(f.Folder, 0o700); err != nil {
		return err
	}
	counts, err := f.Events.CountByDay(ctx)
	if err != nil {
		return err
	}
	days := map[time.Time]Day{}
	for start, count := range counts {
		vectors, err := f.Vectors.CountDay(ctx, start)
		if err != nil {
			return err
		}
		days[start] = Day{Start: start, Detections: count, Vectors: vectors}
	}
	if err := f.refuseLosses(days); err != nil {
		return err
	}
	for _, start := range slices.SortedFunc(maps.Keys(days), time.Time.Compare) {
		if _, err := os.Stat(filepath.Join(f.Folder, days[start].name())); err == nil {
			continue
		}
		if err := f.writeDay(ctx, days[start]); err != nil {
			return fmt.Errorf("write the detections of %s: %w", start.Format(time.DateOnly), err)
		}
		f.Report(days[start])
	}
	return f.removeAllBut(days)
}

// refuseLosses keeps a copy that has more than the databases. Detections do not become fewer before they expire, so
// then a database was lost, and the file is what fills it again.
func (f Files) refuseLosses(days map[time.Time]Day) error {
	old, err := f.Days()
	if err != nil {
		return err
	}
	expired := time.Now().Add(-search.MaxRange).AddDate(0, 0, 1)
	for _, before := range old {
		now := days[before.Start]
		if before.Start.After(expired) && (now.Detections < before.Detections || now.Vectors < before.Vectors) {
			return fmt.Errorf("%s has %d detections and %d vectors in the databases, and %d and %d in the last backup: put them back first",
				before.Start.Format(time.DateOnly), now.Detections, now.Vectors, before.Detections, before.Vectors)
		}
	}
	return nil
}

// writeDay lets a file have its name only when it is whole and on the disk.
func (f Files) writeDay(ctx context.Context, day Day) error {
	partial, err := os.CreateTemp(f.Folder, "partial")
	if err != nil {
		return err
	}
	out := bufio.NewWriterSize(partial, 1<<20)
	for d, readErr := range f.withVectors(ctx, day.Start) {
		if err = readErr; err == nil {
			_, err = protodelim.MarshalTo(out, d.ToProto())
		}
		if err != nil {
			break
		}
	}
	if err = errors.Join(err, out.Flush(), partial.Sync(), partial.Close()); err != nil {
		return errors.Join(err, os.Remove(partial.Name()))
	}
	return os.Rename(partial.Name(), filepath.Join(f.Folder, day.name()))
}

// withVectors gives every detection of a day its vector.
func (f Files) withVectors(ctx context.Context, start time.Time) iter.Seq2[detection.Detection, error] {
	return func(yield func(detection.Detection, error) bool) {
		next, stop := iter.Pull2(ordered(f.Vectors.Day(ctx, start), func(v qdrant.Vector) uuid.UUID { return v.ID }))
		defer stop()
		vector, err, more := next()
		for d, readErr := range ordered(f.Events.Day(ctx, start), func(d detection.Detection) uuid.UUID { return d.ID }) {
			for readErr == nil && err == nil && more && bytes.Compare(vector.ID[:], d.ID[:]) < 0 {
				vector, err, more = next()
			}
			if err := errors.Join(readErr, err); err != nil {
				yield(detection.Detection{}, err)
				return
			}
			if more && vector.ID == d.ID {
				d.Appearance = new(vector.Appearance)
			}
			if !yield(d, nil) {
				return
			}
		}
	}
}

// ordered fails when the ids do not grow, because then a vector would be missed without a word.
func ordered[T any](from iter.Seq2[T, error], id func(T) uuid.UUID) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		var last uuid.UUID
		for item, err := range from {
			if this := id(item); err == nil {
				if bytes.Compare(this[:], last[:]) <= 0 {
					err = fmt.Errorf("%s comes after %s", this, last)
				}
				last = this
			}
			if !yield(item, err) || err != nil {
				return
			}
		}
	}
}

func (f Files) removeAllBut(days map[time.Time]Day) error {
	wanted := map[string]bool{}
	for _, d := range days {
		wanted[d.name()] = true
	}
	entries, err := os.ReadDir(f.Folder)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !wanted[e.Name()] {
			if err := os.Remove(filepath.Join(f.Folder, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// Read puts the days back, the newest first: a search for yesterday should work before one for last month. It leaves
// out the days that are complete, so it can be started again after an interruption.
func (f Files) Read(ctx context.Context) error {
	days, err := f.Days()
	if err != nil {
		return err
	}
	counts, err := f.Events.CountByDay(ctx)
	if err != nil {
		return err
	}
	for _, day := range days {
		vectors, err := f.Vectors.CountDay(ctx, day.Start)
		if err != nil {
			return err
		}
		if counts[day.Start] >= day.Detections && vectors >= day.Vectors {
			continue
		}
		if err := f.readDay(ctx, day); err != nil {
			return fmt.Errorf("put the detections of %s back: %w", day.Start.Format(time.DateOnly), err)
		}
		f.Report(day)
	}
	return nil
}

const (
	eventBatch  = 5000
	vectorBatch = 500
)

func (f Files) readDay(ctx context.Context, day Day) error {
	file, err := os.Open(filepath.Join(f.Folder, day.name()))
	if err != nil {
		return err
	}
	defer file.Close()
	in := bufio.NewReaderSize(file, 1<<20)
	var count uint64
	for {
		batch, err := readBatch(in)
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			break
		}
		if err := f.Events.Insert(ctx, batch); err != nil {
			return err
		}
		for part := range slices.Chunk(batch, vectorBatch) {
			if err := f.Vectors.Upsert(ctx, part); err != nil {
				return err
			}
		}
		count += uint64(len(batch))
	}
	if count < day.Detections {
		return fmt.Errorf("the file has only %d of %d detections", count, day.Detections)
	}
	return nil
}

func readBatch(in *bufio.Reader) ([]detection.Detection, error) {
	var batch []detection.Detection
	for len(batch) < eventBatch {
		var event eventsv1.VehicleDetection
		err := protodelim.UnmarshalFrom(in, &event)
		if errors.Is(err, io.EOF) {
			return batch, nil
		}
		if err != nil {
			return nil, err
		}
		d, err := detection.FromProto(&event)
		if err != nil {
			return nil, err
		}
		batch = append(batch, d)
	}
	return batch, nil
}
