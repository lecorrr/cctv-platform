package uplink

import (
	"context"
	"errors"
	"fmt"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/lecorrr/cctv-platform/internal/audit"
	"github.com/lecorrr/cctv-platform/internal/bus"
	"github.com/lecorrr/cctv-platform/internal/exchange"
	"github.com/lecorrr/cctv-platform/internal/gen/exchangev1"
	"github.com/lecorrr/cctv-platform/internal/link"
	"github.com/lecorrr/cctv-platform/internal/pki"
	"github.com/lecorrr/cctv-platform/internal/video"
)

const (
	askTimeout = 10 * time.Second
	alertsPage = 100
)

func (s *session) ask(ctx context.Context, what string, question, answer proto.Message) error {
	s.asked = true
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	if err := link.Ask(ctx, s.centre, link.SubjectOf(s.site.SiteID, what), question, answer); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

// round says and asks everything once.
func (s *session) round(ctx context.Context) error {
	if err := s.reportStatus(ctx); err != nil {
		return err // without it the rest would only wait for its timeouts
	}
	return errors.Join(s.reportAlerts(ctx, true), s.readWatchlist(ctx), s.renewCertificate(ctx))
}

func (s *session) reportStatus(ctx context.Context) error {
	view, err := s.Licence.Current(ctx)
	if err != nil {
		return err
	}
	cameras, err := s.Store.EveryCamera(ctx)
	if err != nil {
		return err
	}
	status := exchange.Status{Version: s.Version, Cameras: view.Usage.Cameras, Licence: string(view.State), CertificateUntil: s.certificate.NotAfter}
	for _, c := range cameras {
		if c.Online == nil {
			continue
		}
		status.CamerasRecorded++
		if state, _ := video.Judge(*c.Online, *c.Since, c.CheckedAt, time.Now()); state != video.Recording {
			status.CamerasOffline++
		}
	}
	if status.AlertsWaiting, err = s.Store.CountAlertsForCentre(ctx); err != nil {
		return err
	}
	waiting.Set(float64(status.AlertsWaiting))
	certificateDays.Set(time.Until(s.certificate.NotAfter).Hours() / 24)
	if status.AuditNewest, err = s.Store.AuditHead(ctx); err != nil {
		return err
	}
	if s.auditSeq > 0 {
		if status.AuditShown, err = s.Store.AuditRecordHash(ctx, s.auditSeq); err != nil {
			return err
		}
	}
	var answer exchangev1.ReportStatusResponse
	status.SentAt = time.Now()
	if err := s.ask(ctx, link.Status, status.ToProto(), &answer); err != nil {
		return err
	}
	s.auditSeq = answer.GetAuditSeq()
	return nil
}

// reportAlerts sends the newest states until none waits. With probe it asks once even if none does, because a centre
// that was restored from a backup learns only from the question that it has lost some.
func (s *session) reportAlerts(ctx context.Context, probe bool) error {
	for {
		alerts, err := s.Store.AlertsForCentre(ctx, alertsPage)
		if err != nil {
			return err
		}
		if len(alerts) == 0 && !probe {
			return nil
		}
		probe = false
		question := &exchangev1.ReportAlertsRequest{}
		if last := s.site.Confirmed; last != nil {
			question.LastConfirmed = &exchangev1.AlertVersion{AlertId: last.ID.String(), Version: int32(last.Version)}
		}
		for _, a := range alerts {
			question.Alerts = append(question.Alerts, a.ToProto())
		}
		var answer exchangev1.ReportAlertsResponse
		if err := s.ask(ctx, link.Alerts, question, &answer); err != nil {
			return err
		}
		if answer.GetStartOver() {
			if s.site.Confirmed == nil {
				return errors.New("alerts: the centre has lost something that it was never told")
			}
			s.Log.Warn("the centre has lost alerts of this site, all of them are sent again")
			if err := s.Store.SendAllAlertsAgain(ctx); err != nil {
				return err
			}
			s.site.Confirmed = nil
			continue
		}
		if err := s.confirm(ctx, alerts, answer.GetRefused()); err != nil {
			return err
		}
		if len(alerts) < alertsPage {
			return nil
		}
	}
}

func (s *session) confirm(ctx context.Context, sent []exchange.Alert, refused []*exchangev1.RefusedAlert) error {
	problems := make(map[string]string, len(refused))
	for _, r := range refused {
		problems[r.GetAlertId()] = r.GetProblem()
	}
	done, last := make([]exchange.AlertVersion, len(sent)), s.site.Confirmed
	for i, a := range sent {
		done[i] = exchange.AlertVersion{ID: a.ID, Version: a.Version}
		if problem, bad := problems[a.ID.String()]; bad {
			// It would be refused again, so it does not go on waiting.
			s.Log.Error("the centre does not take an alert", "alert", a.ID, "problem", problem)
			continue
		}
		last = &done[i]
	}
	if err := s.Store.ConfirmAlerts(ctx, done, last); err != nil {
		return err
	}
	s.site.Confirmed = last
	return nil
}

// readWatchlist asks for the changes since the last time. When the centre does not know that time any more, the whole
// list takes the place of the one that is here.
func (s *session) readWatchlist(ctx context.Context) error {
	after := s.site.List
	whole := after.Seq == 0
	var entries []exchange.Entry
	for {
		var answer exchangev1.GetWatchlistResponse
		if err := s.ask(ctx, link.Watchlist, &exchangev1.GetWatchlistRequest{After: exchange.RecordToProto(after)}, &answer); err != nil {
			return err
		}
		if answer.GetStartOver() {
			if after.Seq == 0 {
				return errors.New("watchlist: the centre does not know the beginning of its own list")
			}
			s.Log.Warn("the centre has the watchlist of another time, the whole list is read again")
			after, whole, entries = audit.Head{}, true, nil
			continue
		}
		for _, m := range answer.GetEntries() {
			e, err := exchange.EntryFromProto(m)
			if err != nil {
				s.Log.Error("an entry of the centre's watchlist cannot be read", "entry", m.GetId(), "error", err)
				continue
			}
			entries = append(entries, e)
		}
		if upTo := answer.GetUpTo(); upTo != nil {
			after = exchange.RecordFromProto(upTo)
		}
		if !answer.GetMore() {
			break
		}
	}
	if len(entries) == 0 && after.Seq == s.site.List.Seq {
		return nil
	}
	refused, err := s.Store.ReceiveWatchlist(ctx, entries, whole, after)
	if err != nil {
		return err
	}
	if refused > 0 {
		s.Log.Error("this version does not take some entries of the centre's watchlist", "count", refused)
	}
	s.site.List = after
	// The alerter also reads the list on its own, so this may fail.
	if err := s.Bus.Publish(bus.WatchlistChanged, nil); err != nil {
		s.Log.Warn("cannot announce a watchlist change", "error", err)
	}
	return nil
}

// renewCertificate asks for the next one when half of the time is over. The connection is then made anew.
func (s *session) renewCertificate(ctx context.Context) error {
	from, to := s.certificate.NotBefore, s.certificate.NotAfter
	if time.Now().Before(from.Add(to.Sub(from) / 2)) {
		return nil
	}
	request, err := pki.NewRequest(s.key)
	if err != nil {
		return fmt.Errorf("certificate: %w", err)
	}
	var answer exchangev1.RenewCertificateResponse
	if err := s.ask(ctx, link.Certificate, &exchangev1.RenewCertificateRequest{CertificateRequest: request}, &answer); err != nil {
		return err
	}
	if _, _, err := pki.SiteConfig(s.key, answer.GetCertificate(), s.site.Authority, ""); err != nil {
		return fmt.Errorf("certificate: %w", err)
	}
	if err := s.Store.RenewCertificate(ctx, s.site.SiteID, answer.GetCertificate()); err != nil {
		return err
	}
	s.Log.Info("a new certificate has come")
	s.renewed = true
	return nil
}
