package bus_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/bus"
	"github.com/lecorrr/cctv-platform/internal/testenv"
)

const subject = "detections.v1.vehicle.test"

// store is a database that a test can break.
type store struct {
	mu    sync.Mutex
	saved []string
	err   func(items []string) error
}

func (s *store) handle(_ context.Context, items []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		if err := s.err(items); err != nil {
			return err
		}
	}
	s.saved = append(s.saved, items...)
	return nil
}

func (s *store) breakWith(err func(items []string) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}

func (s *store) sorted() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Sorted(slices.Values(s.saved))
}

func startWorker(t *testing.T, n *testenv.NATS, s *store) (stop func()) {
	t.Helper()
	_, js := n.Connect("indexer")
	worker := bus.Worker[string]{
		JetStream: js, Stream: bus.Detections, Consumer: bus.IndexEvents, BatchSize: 10, MaxWait: 50 * time.Millisecond,
		Decode: func(data []byte) (string, error) {
			if string(data) == "garbage" {
				return "", errors.New("not a detection")
			}
			return string(data), nil
		},
		Handle: s.handle, Log: testenv.Logger(t),
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		assert.NoError(t, worker.Run(ctx))
	}()
	stop = sync.OnceFunc(func() { cancel(); <-done })
	t.Cleanup(stop)
	return stop
}

func publish(t *testing.T, js jetstream.JetStream, items ...string) {
	t.Helper()
	messages := make([]bus.Message, len(items))
	for i, item := range items {
		messages[i] = bus.Message{Subject: subject, ID: item, Data: []byte(item)}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, bus.Publish(ctx, js, messages))
}

func numbers(n int) []string {
	items := make([]string, n)
	for i := range items {
		items[i] = "item-" + strconv.Itoa(1000+i)
	}
	return items
}

func eventuallySaved(t *testing.T, s *store, want []string) {
	t.Helper()
	require.EventuallyWithT(t, func(c *assert.CollectT) { assert.Equal(c, want, s.sorted()) }, 15*time.Second, 20*time.Millisecond)
}

func deadLetters(t *testing.T, n *testenv.NATS) []*jetstream.RawStreamMsg {
	t.Helper()
	_, js := n.Connect("setup")
	stream, err := js.Stream(t.Context(), bus.DeadLetters)
	require.NoError(t, err)
	state := stream.CachedInfo().State
	var found []*jetstream.RawStreamMsg
	for seq := state.FirstSeq; seq <= state.LastSeq && state.Msgs > 0; seq++ {
		msg, err := stream.GetMsg(t.Context(), seq)
		require.NoError(t, err)
		found = append(found, msg)
	}
	return found
}

func TestWorkerHandlesEveryMessageOnce(t *testing.T) {
	n := testenv.StartNATS(t)
	n.Setup()
	_, js := n.Connect("ingest")
	s := &store{}
	startWorker(t, n, s)
	want := numbers(250)
	publish(t, js, want...)
	publish(t, js, want...) // the device got no answer and sends the report again
	eventuallySaved(t, s, want)
}

func TestWorkerWaitsForTheDatabase(t *testing.T) {
	n := testenv.StartNATS(t)
	n.Setup()
	_, js := n.Connect("ingest")
	s := &store{}
	s.breakWith(func([]string) error { return errors.New("connection refused") })
	startWorker(t, n, s)
	want := numbers(30)
	publish(t, js, want...)
	time.Sleep(700 * time.Millisecond)
	assert.Empty(t, s.sorted())
	s.breakWith(nil)
	eventuallySaved(t, s, want)
	assert.Empty(t, deadLetters(t, n), "an outage must not cost messages")
}

func TestOneBadMessageDoesNotStopTheOthers(t *testing.T) {
	n := testenv.StartNATS(t)
	n.Setup()
	_, js := n.Connect("ingest")
	s := &store{}
	s.breakWith(func(items []string) error {
		if slices.Contains(items, "item-1007") {
			return bus.Permanent(errors.New("value out of range"))
		}
		return nil
	})
	items := numbers(20)
	publish(t, js, append(slices.Clone(items), "garbage")...)
	startWorker(t, n, s)
	want := slices.DeleteFunc(slices.Clone(items), func(item string) bool { return item == "item-1007" })
	eventuallySaved(t, s, want)

	var dead []*jetstream.RawStreamMsg
	require.Eventually(t, func() bool { dead = deadLetters(t, n); return len(dead) == 2 }, 5*time.Second, 50*time.Millisecond)
	reasons := map[string]string{}
	for _, msg := range dead {
		reasons[string(msg.Data)] = msg.Header.Get("Cctv-Reason")
		assert.Equal(t, subject, msg.Header.Get("Cctv-Subject"))
	}
	assert.Equal(t, map[string]string{"garbage": "decode: not a detection", "item-1007": "value out of range"}, reasons)
}

func TestWorkerSurvivesARestartOfNATS(t *testing.T) {
	n := testenv.StartNATS(t)
	n.Setup()
	_, js := n.Connect("ingest")
	s := &store{}
	startWorker(t, n, s)
	all := numbers(40)
	publish(t, js, all[:20]...)
	eventuallySaved(t, s, all[:20])

	n.Stop()
	time.Sleep(300 * time.Millisecond)
	n.Start()
	require.Eventually(t, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		return bus.Publish(ctx, js, []bus.Message{{Subject: subject, ID: all[20], Data: []byte(all[20])}}) == nil
	}, 10*time.Second, 200*time.Millisecond)
	publish(t, js, all[21:]...)
	eventuallySaved(t, s, all)
}

func TestAStoppedWorkerLeavesItsBatchToTheNextOne(t *testing.T) {
	n := testenv.StartNATS(t)
	n.Setup()
	_, js := n.Connect("ingest")
	s := &store{}
	reached := make(chan struct{}, 10)
	s.breakWith(func([]string) error { reached <- struct{}{}; return errors.New("database is away") })
	stop := startWorker(t, n, s)
	want := numbers(5)
	publish(t, js, want...)
	<-reached
	stop()

	s.breakWith(nil)
	started := time.Now()
	startWorker(t, n, s)
	eventuallySaved(t, s, want)
	assert.Less(t, time.Since(started), 5*time.Second, "the batch waited for its time to acknowledge")
}

func TestOtherKindsOfEventsAreLeftAlone(t *testing.T) {
	n := testenv.StartNATS(t)
	n.Setup()
	_, setup := n.Connect("setup")
	stream, err := setup.Stream(t.Context(), bus.Detections)
	require.NoError(t, err)
	_, js := n.Connect("ingest")
	s := &store{}
	before := lostMessages(t)
	_, err = js.Publish(t.Context(), "detections.v1.person.test", []byte("garbage"))
	require.NoError(t, err)
	publish(t, js, "a car")
	_, err = js.Publish(t.Context(), "detections.v1.person.test", []byte("garbage"))
	require.NoError(t, err)
	stop := startWorker(t, n, s)
	eventuallySaved(t, s, []string{"a car"})
	stop()

	require.NoError(t, stream.Purge(t.Context()))
	stop = startWorker(t, n, s)
	time.Sleep(200 * time.Millisecond)
	stop()
	assert.Zero(t, lostMessages(t)-before, "the last person was never this consumer's to read")
	assert.Empty(t, deadLetters(t, n))
}

func TestALostIndexIsFilledAgain(t *testing.T) {
	n := testenv.StartNATS(t)
	n.Setup()
	_, setup := n.Connect("setup")
	_, js := n.Connect("ingest")
	s := &store{}
	want := numbers(25)
	publish(t, js, want...)
	startWorker(t, n, s)
	eventuallySaved(t, s, want)
	before := lostMessages(t)

	s.mu.Lock()
	s.saved = nil
	s.mu.Unlock()
	require.NoError(t, bus.Rewind(t.Context(), setup, time.Time{}, bus.IndexEvents), "the worker keeps running")
	eventuallySaved(t, s, want)
	assert.Zero(t, lostMessages(t)-before)
	require.Error(t, bus.Rewind(t.Context(), setup, time.Time{}, "index-everything"))
}

func TestAnOlderCopyLearnsWhatCameAfterIt(t *testing.T) {
	n := testenv.StartNATS(t)
	n.Setup()
	_, setup := n.Connect("setup")
	_, js := n.Connect("ingest")
	s := &store{}
	items := numbers(30)
	before, after := items[:20], items[20:]
	publish(t, js, before...)
	startWorker(t, n, s)
	eventuallySaved(t, s, before)
	time.Sleep(10 * time.Millisecond)
	copied := time.Now()
	time.Sleep(10 * time.Millisecond)
	publish(t, js, after...)
	eventuallySaved(t, s, items)

	s.mu.Lock()
	s.saved = slices.Clone(before)
	s.mu.Unlock()
	require.NoError(t, bus.Rewind(t.Context(), setup, copied, bus.IndexEvents))
	eventuallySaved(t, s, items)

	require.NoError(t, bus.Rewind(t.Context(), setup, time.Now(), bus.IndexEvents), "nothing has come since")
	time.Sleep(200 * time.Millisecond)
	assert.Len(t, s.sorted(), len(items))
}

func lostMessages(t *testing.T) float64 {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	for _, family := range families {
		if family.GetName() == "consumer_lost_messages_total" {
			for _, m := range family.GetMetric() {
				if m.GetLabel()[0].GetValue() == bus.IndexEvents {
					return m.GetCounter().GetValue()
				}
			}
		}
	}
	return 0
}

func TestMessagesDroppedUnreadAreCounted(t *testing.T) {
	n := testenv.StartNATS(t)
	n.Setup()
	_, setup := n.Connect("setup")
	stream, err := setup.Stream(t.Context(), bus.Detections)
	require.NoError(t, err)
	_, js := n.Connect("ingest")
	s := &store{}
	before := lostMessages(t)
	items := numbers(10)

	publish(t, js, items[:4]...)
	stop := startWorker(t, n, s)
	eventuallySaved(t, s, items[:4])
	stop()
	require.NoError(t, stream.Purge(t.Context()), "old messages leave the stream like this too")
	stop = startWorker(t, n, s)
	time.Sleep(200 * time.Millisecond)
	stop()
	assert.Zero(t, lostMessages(t)-before, "the messages had been processed")

	publish(t, js, items[4:]...)
	require.NoError(t, stream.Purge(t.Context(), jetstream.WithPurgeSequence(9)))
	startWorker(t, n, s)
	eventuallySaved(t, s, slices.Concat(items[:4], items[8:]))
	assert.InDelta(t, 4, lostMessages(t)-before, 0, "messages 5 to 8 were dropped before anyone read them")
}
