package operator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/lecorrr/cctv-platform/internal/audit"
	"github.com/lecorrr/cctv-platform/internal/bus"
	"github.com/lecorrr/cctv-platform/internal/gen/operatorapi"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/search"
	"github.com/lecorrr/cctv-platform/internal/service"
)

func (s *server) ListAuditRecords(ctx context.Context, req operatorapi.ListAuditRecordsRequestObject) (operatorapi.ListAuditRecordsResponseObject, error) {
	filter := postgres.AuditFilter{Limit: limitOf(req.Params.Limit)}
	if req.Params.Cursor != nil {
		before, err := strconv.ParseInt(*req.Params.Cursor, 10, 64)
		if err != nil || before < 1 {
			return nil, fmt.Errorf("%w: the cursor is damaged", search.ErrInvalid)
		}
		filter.Before = before
	}
	if req.Params.Actor != nil {
		filter.Actor = *req.Params.Actor
	}
	if req.Params.Action != nil {
		filter.Action = *req.Params.Action
	}
	c := callerFrom(ctx)
	if err := s.Store.RecordAudit(ctx, audit.Entry{Actor: c.user.Login, Action: audit.AuditRead, RemoteIP: c.remoteIP,
		Details: audit.Details("actor", filter.Actor, "action", filter.Action)}); err != nil {
		return nil, err
	}
	records, err := s.Store.AuditRecords(ctx, filter)
	if err != nil {
		return nil, err
	}
	answer := operatorapi.ListAuditRecords200JSONResponse{Items: make([]operatorapi.AuditRecord, len(records))}
	for i, r := range records {
		if answer.Items[i], err = describeAudit(r); err != nil {
			return nil, err
		}
	}
	if len(records) == filter.Limit {
		answer.NextCursor = new(strconv.FormatInt(records[len(records)-1].Seq, 10))
	}
	return answer, nil
}

func (s *server) VerifyAuditLog(ctx context.Context, _ operatorapi.VerifyAuditLogRequestObject) (operatorapi.VerifyAuditLogResponseObject, error) {
	c := callerFrom(ctx)
	if err := s.Store.RecordAudit(ctx, audit.Entry{Actor: c.user.Login, Action: audit.AuditVerified, RemoteIP: c.remoteIP}); err != nil {
		return nil, err
	}
	head, err := bus.LastAuditHead(ctx, s.Stream)
	if err != nil {
		return nil, err
	}
	count, err := audit.Verify(func(check func(audit.Record) error) error { return s.Store.EachAuditRecord(ctx, check) }, head)
	answer := operatorapi.VerifyAuditLog200JSONResponse{Valid: err == nil, Records: count}
	if broken, ok := errors.AsType[*audit.BrokenError](err); ok {
		s.Log.Error("the audit log was tampered with", "record", broken.Seq, "problem", broken.Problem)
		answer.BrokenAt, answer.Problem = &broken.Seq, &broken.Problem
		return answer, nil
	}
	return answer, err
}

func describeAudit(r audit.Record) (operatorapi.AuditRecord, error) {
	out := operatorapi.AuditRecord{Seq: r.Seq, At: r.At.UTC(), Actor: r.Actor, Action: string(r.Action)}
	for value, field := range map[*string]**string{&r.Object: &out.Object, &r.Reason: &out.Reason, &r.RemoteIP: &out.RemoteIp} {
		if *value != "" {
			*field = value
		}
	}
	if len(r.Details) > 0 {
		var details map[string]any
		if err := json.Unmarshal(r.Details, &details); err != nil {
			return out, fmt.Errorf("audit record %d: %w", r.Seq, err)
		}
		out.Details = &details
	}
	return out, nil
}

const headInterval = time.Minute

var (
	auditLogBroken = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "audit_log_broken", Help: "1 while the audit log no longer has the record whose hash was copied last.",
	})
	newestBackup = service.NewLateGauge("backup_newest_timestamp_seconds",
		"When the newest backup was made, or when the platform was set up if there is none.")
)

// KeepAuditHead copies the head of the audit log to NATS whenever it has moved. Whoever cuts records off the end
// of the table has to change the copy too, in another system with other credentials.
func KeepAuditHead(ctx context.Context, deps Dependencies) error {
	for {
		problem, err := copyAuditHead(ctx, deps)
		switch {
		case ctx.Err() != nil:
		case err != nil:
			deps.Log.Warn("cannot copy the audit head", "error", err)
		case problem != "":
			deps.Log.Error("the audit log was tampered with", "problem", problem)
			auditLogBroken.Set(1)
		default:
			auditLogBroken.Set(0)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(headInterval):
		}
	}
}

// copyAuditHead leaves the last copy alone when the log does not have that record any more: it is what gives the
// change away, also after the log has grown on.
func copyAuditHead(ctx context.Context, deps Dependencies) (problem string, err error) {
	copied, err := bus.LastAuditHead(ctx, deps.Stream)
	if err != nil {
		return "", err
	}
	newest, err := deps.Store.AuditHead(ctx)
	if err != nil {
		return "", err
	}
	shown, err := deps.Store.AuditRecordHash(ctx, copied.Seq)
	if err != nil {
		return "", err
	}
	witness := audit.Witness{Seen: copied}
	if _, problem := witness.Look(newest, shown); problem != "" || newest.Seq == copied.Seq {
		return problem, nil
	}
	return "", bus.PublishAuditHead(ctx, deps.Stream, newest)
}

// WatchBackups keeps the time of the newest backup as a metric. Backups are made by somebody else, and the audit log
// has a record of each.
func WatchBackups(ctx context.Context, deps Dependencies) error {
	for {
		at, _, err := deps.Store.NewestBackup(ctx)
		if err == nil {
			newestBackup.Set(float64(at.Unix()))
		} else if ctx.Err() == nil {
			deps.Log.Warn("cannot look for backups", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Minute):
		}
	}
}
