package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/caarlos0/env/v11"

	"github.com/lecorrr/cctv-platform/internal/access"
	"github.com/lecorrr/cctv-platform/internal/centre"
	"github.com/lecorrr/cctv-platform/internal/exchange"
	"github.com/lecorrr/cctv-platform/internal/licence"
	"github.com/lecorrr/cctv-platform/internal/operator"
	"github.com/lecorrr/cctv-platform/internal/pki"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/sealed"
	"github.com/lecorrr/cctv-platform/internal/uplink"
)

// openExchange returns what joining sites and centres needs. The licence has to cover it.
func openExchange(ctx context.Context) (*postgres.Store, *sealed.Key, error) {
	cfg, err := env.ParseAs[struct {
		Secret string `env:"EXCHANGE_SECRET,required,unset"`
	}]()
	if err != nil {
		return nil, nil, err
	}
	key, err := sealed.NewKey(cfg.Secret, sealed.Exchange)
	if err != nil {
		return nil, nil, err
	}
	store, err := openStore(ctx)
	if err != nil {
		return nil, nil, err
	}
	view, err := readLicence(ctx, store)
	if err == nil {
		err = view.Allows(licence.Exchange)
	}
	if err != nil {
		store.Close()
		return nil, nil, err
	}
	return store, key, nil
}

func makeCentre(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("centre make", flag.ExitOnError)
	address := flags.String("address", "", "HOST:PORT under which the sites reach this centre")
	_ = flags.Parse(args)
	store, key, err := openExchange(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	if err := centre.Make(ctx, store, key, actor(), *address); err != nil {
		return err
	}
	return describeCentre(ctx, store)
}

func showCentre(ctx context.Context, _ []string) error {
	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	return describeCentre(ctx, store)
}

func describeCentre(ctx context.Context, store *postgres.Store) error {
	made, err := store.Centre(ctx)
	if err != nil {
		return err
	}
	fmt.Println("address:    ", made.Address)
	fmt.Println("fingerprint:", pki.Fingerprint(made.Certificate))
	return nil
}

func addSite(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("site add", flag.ExitOnError)
	name := flags.String("name", "", "")
	_ = flags.Parse(args)
	text, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	if err != nil {
		return fmt.Errorf("read the request of the site: %w", err)
	}
	der, err := pki.Decode(pki.CertificateRequest, string(text))
	if err != nil {
		return fmt.Errorf("read the request of the site: %w", err)
	}
	request, err := pki.ParseRequest(der)
	if err != nil {
		return err
	}
	store, key, err := openExchange(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	answer, err := centre.AddSite(ctx, store, key, actor(), strings.TrimSpace(*name), request)
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "fingerprint of the request:", pki.Fingerprint(der))
	fmt.Fprintf(os.Stderr, "Users see the site when they are in the camera group %q.\n", answer.Site)
	out := json.NewEncoder(os.Stdout)
	out.SetIndent("", "  ")
	return out.Encode(answer)
}

func removeSite(ctx context.Context, args []string) error {
	return changeSite(ctx, "site remove", args, func(store *postgres.Store, name string) error {
		if err := store.RemoveSite(ctx, actor(), name); err != nil {
			return err
		}
		fmt.Println("removed", name+", its connection is cut within seconds")
		return nil
	})
}

func acceptSiteLog(ctx context.Context, args []string) error {
	return changeSite(ctx, "site accept-log", args, func(store *postgres.Store, name string) error {
		if err := store.AcceptSiteLog(ctx, actor(), name); err != nil {
			return err
		}
		fmt.Println("the audit log of", name, "is remembered from now on as it is")
		return nil
	})
}

func changeSite(ctx context.Context, command string, args []string, change func(*postgres.Store, string) error) error {
	flags := flag.NewFlagSet(command, flag.ExitOnError)
	name := flags.String("name", "", "")
	_ = flags.Parse(args)
	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	return change(store, *name)
}

func listSites(ctx context.Context, _ []string) error {
	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	if _, err := store.Centre(ctx); err != nil {
		return err
	}
	sites, err := store.Sites(ctx)
	if err != nil {
		return err
	}
	for _, s := range sites {
		fmt.Printf("%-20s %s\n", s.Name, describeSite(s, time.Now()))
	}
	return nil
}

func describeSite(s postgres.Site, now time.Time) string {
	if s.SeenAt == nil {
		return "has never called"
	}
	state := "online"
	if !s.Online(now) {
		state = "SILENT since " + s.SeenAt.Local().Format(time.DateTime)
	}
	text := fmt.Sprintf("%s, %s, %d cameras, %d of %d recorded ones offline, %d alerts to come, licence: %s", state, *s.Version, *s.Cameras,
		*s.CamerasOffline, *s.CamerasRecorded, *s.AlertsWaiting, *s.Licence)
	if ahead := s.ClockAhead.Round(time.Second); ahead.Abs() > 5*time.Second {
		text += fmt.Sprintf(", its clock is %s off", ahead)
	}
	if *s.AuditProblem != "" {
		text += ", ATTENTION: " + *s.AuditProblem
	}
	return text
}

func requestUplink(ctx context.Context, _ []string) error {
	store, key, err := openExchange(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	request, err := uplink.Request(ctx, store, key)
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "fingerprint of the request:", pki.Fingerprint(request))
	fmt.Print(pki.Encode(pki.CertificateRequest, request))
	return nil
}

func joinCentre(ctx context.Context, _ []string) error {
	var answer exchange.Invitation
	if err := json.NewDecoder(io.LimitReader(os.Stdin, 1<<20)).Decode(&answer); err != nil {
		return fmt.Errorf("read the answer of the centre: %w", err)
	}
	store, key, err := openExchange(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	if err := uplink.Join(ctx, store, key, actor(), answer); err != nil {
		return err
	}
	fmt.Printf("this site is %s at the centre %s\n", answer.Site, answer.Centre)
	fmt.Println("The centre can now see alerts on its plates and search the detections here. Check with it that its")
	fmt.Println("fingerprint is", pki.Fingerprint(answer.Authority))
	return nil
}

func allowSearches(ctx context.Context, args []string) error {
	allowed, known := map[string]bool{"on": true, "off": false}[strings.Join(args, " ")]
	if !known {
		return errors.New("uplink searches needs on or off")
	}
	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	if err := store.AllowCentreSearches(ctx, actor(), allowed); err != nil {
		return err
	}
	fmt.Println("searches by the centre are", strings.Join(args, " "))
	return nil
}

func leaveCentre(ctx context.Context, _ []string) error {
	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	if err := store.LeaveCentre(ctx, actor()); err != nil {
		return err
	}
	fmt.Println("this site belongs to no centre now, and its plates are no longer looked for")
	return nil
}

func showUplink(ctx context.Context, _ []string) error {
	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	link, err := store.Uplink(ctx)
	if err != nil {
		return err
	}
	waiting, err := store.CountAlertsForCentre(ctx)
	if err != nil {
		return err
	}
	fmt.Println("site:       ", link.SiteName)
	fmt.Println("centre:     ", link.Address)
	fmt.Println("fingerprint:", pki.Fingerprint(link.Authority))
	fmt.Println("searches:   ", map[bool]string{true: "on", false: "off"}[link.Searches])
	fmt.Println("state:      ", describeUplink(link, waiting))
	return nil
}

func describeUplink(u postgres.Uplink, waiting int) string {
	last := "never"
	if u.ContactedAt != nil {
		last = u.ContactedAt.Local().Format(time.DateTime)
	}
	text := "in touch, last " + last
	if u.Problem != "" || u.ContactedAt == nil {
		text = "NOT in touch, last " + last
		if u.Problem != "" {
			text += ": " + u.Problem
		}
	}
	return fmt.Sprintf("%s, %d alerts to send", text, waiting)
}

// demoCentre prints lines for the .env file of the second installation of the demo.
func demoCentre(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("demo centre", flag.ExitOnError)
	site := flags.String("site", "Kyiv", "")
	_ = flags.Parse(args)
	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	password := rand.Text()
	hash, err := operator.HashPassword("halyna", password)
	if err != nil {
		return err
	}
	if err := store.AddUser(ctx, actor(), postgres.NewUser{Login: "halyna", PasswordHash: hash, Role: access.Supervisor, CameraGroups: []string{*site}}); err != nil {
		return err
	}
	halyna, err := store.SignInRecord(ctx, "halyna")
	if err != nil {
		return err
	}
	if err := watchVehicles(ctx, store, halyna.User, 12, 18, true); err != nil {
		return err
	}
	fmt.Printf("LOGIN=halyna\nDEMO_PASSWORD=%s\n", password)
	return nil
}
