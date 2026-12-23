package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"time"

	"github.com/lecorrr/cctv-platform/internal/gen/operatorapi"
)

func watch(ctx context.Context, c *client, args []string) error {
	flags := flag.NewFlagSet("watch", flag.ExitOnError)
	plate := flags.String("plate", "", "")
	reason := flags.String("reason", "", "")
	shared := flags.Bool("shared", false, "")
	_ = flags.Parse(args)
	body := operatorapi.NewWatchEntry{Plate: *plate, Reason: *reason, Priority: operatorapi.High}
	if *shared {
		body.Scope = new(operatorapi.NewWatchEntryScopeShared)
	}
	var entry operatorapi.WatchEntry
	if err := c.call(ctx, http.MethodPost, "/v1/watch-entries", body, &entry); err != nil {
		return err
	}
	fmt.Printf("%s is looked for, %s\n", entry.Plate, entry.Scope)
	return nil
}

func sites(ctx context.Context, c *client, _ []string) error {
	var page struct {
		Items []operatorapi.Site `json:"items"`
	}
	if err := c.call(ctx, http.MethodGet, "/v1/sites", nil, &page); err != nil {
		return err
	}
	for _, s := range page.Items {
		if s.Report == nil {
			fmt.Printf("%-16s has never called\n", s.Name)
			continue
		}
		state, r := "online", s.Report
		if !s.Online {
			state = "silent since " + r.At.Local().Format(time.TimeOnly)
		}
		fmt.Printf("%-16s %s, %d cameras, %d of %d recorded ones offline, %d alerts to come\n", s.Name, state, r.Cameras.Total,
			r.Cameras.Offline, r.Cameras.Recorded, r.AlertsWaiting)
		if r.AuditLog.Problem != nil {
			fmt.Println("  ATTENTION:", *r.AuditLog.Problem)
		}
	}
	return nil
}

func searchSites(ctx context.Context, c *client, at operatorapi.DetectionSearch) error {
	body := operatorapi.SiteSearch{
		From: at.From, To: at.To, Reason: at.Reason, Plate: at.Plate, Colours: at.Colours, VehicleClasses: at.VehicleClasses,
	}
	var page struct {
		Items []operatorapi.SiteSearchResult `json:"items"`
	}
	if err := c.call(ctx, http.MethodPost, "/v1/searches/sites", body, &page); err != nil {
		return err
	}
	for _, r := range page.Items {
		for _, d := range r.Detections {
			printDetection(d, r.Site.Name+"  ")
		}
		switch r.State {
		case operatorapi.Answered:
			fmt.Printf("%s: %d detections\n", r.Site.Name, len(r.Detections))
		case operatorapi.Refused:
			fmt.Printf("%s: refused, %s\n", r.Site.Name, *r.Problem)
		case operatorapi.Silent:
			fmt.Printf("%s: SILENT, so this search is not complete\n", r.Site.Name)
		}
	}
	return nil
}
