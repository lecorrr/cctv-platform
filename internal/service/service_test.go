package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type noConfig struct{}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()
	return l.Addr().String()
}

// Without this the client opens spare connections, and a server that stops waits five seconds for each to speak.
var client = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

func answer(url string) int {
	resp, err := client.Get(url)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

func read(t *testing.T, url string) string {
	t.Helper()
	resp, err := client.Get(url)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return string(body)
}

func TestReadyMeansReady(t *testing.T) {
	monitor, api := freeAddr(t), freeAddr(t)
	t.Setenv("MONITOR_ADDR", monitor)
	settingUp, goOn, stopped := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	var databaseIsAway atomic.Bool
	go func() {
		stopped <- run("test", func(s *Service, _ noConfig) error {
			close(settingUp)
			<-goOn
			s.Needs("database", func(context.Context) error {
				if databaseIsAway.Load() {
					return errors.New("away")
				}
				return nil
			})
			return s.ServeHTTP("api", api, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "hello") }))
		})
	}()
	<-settingUp
	assert.Equal(t, http.StatusOK, answer("http://"+monitor+"/livez"))
	assert.Equal(t, http.StatusServiceUnavailable, answer("http://"+monitor+"/readyz"), "the setup is not finished")

	close(goOn)
	require.Eventually(t, func() bool { return answer("http://"+monitor+"/readyz") == http.StatusOK }, 5*time.Second, time.Millisecond)
	assert.Equal(t, http.StatusOK, answer("http://"+api), "ready, so it must answer")
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		metrics := read(t, "http://"+monitor+"/metrics")
		for _, line := range []string{`service_has{what="database"} 1`, `service_running{version="dev"} 1`, `log_messages_total{level="INFO"} 1`} {
			assert.Contains(c, metrics, "\n"+line+"\n")
		}
	}, 5*time.Second, 10*time.Millisecond)
	databaseIsAway.Store(true)
	assert.Equal(t, http.StatusServiceUnavailable, answer("http://"+monitor+"/readyz"))

	require.NoError(t, syscall.Kill(os.Getpid(), syscall.SIGTERM))
	select {
	case err := <-stopped:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the service did not stop")
	}
}

func TestAPortInUseStopsTheService(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer taken.Close()
	t.Setenv("MONITOR_ADDR", taken.Addr().String())
	err = run("test", func(*Service, noConfig) error { return nil })
	assert.ErrorIs(t, err, syscall.EADDRINUSE)
}

func TestAFailedPartStopsTheService(t *testing.T) {
	t.Setenv("MONITOR_ADDR", freeAddr(t))
	broken := errors.New("broken")
	err := run("test", func(s *Service, _ noConfig) error {
		s.Go("worker", func(context.Context) error { return broken })
		return nil
	})
	require.ErrorIs(t, err, broken)
	assert.ErrorContains(t, err, "worker")
}

func TestALateGaugeIsNotANumberBeforeItIsSet(t *testing.T) {
	gauge := NewLateGauge("days_left_in_a_test", "Days.")
	exported := func() float64 {
		families, err := prometheus.DefaultGatherer.Gather()
		require.NoError(t, err)
		for _, f := range families {
			if f.GetName() == "days_left_in_a_test" {
				return f.GetMetric()[0].GetGauge().GetValue()
			}
		}
		return -1
	}
	assert.True(t, math.IsNaN(exported()))
	gauge.Set(0)
	assert.Zero(t, exported())
}
