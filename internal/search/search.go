// Package search describes searches over recorded detections, apart from the databases that answer them.
package search

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"time"

	"github.com/google/uuid"

	"github.com/lecorrr/cctv-platform/internal/detection"
	"github.com/lecorrr/cctv-platform/internal/plate"
)

const (
	// MaxRange is how long detections are kept.
	MaxRange = 92 * 24 * time.Hour
	// MaxDistance is how many wrong characters still make a plate a similar one.
	MaxDistance = 2
)

var ErrInvalid = errors.New("invalid search")

type PlateMatch string

const (
	Exact   PlateMatch = "exact"
	Pattern PlateMatch = "pattern"
	Similar PlateMatch = "similar"
)

type PlateQuery struct {
	Text  string
	Match PlateMatch
	// For Similar: how many characters may differ.
	MaxDistance int
}

// NewPlateQuery takes a plate as somebody typed it. The distance is for Similar and may be 0 for the usual one.
func NewPlateQuery(text string, match PlateMatch, maxDistance int) (*PlateQuery, error) {
	if maxDistance == 0 {
		maxDistance = 1
	}
	q := &PlateQuery{Match: match, MaxDistance: maxDistance}
	var err error
	switch match {
	case Pattern:
		q.Text, err = plate.LikePattern(text)
	case Exact, Similar:
		q.Text, err = plate.Normalise(text)
	default:
		err = fmt.Errorf("%w: a plate cannot be matched as %q", ErrInvalid, match)
	}
	if err == nil && (maxDistance < 1 || maxDistance > MaxDistance) {
		err = fmt.Errorf("%w: up to %d characters may differ, not %d", ErrInvalid, MaxDistance, maxDistance)
	}
	return q, err
}

type Query struct {
	From, To time.Time
	Cameras  []uuid.UUID
	// Nil to search without a plate.
	Plate          *PlateQuery
	VehicleClasses []string
	Colours        []string
	Limit          int
	// Nil for the first page.
	Before *Position
}

// Position is a place in the results, which are sorted from the newest to the oldest.
type Position struct {
	SeenAt time.Time `json:"t"`
	ID     uuid.UUID `json:"i"`
}

type Result struct {
	detection.Detection
	// Characters that differ from the plate searched for. Nil when the search had no plate.
	PlateDistance *int
}

func (r Result) Position() Position { return Position{SeenAt: r.SeenAt, ID: r.ID} }

func (p Position) Cursor() string {
	data, err := json.Marshal(p)
	if err != nil {
		panic(err) // a time and a UUID always encode
	}
	return base64.RawURLEncoding.EncodeToString(data)
}

func ParseCursor(cursor string) (Position, error) {
	data, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return Position{}, fmt.Errorf("%w: the cursor is damaged", ErrInvalid)
	}
	var p Position
	if err := json.Unmarshal(data, &p); err != nil || p.SeenAt.IsZero() || p.ID == uuid.Nil {
		return Position{}, fmt.Errorf("%w: the cursor is damaged", ErrInvalid)
	}
	return p, nil
}

func CheckRange(from, to time.Time) error {
	if !from.Before(to) {
		return fmt.Errorf("%w: from must be before to", ErrInvalid)
	}
	if to.Sub(from) > MaxRange {
		return fmt.Errorf("%w: the range is longer than %d days", ErrInvalid, int(MaxRange.Hours()/24))
	}
	return nil
}

// Window is a half-open piece of time.
type Window struct{ From, To time.Time }

const (
	firstWindow  = 24 * time.Hour
	windowGrowth = 3
)

// Windows cuts a range into pieces from the newest to the oldest, each longer than the one before.
// Results are wanted newest first and the table is sorted by camera, so reading a day at a time finds
// a full page early when matches are common and wastes little when they are rare.
func Windows(from, to time.Time) iter.Seq[Window] {
	return func(yield func(Window) bool) {
		for length := firstWindow; from.Before(to); length *= windowGrowth {
			start := to.Add(-length)
			if start.Before(from) {
				start = from
			}
			if !yield(Window{From: start, To: to}) {
				return
			}
			to = start
		}
	}
}
