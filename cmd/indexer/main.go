// Command indexer stores detections in ClickHouse and their appearance vectors in Qdrant.
package main

import (
	"context"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/lecorrr/cctv-platform/internal/bus"
	"github.com/lecorrr/cctv-platform/internal/clickhouse"
	"github.com/lecorrr/cctv-platform/internal/detection"
	"github.com/lecorrr/cctv-platform/internal/qdrant"
	"github.com/lecorrr/cctv-platform/internal/search"
	"github.com/lecorrr/cctv-platform/internal/service"
)

type config struct {
	NATS       bus.Config
	ClickHouse clickhouse.Config
	Qdrant     qdrant.Config
}

func main() { service.Main("indexer", setup) }

func setup(s *service.Service, cfg config) error {
	nc, err := bus.Connect(cfg.NATS, s.Log)
	if err != nil {
		return err
	}
	js, err := jetstream.New(nc)
	if err != nil {
		return err
	}
	events, err := clickhouse.Open(cfg.ClickHouse)
	if err != nil {
		return err
	}
	vectors, err := qdrant.Open(cfg.Qdrant)
	if err != nil {
		return err
	}
	s.Needs("nats", func(context.Context) error { return bus.Ping(nc) })
	s.Needs("clickhouse", events.Ping)
	s.Needs("qdrant", vectors.Ping)

	// ClickHouse wants few large inserts. A second is also how long a new detection stays out of the searches.
	eventWorker := bus.Worker[detection.Detection]{
		JetStream: js, Stream: bus.Detections, Consumer: bus.IndexEvents, BatchSize: 5000, MaxWait: time.Second,
		Decode: detection.Decode, Handle: events.Insert, Log: s.Log,
	}
	vectorWorker := bus.Worker[detection.Detection]{
		JetStream: js, Stream: bus.Detections, Consumer: bus.IndexVectors, BatchSize: 500, MaxWait: time.Second,
		Decode: detection.Decode, Handle: vectors.Upsert, Log: s.Log,
	}
	s.Go("events", eventWorker.Run)
	s.Go("vectors", vectorWorker.Run)
	s.Go("retention", func(ctx context.Context) error { return dropOldVectors(ctx, s, vectors) })
	return nil
}

// ClickHouse drops old rows itself.
func dropOldVectors(ctx context.Context, s *service.Service, vectors *qdrant.Index) error {
	for {
		if err := vectors.DeleteBefore(ctx, time.Now().Add(-search.MaxRange)); err != nil && ctx.Err() == nil {
			s.Log.Warn("cannot delete old vectors", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Hour):
		}
	}
}
