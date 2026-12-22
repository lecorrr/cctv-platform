// Package sim makes up traffic: vehicles that drive past cameras and a plate reader that makes mistakes.
// It knows the truth behind every detection, so searches can be judged by it. All plates are invented.
package sim

import (
	"math"
	"math/rand/v2"
	"time"

	"github.com/google/uuid"

	"github.com/lecorrr/cctv-platform/internal/detection"
)

const (
	model = "sim-reid-v1"

	letters = "ABCEHIKMOPTX" // the letters on Ukrainian plates
	digits  = "0123456789"

	unreadRate    = 0.03
	lookalikeRate = 0.06
	otherRate     = 0.015
	// How much the light and the angle change a vehicle's appearance vector.
	appearanceNoise = 0.35
)

var (
	regions = []string{"AA", "AB", "AC", "AE", "AH", "AI", "AK", "AM", "AO", "AP", "AT", "AX", "BA", "BB", "BC", "BE", "BH", "BI", "BK", "BM", "BO", "BT", "BX", "CA", "CB", "CE", "KA"}
	// A class stands here as often as it is on the road.
	classes = []string{"car", "car", "car", "suv", "suv", "van", "truck", "bus", "motorcycle"}
	// What a reader takes for what, in both directions.
	confusions = map[byte]string{'O': "0", '0': "O", 'I': "1", '1': "I", 'B': "8", '8': "B"}
)

type Vehicle struct {
	Plate  string
	Class  string
	Colour string
	// The vector is derived from the seed when it is needed: a million of them would take a gigabyte.
	seed uint64
}

// World gives the same traffic for the same seed. It is not safe for concurrent use.
type World struct {
	Vehicles []Vehicle
	cameras  []uuid.UUID
	random   *rand.Rand
}

func NewWorld(seed uint64, vehicles int, cameras []uuid.UUID) *World {
	w := &World{cameras: cameras, random: rand.New(rand.NewPCG(seed, 0))}
	taken := make(map[string]bool, vehicles)
	for len(w.Vehicles) < vehicles {
		v := Vehicle{Plate: w.plate(), Class: w.pick(classes), Colour: w.pick(detection.Colours()), seed: w.random.Uint64()}
		if !taken[v.Plate] {
			taken[v.Plate] = true
			w.Vehicles = append(w.Vehicles, v)
		}
	}
	return w
}

// Reshuffle lets the same vehicles pass in another order, so that a simulator does not repeat itself after a restart.
func (w *World) Reshuffle(seed uint64) { w.random = rand.New(rand.NewPCG(seed, 2)) }

func (w *World) plate() string {
	return w.pick(regions) + w.characters(digits, 4) + w.characters(letters, 2)
}

func (w *World) characters(from string, n int) string {
	out := make([]byte, n)
	for i := range out {
		out[i] = from[w.random.IntN(len(from))]
	}
	return string(out)
}

func (w *World) pick(from []string) string { return from[w.random.IntN(len(from))] }

// Next is a vehicle in front of a camera at a moment. Some vehicles pass far more often than others. The
// appearance vector takes most of the time, so it is optional.
func (w *World) Next(at time.Time, withAppearance bool) (detection.Detection, *Vehicle) {
	index := int(float64(len(w.Vehicles)) * math.Pow(w.random.Float64(), 1.5))
	return w.See(&w.Vehicles[index], w.cameras[w.random.IntN(len(w.cameras))], at, withAppearance)
}

func (w *World) See(v *Vehicle, camera uuid.UUID, at time.Time, withAppearance bool) (detection.Detection, *Vehicle) {
	at = at.UTC().Truncate(time.Millisecond)
	id, err := uuid.NewV7()
	if err != nil {
		panic(err) // the system has no randomness
	}
	d := detection.Detection{
		ID: id, CameraID: camera, SeenAt: at, ReceivedAt: at, Plate: w.read(v.Plate),
		VehicleClass: v.Class, Colour: v.Colour, SnapshotKey: at.Format("2006/01/02/") + id.String() + ".jpg",
	}
	if withAppearance {
		d.Appearance = w.look(v)
	}
	return d, v
}

// read returns nil when the reader gave up.
func (w *World) read(plate string) *detection.PlateRead {
	unsure := func() float32 { return 0.45 + 0.44*w.random.Float32() }
	switch r := w.random.Float64(); {
	case r < unreadRate:
		return nil
	case r < unreadRate+lookalikeRate:
		var candidates []int
		for i := range len(plate) {
			if _, ok := confusions[plate[i]]; ok {
				candidates = append(candidates, i)
			}
		}
		if len(candidates) == 0 {
			break
		}
		i := candidates[w.random.IntN(len(candidates))]
		return &detection.PlateRead{Text: plate[:i] + confusions[plate[i]] + plate[i+1:], Confidence: unsure()}
	case r < unreadRate+lookalikeRate+otherRate:
		i, from := w.random.IntN(len(plate)), digits
		if plate[i] > '9' {
			from = letters
		}
		return &detection.PlateRead{Text: plate[:i] + w.characters(from, 1) + plate[i+1:], Confidence: unsure()}
	}
	return &detection.PlateRead{Text: plate, Confidence: 0.9 + 0.099*w.random.Float32()}
}

func (w *World) look(v *Vehicle) *detection.Appearance {
	own := rand.New(rand.NewPCG(v.seed, 1))
	vector := make([]float32, detection.VectorSize)
	for i := range vector {
		vector[i] = float32(own.NormFloat64() + appearanceNoise*w.random.NormFloat64())
	}
	a, err := detection.NewAppearance(model, vector)
	if err != nil {
		panic(err) // random numbers always point somewhere
	}
	return a
}
