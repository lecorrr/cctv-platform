package sim

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"net/http"
	"slices"
	"sync"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

const (
	pictureWidth, pictureHeight = 640, 360

	header    = 32
	lanes     = 4
	laneTop   = 56
	laneSpace = 70

	// A vehicle is in the middle of the picture at the moment that the detection names.
	pixelsPerSecond = 200
	// Lead is how long before that it comes into view, so detections have to be known this much earlier.
	Lead = 3 * time.Second

	pictureInterval = 100 * time.Millisecond

	// The strip at the bottom is the time in binary, in units of 100 ms, see ReadClocks.
	clockBits   = 40
	clockHeight = 16
	clockUnit   = 100
)

var (
	paints = map[string]color.RGBA{
		"white": {240, 240, 240, 255}, "black": {25, 25, 28, 255}, "grey": {120, 120, 125, 255}, "silver": {185, 190, 195, 255},
		"red": {190, 35, 35, 255}, "blue": {35, 70, 170, 255}, "green": {30, 120, 60, 255}, "yellow": {225, 190, 40, 255}, "brown": {110, 70, 40, 255},
	}
	lengths = map[string]int{"motorcycle": 50, "car": 100, "suv": 105, "van": 120, "truck": 170, "bus": 180}

	road, verge, line = color.RGBA{72, 74, 78, 255}, color.RGBA{38, 44, 40, 255}, color.RGBA{205, 205, 195, 255}
)

type pass struct {
	vehicle *Vehicle
	at      time.Time
	lane    int
}

// Scene is the road in front of one camera.
type Scene struct {
	name         string
	small, large font.Face

	mu      sync.Mutex
	passing []pass
	lane    int
}

func NewScene(name string) (*Scene, error) {
	parsed, err := opentype.Parse(gobold.TTF)
	if err != nil {
		return nil, err
	}
	s := &Scene{name: name}
	if s.small, err = opentype.NewFace(parsed, &opentype.FaceOptions{Size: 13, DPI: 72}); err != nil {
		return nil, err
	}
	s.large, err = opentype.NewFace(parsed, &opentype.FaceOptions{Size: 18, DPI: 72})
	return s, err
}

// Add lets a vehicle pass the middle of the picture at the given time.
func (s *Scene) Add(v *Vehicle, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.passing = append(s.passing, pass{v, at, s.lane})
	s.lane = (s.lane + 1) % lanes
}

func (s *Scene) Draw(now time.Time) image.Image {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.passing = slices.DeleteFunc(s.passing, func(p pass) bool { return now.Sub(p.at) > Lead })

	img := image.NewRGBA(image.Rect(0, 0, pictureWidth, pictureHeight))
	fill := func(x0, y0, x1, y1 int, c color.Color) {
		draw.Draw(img, image.Rect(x0, y0, x1, y1), image.NewUniform(c), image.Point{}, draw.Src)
	}
	write := func(x, y int, face font.Face, c color.Color, text string) {
		(&font.Drawer{Dst: img, Src: image.NewUniform(c), Face: face, Dot: fixed.P(x, y)}).DrawString(text)
	}
	fill(0, 0, pictureWidth, pictureHeight, verge)
	fill(0, laneTop-10, pictureWidth, laneTop+lanes*laneSpace-10, road)
	for lane := 1; lane < lanes; lane++ {
		for x := 0; x < pictureWidth; x += 48 {
			fill(x, laneTop+lane*laneSpace-11, x+24, laneTop+lane*laneSpace-9, line)
		}
	}
	for _, p := range s.passing {
		half := lengths[p.vehicle.Class] / 2
		x, y := pictureWidth/2+int(now.Sub(p.at).Seconds()*pixelsPerSecond), laneTop+p.lane*laneSpace
		fill(x-half, y, x+half, y+48, paints[p.vehicle.Colour])
		fill(x+half-22, y+5, x+half-10, y+43, color.RGBA{60, 80, 95, 255}) // the windscreen
		wide := font.MeasureString(s.small, p.vehicle.Plate).Ceil()
		fill(x-wide/2-10, y+15, x+wide/2-2, y+33, color.White)
		write(x-wide/2-6, y+29, s.small, color.Black, p.vehicle.Plate)
	}
	fill(0, 0, pictureWidth, header, color.Black)
	write(10, 22, s.large, color.White, s.name)
	write(390, 22, s.large, color.White, now.UTC().Format("2006-01-02 15:04:05.0")+" UTC")
	for bit := range clockBits {
		c := color.Gray{}
		if now.UnixMilli()/clockUnit>>(clockBits-1-bit)&1 == 1 {
			c.Y = 255
		}
		fill(bit*pictureWidth/clockBits, pictureHeight-clockHeight, (bit+1)*pictureWidth/clockBits, pictureHeight, c)
	}
	return img
}

// ServeHTTP sends one JPEG after the other for as long as the client stays.
func (s *Scene) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=picture")
	out := http.NewResponseController(w)
	tick := time.NewTicker(pictureInterval)
	defer tick.Stop()
	for {
		var data bytes.Buffer
		if err := jpeg.Encode(&data, s.Draw(time.Now()), &jpeg.Options{Quality: 85}); err != nil {
			return
		}
		if _, err := fmt.Fprintf(w, "--picture\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n%s\r\n", data.Len(), data.Bytes()); err != nil {
			return
		}
		if err := out.Flush(); err != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
		}
	}
}
