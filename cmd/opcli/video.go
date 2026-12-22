package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"time"

	"golang.org/x/term"

	"github.com/lecorrr/cctv-platform/internal/gen/operatorapi"
)

// exact is RFC 3339 with milliseconds.
const exact = "2006-01-02T15:04:05.000Z07:00"

func cameras(ctx context.Context, c *client, _ []string) error {
	items, err := listCameras(ctx, c)
	if err != nil {
		return err
	}
	for _, camera := range items {
		state := "no video"
		if v := camera.Video; v != nil {
			state = fmt.Sprintf("%-10s since %s", v.State, v.Since.Local().Format(time.DateTime))
		}
		fmt.Printf("%-14s %-22s %s\n", camera.Group, camera.Name, state)
	}
	return nil
}

func listCameras(ctx context.Context, c *client) ([]operatorapi.Camera, error) {
	var page struct {
		Items []operatorapi.Camera `json:"items"`
	}
	err := c.call(ctx, http.MethodGet, "/v1/cameras", nil, &page)
	return page.Items, err
}

func alertVideo(ctx context.Context, c *client, args []string) error {
	flags := flag.NewFlagSet("video", flag.ExitOnError)
	id := flags.String("alert", "", "")
	wait := flags.Duration("wait", 0, "")
	_ = flags.Parse(args)
	if err := notToScreen(); err != nil {
		return err
	}
	a, err := findVideo(ctx, c, *id, time.Now().Add(*wait))
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "%s at %s, first seen %s\n", a.PlateWatched, a.Camera.Name, a.FirstSeenAt.Local().Format("2006-01-02 15:04:05.0"))
	if !showsSighting(a) {
		fmt.Fprintln(os.Stderr, "the camera was away at that moment, and this is the nearest part of the recording")
	}
	fmt.Fprintf(os.Stderr, "video from %s to %s\n", a.Video.StartsAt.Local().Format(exact), a.Video.EndsAt.Local().Format(exact))
	hash := sha256.New()
	if err := c.download(ctx, http.MethodGet, "/v1/alerts/"+a.Id.String()+"/video", nil, io.MultiWriter(os.Stdout, hash)); err != nil {
		return err
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != *a.Video.Sha256 {
		return fmt.Errorf("the video is not the one that was stored: its SHA-256 is %s and not %s", got, *a.Video.Sha256)
	}
	fmt.Fprintln(os.Stderr, "the SHA-256 fits:", *a.Video.Sha256)
	return nil
}

func showsSighting(a operatorapi.Alert) bool {
	return !a.FirstSeenAt.Before(a.Video.StartsAt) && a.FirstSeenAt.Before(a.Video.EndsAt)
}

// findVideo returns the alert, or the newest one whose video shows the sighting, when that video is stored.
func findVideo(ctx context.Context, c *client, id string, until time.Time) (operatorapi.Alert, error) {
	stored := func(a operatorapi.Alert) bool { return a.Video != nil && a.Video.State == operatorapi.Stored }
	for first := true; ; first = false {
		if id != "" {
			var a operatorapi.Alert
			if err := c.call(ctx, http.MethodGet, "/v1/alerts/"+id, nil, &a); err != nil {
				return a, err
			}
			if stored(a) {
				return a, nil
			}
			if a.Video == nil || a.Video.State == operatorapi.Missing {
				return a, errors.New("this alert has no video")
			}
		} else {
			var page struct {
				Items []operatorapi.Alert `json:"items"`
			}
			if err := c.call(ctx, http.MethodGet, "/v1/alerts?limit=200", nil, &page); err != nil {
				return operatorapi.Alert{}, err
			}
			if i := slices.IndexFunc(page.Items, func(a operatorapi.Alert) bool { return stored(a) && showsSighting(a) }); i >= 0 {
				return page.Items[i], nil
			}
		}
		if time.Now().After(until) {
			return operatorapi.Alert{}, errors.New("no video is ready")
		}
		if first {
			fmt.Fprintln(os.Stderr, "waiting for a video, which is ready half a minute after its alert")
		}
		select {
		case <-ctx.Done():
			return operatorapi.Alert{}, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func play(ctx context.Context, c *client, args []string) error {
	flags := flag.NewFlagSet("play", flag.ExitOnError)
	name := flags.String("camera", "", "")
	from := flags.String("from", "", "")
	seconds := flags.Int("seconds", 30, "")
	reason := flags.String("reason", "", "")
	_ = flags.Parse(args)
	if err := notToScreen(); err != nil {
		return err
	}
	start, err := parseTime(*from)
	if err != nil {
		return err
	}
	items, err := listCameras(ctx, c)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(items, func(camera operatorapi.Camera) bool { return camera.Name == *name })
	if i < 0 {
		return fmt.Errorf("there is no camera %q", *name)
	}
	recordings := "/v1/cameras/" + items[i].Id.String() + "/recordings"
	var parts struct {
		Items []operatorapi.RecordedSpan `json:"items"`
	}
	end := start.Add(time.Duration(*seconds) * time.Second)
	between := url.Values{"from": {start.Format(time.RFC3339)}, "to": {end.Format(time.RFC3339)}}
	if err := c.call(ctx, http.MethodGet, recordings+"?"+between.Encode(), nil, &parts); err != nil {
		return err
	}
	for _, p := range parts.Items {
		fmt.Fprintf(os.Stderr, "recorded from %s to %s\n", p.StartsAt.Local().Format(time.DateTime), p.EndsAt.Local().Format(time.DateTime))
	}
	if len(parts.Items) > 1 {
		fmt.Fprintln(os.Stderr, "the camera dropped out in between, and this video ends there")
	}
	body := operatorapi.Playback{From: start, Seconds: *seconds, Reason: *reason}
	return c.download(ctx, http.MethodPost, recordings+"/playback", body, os.Stdout)
}

// parseTime takes 14:05:30 for today, a date with it, or a time with its zone.
func parseTime(text string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, text); err == nil {
		return t, nil
	}
	if t, err := time.ParseInLocation(time.DateTime, text, time.Local); err == nil {
		return t, nil
	}
	t, err := time.ParseInLocation(time.DateTime, time.Now().Format(time.DateOnly)+" "+text, time.Local)
	if err != nil {
		return t, fmt.Errorf("-from %q: use 14:05:30 or 2026-12-22 14:05:30", text)
	}
	return t, nil
}

func (c *client) download(ctx context.Context, method, path string, body any, to io.Writer) error {
	resp, err := c.request(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	n, err := io.Copy(to, resp.Body)
	if err != nil {
		return fmt.Errorf("the video broke off after %d bytes: %w", n, err)
	}
	return nil
}

func notToScreen() error {
	if term.IsTerminal(int(os.Stdout.Fd())) {
		return errors.New("send the video to a file: opcli video > alert.mp4")
	}
	return nil
}
