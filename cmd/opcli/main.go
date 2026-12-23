// Command opcli is a small operator's client for the terminal: live alerts, searches and the audit log.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // the image has no time zones

	"github.com/caarlos0/env/v11"
	"github.com/google/uuid"

	"github.com/lecorrr/cctv-platform/internal/gen/operatorapi"
)

const usage = `usage: opcli COMMAND
  alerts [-count N] [-wait 1m]                   follow the alerts, or stop after N of them or after a time
  search [-plate TEXT] [-match exact|pattern|similar] [-colour C] [-class C] [-hours H] [-sites] -reason TEXT
  similar -detection ID [-hours H] -reason TEXT  vehicles that look like the one in a detection
  watch -plate TEXT [-shared] -reason TEXT       look for a plate, with -shared at all sites of this centre
  cameras                                        the cameras and whether they are recorded
  sites                                          the sites of this centre and how they are doing
  video [-alert ID] [-wait 1m] > FILE.mp4        the video of an alert, or of the newest one that has a video
  play -camera NAME -from TIME [-seconds N] -reason TEXT > FILE.mp4   a part of a recording
  audit                                          the newest audit records and the check of the log (auditors)`

type config struct {
	URL      string `env:"API_URL" envDefault:"http://127.0.0.1:8480"`
	Login    string `env:"LOGIN,required"`
	Password string `env:"PASSWORD,required,unset"`
}

type client struct {
	url, token string
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, "opcli:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	commands := map[string]func(context.Context, *client, []string) error{
		"alerts": alerts, "search": searchDetections, "similar": similar, "watch": watch, "cameras": cameras, "sites": sites, "video": alertVideo, "play": play, "audit": audit,
	}
	if len(args) == 0 || commands[args[0]] == nil {
		return errors.New(usage)
	}
	cfg, err := env.ParseAs[config]()
	if err != nil {
		return err
	}
	c := &client{url: strings.TrimRight(cfg.URL, "/")}
	var session operatorapi.Session
	if err := c.call(ctx, http.MethodPost, "/v1/sessions", operatorapi.Credentials{Login: cfg.Login, Password: cfg.Password}, &session); err != nil {
		return fmt.Errorf("sign in: %w", err)
	}
	c.token = session.Token
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = c.call(ctx, http.MethodDelete, "/v1/sessions/current", nil, nil)
	}()
	return commands[args[0]](ctx, c, args[1:])
}

func (c *client) request(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var data bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&data).Encode(body); err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.url+path, &data)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= http.StatusBadRequest {
		defer resp.Body.Close()
		var problem operatorapi.Problem
		if err := json.NewDecoder(resp.Body).Decode(&problem); err != nil || problem.Detail == nil {
			return nil, errors.New(resp.Status)
		}
		return nil, fmt.Errorf("%s: %s", resp.Status, *problem.Detail)
	}
	return resp, nil
}

func (c *client) call(ctx context.Context, method, path string, body, into any) error {
	resp, err := c.request(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if into == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(into)
}

func alerts(ctx context.Context, c *client, args []string) error {
	flags := flag.NewFlagSet("alerts", flag.ExitOnError)
	count := flags.Int("count", 0, "")
	wait := flags.Duration("wait", 0, "")
	_ = flags.Parse(args)
	if *wait > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, *wait, fmt.Errorf("the alerts did not come within %s", *wait))
		defer cancel()
	}
	resp, err := c.request(ctx, http.MethodGet, "/v1/alerts/stream", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	fmt.Fprintln(os.Stderr, "waiting for alerts, Ctrl+C to stop")
	lines := bufio.NewScanner(resp.Body)
	lines.Buffer(nil, 1<<20)
	event := ""
	for seen := 0; lines.Scan(); {
		if name, ok := strings.CutPrefix(lines.Text(), "event: "); ok {
			event = name
		}
		data, ok := strings.CutPrefix(lines.Text(), "data: ")
		if !ok {
			continue
		}
		if err := printAlert(event, []byte(data)); err != nil {
			return err
		}
		if seen++; seen == *count {
			return nil
		}
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if err := lines.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

func printAlert(event string, data []byte) error {
	var a operatorapi.SiteAlert // it has all that is printed of an alert here
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	camera, note := a.Camera.Name, ""
	if event == "site-alert" {
		camera = a.Site.Name + ", " + camera
	}
	if a.Match == operatorapi.AlertMatchLookalike {
		note = "  read as " + a.PlateRead
	}
	fmt.Printf("%s  %-12s %-6s %-9s %-22s x%d%s\n", a.LastSeenAt.Local().Format(time.TimeOnly), a.Status, a.Priority, a.PlateWatched, camera, a.Sightings, note)
	return nil
}

func searchDetections(ctx context.Context, c *client, args []string) error {
	flags := flag.NewFlagSet("search", flag.ExitOnError)
	plate := flags.String("plate", "", "")
	match := flags.String("match", "similar", "")
	colour := flags.String("colour", "", "")
	class := flags.String("class", "", "")
	hours := flags.Int("hours", 24, "")
	reason := flags.String("reason", "", "")
	atSites := flags.Bool("sites", false, "")
	_ = flags.Parse(args)
	body := operatorapi.DetectionSearch{From: time.Now().Add(-time.Duration(*hours) * time.Hour), To: time.Now(), Reason: *reason}
	if *plate != "" {
		body.Plate = &operatorapi.PlateQuery{Text: *plate, Match: operatorapi.PlateQueryMatch(*match)}
	}
	if *colour != "" {
		body.Colours = &[]operatorapi.Colour{operatorapi.Colour(*colour)}
	}
	if *class != "" {
		body.VehicleClasses = &[]operatorapi.VehicleClass{operatorapi.VehicleClass(*class)}
	}
	if *atSites {
		return searchSites(ctx, c, body)
	}
	var page struct {
		Items      []operatorapi.Detection `json:"items"`
		NextCursor *string                 `json:"next_cursor"`
	}
	if err := c.call(ctx, http.MethodPost, "/v1/searches/detections", body, &page); err != nil {
		return err
	}
	for _, d := range page.Items {
		printDetection(d, "")
	}
	more := ""
	if page.NextCursor != nil {
		more = ", there are more"
	}
	fmt.Printf("%d detections%s\n", len(page.Items), more)
	return nil
}

func similar(ctx context.Context, c *client, args []string) error {
	flags := flag.NewFlagSet("similar", flag.ExitOnError)
	id := flags.String("detection", "", "")
	hours := flags.Int("hours", 24, "")
	reason := flags.String("reason", "", "")
	_ = flags.Parse(args)
	detection, err := uuid.Parse(*id)
	if err != nil {
		return fmt.Errorf("-detection: %w", err)
	}
	body := operatorapi.SimilarVehicleSearch{DetectionId: detection, From: time.Now().Add(-time.Duration(*hours) * time.Hour), To: time.Now(), Reason: *reason}
	var page struct {
		Items []operatorapi.SimilarVehicle `json:"items"`
	}
	if err := c.call(ctx, http.MethodPost, "/v1/searches/similar-vehicles", body, &page); err != nil {
		return err
	}
	for _, s := range page.Items {
		printDetection(s.Detection, fmt.Sprintf("%.2f  ", s.Score))
	}
	fmt.Println(len(page.Items), "vehicles")
	return nil
}

func printDetection(d operatorapi.Detection, prefix string) {
	plate, looks := "-", ""
	if d.Plate != nil {
		plate = d.Plate.Text
		if d.Plate.Distance != nil && *d.Plate.Distance > 0 {
			plate += fmt.Sprintf(" (%d off)", *d.Plate.Distance)
		}
	}
	if d.Colour != nil && d.VehicleClass != nil {
		looks = string(*d.Colour) + " " + string(*d.VehicleClass)
	}
	fmt.Printf("%s%s  %-18s %-18s %-22s %s\n", prefix, d.SeenAt.Local().Format(time.DateTime), plate, looks, d.Camera.Name, d.Id)
}

func audit(ctx context.Context, c *client, _ []string) error {
	var page struct {
		Items []operatorapi.AuditRecord `json:"items"`
	}
	if err := c.call(ctx, http.MethodGet, "/v1/audit-records?limit=20", nil, &page); err != nil {
		return err
	}
	for _, r := range page.Items {
		reason := ""
		if r.Reason != nil {
			reason = *r.Reason
		}
		fmt.Printf("%6d  %s  %-18s %-24s %s\n", r.Seq, r.At.Local().Format(time.DateTime), r.Actor, r.Action, reason)
	}
	var check operatorapi.AuditVerification
	if err := c.call(ctx, http.MethodGet, "/v1/audit-records/verification", nil, &check); err != nil {
		return err
	}
	if !check.Valid {
		return fmt.Errorf("the audit log was tampered with: %s", *check.Problem)
	}
	fmt.Printf("%d records, the chain is intact\n", check.Records)
	return nil
}
