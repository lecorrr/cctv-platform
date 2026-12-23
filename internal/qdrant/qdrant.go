// Package qdrant finds vehicles that look alike, by the appearance vectors of their detections.
package qdrant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/qdrant/go-client/qdrant"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/lecorrr/cctv-platform/internal/detection"
)

type Config struct {
	Host       string `env:"QDRANT_HOST,required"`
	Port       int    `env:"QDRANT_PORT" envDefault:"6334"`
	APIKey     string `env:"QDRANT_API_KEY,required,unset"`
	Collection string `env:"QDRANT_COLLECTION" envDefault:"vehicles_v1"`
}

const (
	timeout = 10 * time.Second

	fieldCamera = "camera_id"
	fieldModel  = "model"
	fieldSeenAt = "seen_at_ms"
)

var ErrNotFound = errors.New("no appearance vector")

type Index struct {
	client     *qdrant.Client
	collection string
}

func Open(cfg Config) (*Index, error) {
	client, err := qdrant.NewClient(&qdrant.Config{
		Host: cfg.Host, Port: cfg.Port, APIKey: cfg.APIKey,
		// The check calls the server at once, and a service must start while Qdrant is away.
		SkipCompatibilityCheck: true,
	})
	if err != nil {
		return nil, fmt.Errorf("connect to Qdrant: %w", err)
	}
	return &Index{client: client, collection: cfg.Collection}, nil
}

func (x *Index) Close() error { return x.client.Close() }

func (x *Index) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if _, err := x.client.HealthCheck(ctx); err != nil {
		return fmt.Errorf("connect to Qdrant: %w", err)
	}
	return nil
}

// Setup creates the collection and the payload indexes unless they exist.
func (x *Index) Setup(ctx context.Context) error {
	exists, err := x.client.CollectionExists(ctx, x.collection)
	if err != nil {
		return fmt.Errorf("set up Qdrant: %w", err)
	}
	if !exists {
		err := x.client.CreateCollection(ctx, &qdrant.CreateCollection{
			CollectionName: x.collection,
			VectorsConfig:  qdrant.NewVectorsConfig(&qdrant.VectorParams{Size: detection.VectorSize, Distance: qdrant.Distance_Cosine}),
		})
		if err != nil {
			return fmt.Errorf("set up Qdrant: %w", err)
		}
	}
	// Every search filters by these fields. An indexed field gets links of its own in the graph, so a narrow
	// filter does not cut the search off from the matches.
	for _, index := range []*qdrant.CreateFieldIndexCollection{
		{
			FieldName: fieldModel, FieldType: qdrant.FieldType_FieldTypeKeyword.Enum(),
			FieldIndexParams: qdrant.NewPayloadIndexParamsKeyword(&qdrant.KeywordIndexParams{IsTenant: new(true)}),
		},
		{FieldName: fieldCamera, FieldType: qdrant.FieldType_FieldTypeUuid.Enum()},
		{
			FieldName: fieldSeenAt, FieldType: qdrant.FieldType_FieldTypeInteger.Enum(),
			FieldIndexParams: qdrant.NewPayloadIndexParamsInt(&qdrant.IntegerIndexParams{
				Lookup: new(false), Range: new(true), IsPrincipal: new(true),
			}),
		},
	} {
		index.CollectionName, index.Wait = x.collection, new(true)
		if _, err := x.client.CreateFieldIndex(ctx, index); err != nil {
			return fmt.Errorf("set up Qdrant: index %s: %w", index.FieldName, err)
		}
	}
	return nil
}

// Upsert stores the vectors of the detections that have one. Storing a detection again replaces it.
func (x *Index) Upsert(ctx context.Context, detections []detection.Detection) error {
	points := make([]*qdrant.PointStruct, 0, len(detections))
	for _, d := range detections {
		if d.Appearance == nil {
			continue
		}
		points = append(points, &qdrant.PointStruct{
			Id:      qdrant.NewID(d.ID.String()),
			Vectors: qdrant.NewVectorsDense(d.Appearance.Vector),
			Payload: map[string]*qdrant.Value{
				fieldCamera: qdrant.NewValueString(d.CameraID.String()),
				fieldModel:  qdrant.NewValueString(d.Appearance.Model),
				fieldSeenAt: qdrant.NewValueInt(d.SeenAt.UnixMilli()),
			},
		})
	}
	if len(points) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	_, err := x.client.Upsert(ctx, &qdrant.UpsertPoints{CollectionName: x.collection, Points: points, Wait: new(true)})
	if err != nil {
		return fmt.Errorf("store in Qdrant: %w", err)
	}
	return nil
}

// Point is a stored detection without its vector.
type Point struct {
	ID       uuid.UUID
	CameraID uuid.UUID
	SeenAt   time.Time
	Model    string
}

func pointFrom(id *qdrant.PointId, payload map[string]*qdrant.Value) (Point, error) {
	pointID, err := uuid.Parse(id.GetUuid())
	if err != nil {
		return Point{}, fmt.Errorf("point id in Qdrant: %w", err)
	}
	cameraID, err := uuid.Parse(payload[fieldCamera].GetStringValue())
	if err != nil {
		return Point{}, fmt.Errorf("point %s in Qdrant: camera: %w", pointID, err)
	}
	return Point{
		ID: pointID, CameraID: cameraID, Model: payload[fieldModel].GetStringValue(),
		SeenAt: time.UnixMilli(payload[fieldSeenAt].GetIntegerValue()).UTC(),
	}, nil
}

// Find returns ErrNotFound when the detection is unknown or came without a vector.
func (x *Index) Find(ctx context.Context, id uuid.UUID) (Point, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	points, err := x.client.Get(ctx, &qdrant.GetPoints{
		CollectionName: x.collection, Ids: []*qdrant.PointId{qdrant.NewID(id.String())}, WithPayload: qdrant.NewWithPayload(true),
	})
	if err != nil {
		return Point{}, fmt.Errorf("read from Qdrant: %w", err)
	}
	if len(points) == 0 {
		return Point{}, ErrNotFound
	}
	return pointFrom(points[0].GetId(), points[0].GetPayload())
}

type Query struct {
	// The detection whose looks to search for. It is not among the results.
	Like     Point
	Cameras  []uuid.UUID
	From, To time.Time
	Limit    int
}

type Match struct {
	Point
	// Cosine similarity, 1 for the same picture.
	Score float32
}

// Similar returns the closest matches, the most alike first.
func (x *Index) Similar(ctx context.Context, q Query) ([]Match, error) {
	if len(q.Cameras) == 0 {
		return nil, nil
	}
	cameras := make([]string, len(q.Cameras))
	for i, id := range q.Cameras {
		cameras[i] = id.String()
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	found, err := x.client.Query(ctx, &qdrant.QueryPoints{
		CollectionName: x.collection,
		Query:          qdrant.NewQueryID(qdrant.NewID(q.Like.ID.String())),
		Filter: &qdrant.Filter{Must: []*qdrant.Condition{
			// Vectors of different models have nothing to do with each other.
			qdrant.NewMatch(fieldModel, q.Like.Model),
			qdrant.NewMatchKeywords(fieldCamera, cameras...),
			qdrant.NewRange(fieldSeenAt, &qdrant.Range{
				Gte: new(float64(q.From.UnixMilli())), Lt: new(float64(q.To.UnixMilli())),
			}),
		}},
		Limit:       new(uint64(q.Limit)),
		WithPayload: qdrant.NewWithPayload(true),
	})
	if err != nil {
		return nil, fmt.Errorf("search Qdrant: %w", err)
	}
	matches := make([]Match, len(found))
	for i, f := range found {
		point, err := pointFrom(f.GetId(), f.GetPayload())
		if err != nil {
			return nil, err
		}
		matches[i] = Match{Point: point, Score: f.GetScore()}
	}
	return matches, nil
}

func (x *Index) Count(ctx context.Context) (uint64, error) {
	count, err := x.client.Count(ctx, &qdrant.CountPoints{CollectionName: x.collection, Exact: new(true)})
	if err != nil {
		return 0, fmt.Errorf("count in Qdrant: %w", err)
	}
	return count, nil
}

// Diagnose returns how the collection is doing, as JSON. It holds no vector.
func (x *Index) Diagnose(ctx context.Context) (json.RawMessage, error) {
	info, err := x.client.GetCollectionInfo(ctx, x.collection)
	if err != nil {
		return nil, fmt.Errorf("describe the Qdrant collection: %w", err)
	}
	return protojson.Marshal(info)
}

// DeleteBefore applies the retention period, which Qdrant has no rule for.
func (x *Index) DeleteBefore(ctx context.Context, t time.Time) error {
	_, err := x.client.Delete(ctx, &qdrant.DeletePoints{
		CollectionName: x.collection,
		Points: qdrant.NewPointsSelectorFilter(&qdrant.Filter{Must: []*qdrant.Condition{
			qdrant.NewRange(fieldSeenAt, &qdrant.Range{Lt: new(float64(t.UnixMilli()))}),
		}}),
		Wait: new(true),
	})
	if err != nil {
		return fmt.Errorf("delete from Qdrant: %w", err)
	}
	return nil
}
