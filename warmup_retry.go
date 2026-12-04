package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"sort"
	"time"
)

const warmupRetryFile = "warmup-retries.json"
const warmupRetryDelay = 10 * time.Minute
const warmupRetryExpires = 2 * warmupRetryDelay

func warmupStateBytes(name string) int {
	if name == warmupRetryFile || name == warmupCyclesFile || name == warmupUpgradeFile {
		return 2 * warmupLedgerBytes
	}
	return warmupLedgerBytes
}

// Keep retries separate so an older plugin can still read the first-attempt
// ledger. Both files share its exclusive lock and are synced before dispatch.
type warmupRetryRecord struct {
	Cycle       int64     `json:"cycle"`
	AttemptedAt time.Time `json:"attempted_at"`
	Closed      bool      `json:"closed,omitempty"`
}

func (l *warmupLedger) readRetries(claims map[string]int64) (map[string]warmupRetryRecord, error) {
	if _, err := l.root.Lstat(warmupRetryFile); errors.Is(err, os.ErrNotExist) {
		return make(map[string]warmupRetryRecord), nil
	}
	f, err := openWarmupRegular(l.root, warmupRetryFile)
	if err != nil {
		return nil, errWarmupLedger
	}
	defer f.Close()
	limit := warmupStateBytes(warmupRetryFile)
	raw, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	var records map[string]warmupRetryRecord
	if err != nil || len(raw) > limit || json.Unmarshal(raw, &records) != nil || records == nil || len(records) > warmupLedgerLimit {
		return nil, errWarmupLedger
	}
	for key, record := range records {
		if claims[key] == 0 || record.Cycle <= 0 || record.Cycle > claims[key] || record.AttemptedAt.Unix() < record.Cycle {
			return nil, errWarmupLedger
		}
		if record.Cycle < claims[key] {
			delete(records, key) // A prior window's sidecar entry is obsolete.
		}
	}
	return records, nil
}

func (l *warmupLedger) recordUncertain(key string, cycle, attemptedAt time.Time) error {
	if _, exists := l.retries[key]; exists {
		return errWarmupLedger
	}
	l.retries[key] = warmupRetryRecord{Cycle: cycle.Unix(), AttemptedAt: attemptedAt}
	return l.write(warmupRetryFile, l.retries)
}

// Consumes the retry slot before dispatch. A crash between this write and the
// request skips the retry rather than risking duplication on restart.
func (l *warmupLedger) claimRetry(key, workspace string, now time.Time) (upgradeHold bool, err error) {
	entries, err := l.read()
	if err != nil {
		return false, err
	}
	if _, hold, err := l.workspaceUpgradeHold(entries, workspace, now); hold || err != nil {
		return hold, err
	}
	return false, l.closeRetry(key)
}

func (l *warmupLedger) closeRetry(key string) error {
	r, exists := l.retries[key]
	if !exists || r.Closed {
		return errWarmupLedger
	}
	r.Closed = true
	l.retries[key] = r
	return l.write(warmupRetryFile, l.retries)
}

func (e *engine) pauseWarmup() {
	e.mu.Lock()
	e.warmupError = "state_unavailable"
	e.mu.Unlock()
}

func (w *warmupWorker) retryCandidates(e *engine) ([]warmupCandidate, error) {
	if len(w.ledger.retries) == 0 {
		return nil, nil
	}
	e.mu.Lock()
	if e.listErr != "" || e.warmupError != "" {
		e.mu.Unlock()
		return nil, nil
	}
	now := e.now()
	counts := make(map[string]int)
	for _, s := range e.states {
		if s.Snapshot != nil {
			counts[s.Snapshot.warmupAccountKey]++
		}
	}
	var closeKeys []string
	var candidates []warmupCandidate
	for id, s := range e.states {
		if s.Snapshot == nil {
			continue
		}
		key := s.Snapshot.warmupAccountKey
		r, ok := w.ledger.retries[key]
		if !ok {
			continue
		}
		if r.Closed {
			if s.WarmupSentAt.IsZero() && (s.WarmupStatus == "" || s.WarmupStatus == "pending") && s.WarmupWindow.idlePairStart.After(r.AttemptedAt) {
				s.WarmupStatus = "not_confirmed"
				e.states[id] = s
			}
			continue
		}
		if s.WarmupWindow.activeRead.After(r.AttemptedAt) || !now.Before(r.AttemptedAt.Add(warmupRetryExpires)) {
			closeKeys = append(closeKeys, key)
			if s.WarmupStatus != "confirmed" {
				s.WarmupStatus = "not_confirmed"
				if s.WarmupWindow.activeRead.After(r.AttemptedAt) {
					s.WarmupStatus = "window_active"
				}
				e.states[id] = s
			}
			continue
		}
		if s.WarmupStatus != "confirmed" && s.WarmupStatus != warmupIdentityUnclear &&
			s.WarmupStatus != "traffic_in_flight" && s.WarmupStatus != warmupUpgradeWaiting {
			s.WarmupStatus = "checking"
			e.states[id] = s
		}
		if counts[key] == 1 && s.warmupRetryReady(key, r, now, e.cfg) {
			candidates = append(candidates, warmupCandidate{id: id, index: s.Index, stamp: s.Stamp, key: key, cycle: time.Unix(r.Cycle, 0), retry: true})
		}
	}
	e.mu.Unlock()
	for _, key := range closeKeys {
		if !w.ledger.retries[key].Closed {
			if err := w.ledger.closeRetry(key); err != nil {
				return nil, err
			}
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].id < candidates[j].id })
	return candidates, nil
}

func (w *warmupWorker) stillReady(e *engine, c warmupCandidate, beforeClaim bool) bool {
	if !c.retry {
		return e.warmupStillReady(c)
	}
	r, ok := w.ledger.retries[c.key]
	if !ok || r.Cycle != c.cycle.Unix() || r.Closed != !beforeClaim {
		return false
	}
	r.Closed = false // The second check verifies safety after consuming the slot.
	e.mu.RLock()
	defer e.mu.RUnlock()
	s, ok := e.states[c.id]
	if !ok || e.listErr != "" || e.warmupError != "" || e.resetBusy[c.key] || s.Index != c.index || s.Stamp != c.stamp ||
		!s.warmupRetryReady(c.key, r, e.now(), e.cfg) {
		return false
	}
	for id, other := range e.states {
		if id != c.id && other.Snapshot != nil && other.Snapshot.warmupAccountKey == c.key {
			return false
		}
	}
	return true
}

func (s accountState) warmupRetryReady(key string, r warmupRetryRecord, now time.Time, cfg config) bool {
	firstAllowed := r.AttemptedAt.Add(warmupRetryDelay)
	return !r.Closed && now.Before(r.AttemptedAt.Add(warmupRetryExpires)) &&
		s.Snapshot != nil && s.LastError == "" && s.Snapshot.warmupAccountKey == key && !now.Before(s.WarmupRetryAt) &&
		!s.WarmupWindow.idlePairStart.IsZero() && !s.WarmupWindow.idlePairStart.Before(firstAllowed) && !s.WarmupWindow.activeRead.After(r.AttemptedAt) &&
		warmupQuotaReady(*s.Snapshot, cfg.WarmupModel, now, min(cfg.MaxAge, 2*time.Minute))
}
