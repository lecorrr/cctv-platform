package audit_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/audit"
)

func chain(n int) []audit.Record {
	var records []audit.Record
	var seq int64
	var hash []byte
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for i := range n {
		r := audit.Append(seq, hash, at.Add(time.Duration(i)*time.Second), audit.Entry{
			Actor: "olena", Action: audit.DetectionSearch, Reason: "case 17-2026",
			Details: json.RawMessage(`{"plate":"AA1234BB"}`), RemoteIP: "10.0.0.7",
		})
		records = append(records, r)
		seq, hash = r.Seq, r.Hash
	}
	return records
}

func verify(records []audit.Record) error {
	var v audit.Verifier
	for _, r := range records {
		if err := v.Check(r); err != nil {
			return err
		}
	}
	return nil
}

func TestUntouchedChainIsValid(t *testing.T) {
	assert.NoError(t, verify(chain(20)))
	assert.NoError(t, verify(nil))
}

func TestTamperingShowsAtTheRecord(t *testing.T) {
	for name, tamper := range map[string]func([]audit.Record) []audit.Record{
		"actor":   func(r []audit.Record) []audit.Record { r[4].Actor = "petro"; return r },
		"action":  func(r []audit.Record) []audit.Record { r[4].Action = audit.SignIn; return r },
		"object":  func(r []audit.Record) []audit.Record { r[4].Object = "x"; return r },
		"reason":  func(r []audit.Record) []audit.Record { r[4].Reason = ""; return r },
		"details": func(r []audit.Record) []audit.Record { r[4].Details = json.RawMessage(`{}`); return r },
		"address": func(r []audit.Record) []audit.Record { r[4].RemoteIP = "10.0.0.8"; return r },
		"time":    func(r []audit.Record) []audit.Record { r[4].At = r[4].At.Add(time.Microsecond); return r },
		"removed": func(r []audit.Record) []audit.Record { return append(r[:4], r[5:]...) },
		"text moved between fields": func(r []audit.Record) []audit.Record {
			r[4].Actor, r[4].Action = "olenas", "earch.detections"
			return r
		},
		"rewritten with a fresh hash": func(r []audit.Record) []audit.Record {
			r[4] = audit.Append(r[3].Seq, r[3].Hash, r[4].At, audit.Entry{Actor: "petro", Action: audit.SignIn})
			return r
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := verify(tamper(chain(10)))
			var broken *audit.BrokenError
			require.True(t, errors.As(err, &broken), "got %v", err)
			want := int64(5)
			if name == "rewritten with a fresh hash" {
				want = 6 // the forged record is consistent in itself; the next one gives it away
			}
			assert.Equal(t, want, broken.Seq)
		})
	}
}

func TestHeadExposesACutTail(t *testing.T) {
	records := chain(10)
	var v audit.Verifier
	for _, r := range records[:8] {
		require.NoError(t, v.Check(r))
	}
	seq, _ := v.Head()
	assert.EqualValues(t, 8, seq, "a cut tail verifies, so the head is compared with a copy kept elsewhere")
}
