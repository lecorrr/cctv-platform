// Package onvif talks to cameras: it finds them on the network and asks them for the address of their video.
package onvif

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	callTimeout = 10 * time.Second
	defaultPath = "/onvif/device_service"
)

// Device is a camera, or a recorder with several of them.
type Device struct {
	address        *url.URL
	media          *url.URL
	user, password string
	client         *http.Client
	anyHost        bool
	// How far the camera's clock is ahead of ours. Many have never been set.
	ahead time.Duration
}

type Options struct {
	User, Password string
	// Believe the hosts in the addresses that the camera names. Needed when its video comes from another machine.
	AnyHost bool
}

// Connect takes the address of the device service, or just a host.
func Connect(ctx context.Context, address string, options Options) (*Device, error) {
	if !strings.Contains(address, "://") {
		address = "http://" + address
	}
	parsed, err := url.Parse(address)
	if err != nil || parsed.Host == "" || parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, fmt.Errorf("%q is not the address of a camera", address)
	}
	if parsed.Path == "" || parsed.Path == "/" {
		parsed.Path = defaultPath
	}
	d := &Device{address: parsed, user: options.User, password: options.Password, anyHost: options.AnyHost, client: &http.Client{
		// A camera has no reason to send us elsewhere with the proof of its password.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	now, err := d.clock(ctx)
	if err != nil {
		return nil, fmt.Errorf("ask %s for its time: %w", parsed.Host, err)
	}
	d.ahead = time.Until(now)
	if d.media, err = d.mediaService(ctx); err != nil {
		return nil, fmt.Errorf("ask %s for its services: %w", parsed.Host, err)
	}
	return d, nil
}

// clock is the one question that a camera answers to everybody.
func (d *Device) clock(ctx context.Context) (time.Time, error) {
	type answer struct {
		UTC struct {
			Date struct{ Year, Month, Day int }
			Time struct{ Hour, Minute, Second int }
		} `xml:"SystemDateAndTime>UTCDateTime"`
	}
	a, err := call[answer](ctx, d, d.address, "", `<tds:GetSystemDateAndTime/>`)
	if err != nil {
		return time.Time{}, err
	}
	if a.UTC.Date.Year == 0 {
		return time.Now(), nil // it does not tell, so take its clock for right
	}
	return time.Date(a.UTC.Date.Year, time.Month(a.UTC.Date.Month), a.UTC.Date.Day,
		a.UTC.Time.Hour, a.UTC.Time.Minute, a.UTC.Time.Second, 0, time.UTC), nil
}

func (d *Device) mediaService(ctx context.Context) (*url.URL, error) {
	type answer struct {
		Media string `xml:"Capabilities>Media>XAddr"`
	}
	a, err := call[answer](ctx, d, d.address, d.credentials(), `<tds:GetCapabilities><tds:Category>Media</tds:Category></tds:GetCapabilities>`)
	if err != nil {
		return nil, err
	}
	if a.Media == "" {
		return nil, errors.New("it has no media service")
	}
	return d.checkAddress(a.Media)
}

// checkAddress keeps the port and the path of an address that the camera gave, but not its host. Behind an address
// translation a camera names one that cannot be reached, and a hijacked one could name a server inside.
func (d *Device) checkAddress(address string) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimSpace(address))
	if err != nil {
		return nil, fmt.Errorf("the camera named an address that is none: %w", err)
	}
	parsed.User = nil
	if d.anyHost {
		return parsed, nil
	}
	host := d.address.Hostname()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port := parsed.Port(); port != "" {
		host += ":" + port
	}
	parsed.Host = host
	return parsed, nil
}

type Information struct{ Manufacturer, Model, FirmwareVersion, SerialNumber string }

func (d *Device) Information(ctx context.Context) (Information, error) {
	info, err := call[Information](ctx, d, d.address, d.credentials(), `<tds:GetDeviceInformation/>`)
	if err != nil {
		return Information{}, fmt.Errorf("ask %s what it is: %w", d.address.Host, err)
	}
	return info, nil
}

// Profile is one of the streams of a camera. Most have a large one to record and a small one for walls of pictures.
type Profile struct {
	Token    string `xml:"token,attr"`
	Name     string
	Encoding string  `xml:"VideoEncoderConfiguration>Encoding"`
	Width    int     `xml:"VideoEncoderConfiguration>Resolution>Width"`
	Height   int     `xml:"VideoEncoderConfiguration>Resolution>Height"`
	Rate     float64 `xml:"VideoEncoderConfiguration>RateControl>FrameRateLimit"`
}

func (p Profile) String() string {
	rate := ""
	if p.Rate > 0 { // not every camera tells
		rate = fmt.Sprintf(", %g pictures a second", p.Rate)
	}
	return fmt.Sprintf("%s (%s %dx%d%s)", cmp.Or(p.Name, p.Token), p.Encoding, p.Width, p.Height, rate)
}

// Profiles returns those with video, the largest picture first.
func (d *Device) Profiles(ctx context.Context) ([]Profile, error) {
	type answer struct{ Profiles []Profile }
	a, err := call[answer](ctx, d, d.media, d.credentials(), `<trt:GetProfiles/>`)
	if err != nil {
		return nil, fmt.Errorf("ask %s for its streams: %w", d.address.Host, err)
	}
	profiles := slices.DeleteFunc(a.Profiles, func(p Profile) bool { return p.Encoding == "" })
	if len(profiles) == 0 {
		return nil, fmt.Errorf("%s has no video", d.address.Host)
	}
	slices.SortStableFunc(profiles, func(a, b Profile) int { return cmp.Compare(b.Width*b.Height, a.Width*a.Height) })
	return profiles, nil
}

// StreamURL returns the RTSP address of a stream, without the user and the password.
func (d *Device) StreamURL(ctx context.Context, p Profile) (*url.URL, error) {
	type answer struct {
		URI string `xml:"MediaUri>Uri"`
	}
	a, err := call[answer](ctx, d, d.media, d.credentials(), `<trt:GetStreamUri><trt:StreamSetup><tt:Stream>RTP-Unicast</tt:Stream>`+
		`<tt:Transport><tt:Protocol>RTSP</tt:Protocol></tt:Transport></trt:StreamSetup><trt:ProfileToken>`+escape(p.Token)+`</trt:ProfileToken></trt:GetStreamUri>`)
	if err != nil {
		return nil, fmt.Errorf("ask %s for the address of its video: %w", d.address.Host, err)
	}
	stream, err := d.checkAddress(a.URI)
	if err != nil {
		return nil, err
	}
	if stream.Scheme != "rtsp" && stream.Scheme != "rtsps" {
		return nil, fmt.Errorf("%s offers its video over %q and not over RTSP", d.address.Host, stream.Scheme)
	}
	return stream, nil
}
