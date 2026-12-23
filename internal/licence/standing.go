package licence

import (
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

const (
	trialPeriod  = 30 * 24 * time.Hour
	trialCameras = 16
	// How long everything goes on after the end, so that a late invoice does not stop an investigation.
	gracePeriod = 30 * 24 * time.Hour
)

type State string

const (
	// Trial starts when the platform is set up and has every feature.
	Trial State = "trial"
	Valid State = "valid"
	// Grace is the time after the end of a licence. Nothing stops yet, and no camera can be added.
	Grace State = "grace"
	// Ended stops the searches. Whatever tells an operator of danger goes on.
	Ended State = "ended"
)

// Standing is what holds for an installation at one moment.
type Standing struct {
	State State
	// When this state ends. Zero when it has no end.
	Until time.Time
	// Nil without a licence.
	Terms *Terms
}

// Judge says how an installation stands that was set up at a time and has the terms, or nil.
func Judge(terms *Terms, setUp, now time.Time) Standing {
	if terms == nil {
		if end := setUp.Add(trialPeriod); now.Before(end) {
			return Standing{State: Trial, Until: end}
		}
		return Standing{State: Ended}
	}
	switch end := terms.Until.Add(gracePeriod); {
	case now.Before(terms.Until):
		return Standing{State: Valid, Until: terms.Until, Terms: terms}
	case now.Before(end):
		return Standing{State: Grace, Until: end, Terms: terms}
	}
	return Standing{State: Ended, Terms: terms}
}

// Record is what an installation has to show, as it is stored.
type Record struct {
	Installation uuid.UUID
	// When the platform was set up here for the first time.
	SetUpAt time.Time
	// The licence as the vendor signed it. Empty without one.
	Text string
	// The latest time that the audit log has seen since this licence was first installed, or since the set-up. The clock
	// may have been set back since then.
	LatestAt time.Time
}

// Assess reads the licence and judges it. With an error the installation stands as if it had none.
func Assess(r Record, vendor Keys, now time.Time) (Standing, error) {
	now = latest(now, r.LatestAt)
	if r.Text == "" {
		return Judge(nil, r.SetUpAt, now), nil
	}
	terms, err := Parse(r.Text, vendor)
	if err == nil && terms.Installation != r.Installation {
		err = fmt.Errorf("%w here: it was made out to another installation, %s", ErrInvalid, terms.Installation)
	}
	if err != nil {
		return Judge(nil, r.SetUpAt, now), err
	}
	return Judge(&terms, r.SetUpAt, latest(now, terms.Issued)), nil
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// ErrNotCovered is a refusal that a licence would lift.
var ErrNotCovered = errors.New("not covered by the licence")

func (s Standing) ended() error {
	if s.State != Ended {
		return nil
	}
	if s.Terms == nil {
		return fmt.Errorf("%w: the trial is over", ErrNotCovered)
	}
	return fmt.Errorf("%w: its last day was %s", ErrNotCovered, s.Terms.LastDay())
}

// AllowsSearch tells whether detections can be searched. That is part of every licence.
func (s Standing) AllowsSearch() error { return s.ended() }

func (s Standing) Allows(f Feature) error {
	if err := s.ended(); err != nil {
		return err
	}
	if s.State != Trial && !s.Terms.Covers(f) {
		return fmt.Errorf("%w: it does not include %s", ErrNotCovered, f)
	}
	return nil
}

func (s Standing) Features() []Feature {
	var allowed []Feature
	for _, f := range Features() {
		if s.Allows(f) == nil {
			allowed = append(allowed, f)
		}
	}
	return allowed
}

// Cameras is how many the installation may have. More of them than that stay, but none can be added.
func (s Standing) Cameras() int {
	if s.Terms == nil {
		return trialCameras
	}
	return s.Terms.Cameras
}

// AllowsMoreCameras returns an error when no camera can be added at all, whatever their number.
func (s Standing) AllowsMoreCameras() error {
	if s.State == Grace {
		return fmt.Errorf("%w: its last day was %s", ErrNotCovered, s.Terms.LastDay())
	}
	return s.ended()
}

// Usage is what an installation has now.
type Usage struct {
	Cameras int `json:"cameras"`
	// Those that are recorded.
	WithVideo int `json:"with_video"`
	// It is a centre, or the site of one.
	Exchange bool `json:"exchange"`
}

// Fits refuses terms that do not cover what is in use. Nothing that works is switched off by a new licence, so one that
// is too small must not be installed.
func (t Terms) Fits(u Usage) error {
	if u.Cameras > t.Cameras {
		return fmt.Errorf("%w: it is for %d cameras and there are %d", ErrNotCovered, t.Cameras, u.Cameras)
	}
	if u.WithVideo > 0 && !t.Covers(Video) {
		return fmt.Errorf("%w: it does not include %s, and %d cameras are recorded", ErrNotCovered, Video, u.WithVideo)
	}
	if u.Exchange && !t.Covers(Exchange) {
		return fmt.Errorf("%w: it does not include %s, and this installation is a centre or the site of one", ErrNotCovered, Exchange)
	}
	return nil
}
