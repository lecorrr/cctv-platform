package watchlist_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"

	"github.com/lecorrr/cctv-platform/internal/watchlist"
)

var noon = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func entry(plate string) watchlist.Entry {
	return watchlist.Entry{ID: uuid.New(), Plate: plate}
}

func TestFind(t *testing.T) {
	stolen, other := entry("AA1234BO"), entry("KA0001AA")
	expired := entry("BC7777BC")
	expired.ExpiresAt = noon
	list := watchlist.NewList([]watchlist.Entry{stolen, other, expired})

	tests := []struct {
		name       string
		read       string
		confidence float32
		seenAt     time.Time
		want       []watchlist.Match
	}{
		{"exact", "AA1234BO", 0.99, noon, []watchlist.Match{{Entry: stolen}}},
		{"exact with an unsure reader", "AA1234BO", 0.4, noon, []watchlist.Match{{Entry: stolen}}},
		{"misread by an unsure reader", "AA12348O", 0.7, noon, []watchlist.Match{{Entry: stolen, Lookalike: true}}},
		{"different plate from a sure reader", "AA12348O", 0.97, noon, nil},
		{"one digit off is another car", "AA1235BO", 0.5, noon, nil},
		{"before the entry expired", "BC7777BC", 0.99, noon.Add(-time.Second), []watchlist.Match{{Entry: expired}}},
		{"after the entry expired", "BC7777BC", 0.99, noon, nil},
		{"unknown", "XX0000XX", 0.5, noon, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, list.Find(tt.read, tt.confidence, tt.seenAt))
		})
	}
}

func TestFindReturnsEveryPlateAMisreadCouldBe(t *testing.T) {
	list := watchlist.NewList([]watchlist.Entry{entry("AA1000BB"), entry("AA100OBB")})
	assert.Len(t, list.Find("AA10O0BB", 0.6, noon), 2)
}

func TestTheSiteAndItsCentreLookForTheSamePlate(t *testing.T) {
	own, ofTheCentre := entry("AA1234BB"), entry("AA1234BB")
	list := watchlist.NewList([]watchlist.Entry{own, ofTheCentre})
	assert.Equal(t, []watchlist.Match{{Entry: own}, {Entry: ofTheCentre}}, list.Find("AA1234BB", 0.99, noon))
	assert.Equal(t, []watchlist.Match{{Entry: own, Lookalike: true}, {Entry: ofTheCentre, Lookalike: true}}, list.Find("AA12348B", 0.5, noon))

	own.ExpiresAt = noon
	list = watchlist.NewList([]watchlist.Entry{own, ofTheCentre})
	assert.Equal(t, []watchlist.Match{{Entry: ofTheCentre}}, list.Find("AA1234BB", 0.99, noon), "one of them has expired")
}

func TestEmptyListFindsNothing(t *testing.T) {
	assert.Empty(t, watchlist.NewList(nil).Find("AA1234BB", 0.5, noon))
}

func BenchmarkFind(b *testing.B) {
	entries := make([]watchlist.Entry, 100_000)
	for i := range entries {
		entries[i] = entry(fmt.Sprintf("AA%06d", i))
	}
	list := watchlist.NewList(entries)
	for b.Loop() {
		list.Find("AA0I2345", 0.7, noon)
	}
}
