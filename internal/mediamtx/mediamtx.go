// Package mediamtx steers MediaMTX, the server that receives the cameras' video and records it.
package mediamtx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/lecorrr/cctv-platform/internal/video"
)

const (
	callTimeout = 5 * time.Second
	maxAnswer   = 16 << 20
	pageSize    = 100
)

var (
	// ErrNotFound means that the camera was not recorded at the time asked for.
	ErrNotFound = errors.New("there is no recording of that time")
	// ErrUnavailable is every other trouble. It passes, also the server's answer that it does not know a camera: after a
	// restart it is told again.
	ErrUnavailable = errors.New("the recording server is not available")
)

type Access struct {
	User     string `env:"MEDIA_USER,required"`
	Password string `env:"MEDIA_PASSWORD,required,unset"`
}

type client struct {
	url    string
	access Access
}

// request returns the answer when its status is 200. The caller closes the body.
func (c client) request(ctx context.Context, method, path string, query url.Values, body any) (*http.Response, error) {
	var data io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		data = bytes.NewReader(encoded)
	}
	target := c.url + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, data)
	if err != nil {
		return nil, fmt.Errorf("MediaMTX: %w", err)
	}
	req.SetBasicAuth(c.access.User, c.access.Password)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if resp.StatusCode == http.StatusOK {
		return resp, nil
	}
	defer resp.Body.Close()
	var refusal struct{ Error string }
	_ = json.NewDecoder(io.LimitReader(resp.Body, maxAnswer)).Decode(&refusal)
	kind := ErrUnavailable
	if resp.StatusCode == http.StatusNotFound {
		kind = ErrNotFound
	}
	return nil, fmt.Errorf("%w: %s: %s", kind, resp.Status, refusal.Error)
}

func (c client) call(ctx context.Context, method, path string, query url.Values, body, into any) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	resp, err := c.request(ctx, method, path, query, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if into == nil {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxAnswer)).Decode(into); err != nil {
		return fmt.Errorf("%w: its answer to %s: %w", ErrUnavailable, path, err)
	}
	return nil
}

// Control changes and watches the cameras of the server. It forgets them with every restart.
type Control struct{ client }

func NewControl(address string, access Access) *Control {
	return &Control{client{strings.TrimRight(address, "/"), access}}
}

func (c *Control) Ping(ctx context.Context) error {
	return c.call(ctx, http.MethodGet, "/v3/info", nil, nil, nil)
}

type page[T any] struct {
	PageCount int
	Items     []T
}

func each[T any](ctx context.Context, c client, path string, do func(T)) error {
	for number := 0; ; number++ {
		var p page[T]
		query := url.Values{"page": {strconv.Itoa(number)}, "itemsPerPage": {strconv.Itoa(pageSize)}}
		if err := c.call(ctx, http.MethodGet, path, query, nil, &p); err != nil {
			return err
		}
		for _, item := range p.Items {
			do(item)
		}
		if number+1 >= p.PageCount {
			return nil
		}
	}
}

// Cameras returns the names of the cameras that the server records.
func (c *Control) Cameras(ctx context.Context) (map[string]bool, error) {
	names := map[string]bool{}
	err := each(ctx, c.client, "/v3/config/paths/list", func(p struct{ Name string }) { names[p.Name] = true })
	return names, err
}

// Record starts to record a camera, or changes its address. The same address again changes nothing.
func (c *Control) Record(ctx context.Context, name, source string, known bool) error {
	action := "add"
	if known {
		action = "replace"
	}
	// The rest comes from pathDefaults in the server's configuration.
	return c.call(ctx, http.MethodPost, "/v3/config/paths/"+action+"/"+url.PathEscape(name), nil, map[string]string{"source": source}, nil)
}

func (c *Control) Forget(ctx context.Context, name string) error {
	return c.call(ctx, http.MethodDelete, "/v3/config/paths/delete/"+url.PathEscape(name), nil, nil, nil)
}

type State struct {
	Recorded bool
	// Since when it is.
	Since time.Time
	// Why it is not.
	Problem string
}

func (c *Control) States(ctx context.Context) (map[string]State, error) {
	states := map[string]State{}
	err := each(ctx, c.client, "/v3/paths/list", func(p struct {
		Name string
		// Not "online", which this server says of every camera that it is told to fetch, also of one that never answered.
		Recording     bool
		AvailableTime time.Time
	}) {
		states[p.Name] = State{Recorded: p.Recording, Since: p.AvailableTime}
	})
	if err != nil {
		return nil, err
	}
	for name, state := range states {
		if state.Recorded {
			continue
		}
		var source struct{ LastError string }
		err := c.call(ctx, http.MethodGet, "/v3/paths/static-sources/get/"+url.PathEscape(name), nil, nil, &source)
		if err != nil && !errors.Is(err, ErrNotFound) { // not found: somebody else's camera, which is not fetched but sent
			return nil, err
		}
		state.Problem = source.LastError
		if state.Problem == "" {
			state.Problem = "connecting"
		}
		states[name] = state
	}
	return states, nil
}

// Recordings reads what the server has recorded.
type Recordings struct{ client }

func NewRecordings(address string, access Access) *Recordings {
	return &Recordings{client{strings.TrimRight(address, "/"), access}}
}

// List returns the parts of the span that are recorded, oldest first. A camera that reconnects starts a new part.
func (r *Recordings) List(ctx context.Context, name string, span video.Span) ([]video.Span, error) {
	var parts []struct {
		Start    time.Time
		Duration float64
	}
	query := url.Values{"path": {name}, "start": {span.From.Format(time.RFC3339Nano)}, "end": {span.To.Format(time.RFC3339Nano)}}
	if err := r.call(ctx, http.MethodGet, "/list", query, nil, &parts); errors.Is(err, ErrNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	spans := make([]video.Span, len(parts))
	for i, p := range parts {
		spans[i] = video.Span{From: p.Start, To: p.Start.Add(time.Duration(p.Duration * float64(time.Second)))}
	}
	return spans, nil
}

// Cut returns the span as MP4, up to the first interruption. It ends without an error also when the server has
// trouble in the middle, so whoever keeps the video has to check it.
func (r *Recordings) Cut(ctx context.Context, name string, span video.Span) (io.ReadCloser, error) {
	query := url.Values{
		"path": {name}, "start": {span.From.Format(time.RFC3339Nano)}, "format": {"mp4"},
		"duration": {strconv.FormatFloat(span.Duration().Seconds(), 'f', 3, 64)},
	}
	resp, err := r.request(ctx, http.MethodGet, "/get", query, nil)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}
