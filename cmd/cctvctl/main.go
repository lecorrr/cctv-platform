// Command cctvctl prepares and administers an installation. It works with the owner's rights, so it is for the
// administrator of the server and not for operators.
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"os/user"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // the image has no time zones

	"github.com/caarlos0/env/v11"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/term"

	"github.com/lecorrr/cctv-platform/internal/access"
	"github.com/lecorrr/cctv-platform/internal/alert"
	"github.com/lecorrr/cctv-platform/internal/bus"
	"github.com/lecorrr/cctv-platform/internal/clickhouse"
	"github.com/lecorrr/cctv-platform/internal/operator"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/qdrant"
	"github.com/lecorrr/cctv-platform/internal/sim"
)

type command struct {
	name, arguments, help string
	run                   func(ctx context.Context, args []string) error
}

var commands = []command{
	{"setup", "", "create or update the databases, the streams and the vector collection", setup},
	{"status", "", "compare the stream with the search databases and show what waits", status},
	{"user add", "-login NAME -role ROLE -groups A,B", "add a user; it asks for the password or reads it from a pipe", addUser},
	{"user disable", "-login NAME", "disable a user and end their sessions", disableUser},
	{"device add", "-name NAME -camera CAMERA=GROUP ...", "register a device with its cameras and print its key", addDevice},
	{"device revoke", "-name NAME", "refuse a device from now on", revokeDevice},
	{"device new-key", "-name NAME", "replace the key of a device and print the new one", replaceDeviceKey},
	{"device restore", "-name NAME", "bring a revoked device back and print its new key", restoreDevice},
	{"camera discover", "[-wait 3s]", "find cameras on the network through ONVIF", discoverCameras},
	{"camera connect", "-camera NAME -onvif ADDRESS|-rtsp URL -user USER", "record a camera; it asks for the camera's password", connectCamera},
	{"camera disconnect", "-camera NAME", "stop recording a camera", disconnectCamera},
	{"camera list", "", "show the cameras and whether they are recorded", listCameras},
	{"licence request", "", "print what the vendor needs to issue a licence", requestLicence},
	{"licence install", "< FILE", "install a licence", installLicence},
	{"licence show", "", "show what this installation is licensed for", showLicence},
	{"centre make", "-address HOST:PORT", "let other installations join this one as its sites", makeCentre},
	{"centre show", "", "show the address and the fingerprint of this centre", showCentre},
	{"site add", "-name NAME < REQUEST", "let a site join and print the answer for it", addSite},
	{"site remove", "-name NAME", "cut a site off; its alerts stay", removeSite},
	{"site accept-log", "-name NAME", "take the audit log of a site as it is now, after its database was restored", acceptSiteLog},
	{"site list", "", "show the sites of this centre and how they are doing", listSites},
	{"uplink request", "", "print the request of this site to join a centre", requestUplink},
	{"uplink join", "< ANSWER", "join the centre that has answered the request", joinCentre},
	{"uplink searches", "on|off", "let the centre search the detections of this site, or not", allowSearches},
	{"uplink leave", "", "leave the centre; its plates are no longer looked for", leaveCentre},
	{"uplink show", "", "show the centre of this site and whether it answers", showUplink},
	{"audit verify", "", "check that no audit record was changed or removed", verifyAudit},
	{"videos verify", "", "check that the videos of alerts are the ones that were stored", verifyVideos},
	{"reindex", "events|vectors", "fill ClickHouse or Qdrant again from the detections in the stream", reindex},
	{"dead-letters list", "", "show the messages that could not be processed", listDeadLetters},
	{"dead-letters replay", "", "process them again, after the cause is fixed", replayDeadLetters},
	{"demo video", "", "connect the cameras of camsim", demoVideo},
	{"demo centre", "", "add a user and some shared plates at the centre of the demo and print its settings", demoCentre},
	{"demo", "", "register a made-up site for camsim and print its settings", demo},
	{"health", "URL", "succeed when the URL answers 200; for container health checks", health},
}

func main() {
	slog.SetLogLoggerLevel(slog.LevelError) // the Qdrant client warns three times that there is no TLS, see the README
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	line := strings.Join(os.Args[1:], " ")
	for _, c := range commands {
		if line == c.name || strings.HasPrefix(line, c.name+" ") {
			if err := c.run(ctx, os.Args[1+len(strings.Fields(c.name)):]); err != nil {
				fmt.Fprintln(os.Stderr, "cctvctl:", err)
				os.Exit(1)
			}
			return
		}
	}
	fmt.Fprintln(os.Stderr, "usage: cctvctl COMMAND")
	for _, c := range commands {
		fmt.Fprintf(os.Stderr, "  %-66s %s\n", strings.TrimSpace(c.name+" "+c.arguments), c.help)
	}
	os.Exit(2)
}

type database struct {
	URL string `env:"DATABASE_URL,required,unset"`
}

func openStore(ctx context.Context) (*postgres.Store, error) {
	cfg, err := env.ParseAs[database]()
	if err != nil {
		return nil, err
	}
	return postgres.Open(ctx, cfg.URL, "cctvctl")
}

func openStream() (*nats.Conn, jetstream.JetStream, error) {
	cfg, err := env.ParseAs[bus.Config]()
	if err != nil {
		return nil, nil, err
	}
	nc, err := nats.Connect(cfg.URL, nats.Name("cctvctl"), nats.UserInfo(cfg.User, cfg.Password), nats.CustomInboxPrefix("_INBOX_"+cfg.User))
	if err != nil {
		return nil, nil, fmt.Errorf("NATS: %w", err)
	}
	js, err := jetstream.New(nc)
	return nc, js, err
}

func setup(ctx context.Context, _ []string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	cfg, err := env.ParseAs[struct {
		Database database
		Roles    struct {
			Ingest   string `env:"INGEST_DB_PASSWORD,required,unset"`
			Alerter  string `env:"ALERTER_DB_PASSWORD,required,unset"`
			Recorder string `env:"RECORDER_DB_PASSWORD,required,unset"`
			API      string `env:"API_DB_PASSWORD,required,unset"`
			Centre   string `env:"CENTRE_DB_PASSWORD,required,unset"`
			Uplink   string `env:"UPLINK_DB_PASSWORD,required,unset"`
		}
		Sizes      bus.Sizes
		ClickHouse clickhouse.Config
		Qdrant     qdrant.Config
	}]()
	if err != nil {
		return err
	}
	roles := map[string]string{
		"cctv_ingest": cfg.Roles.Ingest, "cctv_alerter": cfg.Roles.Alerter, "cctv_recorder": cfg.Roles.Recorder, "cctv_api": cfg.Roles.API,
		"cctv_centre": cfg.Roles.Centre, "cctv_uplink": cfg.Roles.Uplink,
	}
	if err := postgres.SetUpRoles(ctx, cfg.Database.URL, roles); err != nil {
		return err
	}
	if err := postgres.Migrate(ctx, cfg.Database.URL); err != nil {
		return err
	}
	store, err := postgres.Open(ctx, cfg.Database.URL, "cctvctl")
	if err != nil {
		return err
	}
	defer store.Close()
	if err := store.EnsureInstallation(ctx, actor()); err != nil {
		return err
	}
	fmt.Println("PostgreSQL is up to date")
	if err := clickhouse.Migrate(ctx, cfg.ClickHouse); err != nil {
		return err
	}
	fmt.Println("ClickHouse is up to date")
	index, err := qdrant.Open(cfg.Qdrant)
	if err != nil {
		return err
	}
	defer index.Close()
	if err := index.Setup(ctx); err != nil {
		return err
	}
	fmt.Println("Qdrant is up to date")
	nc, js, err := openStream()
	if err != nil {
		return err
	}
	defer nc.Close()
	if err := bus.Setup(ctx, js, cfg.Sizes); err != nil {
		return err
	}
	fmt.Println("NATS is up to date")
	return nil
}

// actor names the person at the keyboard in the audit log.
func actor() string {
	if name := os.Getenv("SUDO_USER"); name != "" {
		return "cctvctl:" + name
	}
	if u, err := user.Current(); err == nil {
		return "cctvctl:" + u.Username
	}
	return "cctvctl"
}

func addUser(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("user add", flag.ExitOnError)
	login := flags.String("login", "", "")
	role := flags.String("role", "", "operator, analyst, supervisor or auditor")
	groups := flags.String("groups", "", "camera groups, separated by commas")
	_ = flags.Parse(args)
	if *login == "" || !access.Role(*role).Valid() {
		return errors.New("user add needs -login and a -role of operator, analyst, supervisor or auditor")
	}
	password, err := readPassword()
	if err != nil {
		return err
	}
	hash, err := operator.HashPassword(*login, password)
	if err != nil {
		return err
	}
	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	names := slices.DeleteFunc(strings.Split(*groups, ","), func(s string) bool { return s == "" })
	err = store.AddUser(ctx, actor(), postgres.NewUser{Login: strings.ToLower(*login), PasswordHash: hash, Role: access.Role(*role), CameraGroups: names})
	if err != nil {
		return err
	}
	fmt.Printf("added %s as %s\n", strings.ToLower(*login), *role)
	return nil
}

// readPassword asks for the password without showing it, or takes the first line of a pipe.
func readPassword() (string, error) {
	var text string
	if stdin := int(os.Stdin.Fd()); term.IsTerminal(stdin) {
		fmt.Fprint(os.Stderr, "Password: ")
		data, err := term.ReadPassword(stdin)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", fmt.Errorf("read the password: %w", err)
		}
		text = string(data)
	} else {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", fmt.Errorf("read the password: %w", err)
		}
		text = strings.TrimRight(line, "\r\n")
	}
	if text == "" {
		return "", errors.New("the password is empty")
	}
	return text, nil
}

func disableUser(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("user disable", flag.ExitOnError)
	login := flags.String("login", "", "")
	_ = flags.Parse(args)
	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	if err := store.DisableUser(ctx, actor(), strings.ToLower(*login)); err != nil {
		return err
	}
	fmt.Println("disabled", *login)
	return nil
}

func addDevice(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("device add", flag.ExitOnError)
	name := flags.String("name", "", "")
	var cameras []postgres.NewCamera
	flags.Func("camera", "CAMERA=GROUP, once per camera", func(value string) error {
		camera, group, ok := strings.Cut(value, "=")
		if !ok || camera == "" || group == "" {
			return errors.New("expected CAMERA=GROUP")
		}
		cameras = append(cameras, postgres.NewCamera{Name: camera, Group: group})
		return nil
	})
	_ = flags.Parse(args)
	if *name == "" || len(cameras) == 0 {
		return errors.New("device add needs -name and at least one -camera")
	}
	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	limit, err := cameraLimit(ctx, store)
	if err != nil {
		return err
	}
	key := newDeviceKey()
	ids, err := store.AddDevice(ctx, actor(), *name, key, cameras, limit)
	if err != nil {
		return err
	}
	byName := make(map[string]string, len(ids))
	for i, id := range ids {
		byName[cameras[i].Name] = id.String()
	}
	// The key is shown this once; the database has only its hash.
	out := json.NewEncoder(os.Stdout)
	out.SetIndent("", "  ")
	return out.Encode(map[string]any{"device": *name, "key": key, "cameras": byName})
}

func newDeviceKey() string { return rand.Text() + rand.Text() }

func revokeDevice(ctx context.Context, args []string) error {
	return changeDevice(ctx, "device revoke", args, func(store *postgres.Store, name string) error {
		if err := store.RevokeDevice(ctx, actor(), name); err != nil {
			return err
		}
		fmt.Println("revoked", name+", it is refused within 30 seconds")
		return nil
	})
}

func replaceDeviceKey(ctx context.Context, args []string) error {
	return changeDevice(ctx, "device new-key", args, func(store *postgres.Store, name string) error {
		key := newDeviceKey()
		if err := store.ReplaceDeviceKey(ctx, actor(), name, key); err != nil {
			return err
		}
		fmt.Println(key)
		return nil
	})
}

func restoreDevice(ctx context.Context, args []string) error {
	return changeDevice(ctx, "device restore", args, func(store *postgres.Store, name string) error {
		limit, err := cameraLimit(ctx, store)
		if err != nil {
			return err
		}
		key := newDeviceKey()
		if err := store.RestoreDevice(ctx, actor(), name, key, limit); err != nil {
			return err
		}
		fmt.Println(key)
		return nil
	})
}

func changeDevice(ctx context.Context, command string, args []string, change func(*postgres.Store, string) error) error {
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

func status(ctx context.Context, _ []string) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cfg, err := env.ParseAs[struct {
		ClickHouse clickhouse.Config
		Qdrant     qdrant.Config
	}]()
	if err != nil {
		return err
	}
	nc, js, err := openStream()
	if err != nil {
		return err
	}
	defer nc.Close()
	stream, err := bus.ReadState(ctx, js)
	if err != nil {
		return err
	}
	events, err := clickhouse.Open(cfg.ClickHouse)
	if err != nil {
		return err
	}
	defer events.Close()
	index, err := qdrant.Open(cfg.Qdrant)
	if err != nil {
		return err
	}
	defer index.Close()

	since := ""
	if stream.Detections > 0 {
		since = " since " + stream.Since.Local().Format(time.DateTime)
	}
	fmt.Printf("%d detections in the stream%s\n", stream.Detections, since)
	rows, noRows := events.Count(ctx)
	fmt.Printf("%s in ClickHouse, %d wait\n", number(rows, noRows), stream.Waiting[bus.IndexEvents])
	vectors, noVectors := index.Count(ctx)
	fmt.Printf("%s vectors in Qdrant, %d wait\n", number(vectors, noVectors), stream.Waiting[bus.IndexVectors])
	fmt.Printf("%d wait for the watchlist\n", stream.Waiting[bus.RaiseAlerts])
	fmt.Printf("%d dead letters\n", stream.DeadLetters)
	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	videos, noVideos := store.CountVideos(ctx)
	if noVideos == nil {
		fmt.Printf("%d videos of alerts, %d still to come, %d without a recording\n", videos[alert.VideoStored], videos[alert.VideoPending], videos[alert.VideoMissing])
	}
	view, noLicence := readLicence(ctx, store)
	if noLicence == nil {
		fmt.Println("licence:", describeLicence(view))
	}
	return errors.Join(noRows, noVectors, noVideos, noLicence, exchangeStatus(ctx, store))
}

// exchangeStatus says nothing for an installation that stands alone.
func exchangeStatus(ctx context.Context, store *postgres.Store) error {
	link, err := store.Uplink(ctx)
	if err == nil {
		var waiting int
		if waiting, err = store.CountAlertsForCentre(ctx); err == nil {
			fmt.Println("centre:", describeUplink(link, waiting))
		}
	}
	if err != nil && !errors.Is(err, postgres.ErrNotFound) {
		return err
	}
	sites, err := store.Sites(ctx)
	if err != nil {
		return err
	}
	for _, s := range sites {
		fmt.Printf("site %s: %s\n", s.Name, describeSite(s, time.Now()))
	}
	return nil
}

func number(count uint64, err error) string {
	if err != nil {
		return "?"
	}
	return strconv.FormatUint(count, 10)
}

func reindex(ctx context.Context, args []string) error {
	consumer := map[string]string{"events": bus.IndexEvents, "vectors": bus.IndexVectors}[strings.Join(args, " ")]
	if consumer == "" {
		return errors.New("reindex needs events or vectors")
	}
	nc, js, err := openStream()
	if err != nil {
		return err
	}
	defer nc.Close()
	if err := bus.Reindex(ctx, js, consumer); err != nil {
		return err
	}
	fmt.Println("the indexer starts again from the oldest detection in the stream")
	return nil
}

func listDeadLetters(ctx context.Context, _ []string) error {
	nc, js, err := openStream()
	if err != nil {
		return err
	}
	defer nc.Close()
	count := 0
	err = bus.EachDeadLetter(ctx, js, func(l bus.DeadLetter) error {
		count++
		fmt.Printf("%d  %s  %-14s %s\n    %s\n", l.Sequence, l.At.Local().Format(time.DateTime), l.Consumer, l.Subject, l.Reason)
		return nil
	})
	fmt.Println(count, "dead letters")
	return err
}

func replayDeadLetters(ctx context.Context, _ []string) error {
	nc, js, err := openStream()
	if err != nil {
		return err
	}
	defer nc.Close()
	count := 0
	err = bus.EachDeadLetter(ctx, js, func(l bus.DeadLetter) error {
		count++
		return bus.Replay(ctx, js, l)
	})
	fmt.Println(count, "dead letters put back")
	return err
}

// demo prints lines for the .env file: camsim takes the key and the cameras from there.
func demo(ctx context.Context, _ []string) error {
	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	var cameras []postgres.NewCamera
	for _, c := range sim.Cameras() {
		cameras = append(cameras, postgres.NewCamera{Name: c.Name, Group: c.Group})
	}
	limit, err := cameraLimit(ctx, store)
	if err != nil {
		return err
	}
	key, password := newDeviceKey(), rand.Text()
	ids, err := store.AddDevice(ctx, actor(), "demo server", key, cameras, limit)
	if err != nil {
		return err
	}
	for login, role := range map[string]access.Role{"olena": access.Supervisor, "andrii": access.Operator, "iryna": access.Auditor} {
		hash, err := operator.HashPassword(login, password)
		if err != nil {
			return err
		}
		groups := []string{"Bridge", "Station", "Ring road"}
		if role == access.Operator {
			groups = groups[:1]
		}
		if err := store.AddUser(ctx, actor(), postgres.NewUser{Login: login, PasswordHash: hash, Role: role, CameraGroups: groups}); err != nil {
			return err
		}
	}
	olena, err := store.SignInRecord(ctx, "olena")
	if err != nil {
		return err
	}
	if err := watchVehicles(ctx, store, olena.User, 0, 12, false); err != nil {
		return err
	}
	texts := make([]string, len(ids))
	for i, id := range ids {
		texts[i] = id.String()
	}
	fmt.Printf("DEMO_DEVICE_KEY=%s\nDEMO_CAMERAS=%s\nDEMO_PASSWORD=%s\n", key, strings.Join(texts, ","), password)
	return nil
}

// watchVehicles looks for some of the simulator's vehicles. The first ones are the busiest, so that alerts come within
// seconds.
func watchVehicles(ctx context.Context, store *postgres.Store, user postgres.User, from, to int, shared bool) error {
	for i, v := range sim.NewWorld(1, 5000, nil).Vehicles[from:to] {
		entry := postgres.NewWatchEntry{Plate: v.Plate, Reason: fmt.Sprintf("demo case %d-2026", from+i+1), Priority: alert.Normal, Shared: shared}
		if i%3 == 0 {
			entry.Priority = alert.High
		}
		if _, err := store.AddWatchEntry(ctx, user, "", entry); err != nil {
			return err
		}
	}
	return nil
}

func health(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return errors.New("health needs a URL")
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, args[0], nil) //nolint:gosec // the administrator names the URL
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // as above
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", resp.Status, body)
	}
	return nil
}
