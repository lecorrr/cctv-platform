package operator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/lecorrr/cctv-platform/internal/alert"
	"github.com/lecorrr/cctv-platform/internal/audit"
	"github.com/lecorrr/cctv-platform/internal/exchange"
	"github.com/lecorrr/cctv-platform/internal/gen/exchangev1"
	"github.com/lecorrr/cctv-platform/internal/gen/operatorapi"
	"github.com/lecorrr/cctv-platform/internal/link"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/search"
)

func (s *server) ListSites(ctx context.Context, _ operatorapi.ListSitesRequestObject) (operatorapi.ListSitesResponseObject, error) {
	sites, err := s.Store.VisibleSites(ctx, callerFrom(ctx).user.ID)
	if err != nil {
		return nil, err
	}
	items := make([]operatorapi.Site, len(sites))
	for i, site := range sites {
		items[i] = describeSite(site, time.Now())
	}
	return operatorapi.ListSites200JSONResponse{Items: items}, nil
}

func describeSite(s postgres.Site, now time.Time) operatorapi.Site {
	out := operatorapi.Site{Id: s.ID, Name: s.Name, Online: s.Online(now)}
	if s.SeenAt == nil {
		return out
	}
	out.Report = &operatorapi.SiteReport{
		At: s.SeenAt.UTC(), Version: *s.Version, Licence: *s.Licence, AlertsWaiting: *s.AlertsWaiting,
		CertificateUntil: s.CertificateUntil.UTC(), ClockAheadSeconds: float32(s.ClockAhead.Seconds()),
	}
	out.Report.Cameras.Total, out.Report.Cameras.Recorded, out.Report.Cameras.Offline = *s.Cameras, *s.CamerasRecorded, *s.CamerasOffline
	out.Report.AuditLog.ConfirmedAt = utc(s.AuditConfirmedAt)
	if *s.AuditProblem != "" {
		out.Report.AuditLog.Problem = s.AuditProblem
	}
	return out
}

func (s *server) ListSiteAlerts(ctx context.Context, req operatorapi.ListSiteAlertsRequestObject) (operatorapi.ListSiteAlertsResponseObject, error) {
	before, err := parseIDCursor(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	filter := postgres.SiteAlertFilter{Before: before, Limit: limitOf(req.Params.Limit)}
	if req.Params.Status != nil {
		filter.Status = alert.Status(*req.Params.Status)
	}
	if req.Params.SiteId != nil {
		filter.Site = *req.Params.SiteId
	}
	alerts, err := s.Store.SiteAlerts(ctx, callerFrom(ctx).user.ID, filter)
	if err != nil {
		return nil, err
	}
	answer := operatorapi.ListSiteAlerts200JSONResponse{Items: make([]operatorapi.SiteAlert, len(alerts))}
	for i, a := range alerts {
		answer.Items[i] = describeSiteAlert(a)
	}
	if len(alerts) == filter.Limit {
		answer.NextCursor = new(alerts[len(alerts)-1].ID.String())
	}
	return answer, nil
}

func describeSiteAlert(a postgres.SiteAlert) operatorapi.SiteAlert {
	out := operatorapi.SiteAlert{
		Site: operatorapi.SiteRef{Id: a.SiteID, Name: a.SiteName}, Id: a.ID, Version: a.Version, Status: operatorapi.AlertStatus(a.Status),
		Priority: operatorapi.Priority(a.Priority), Match: describeMatch(a.Lookalike), PlateWatched: a.PlateWatched, PlateRead: a.PlateRead,
		Reason: a.Reason, Camera: operatorapi.CameraRef{Id: a.CameraID, Name: a.CameraName}, Sightings: a.Sightings,
		FirstSeenAt: a.FirstSeenAt.UTC(), LastSeenAt: a.LastSeenAt.UTC(), HandledBy: a.HandledBy, HandledAt: utc(a.HandledAt),
		Outcome: (*operatorapi.AlertOutcome)(a.Outcome), ReceivedAt: a.ReceivedAt.UTC(),
	}
	if a.Note != "" {
		out.Note = &a.Note
	}
	return out
}

// SearchSites asks the sites at the same time. One that is silent does not hold up the others, and the answer names it.
func (s *server) SearchSites(ctx context.Context, req operatorapi.SearchSitesRequestObject) (operatorapi.SearchSitesResponseObject, error) {
	c, body := callerFrom(ctx), *req.Body
	question := &exchangev1.SearchRequest{
		AskedBy: c.user.Login, Reason: body.Reason, From: timestamppb.New(body.From), To: timestamppb.New(body.To),
		VehicleClasses: texts(body.VehicleClasses), Colours: texts(body.Colours), Limit: int32(limitOf(body.Limit)),
	}
	if p := body.Plate; p != nil {
		question.Plate = &exchangev1.PlateQuery{Text: p.Text, Match: string(p.Match)}
		if p.MaxDistance != nil {
			question.Plate.MaxDistance = int32(*p.MaxDistance)
		}
	}
	// By the rules that the sites will check it by.
	if _, err := exchange.QueryFromProto(question); err != nil {
		return nil, fmt.Errorf("%w: %w", search.ErrInvalid, err)
	}
	sites, err := s.sitesToSearch(ctx, body.SiteIds)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(sites))
	for i, site := range sites {
		names[i] = site.Name
	}
	details := audit.Details("from", body.From.UTC(), "to", body.To.UTC(), "sites", names, "plate", body.Plate,
		"vehicle_classes", question.GetVehicleClasses(), "colours", question.GetColours())
	if err := s.auditSearch(ctx, audit.SitesSearch, "", body.Reason, details); err != nil {
		return nil, err
	}
	answer := operatorapi.SearchSites200JSONResponse{Items: make([]operatorapi.SiteSearchResult, len(sites))}
	var asked sync.WaitGroup
	for i, site := range sites {
		asked.Go(func() { answer.Items[i] = s.searchSite(ctx, site, question) })
	}
	asked.Wait()
	return answer, ctx.Err()
}

func (s *server) sitesToSearch(ctx context.Context, wanted *[]uuid.UUID) ([]postgres.Site, error) {
	visible, err := s.Store.VisibleSites(ctx, callerFrom(ctx).user.ID)
	if err != nil || wanted == nil {
		return visible, err
	}
	for _, id := range *wanted {
		if !slices.ContainsFunc(visible, func(site postgres.Site) bool { return site.ID == id }) {
			return nil, fmt.Errorf("%w: no site %s", postgres.ErrNotFound, id)
		}
	}
	return slices.DeleteFunc(visible, func(site postgres.Site) bool { return !slices.Contains(*wanted, site.ID) }), nil
}

func (s *server) searchSite(ctx context.Context, site postgres.Site, question *exchangev1.SearchRequest) operatorapi.SiteSearchResult {
	result := operatorapi.SiteSearchResult{
		Site: operatorapi.SiteRef{Id: site.ID, Name: site.Name}, State: operatorapi.Answered, Detections: []operatorapi.Detection{},
	}
	var found exchangev1.SearchResponse
	err := link.AskSite(ctx, s.NATS, site.ID, question, &found)
	if err == nil {
		result.Detections, err = describeFound(found.GetDetections())
	}
	switch {
	case errors.Is(err, link.ErrRefused):
		result.State, result.Problem = operatorapi.Refused, new(link.Reason(err))
	case err != nil:
		s.Log.Warn("a site was not searched", "site", site.Name, "error", err)
		result.State = operatorapi.Silent
	}
	return result
}

func describeFound(found []*exchangev1.SiteDetection) ([]operatorapi.Detection, error) {
	detections := make([]operatorapi.Detection, len(found))
	for i, m := range found {
		r, camera, err := exchange.ResultFromProto(m)
		if err != nil {
			return []operatorapi.Detection{}, fmt.Errorf("the site's answer cannot be read: %w", err)
		}
		detections[i] = describeDetection(r, camera)
	}
	return detections, nil
}
