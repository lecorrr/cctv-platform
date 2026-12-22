// Package recorder keeps the recording server in line with the cameras in the database, and keeps the video of alerts.
package recorder

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/lecorrr/cctv-platform/internal/mediamtx"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/sealed"
)

const lookInterval = 5 * time.Second

var (
	withVideo = promauto.NewGauge(prometheus.GaugeOpts{Name: "cameras_with_video", Help: "Cameras that should be recorded."})
	recording = promauto.NewGauge(prometheus.GaugeOpts{Name: "cameras_recorded", Help: "Cameras that send video and are recorded."})
)

// Cameras tells the recording server which cameras to record, again after each of its restarts, and writes down which
// of them send. While PostgreSQL is away it goes on with the cameras that it knows.
type Cameras struct {
	store *postgres.Store
	media *mediamtx.Control
	key   *sealed.Key
	log   *slog.Logger

	// Addresses by camera, nil before the first reading.
	wanted map[string]string
	// What the server was told. It hides the passwords when asked, so its own list says less.
	told    map[string]string
	problem map[string]string
}

func NewCameras(store *postgres.Store, media *mediamtx.Control, key *sealed.Key, log *slog.Logger) *Cameras {
	return &Cameras{store: store, media: media, key: key, log: log, told: map[string]string{}, problem: map[string]string{}}
}

func (c *Cameras) Run(ctx context.Context) error {
	for ctx.Err() == nil {
		if err := c.look(ctx); err != nil && ctx.Err() == nil {
			c.log.Warn("cannot look after the cameras", "error", err)
		}
		sleep(ctx, lookInterval)
	}
	return nil
}

func (c *Cameras) look(ctx context.Context) error {
	unread := c.read(ctx)
	if c.wanted == nil {
		return unread
	}
	states, unwatched := c.tell(ctx)
	if unwatched != nil {
		// Without the server nothing is recorded, whatever the cameras do.
		for name := range c.wanted {
			states[name] = mediamtx.State{Problem: mediamtx.ErrUnavailable.Error()}
		}
	}
	return errors.Join(unread, unwatched, c.save(ctx, states))
}

func (c *Cameras) read(ctx context.Context) error {
	streams, err := c.store.Streams(ctx)
	if err != nil {
		return err
	}
	c.wanted = make(map[string]string, len(streams))
	for _, s := range streams {
		name := s.CameraID.String()
		source, err := c.key.Open(s.Source, name)
		if err != nil {
			c.log.Error("cannot open the address of a camera, connect it again", "camera", name, "error", err)
			continue
		}
		c.wanted[name] = source
	}
	return nil
}

// tell brings the server's cameras in line and returns how they are.
func (c *Cameras) tell(ctx context.Context) (map[string]mediamtx.State, error) {
	states := map[string]mediamtx.State{}
	known, err := c.media.Cameras(ctx) // none after a restart of the server, so it is told again
	if err != nil {
		return states, err
	}
	refused := map[string]mediamtx.State{}
	for name, source := range c.wanted {
		if known[name] && c.told[name] == source {
			continue
		}
		// One camera with a bad address does not hold up the others.
		if err := c.media.Record(ctx, name, source, known[name]); err != nil {
			refused[name] = mediamtx.State{Problem: err.Error()}
			continue
		}
		c.told[name] = source
	}
	for name := range known {
		if _, ok := c.wanted[name]; ok || uuid.Validate(name) != nil {
			continue // cameras that somebody wrote into the server's own configuration stay
		}
		if err := c.media.Forget(ctx, name); err != nil && !errors.Is(err, mediamtx.ErrNotFound) {
			return states, err
		}
	}
	if states, err = c.media.States(ctx); err != nil {
		return map[string]mediamtx.State{}, err
	}
	maps.Copy(states, refused)
	return states, nil
}

func (c *Cameras) save(ctx context.Context, states map[string]mediamtx.State) error {
	found := make([]postgres.StreamState, 0, len(c.wanted))
	recorded := 0
	for _, name := range slices.Sorted(maps.Keys(c.wanted)) {
		state := states[name]
		if state.Recorded {
			recorded++
		}
		if before, seen := c.problem[name]; !seen || before != state.Problem {
			c.problem[name] = state.Problem
			if state.Recorded {
				c.log.Info("a camera is recorded", "camera", name)
			} else {
				c.log.Warn("a camera is not recorded", "camera", name, "problem", state.Problem)
			}
		}
		found = append(found, postgres.StreamState{CameraID: uuid.MustParse(name), Online: state.Recorded, Since: state.Since, Problem: state.Problem})
	}
	withVideo.Set(float64(len(c.wanted)))
	recording.Set(float64(recorded))
	return c.store.SaveStreamStates(ctx, found)
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
