package qdrant

import (
	"context"
	"fmt"
	"iter"
	"time"

	"github.com/google/uuid"
	"github.com/qdrant/go-client/qdrant"

	"github.com/lecorrr/cctv-platform/internal/detection"
)

func during(day time.Time) *qdrant.Filter {
	return &qdrant.Filter{Must: []*qdrant.Condition{qdrant.NewRange(fieldSeenAt, &qdrant.Range{
		Gte: new(float64(day.UnixMilli())), Lt: new(float64(day.AddDate(0, 0, 1).UnixMilli())),
	})}}
}

// CountDay returns how many vectors the day has that starts at the given time.
func (x *Index) CountDay(ctx context.Context, day time.Time) (uint64, error) {
	count, err := x.client.Count(ctx, &qdrant.CountPoints{CollectionName: x.collection, Filter: during(day), Exact: new(true)})
	if err != nil {
		return 0, fmt.Errorf("count a day in Qdrant: %w", err)
	}
	return count, nil
}

const pageSize = 1000

// Day returns the vectors of one day with the ids of their detections, in the order of these ids.
func (x *Index) Day(ctx context.Context, day time.Time) iter.Seq2[Vector, error] {
	return func(yield func(Vector, error) bool) {
		request := &qdrant.ScrollPoints{
			CollectionName: x.collection, Filter: during(day), Limit: new(uint32(pageSize)),
			WithPayload: qdrant.NewWithPayloadInclude(fieldModel), WithVectors: qdrant.NewWithVectors(true),
		}
		for {
			page, next, err := x.page(ctx, request)
			if err != nil {
				yield(Vector{}, fmt.Errorf("read a day from Qdrant: %w", err))
				return
			}
			for _, v := range page {
				if !yield(v, nil) {
					return
				}
			}
			if next == nil {
				return
			}
			request.Offset = next
		}
	}
}

type Vector struct {
	ID uuid.UUID
	detection.Appearance
}

func (x *Index) page(ctx context.Context, request *qdrant.ScrollPoints) ([]Vector, *qdrant.PointId, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	points, next, err := x.client.ScrollAndOffset(ctx, request)
	if err != nil {
		return nil, nil, err
	}
	vectors := make([]Vector, len(points))
	for i, p := range points {
		id, err := uuid.Parse(p.GetId().GetUuid())
		if err != nil {
			return nil, nil, fmt.Errorf("point id: %w", err)
		}
		vectors[i] = Vector{
			ID: id, Model: p.GetPayload()[fieldModel].GetStringValue(), Vector: p.GetVectors().GetVector().GetDense().GetData(),
		}
	}
	return vectors, next, nil
}
