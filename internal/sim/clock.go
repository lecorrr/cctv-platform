package sim

import (
	"errors"
	"fmt"
	"io"
	"time"
)

// ReadClocks returns when each picture of a recorded video was drawn. It is how a test sees that a video shows the
// moment that it claims to show, through the encoder, the network, the recording and the cut. It takes one byte for each
// bit of a clock, which is what ffmpeg leaves of a picture with the filter in deploy/smoke.sh.
func ReadClocks(gray io.Reader) ([]time.Time, error) {
	var drawn []time.Time
	for {
		var strip [clockBits]byte
		if _, err := io.ReadFull(gray, strip[:]); errors.Is(err, io.EOF) {
			return drawn, nil
		} else if err != nil {
			return nil, fmt.Errorf("read the clock of picture %d: %w", len(drawn)+1, err)
		}
		var units int64
		for _, level := range strip {
			units <<= 1
			if level > 127 {
				units |= 1
			}
		}
		drawn = append(drawn, time.UnixMilli(units*clockUnit).UTC())
	}
}
