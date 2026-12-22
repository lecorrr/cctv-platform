package sim

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shrink leaves one byte of each bit of the clock, as ffmpeg does it in deploy/smoke.sh.
func shrink(img image.Image) []byte {
	strip := make([]byte, clockBits)
	const wide = pictureWidth / clockBits
	for bit := range strip {
		sum := 0
		for x := bit * wide; x < (bit+1)*wide; x++ {
			for y := pictureHeight - 12; y < pictureHeight-4; y++ {
				sum += int(color.GrayModel.Convert(img.At(x, y)).(color.Gray).Y)
			}
		}
		strip[bit] = byte(sum / (wide * 8))
	}
	return strip
}

func TestTheSameVehiclesPassInAnotherOrder(t *testing.T) {
	passing := func(w *World) (plates []string) {
		for range 100 {
			_, v := w.Next(time.Now(), false)
			plates = append(plates, v.Plate)
		}
		return plates
	}
	cameras := []uuid.UUID{uuid.New(), uuid.New()}
	first, second, third := NewWorld(1, 50, cameras), NewWorld(1, 50, cameras), NewWorld(1, 50, cameras)
	third.Reshuffle(7)
	assert.Equal(t, first.Vehicles, third.Vehicles)
	usual := passing(first)
	assert.Equal(t, usual, passing(second))
	assert.NotEqual(t, usual, passing(third))
}

func TestTheClockInThePictureCanBeRead(t *testing.T) {
	scene, err := NewScene("Gate 1")
	require.NoError(t, err)
	var strips bytes.Buffer
	var want []time.Time
	at := time.Date(2026, 12, 22, 20, 56, 41, 600e6, time.UTC)
	for _, later := range []time.Duration{0, 100 * time.Millisecond, 199 * time.Millisecond, time.Hour, 24 * 365 * 20 * time.Hour} {
		var data bytes.Buffer
		require.NoError(t, jpeg.Encode(&data, scene.Draw(at.Add(later)), &jpeg.Options{Quality: 30}))
		img, err := jpeg.Decode(&data)
		require.NoError(t, err)
		strips.Write(shrink(img))
		want = append(want, at.Add(later).Truncate(100*time.Millisecond))
	}
	got, err := ReadClocks(&strips)
	require.NoError(t, err)
	assert.Equal(t, want, got)

	_, err = ReadClocks(bytes.NewReader(make([]byte, clockBits+1)))
	require.ErrorContains(t, err, "picture 2")
	got, err = ReadClocks(bytes.NewReader(nil))
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestAVehicleIsInTheMiddleWhenItIsSeen(t *testing.T) {
	scene, err := NewScene("Gate 1")
	require.NoError(t, err)
	seen := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	scene.Add(&Vehicle{Plate: "AA1234BB", Class: "bus", Colour: "red"}, seen)
	red := func(at time.Time) (from, to int) {
		img := scene.Draw(at)
		from, to = -1, -1
		for x := range pictureWidth {
			if img.At(x, laneTop+2) == paints["red"] {
				if from < 0 {
					from = x
				}
				to = x + 1
			}
		}
		return from, to
	}
	from, to := red(seen.Add(-Lead))
	assert.Equal(t, [2]int{-1, -1}, [2]int{from, to}, "it is not in the picture yet")
	from, to = red(seen)
	assert.Equal(t, pictureWidth/2, (from+to)/2)
	from, _ = red(seen.Add(500 * time.Millisecond))
	assert.Greater(t, from, pictureWidth/2, "it moves to the right")
	red(seen.Add(Lead + time.Second))
	assert.Empty(t, scene.passing, "a vehicle that has passed is forgotten")
}
