// Package video says which part of a recording belongs to an alert, and whether a video file is whole.
package video

import "time"

const (
	before = 10 * time.Second
	after  = 20 * time.Second

	// The picture takes a moment to arrive, and the recording server writes once a second.
	settle = 3 * time.Second
	// A part of the recording that is not there by then will not come any more.
	patience = 45 * time.Second
	// The recording server gives lengths in fractions of a second, which are not exact.
	tolerance = 100 * time.Millisecond
	// Shorter pieces show nothing.
	shortest = time.Second

	// The recorder says at least once a minute how it finds a camera. After this its word is too old.
	wordHolds = 3 * time.Minute
)

// CameraState is what can be said about the video of a camera.
type CameraState string

const (
	Recording CameraState = "recording"
	Offline   CameraState = "offline"
	// Unknown means that nobody has looked lately, so the recorder itself may be away.
	Unknown CameraState = "unknown"
)

// Judge turns the recorder's last word into a state and the time since when it is so. checked is nil when the
// recorder has never looked.
func Judge(online bool, since time.Time, checked *time.Time, now time.Time) (CameraState, time.Time) {
	switch {
	case checked == nil:
		return Unknown, since
	case now.Sub(*checked) > wordHolds:
		return Unknown, *checked
	case online:
		return Recording, since
	}
	return Offline, since
}

// Span is the time that a video covers.
type Span struct{ From, To time.Time }

func (s Span) Duration() time.Duration { return s.To.Sub(s.From) }

// Around is what an operator wants to see of an alert: how the vehicle comes and where it goes.
func Around(seen time.Time) Span { return Span{From: seen.Add(-before), To: seen.Add(after)} }

// ReadyAt is the first moment at which the whole span can be recorded.
func (s Span) ReadyAt() time.Time { return s.To.Add(settle) }

// Settled tells that waiting longer for the rest of a recording is of no use.
func (s Span) Settled(now time.Time) bool { return now.After(s.To.Add(patience)) }

// Covers tells whether s shows all of wanted.
func (s Span) Covers(wanted Span) bool {
	return !s.From.After(wanted.From.Add(tolerance)) && !s.To.Before(wanted.To.Add(-tolerance))
}

// Pick chooses what to keep when the camera was away for a part of the wanted time: the piece with the sighting in
// it, or else the one next to it. It returns false when nothing of that time was recorded.
func Pick(recorded []Span, wanted Span) (Span, bool) {
	seen := wanted.From.Add(before)
	var best Span
	found, distance := false, time.Duration(0)
	for _, r := range recorded {
		piece := Span{From: later(r.From, wanted.From), To: earlier(r.To, wanted.To)}
		if piece.Duration() < shortest {
			continue
		}
		d := max(piece.From.Sub(seen), seen.Sub(piece.To), 0)
		if !found || d < distance {
			best, found, distance = piece, true, d
		}
	}
	return best, found
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
