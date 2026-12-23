package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/caarlos0/env/v11"

	"github.com/lecorrr/cctv-platform/internal/audit"
	"github.com/lecorrr/cctv-platform/internal/backup"
	"github.com/lecorrr/cctv-platform/internal/bus"
	"github.com/lecorrr/cctv-platform/internal/clickhouse"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/qdrant"
)

// openFiles returns the folder with the detections by day. It stays between two backups, so that the next one only
// has to write what is new.
func openFiles(verb string) (files backup.Files, work string, closeAll func(), err error) {
	cfg, err := env.ParseAs[struct {
		Work       string `env:"WORK_FOLDER,required"`
		ClickHouse clickhouse.Config
		Qdrant     qdrant.Config
	}]()
	if err != nil {
		return backup.Files{}, "", nil, err
	}
	events, err := clickhouse.Open(cfg.ClickHouse)
	if err != nil {
		return backup.Files{}, "", nil, err
	}
	index, err := qdrant.Open(cfg.Qdrant)
	if err != nil {
		_ = events.Close()
		return backup.Files{}, "", nil, err
	}
	files = backup.Files{
		Folder: filepath.Join(cfg.Work, "detections"), Events: events, Vectors: index,
		Report: func(d backup.Day) {
			fmt.Printf("%s %s: %d detections, %d vectors\n", verb, d.Start.Format(time.DateOnly), d.Detections, d.Vectors)
		},
	}
	return files, cfg.Work, func() {
		_ = events.Close()
		_ = index.Close()
	}, nil
}

func collectBackup(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("backup collect", flag.ExitOnError)
	from := flags.String("settings", "-", "the file with the settings and passwords, - for the standard input")
	_ = flags.Parse(args)
	files, work, closeAll, err := openFiles("wrote")
	if err != nil {
		return err
	}
	defer closeAll()
	settings, err := readSettings(*from)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(work, "settings.env"), settings, 0o600); err != nil {
		return err
	}
	return files.Write(ctx)
}

// Without these, nobody can read what is sealed in the database, and the services do not get into the restored one.
var needed = regexp.MustCompile(`(?m)^(CAMERA_SECRET|EXCHANGE_SECRET|POSTGRES_PASSWORD)=.`)

func readSettings(from string) ([]byte, error) {
	in := os.Stdin
	if from != "-" {
		file, err := os.Open(from) //nolint:gosec // the administrator names it
		if err != nil {
			return nil, err
		}
		defer file.Close()
		in = file
	}
	settings, err := io.ReadAll(io.LimitReader(in, 1<<20))
	if err != nil {
		return nil, err
	}
	if len(needed.FindAll(settings, -1)) != 3 {
		return nil, errors.New("these are not the settings of an installation, they come from its .env")
	}
	return settings, nil
}

// recordBackup reads what "restic backup --json" has written. A report without the end is of a backup that failed.
func recordBackup(ctx context.Context, _ []string) error {
	var report struct {
		Type     string `json:"message_type"`
		Snapshot string `json:"snapshot_id"`
		Files    uint64 `json:"total_files_processed"`
		Bytes    uint64 `json:"total_bytes_processed"`
		Added    uint64 `json:"data_added"`
	}
	lines := bufio.NewScanner(os.Stdin)
	for report.Type != "summary" && lines.Scan() {
		if err := json.Unmarshal(lines.Bytes(), &report); err != nil {
			return fmt.Errorf("the report of restic: %w", err)
		}
	}
	if err := lines.Err(); err != nil {
		return err
	}
	if report.Type != "summary" || report.Snapshot == "" {
		return errors.New("restic does not say that it has made a backup")
	}
	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	return store.RecordAudit(ctx, audit.Entry{
		Actor: actor(), Action: audit.BackupMade, Object: report.Snapshot,
		Details: audit.Details("files", report.Files, "bytes", report.Bytes, "added", report.Added),
	})
}

func restoreDetections(ctx context.Context, _ []string) error {
	files, _, closeAll, err := openFiles("put back")
	if err != nil {
		return err
	}
	defer closeAll()
	return files.Read(ctx)
}

// finishRestore tells NATS what it cannot know. The audit log now ends where the backup did; until then it counts as
// cut. And the detections that arrived after the backup were handled, but by a database that is gone.
func finishRestore(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("restore finish", flag.ExitOnError)
	snapshot := flags.String("snapshot", "", "the backup that was put back")
	_ = flags.Parse(args)
	if *snapshot == "" {
		return errors.New("-snapshot is missing")
	}
	store, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer store.Close()
	nc, js, err := openStream()
	if err != nil {
		return err
	}
	defer nc.Close()
	lost, err := bus.LastAuditHead(ctx, js)
	if err != nil {
		return err
	}
	kept, err := store.AuditRecords(ctx, postgres.AuditFilter{Limit: 1})
	if err != nil {
		return err
	}
	if len(kept) == 0 {
		return errors.New("the audit log is empty: this is not the database of an installation")
	}
	// The copy was made after its last record.
	since := kept[0].At.Add(-time.Minute)
	if err := bus.Rewind(ctx, js, since, bus.IndexEvents, bus.IndexVectors, bus.RaiseAlerts); err != nil {
		return err
	}
	err = store.RecordAudit(ctx, audit.Entry{
		Actor: actor(), Action: audit.BackupRestored, Object: *snapshot,
		Details: audit.Details("last_record", kept[0].Seq, "last_record_before", lost.Seq),
	})
	if err != nil {
		return err
	}
	head, err := store.AuditHead(ctx)
	if err != nil {
		return err
	}
	return bus.PublishAuditHead(ctx, js, head)
}
