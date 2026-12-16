package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gofrs/flock"
)

const warmupLedgerLimit = 4096
const warmupLedgerBytes = 1024 * 1024
const warmupLedgerFile = "warmup-journal.json"
const warmupLedgerLock = "warmup-attempts.lock"

var errWarmupLedger = errors.New("warmup_state_unavailable")

// One record per workspace + user digest. All timestamps are Unix seconds.
// Only the worker writes. Readers see a complete snapshot after fsync/rename.
type warmupRecord struct {
	ActiveEnd    int64 `json:"active_end,omitempty"`
	ActiveRead   int64 `json:"active_read,omitempty"`
	Claim        int64 `json:"claim,omitempty"`
	AttemptedAt  int64 `json:"attempted_at,omitempty"`
	RetryPending bool  `json:"retry_pending,omitempty"`
}

type warmupLedger struct {
	root    *os.Root
	lock    *flock.Flock
	mu      sync.RWMutex
	records map[string]warmupRecord
}

// State is provisioned explicitly, so deleting the journal cannot silently reset
// deduplication. Acquire an OS lock across instances; a crash releases the lock.
func openWarmupLedger(dir string) (*warmupLedger, error) {
	if !filepath.IsAbs(dir) {
		return nil, errWarmupLedger
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || !warmupPrivateMode(info.Mode(), true) {
		return nil, errWarmupLedger
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, errWarmupLedger
	}
	fail := func() (*warmupLedger, error) { root.Close(); return nil, errWarmupLedger }
	name := filepath.Join(dir, warmupLedgerLock)
	file, err := openWarmupRegular(root, warmupLedgerLock)
	if err != nil {
		return fail()
	}
	file.Close()
	lock := flock.New(name, flock.SetFlag(os.O_RDWR), flock.SetPermissions(0600))
	locked, err := lock.TryLock()
	if !locked || err != nil {
		return fail()
	}
	l := &warmupLedger{root: root, lock: lock}
	l.records, err = l.read()
	if err != nil {
		l.close()
		return nil, errWarmupLedger
	}
	return l, nil
}

func openWarmupRegular(root *os.Root, name string) (*os.File, error) {
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || !warmupPrivateMode(info.Mode(), false) {
		return nil, errWarmupLedger
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, errWarmupLedger
	}
	now, err := f.Stat()
	if err != nil || !os.SameFile(info, now) {
		f.Close()
		return nil, errWarmupLedger
	}
	return f, nil
}

func (l *warmupLedger) close() { l.lock.Unlock(); l.root.Close() }

func validWarmupKey(key string) bool {
	raw, err := hex.DecodeString(key)
	return err == nil && len(raw) == 32 && strings.ToLower(key) == key
}

func (r warmupRecord) valid() bool {
	const last = 253402300799
	return (r.ActiveRead > 0 || r.Claim > 0) && r.ActiveRead >= 0 && r.ActiveEnd <= last &&
		((r.ActiveRead == 0 && r.ActiveEnd == 0) || (r.ActiveRead > 0 && r.ActiveEnd > r.ActiveRead && r.ActiveEnd-r.ActiveRead <= int64((warmupWindow+warmupResetJitter)/time.Second))) &&
		((r.Claim == 0 && r.AttemptedAt == 0 && !r.RetryPending) || (r.Claim > 0 && r.Claim <= r.AttemptedAt && r.AttemptedAt <= last)) &&
		(!r.RetryPending || r.ActiveRead <= r.AttemptedAt)
}

func (l *warmupLedger) read() (map[string]warmupRecord, error) {
	f, err := openWarmupRegular(l.root, warmupLedgerFile)
	if err != nil {
		return nil, errWarmupLedger
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, warmupLedgerBytes+1))
	if err != nil || len(data) > warmupLedgerBytes {
		return nil, errWarmupLedger
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	var entries map[string]warmupRecord
	if d.Decode(&entries) != nil || d.Decode(new(any)) != io.EOF || entries == nil || len(entries) > warmupLedgerLimit {
		return nil, errWarmupLedger
	}
	for k, r := range entries {
		if !validWarmupKey(k) || !r.valid() {
			return nil, errWarmupLedger
		}
	}
	return entries, nil
}

func (l *warmupLedger) record(key string) warmupRecord {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.records[key]
}

// No disk I/O under the engine or reader lock. Never recreate a missing
// journal or overwrite changes made outside the single locked writer.
func (l *warmupLedger) update(changes map[string]warmupRecord) error {
	if len(changes) == 0 {
		return nil
	}
	next, err := l.read()
	if err != nil || !maps.Equal(next, l.records) {
		return errWarmupLedger
	}
	for key, r := range changes {
		if r == (warmupRecord{}) {
			delete(next, key)
			continue
		}
		if !validWarmupKey(key) || !r.valid() {
			return errWarmupLedger
		}
		next[key] = r
	}
	if len(next) > warmupLedgerLimit || l.write(next) != nil {
		return errWarmupLedger
	}
	l.mu.Lock()
	l.records = next
	l.mu.Unlock()
	return nil
}

func (l *warmupLedger) put(key string, r warmupRecord) error {
	return l.update(map[string]warmupRecord{key: r})
}

// A claim consumes the entire idle episode. A later observed active timer
// is the only way to reopen it; elapsed time or a weekly refill never is.
func (r warmupRecord) available() bool { return r.Claim == 0 || r.ActiveRead > r.AttemptedAt }

func (r warmupRecord) retryReady(first, now time.Time) bool {
	at := time.Unix(r.AttemptedAt, 0)
	return r.RetryPending && !first.Before(at.Add(warmupRetryDelay)) && now.Before(at.Add(warmupRetryExpires))
}

// Reserve before commit. Only the caller that knows transport never ran may
// restore the exact previous record. Crashing here consumes the slot.
func (l *warmupLedger) reserve(c warmupCandidate, now time.Time) (func() error, error) {
	prior := l.record(c.key)
	next := prior
	if c.retry {
		if prior.Claim != c.cycle.Unix() || !prior.retryReady(c.first, now) {
			return nil, nil
		}
		next.RetryPending = false
	} else {
		if !prior.available() || c.cycle.Unix() <= prior.Claim || c.cycle.After(now) {
			return nil, nil
		}
		next.Claim = c.cycle.Unix()
		next.AttemptedAt = now.Unix()
		next.RetryPending = false
	}
	if err := l.put(c.key, next); err != nil {
		return nil, err
	}
	return func() error { return l.put(c.key, prior) }, nil
}

// A stable temp name is safe under the ledger's exclusive lock.
func (l *warmupLedger) write(entries map[string]warmupRecord) error {
	raw, err := json.Marshal(entries)
	if err != nil || len(raw) > warmupLedgerBytes {
		return errWarmupLedger
	}
	return writePrivateState(l.root, warmupLedgerFile, raw)
}

// The caller holds the per-file writer lock. Never replace a loaded file in place.
func writePrivateState(root *os.Root, name string, raw []byte) error {
	tmp := name + ".tmp"
	if err := root.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errWarmupLedger
	}
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errWarmupLedger
	}
	defer root.Remove(tmp)
	_, writeErr := f.Write(raw)
	syncErr := f.Sync()
	closeErr := f.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil || replaceWarmupLedger(root, tmp, name) != nil {
		return errWarmupLedger
	}
	return nil
}
