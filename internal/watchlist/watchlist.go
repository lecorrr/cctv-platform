// Package watchlist decides which watched plates a plate read stands for.
package watchlist

import (
	"time"

	"github.com/google/uuid"

	"github.com/lecorrr/cctv-platform/internal/plate"
)

// Above this confidence a different plate is taken as a different car, not as a misread one.
const lookalikeMaxConfidence = 0.9

type Entry struct {
	ID    uuid.UUID
	Plate string
	// Zero when the entry has no end.
	ExpiresAt time.Time
}

type Match struct {
	Entry Entry
	// The plates differ in characters that readers confuse.
	Lookalike bool
}

// List is a snapshot of the plates in force. It never changes, so readers need no lock.
type List struct {
	byPlate    map[string]Entry
	bySkeleton map[string][]Entry
}

func NewList(entries []Entry) *List {
	list := &List{
		byPlate:    make(map[string]Entry, len(entries)),
		bySkeleton: make(map[string][]Entry, len(entries)),
	}
	for _, e := range entries {
		list.byPlate[e.Plate] = e
		skeleton := plate.Skeleton(e.Plate)
		list.bySkeleton[skeleton] = append(list.bySkeleton[skeleton], e)
	}
	return list
}

func (l *List) Len() int { return len(l.byPlate) }

// Find returns the entry for the plate as read. Without one, and when the reader was unsure, it returns
// the entries that the plate could be a misreading of.
func (l *List) Find(read string, confidence float32, seenAt time.Time) []Match {
	if e, ok := l.byPlate[read]; ok && inForce(e, seenAt) {
		return []Match{{Entry: e}}
	}
	if confidence > lookalikeMaxConfidence {
		return nil
	}
	var found []Match
	for _, e := range l.bySkeleton[plate.Skeleton(read)] {
		if inForce(e, seenAt) {
			found = append(found, Match{Entry: e, Lookalike: true})
		}
	}
	return found
}

func inForce(e Entry, at time.Time) bool {
	return e.ExpiresAt.IsZero() || at.Before(e.ExpiresAt)
}
