// Package audit links audit records into a chain, so that a changed or removed record shows.
package audit

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash"
	"time"
)

type Action string

const (
	SignIn            Action = "session.sign_in"
	SignInRefused     Action = "session.sign_in_refused"
	SignOut           Action = "session.sign_out"
	AccessDenied      Action = "access.denied"
	WatchEntryAdded   Action = "watch_entry.add"
	WatchEntryRemoved Action = "watch_entry.remove"
	AlertAcknowledged Action = "alert.acknowledge"
	AlertClosed       Action = "alert.close"
	DetectionSearch   Action = "search.detections"
	SimilarSearch     Action = "search.similar_vehicles"
	RecordingPlayed   Action = "recording.play"
	VideoStored       Action = "alert.video_store"
	VideoViewed       Action = "alert.video_view"
	AuditRead         Action = "audit.read"
	AuditVerified     Action = "audit.verify"
	UserAdded         Action = "user.add"
	UserDisabled      Action = "user.disable"
	DeviceAdded       Action = "device.add"
	DeviceRevoked     Action = "device.revoke"
	DeviceKeyReplaced Action = "device.replace_key"
	DeviceRestored    Action = "device.restore"
	CameraConnected   Action = "camera.connect"
	CameraRemoved     Action = "camera.disconnect"
	// InstallationMade is written once, when the platform is set up. The trial counts from it.
	InstallationMade Action = "installation.create"
	LicenceInstalled Action = "licence.install"
	BackupMade       Action = "backup.make"
	BackupRestored   Action = "backup.restore"

	// At a centre.
	CentreMade      Action = "centre.create"
	SiteAdded       Action = "site.add"
	SiteRemoved     Action = "site.remove"
	SiteLogAccepted Action = "site.accept_log"
	SiteLogBroken   Action = "site.log_broken"
	SitesSearch     Action = "search.sites"
	// At a site.
	CentreJoined      Action = "uplink.join"
	CentreLeft        Action = "uplink.leave"
	CentreSearches    Action = "uplink.searches"
	WatchlistReceived Action = "watchlist.receive"
)

type Entry struct {
	Actor  string
	Action Action
	// What the action was done to, such as an alert's id. Empty when there is no one object.
	Object string
	Reason string
	// The rest, as JSON. Empty when there is nothing to add.
	Details  json.RawMessage
	RemoteIP string
}

type Record struct {
	Seq int64
	At  time.Time
	Entry
	PrevHash []byte
	Hash     []byte
}

// Append returns the record that follows the one with the given number and hash.
func Append(prevSeq int64, prevHash []byte, at time.Time, e Entry) Record {
	r := Record{
		Seq: prevSeq + 1,
		// PostgreSQL keeps microseconds; the hash has to match what is read back.
		At:       at.UTC().Truncate(time.Microsecond),
		Entry:    e,
		PrevHash: prevHash,
	}
	r.Hash = r.computeHash()
	return r
}

func (r Record) computeHash() []byte {
	h := sha256.New()
	writeInt(h, r.Seq)
	writeInt(h, r.At.UnixMicro())
	for _, field := range [][]byte{
		r.PrevHash, []byte(r.Actor), []byte(r.Action), []byte(r.Object), []byte(r.Reason), r.Details, []byte(r.RemoteIP),
	} {
		// The length keeps "ab"+"c" and "a"+"bc" apart.
		writeInt(h, int64(len(field)))
		h.Write(field)
	}
	return h.Sum(nil)
}

func writeInt(h hash.Hash, v int64) {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(v))
	h.Write(buf[:])
}

// Verifier checks records in order, starting from the first one ever written.
type Verifier struct {
	seq  int64
	hash []byte
}

// BrokenError names the first record that does not fit the chain.
type BrokenError struct {
	Seq     int64
	Problem string
}

func (e *BrokenError) Error() string { return fmt.Sprintf("audit record %d: %s", e.Seq, e.Problem) }

func (v *Verifier) Check(r Record) error {
	switch want := v.seq + 1; {
	case r.Seq != want:
		return &BrokenError{Seq: want, Problem: "the record is missing"}
	case !bytes.Equal(r.PrevHash, v.hash):
		return &BrokenError{Seq: r.Seq, Problem: "it does not follow from the record before it"}
	case !bytes.Equal(r.Hash, r.computeHash()):
		return &BrokenError{Seq: r.Seq, Problem: "its contents were changed"}
	}
	v.seq, v.hash = r.Seq, r.Hash
	return nil
}

func (v *Verifier) Head() (int64, []byte) { return v.seq, v.hash }

// Head is the number and hash of the newest record. A copy of it is kept outside the database.
type Head struct {
	Seq  int64
	Hash []byte
}

// Verify checks the whole chain, which each passes on record by record, and that it still contains the head seen
// before. A cut tail leaves a valid chain, so only that copy gives it away. It returns the number of records.
func Verify(each func(check func(Record) error) error, seen Head) (int64, error) {
	var v Verifier
	err := each(func(r Record) error {
		if err := v.Check(r); err != nil {
			return err
		}
		if r.Seq == seen.Seq && !bytes.Equal(r.Hash, seen.Hash) {
			return &BrokenError{Seq: r.Seq, Problem: "it differs from the copy of its hash"}
		}
		return nil
	})
	if err == nil && v.seq < seen.Seq {
		err = &BrokenError{Seq: v.seq + 1, Problem: fmt.Sprintf("records up to %d were cut off the end", seen.Seq)}
	}
	return v.seq, err
}

// Witness is somebody outside who remembers one record of a log and asks to see it again. Whoever rewrites the log
// cannot rewrite that memory.
type Witness struct {
	// The record that it remembers. Zero before the first.
	Seen Head
}

// Look takes the newest record of the log, and the one that the witness remembers as the log shows it now. It returns
// whether the log still has that one, and remembers the newest from then on. It returns a problem when the log is
// another one than before, and keeps its memory. Without the shown record there is no judgement yet.
func (w *Witness) Look(newest, shown Head) (confirmed bool, problem string) {
	switch {
	case newest.Seq < w.Seen.Seq:
		return false, fmt.Sprintf("the audit log ends with record %d, and it had %d", newest.Seq, w.Seen.Seq)
	case w.Seen.Seq == 0:
	case shown.Seq != w.Seen.Seq:
		return false, ""
	case !bytes.Equal(shown.Hash, w.Seen.Hash):
		return false, fmt.Sprintf("record %d of the audit log is another one than before", w.Seen.Seq)
	}
	w.Seen = newest
	return true, ""
}

// Details builds the JSON of an entry from names and values in turn.
func Details(pairs ...any) json.RawMessage {
	fields := make(map[string]any, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		fields[pairs[i].(string)] = pairs[i+1]
	}
	data, err := json.Marshal(fields)
	if err != nil {
		panic(fmt.Sprintf("audit details: %v", err)) // the callers pass plain values
	}
	return data
}
