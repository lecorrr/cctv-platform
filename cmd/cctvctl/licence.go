package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/lecorrr/cctv-platform/internal/licence"
	"github.com/lecorrr/cctv-platform/internal/licensing"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/service"
)

func readLicence(ctx context.Context, store *postgres.Store) (licensing.View, error) {
	vendor, err := licence.VendorKeys()
	if err != nil {
		return licensing.View{}, err
	}
	return licensing.Read(ctx, store, vendor)
}

// cameraLimit returns how many cameras there may be after one more is added.
func cameraLimit(ctx context.Context, store *postgres.Store) (int, error) {
	view, err := readLicence(ctx, store)
	if err != nil {
		return 0, err
	}
	if err := view.AllowsMoreCameras(); err != nil {
		return 0, err
	}
	return view.Cameras(), nil
}

func requestLicence(ctx context.Context, _ []string) error {
	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	view, err := readLicence(ctx, store)
	if err != nil {
		return err
	}
	out := json.NewEncoder(os.Stdout)
	out.SetIndent("", "  ")
	return out.Encode(licence.Request{Installation: view.Installation, Version: service.Version, Usage: view.Usage})
}

func installLicence(ctx context.Context, _ []string) error {
	text, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	if err != nil {
		return fmt.Errorf("read the licence: %w", err)
	}
	vendor, err := licence.VendorKeys()
	if err != nil {
		return err
	}
	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	record, _, err := store.LicenceRecord(ctx)
	if err != nil {
		return err
	}
	// As it would stand with the new one. What the log has seen before is forgotten with a new licence, because a clock
	// that once ran ahead would otherwise stop every licence for good.
	record.Text, record.LatestAt = string(text), time.Time{}
	standing, err := licence.Assess(record, vendor, time.Now())
	if err != nil {
		return err
	}
	if err := standing.AllowsMoreCameras(); err != nil {
		return err
	}
	if err := store.InstallLicence(ctx, actor(), *standing.Terms, string(text)); err != nil {
		return err
	}
	fmt.Println("installed:", standing.Terms)
	view, err := readLicence(ctx, store)
	if err != nil {
		return err
	}
	fmt.Println("licence:  ", describeLicence(view))
	return nil
}

func showLicence(ctx context.Context, _ []string) error {
	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	view, err := readLicence(ctx, store)
	if err != nil {
		return err
	}
	fmt.Println("installation:", view.Installation)
	fmt.Println("licence:     ", describeLicence(view))
	fmt.Println("features:    ", licence.Names(view.Features()))
	return nil
}

func describeLicence(v licensing.View) string {
	text := fmt.Sprintf("%s, %d of %d cameras", v.State, v.Usage.Cameras, v.Cameras())
	switch v.State {
	case licence.Trial:
		text = fmt.Sprintf("%s until %s", text, v.Until.Local().Format(time.DateOnly))
	case licence.Valid:
		text = fmt.Sprintf("%s, %s until %s", text, v.Terms.Customer, v.Terms.LastDay())
	case licence.Grace:
		text = fmt.Sprintf("%s, its last day was %s, and searches stop on %s", text, v.Terms.LastDay(), v.Until.Local().Format(time.DateOnly))
	case licence.Ended:
		text += ", searches are off"
	}
	if v.Problem != "" {
		text += " (" + v.Problem + ")"
	}
	return text
}
