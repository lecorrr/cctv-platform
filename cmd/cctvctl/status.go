package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/caarlos0/env/v11"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/lecorrr/cctv-platform/internal/alert"
	"github.com/lecorrr/cctv-platform/internal/bus"
	"github.com/lecorrr/cctv-platform/internal/clickhouse"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/qdrant"
	"github.com/lecorrr/cctv-platform/internal/service"
	"github.com/lecorrr/cctv-platform/internal/support"
)

// databases are all of them. The commands that use them are for bad days, so one that is away does not stop the others.
type databases struct {
	store  *postgres.Store
	events *clickhouse.Store
	index  *qdrant.Index
	// Empty for an installation without Prometheus.
	history support.History

	nc *nats.Conn
	js jetstream.JetStream
	// Why there is no NATS.
	noStream error
}

func openDatabases(ctx context.Context) (*databases, error) {
	cfg, err := env.ParseAs[struct {
		ClickHouse clickhouse.Config
		Qdrant     qdrant.Config
		Prometheus string `env:"PROMETHEUS_URL"`
	}]()
	if err != nil {
		return nil, err
	}
	d := &databases{history: support.History{URL: cfg.Prometheus, Client: &http.Client{Timeout: 30 * time.Second}}}
	if d.store, err = openStore(ctx); err != nil {
		return nil, err
	}
	if d.events, err = clickhouse.Open(cfg.ClickHouse); err != nil {
		return nil, err
	}
	if d.index, err = qdrant.Open(cfg.Qdrant); err != nil {
		return nil, err
	}
	d.nc, d.js, d.noStream = openStream()
	return d, nil
}

func (d *databases) close() {
	d.store.Close()
	_ = d.events.Close()
	_ = d.index.Close()
	if d.nc != nil {
		d.nc.Close()
	}
}

func status(ctx context.Context, _ []string) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	d, err := openDatabases(ctx)
	if err != nil {
		return err
	}
	defer d.close()
	return d.writeStatus(ctx, os.Stdout)
}

func (d *databases) writeStatus(ctx context.Context, w io.Writer) error {
	stream, noStream := bus.State{}, d.noStream
	if noStream == nil {
		stream, noStream = bus.ReadState(ctx, d.js)
	}
	inStream := func(n uint64) string { return number(n, noStream) }
	since := ""
	if stream.Detections > 0 {
		since = " since " + stream.Since.Local().Format(time.DateTime)
	}
	fmt.Fprintf(w, "%s detections in the stream%s\n", inStream(stream.Detections), since)
	rows, noRows := d.events.Count(ctx)
	fmt.Fprintf(w, "%s in ClickHouse, %s wait\n", number(rows, noRows), inStream(stream.Waiting[bus.IndexEvents]))
	vectors, noVectors := d.index.Count(ctx)
	fmt.Fprintf(w, "%s vectors in Qdrant, %s wait\n", number(vectors, noVectors), inStream(stream.Waiting[bus.IndexVectors]))
	fmt.Fprintf(w, "%s wait for the watchlist\n", inStream(stream.Waiting[bus.RaiseAlerts]))
	fmt.Fprintf(w, "%s dead letters\n", inStream(stream.DeadLetters))
	return errors.Join(noStream, noRows, noVectors, d.writeStored(ctx, w), d.writeAlarms(ctx, w))
}

// writeStored writes what PostgreSQL knows. When it does not answer to the first question, the others would only wait too.
func (d *databases) writeStored(ctx context.Context, w io.Writer) error {
	videos, err := d.store.CountVideos(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "%d videos of alerts, %d still to come, %d without a recording\n", videos[alert.VideoStored], videos[alert.VideoPending], videos[alert.VideoMissing])
	view, noLicence := readLicence(ctx, d.store)
	if noLicence == nil {
		fmt.Fprintln(w, "licence:", describeLicence(view))
	}
	backup, made, unknown := d.store.NewestBackup(ctx)
	switch {
	case unknown != nil:
	case made:
		fmt.Fprintln(w, "backup: the newest is from", backup.Local().Format(time.DateTime))
	default:
		fmt.Fprintln(w, "backup: there is none yet")
	}
	return errors.Join(noLicence, unknown, d.writeExchange(ctx, w))
}

func number(count uint64, err error) string {
	if err != nil {
		return "?"
	}
	return strconv.FormatUint(count, 10)
}

// writeExchange says nothing for an installation that stands alone.
func (d *databases) writeExchange(ctx context.Context, w io.Writer) error {
	link, err := d.store.Uplink(ctx)
	if err == nil {
		var waiting int
		if waiting, err = d.store.CountAlertsForCentre(ctx); err == nil {
			fmt.Fprintln(w, "centre:", describeUplink(link, waiting))
		}
	}
	if err != nil && !errors.Is(err, postgres.ErrNotFound) {
		return err
	}
	sites, err := d.store.Sites(ctx)
	if err != nil {
		return err
	}
	for _, s := range sites {
		fmt.Fprintf(w, "site %s: %s\n", s.Name, describeSite(s, time.Now()))
	}
	return nil
}

func (d *databases) writeAlarms(ctx context.Context, w io.Writer) error {
	if d.history.URL == "" {
		return nil
	}
	firing, err := d.history.Firing(ctx)
	if err != nil {
		return err
	}
	if len(firing) == 0 {
		fmt.Fprintln(w, "no alarms")
	}
	for _, a := range firing {
		fmt.Fprintf(w, "ALARM since %s, %s: %s\n      %s\n", a.ActiveAt.Local().Format(time.DateTime), a.Labels["alertname"], a.Annotations["summary"], a.Annotations["first_step"])
	}
	return nil
}

// packSupport writes the archive to the standard output. What could not be read is in it as problems.txt.
func packSupport(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("support", flag.ExitOnError)
	hours := flags.Uint("hours", 6, "how far the metrics go back")
	_ = flags.Parse(args)
	d, err := openDatabases(ctx)
	if err != nil {
		return err
	}
	defer d.close()
	now := time.Now()
	p := support.New(os.Stdout, "platform", now)
	limited := func(read func(context.Context, io.Writer) error) func(io.Writer) error {
		return func(w io.Writer) error {
			ctx, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			return read(ctx, w)
		}
	}
	asJSON := func(read func(context.Context) (any, error)) func(io.Writer) error {
		return limited(func(ctx context.Context, w io.Writer) error {
			found, problem := read(ctx)
			out := json.NewEncoder(w)
			out.SetIndent("", "  ")
			return errors.Join(problem, out.Encode(found))
		})
	}
	p.Add("about.txt", limited(func(ctx context.Context, w io.Writer) error {
		fmt.Fprintf(w, "cctv-platform %s\npacked %s, the metrics go back %d hours\n", service.Version, now.Format(time.RFC3339), *hours)
		record, _, err := d.store.LicenceRecord(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintf(w, "installation %s, set up %s\n", record.Installation, record.SetUpAt.Format(time.RFC3339))
		return nil
	}))
	p.Add("status.txt", limited(d.writeStatus))
	p.Add("postgres.json", asJSON(func(ctx context.Context) (any, error) { return d.store.Diagnose(ctx) }))
	p.Add("clickhouse.json", asJSON(func(ctx context.Context) (any, error) { return d.events.Diagnose(ctx) }))
	p.Add("qdrant.json", asJSON(func(ctx context.Context) (any, error) { return d.index.Diagnose(ctx) }))
	p.Add("nats.json", asJSON(func(ctx context.Context) (any, error) {
		if d.noStream != nil {
			return nil, d.noStream
		}
		return bus.Diagnose(ctx, d.js)
	}))
	p.Add("dead-letters.txt", limited(func(ctx context.Context, w io.Writer) error {
		if d.noStream != nil {
			return d.noStream
		}
		return writeDeadLetters(ctx, d.js, w)
	}))
	if d.history.URL != "" {
		if err := d.packMetrics(ctx, p, now, time.Duration(*hours)*time.Hour); err != nil {
			p.Add("metrics", func(io.Writer) error { return err })
		}
	}
	for _, problem := range p.Problems() {
		fmt.Fprintln(os.Stderr, "missing in the archive:", problem)
	}
	return p.Close()
}

// packMetrics makes a file for each name, so that none of them has to fit into the memory together with the others.
func (d *databases) packMetrics(ctx context.Context, p *support.Package, until time.Time, period time.Duration) error {
	names, err := d.history.Names(ctx)
	if err != nil {
		return err
	}
	for _, name := range names {
		p.Add("metrics/"+name+".txt", func(w io.Writer) error { return d.history.Write(ctx, w, name, until, period) })
	}
	return nil
}
