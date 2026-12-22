package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/lecorrr/cctv-platform/internal/sim"
)

// How far the time of a recording may be from the time in its pictures: they were encoded and sent in between.
const lateness = 2 * time.Second

// checkVideo compares the clocks in the pictures of a video with the time that the platform says it shows.
func checkVideo(args []string, gray io.Reader) error {
	flags := flag.NewFlagSet("check-video", flag.ExitOnError)
	from := flags.String("from", "", "the start of the video, as in RFC 3339")
	to := flags.String("to", "", "its end")
	_ = flags.Parse(args)
	starts, err := time.Parse(time.RFC3339, *from)
	if err != nil {
		return err
	}
	ends, err := time.Parse(time.RFC3339, *to)
	if err != nil {
		return err
	}
	drawn, err := sim.ReadClocks(gray)
	if err != nil {
		return err
	}
	if len(drawn) == 0 {
		return errors.New("the video has no pictures")
	}
	zone := starts.Location()
	first, last := drawn[0].In(zone), drawn[len(drawn)-1].In(zone)
	if starts.Sub(first).Abs() > lateness || ends.Sub(last).Abs() > lateness {
		return fmt.Errorf("the video should show %s to %s, and its pictures were drawn from %s to %s", starts, ends, first, last)
	}
	for i := 1; i < len(drawn); i++ {
		if step := drawn[i].Sub(drawn[i-1]); step < 0 || step > lateness {
			return fmt.Errorf("picture %d was drawn %s after the one before it", i+1, step)
		}
	}
	fmt.Printf("%d pictures, drawn from %s to %s\n", len(drawn), first.Format("15:04:05.0"), last.Format("15:04:05.0"))
	return nil
}
