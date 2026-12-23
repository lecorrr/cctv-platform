package audit_test

import (
	"encoding/json"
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
			require.ErrorAs(t, err, &broken)
			want := int64(5)
			if name == "rewritten with a fresh hash" {
				want = 6 // the forged record is consistent in itself; the next one gives it away
			}
			assert.Equal(t, want, broken.Seq)
		})
	}
}

func TestVerifyComparesWithTheCopyOfTheHead(t *testing.T) {
	records := chain(10)
	each := func(records []audit.Record) func(func(audit.Record) error) error {
		return func(check func(audit.Record) error) error {
			for _, r := range records {
				if err := check(r); err != nil {
					return err
				}
			}
			return nil
		}
	}
	head := audit.Head{Seq: 8, Hash: records[7].Hash}

	count, err := audit.Verify(each(records), head)
	require.NoError(t, err, "records written after the copy are fine")
	assert.EqualValues(t, 10, count)
	_, err = audit.Verify(each(records), audit.Head{})
	require.NoError(t, err, "no copy was made yet")

	var broken *audit.BrokenError
	_, err = audit.Verify(each(records[:5]), head)
	require.ErrorAs(t, err, &broken)
	assert.EqualValues(t, 6, broken.Seq, "the tail was cut off")

	rebuilt := chain(6)
	for i := range 4 {
		last := rebuilt[len(rebuilt)-1]
		rebuilt = append(rebuilt, audit.Append(last.Seq, last.Hash, last.At, audit.Entry{Actor: "petro", Object: string(rune('a' + i))}))
	}
	_, err = audit.Verify(each(rebuilt), head)
	require.ErrorAs(t, err, &broken)
	assert.EqualValues(t, 8, broken.Seq, "the tail was written anew with valid hashes")
}

func TestAWitness(t *testing.T) {
	head := func(seq int64, hash string) audit.Head { return audit.Head{Seq: seq, Hash: []byte(hash)} }
	var w audit.Witness
	confirmed, problem := w.Look(head(5, "five"), audit.Head{})
	assert.True(t, confirmed, "the first look is taken as it is")
	assert.Empty(t, problem)

	confirmed, problem = w.Look(head(7, "seven"), audit.Head{})
	assert.False(t, confirmed, "the site has not been asked yet, for example after a restart")
	assert.Empty(t, problem)
	assert.Equal(t, head(5, "five"), w.Seen, "so the memory stays")

	confirmed, problem = w.Look(head(7, "seven"), head(5, "five"))
	assert.True(t, confirmed)
	assert.Empty(t, problem)
	assert.Equal(t, head(7, "seven"), w.Seen)

	for name, look := range map[string][2]audit.Head{
		"another record 7": {head(9, "nine"), head(7, "changed")},
		"a cut log":        {head(6, "six"), head(7, "")},
		"an empty log":     {{}, {}},
	} {
		confirmed, problem = w.Look(look[0], look[1])
		assert.False(t, confirmed, name)
		assert.NotEmpty(t, problem, name)
		assert.Equal(t, head(7, "seven"), w.Seen, "%s: a rewritten log does not become the known one", name)
	}
	confirmed, _ = w.Look(head(9, "nine"), head(7, "seven"))
	assert.True(t, confirmed, "the right log is back")
}
