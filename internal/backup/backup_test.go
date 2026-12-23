package backup_test

import (
	"bytes"
	"context"
	"errors"
	"iter"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/backup"
	"github.com/lecorrr/cctv-platform/internal/detection"
	"github.com/lecorrr/cctv-platform/internal/qdrant"
)

func byID[T any](id func(T) uuid.UUID) func(a, b T) int {
	return func(a, b T) int {
		x, y := id(a), id(b)
		return bytes.Compare(x[:], y[:])
	}
}

func dayOf(t time.Time) time.Time { return t.Truncate(24 * time.Hour) }

// database is ClickHouse and Qdrant for a test.
type database struct {
	detections map[uuid.UUID]detection.Detection
	// The days whose detections or vectors were read.
	read []string
	// A read of the detections fails after this many.
	failAfter int
	shuffled  bool
}

func newDatabase() *database {
	return &database{detections: map[uuid.UUID]detection.Detection{}, failAfter: -1}
}

type events struct{ *database }

func (e events) CountByDay(context.Context) (map[time.Time]uint64, error) {
	counts := map[time.Time]uint64{}
	for _, d := range e.detections {
		counts[dayOf(d.SeenAt)]++
	}
	return counts, nil
}

func (e events) Day(_ context.Context, start time.Time) iter.Seq2[detection.Detection, error] {
	e.read = append(e.read, start.Format(time.DateOnly))
	found := slices.SortedFunc(maps.Values(e.detections), byID(func(d detection.Detection) uuid.UUID { return d.ID }))
	if e.shuffled {
		slices.Reverse(found)
	}
	return func(yield func(detection.Detection, error) bool) {
		count := 0
		for _, d := range found {
			if !dayOf(d.SeenAt).Equal(start) {
				continue
			}
			if count == e.failAfter {
				yield(detection.Detection{}, errors.New("the connection is lost"))
				return
			}
			count++
			d.Appearance = nil
			if !yield(d, nil) {
				return
			}
		}
	}
}

func (e events) Insert(_ context.Context, detections []detection.Detection) error {
	for _, d := range detections {
		d.Appearance = nil
		e.detections[d.ID] = d
	}
	return nil
}

type vectors struct{ *database }

func (v vectors) CountDay(_ context.Context, start time.Time) (uint64, error) {
	var count uint64
	for _, d := range v.detections {
		if d.Appearance != nil && dayOf(d.SeenAt).Equal(start) {
			count++
		}
	}
	return count, nil
}

func (v vectors) Day(_ context.Context, start time.Time) iter.Seq2[qdrant.Vector, error] {
	return func(yield func(qdrant.Vector, error) bool) {
		for _, d := range slices.SortedFunc(maps.Values(v.detections), byID(func(d detection.Detection) uuid.UUID { return d.ID })) {
			if d.Appearance != nil && dayOf(d.SeenAt).Equal(start) && !yield(qdrant.Vector{ID: d.ID, Appearance: *d.Appearance}, nil) {
				return
			}
		}
	}
}

func (v vectors) Upsert(_ context.Context, detections []detection.Detection) error {
	for _, d := range detections {
		v.detections[d.ID] = d
	}
	return nil
}

var today = dayOf(time.Now().UTC())

func (db *database) add(count int, seen time.Time) {
	for i := range count {
		d := detection.Detection{
			ID: uuid.New(), CameraID: uuid.New(), DeviceID: uuid.New(), SeenAt: seen, ReceivedAt: seen.Add(time.Second),
			VehicleClass: "car", Colour: "red", SnapshotKey: "a.jpg",
		}
		// Not every detection has a plate, and not every one has a vector.
		if i%2 == 0 {
			d.Plate = &detection.PlateRead{Text: "AA1234BB", Confidence: 0.5}
		}
		if i%3 != 0 {
			d.Appearance = &detection.Appearance{Model: "m1", Vector: slices.Repeat([]float32{float32(i)}, detection.VectorSize)}
		}
		db.detections[d.ID] = d
	}
}

func files(folder string, db *database) (backup.Files, *[]string) {
	var reported []string
	return backup.Files{Folder: folder, Events: events{db}, Vectors: vectors{db}, Report: func(d backup.Day) {
		reported = append(reported, d.Start.Format(time.DateOnly))
	}}, &reported
}

func names(t *testing.T, folder string) []string {
	t.Helper()
	entries, err := os.ReadDir(folder)
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestTheDetectionsComeBackAsTheyWere(t *testing.T) {
	source, folder := newDatabase(), t.TempDir()
	source.add(12_000, today.Add(-30*time.Hour)) // more than one batch
	source.add(7, today)
	from, _ := files(folder, source)
	require.NoError(t, from.Write(t.Context()))

	empty := newDatabase()
	to, reported := files(folder, empty)
	require.NoError(t, to.Read(t.Context()))
	assert.Equal(t, []string{today.Format(time.DateOnly), today.AddDate(0, 0, -2).Format(time.DateOnly)}, *reported, "the newest day comes first")
	require.Equal(t, source.detections, empty.detections)

	*reported = nil
	require.NoError(t, to.Read(t.Context()))
	assert.Empty(t, *reported, "nothing is missing any more")
}

func TestOnlyDaysThatChangedAreWrittenAgain(t *testing.T) {
	db, folder := newDatabase(), t.TempDir()
	yesterday := today.AddDate(0, 0, -1)
	db.add(5, yesterday)
	db.add(4, today)
	f, reported := files(folder, db)
	require.NoError(t, f.Write(t.Context()))
	require.Equal(t, []string{yesterday.Format(time.DateOnly), today.Format(time.DateOnly)}, *reported)

	*reported, db.read = nil, nil
	require.NoError(t, f.Write(t.Context()))
	assert.Empty(t, *reported)
	assert.Empty(t, db.read, "days that have not changed are not read")

	db.add(1, today)
	require.NoError(t, f.Write(t.Context()))
	assert.Equal(t, []string{today.Format(time.DateOnly)}, *reported)
	assert.Len(t, names(t, folder), 2, "the older file of today is gone")
}

func TestAVectorThatCameLateIsWritten(t *testing.T) {
	db, folder := newDatabase(), t.TempDir()
	db.add(1, today)
	f, reported := files(folder, db)
	require.NoError(t, f.Write(t.Context()))
	for id, d := range db.detections {
		d.Appearance = &detection.Appearance{Model: "m1", Vector: make([]float32, detection.VectorSize)}
		db.detections[id] = d
	}
	*reported = nil
	require.NoError(t, f.Write(t.Context()))
	assert.Len(t, *reported, 1)
}

func TestADatabaseThatWasLostDoesNotEmptyTheBackup(t *testing.T) {
	db, folder := newDatabase(), t.TempDir()
	db.add(5, today)
	f, _ := files(folder, db)
	require.NoError(t, f.Write(t.Context()))
	before := names(t, folder)

	clear(db.detections)
	db.add(2, today)
	require.ErrorContains(t, f.Write(t.Context()), "put them back first")
	assert.Equal(t, before, names(t, folder))

	require.NoError(t, f.Read(t.Context()))
	require.NoError(t, f.Write(t.Context()))
	assert.Len(t, db.detections, 7)
}

func TestExpiredDaysLeaveTheBackup(t *testing.T) {
	db, folder := newDatabase(), t.TempDir()
	db.add(5, today.AddDate(0, 0, -92))
	db.add(1, today)
	f, _ := files(folder, db)
	require.NoError(t, f.Write(t.Context()))
	require.Len(t, names(t, folder), 2)
	maps.DeleteFunc(db.detections, func(_ uuid.UUID, d detection.Detection) bool { return d.SeenAt.Before(today) })
	require.NoError(t, f.Write(t.Context()))
	assert.Len(t, names(t, folder), 1)
}

func TestAnUnfinishedDayIsNotAFile(t *testing.T) {
	db, folder := newDatabase(), t.TempDir()
	db.add(5, today)
	db.failAfter = 3
	f, reported := files(folder, db)
	require.ErrorContains(t, f.Write(t.Context()), "the connection is lost")
	assert.Empty(t, names(t, folder))
	assert.Empty(t, *reported)
}

func TestDetectionsInAnotherOrderAreRefused(t *testing.T) {
	db := newDatabase()
	db.add(5, today)
	db.shuffled = true
	f, _ := files(t.TempDir(), db)
	require.ErrorContains(t, f.Write(t.Context()), "comes after")
}

func TestADamagedFileIsNoticed(t *testing.T) {
	db, folder := newDatabase(), t.TempDir()
	db.add(5, today)
	f, _ := files(folder, db)
	require.NoError(t, f.Write(t.Context()))
	path := filepath.Join(folder, names(t, folder)[0])
	whole, err := os.ReadFile(path)
	require.NoError(t, err)
	clear(db.detections)

	require.NoError(t, os.WriteFile(path, whole[:len(whole)-10], 0o600))
	require.ErrorContains(t, f.Read(t.Context()), "unexpected EOF")
	require.NoError(t, os.WriteFile(path, nil, 0o600))
	require.ErrorContains(t, f.Read(t.Context()), "only 0 of 5")

	require.NoError(t, os.Rename(path, strings.Replace(path, "_5_", "_x_", 1)))
	require.ErrorContains(t, f.Read(t.Context()), "not the name of a day")
}
