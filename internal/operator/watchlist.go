package operator

import (
	"context"
	"fmt"
	"time"

	"github.com/lecorrr/cctv-platform/internal/alert"
	"github.com/lecorrr/cctv-platform/internal/bus"
	"github.com/lecorrr/cctv-platform/internal/gen/operatorapi"
	"github.com/lecorrr/cctv-platform/internal/plate"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/search"
)

func (s *server) ListWatchEntries(ctx context.Context, req operatorapi.ListWatchEntriesRequestObject) (operatorapi.ListWatchEntriesResponseObject, error) {
	before, err := parseIDCursor(req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	filter := postgres.WatchEntryFilter{Active: req.Params.Active, Before: before, Limit: limitOf(req.Params.Limit)}
	entries, err := s.Store.WatchEntries(ctx, filter)
	if err != nil {
		return nil, err
	}
	answer := operatorapi.ListWatchEntries200JSONResponse{Items: make([]operatorapi.WatchEntry, len(entries))}
	for i, e := range entries {
		answer.Items[i] = describeWatchEntry(e)
	}
	if len(entries) == filter.Limit {
		answer.NextCursor = new(entries[len(entries)-1].ID.String())
	}
	return answer, nil
}

func (s *server) CreateWatchEntry(ctx context.Context, req operatorapi.CreateWatchEntryRequestObject) (operatorapi.CreateWatchEntryResponseObject, error) {
	text, err := plate.Normalise(req.Body.Plate)
	if err != nil {
		return nil, err
	}
	if req.Body.ExpiresAt != nil && !req.Body.ExpiresAt.After(time.Now()) {
		return nil, fmt.Errorf("%w: expires_at is in the past", search.ErrInvalid)
	}
	c := callerFrom(ctx)
	entry, err := s.Store.AddWatchEntry(ctx, c.user, c.remoteIP, postgres.NewWatchEntry{
		Plate: text, Reason: req.Body.Reason, Priority: alert.Priority(req.Body.Priority), ExpiresAt: req.Body.ExpiresAt,
		Shared: req.Body.Scope != nil && *req.Body.Scope == operatorapi.NewWatchEntryScopeShared,
	})
	if err != nil {
		return nil, err
	}
	s.announceWatchlist()
	return operatorapi.CreateWatchEntry201JSONResponse(describeWatchEntry(entry)), nil
}

func (s *server) RemoveWatchEntry(ctx context.Context, req operatorapi.RemoveWatchEntryRequestObject) (operatorapi.RemoveWatchEntryResponseObject, error) {
	c := callerFrom(ctx)
	if err := s.Store.RemoveWatchEntry(ctx, c.user, c.remoteIP, req.Id); err != nil {
		return nil, err
	}
	s.announceWatchlist()
	return operatorapi.RemoveWatchEntry204Response{}, nil
}

// announceWatchlist may fail: the alerter also reads the list every half a minute, and so do the sites of a centre.
func (s *server) announceWatchlist() {
	if err := s.NATS.Publish(bus.WatchlistChanged, nil); err != nil {
		s.Log.Warn("cannot announce a watchlist change", "error", err)
	}
}

func describeWatchEntry(e postgres.WatchEntry) operatorapi.WatchEntry {
	out := operatorapi.WatchEntry{
		Id: e.ID, Plate: e.Plate, Reason: e.Reason, Priority: operatorapi.Priority(e.Priority), Active: e.Active, ExpiresAt: utc(e.ExpiresAt),
		Scope: operatorapi.WatchEntryScopeLocal, CreatedBy: e.CreatedBy, CreatedAt: e.CreatedAt.UTC(), RemovedBy: e.RemovedBy, RemovedAt: utc(e.RemovedAt),
	}
	switch {
	case e.Shared:
		out.Scope = operatorapi.WatchEntryScopeShared
	case e.FromCentre:
		out.Scope = operatorapi.WatchEntryScopeCentre
	}
	return out
}
