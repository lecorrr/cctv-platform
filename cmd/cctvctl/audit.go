package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"

	"github.com/caarlos0/env/v11"

	"github.com/lecorrr/cctv-platform/internal/audit"
	"github.com/lecorrr/cctv-platform/internal/bus"
	"github.com/lecorrr/cctv-platform/internal/videofiles"
)

func verifyAudit(ctx context.Context, _ []string) error {
	count, err := readAudit(ctx, func(audit.Record) error { return nil })
	if err != nil {
		return err
	}
	fmt.Printf("%d records, the chain is intact\n", count)
	return nil
}

// readAudit passes every record to do and fails when the log was tampered with.
func readAudit(ctx context.Context, do func(audit.Record) error) (int64, error) {
	store, err := openStore(ctx)
	if err != nil {
		return 0, err
	}
	defer store.Close()
	nc, js, err := openStream()
	if err != nil {
		return 0, err
	}
	defer nc.Close()
	head, err := bus.LastAuditHead(ctx, js)
	if err != nil {
		return 0, err
	}
	return audit.Verify(func(check func(audit.Record) error) error {
		return store.EachAuditRecord(ctx, func(r audit.Record) error {
			if err := check(r); err != nil {
				return err
			}
			return do(r)
		})
	}, head)
}

// verifyVideos compares the files with the hashes in the audit log, which nobody can change without breaking its chain.
func verifyVideos(ctx context.Context, _ []string) error {
	cfg, err := env.ParseAs[struct {
		Folder string `env:"VIDEO_FOLDER,required"`
	}]()
	if err != nil {
		return err
	}
	files, err := videofiles.Open(cfg.Folder)
	if err != nil {
		return err
	}
	stored := map[string]string{}
	_, err = readAudit(ctx, func(r audit.Record) error {
		if r.Action != audit.VideoStored {
			return nil
		}
		var details struct{ File, SHA256 string }
		if err := json.Unmarshal(r.Details, &details); err != nil {
			return fmt.Errorf("audit record %d: %w", r.Seq, err)
		}
		stored[details.File] = details.SHA256
		return nil
	})
	if err != nil {
		return err
	}
	wrong := 0
	for _, name := range slices.Sorted(maps.Keys(stored)) {
		hash, err := files.Hash(name)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			fmt.Println(name, "is gone")
		case err != nil:
			return err
		case hex.EncodeToString(hash) != stored[name]:
			fmt.Println(name, "was changed")
		default:
			continue
		}
		wrong++
	}
	if wrong > 0 {
		return fmt.Errorf("%d of %d videos are not as they were stored", wrong, len(stored))
	}
	fmt.Printf("%d videos, all as they were stored\n", len(stored))
	return nil
}
