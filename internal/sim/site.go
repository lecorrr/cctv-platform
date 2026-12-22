package sim

import (
	"fmt"
	"strings"
)

// CameraUser is the user that all of them know.
const CameraUser = "viewer"

// Camera is one of the made-up site.
type Camera struct {
	Name  string
	Group string
	// The name of its video. Empty for a camera that only reports what it sees.
	Stream string
}

// Cameras returns the site's cameras, always in the same order. Four of the twelve have video, so that a small machine
// can keep up.
func Cameras() []Camera {
	var cameras []Camera
	for _, group := range []string{"Bridge", "Station", "Ring road"} {
		for i := range 4 {
			c := Camera{Name: fmt.Sprintf("%s %d", group, i+1), Group: group}
			if i == 0 || group == "Bridge" && i == 1 {
				c.Stream = strings.ReplaceAll(strings.ToLower(c.Name), " ", "-")
			}
			cameras = append(cameras, c)
		}
	}
	return cameras
}
