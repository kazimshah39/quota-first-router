package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sync"
	"time"
)

const warmupCyclesFile = "warmup-cycles.json"
const warmupCatchUpAge = warmupWindow + warmupRetryExpires

type warmupCycleRecord struct {
	ActiveEnd   int64 `json:"active_end,omitempty"`
	ActiveRead  int64 `json:"active_read,omitempty"`
	CatchUpUsed bool  `json:"catch_up_used,omitempty"`
	CorrectedAt int64 `json:"corrected_at,omitempty"`
}

// The worker is the only writer. The quota poller can restore a deadline
// under this lock; disk I/O is kept off the quota and routing paths.
type warmupCycles struct {
	mu      sync.RWMutex
	records map[string]warmupCycleRecord
}

func (l *warmupLedger) readCycles() (map[string]warmupCycleRecord, error) {
	if _, err := l.root.Lstat(warmupCyclesFile); errors.Is(err, os.ErrNotExist) {
		return make(map[string]warmupCycleRecord), nil
	}
	f, err := openWarmupRegular(l.root, warmupCyclesFile)
	if err != nil {
		return nil, errWarmupLedger
	}
	defer f.Close()
	limit := warmupStateBytes(warmupCyclesFile)
	raw, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	var records map[string]warmupCycleRecord
	if err != nil || len(raw) > limit || json.Unmarshal(raw, &records) != nil || records == nil || len(records) > warmupLedgerLimit {
		return nil, errWarmupLedger
	}
	for key, r := range records {
		if decoded, err := hex.DecodeString(key); err != nil || len(decoded) != 32 || r.ActiveEnd > 253402300799 ||
			r.ActiveRead < 0 || r.ActiveEnd < 0 || r.CorrectedAt < 0 || r.CorrectedAt > 253402300799 ||
			(r.ActiveEnd == 0) != (r.ActiveRead == 0) ||
			(r.CorrectedAt != 0 && (r.ActiveRead <= 0 || r.CorrectedAt <= r.ActiveRead || r.CorrectedAt >= r.ActiveEnd)) ||
			(r.ActiveEnd != 0 && (r.ActiveEnd <= r.ActiveRead || r.ActiveEnd-r.ActiveRead > int64((warmupWindow+warmupResetJitter)/time.Second))) {
			return nil, errWarmupLedger
		}
	}
	return records, nil
}

func (l *warmupLedger) cycleRecord(key string) warmupCycleRecord {
	l.cycles.mu.RLock()
	defer l.cycles.mu.RUnlock()
	return l.cycles.records[key]
}

func (l *warmupLedger) writeCycles(updates map[string]warmupCycleRecord) error {
	if len(updates) == 0 {
		return nil
	}
	l.cycles.mu.RLock()
	next := make(map[string]warmupCycleRecord, len(l.cycles.records))
	for key, r := range l.cycles.records {
		next[key] = r
	}
	l.cycles.mu.RUnlock()
	for key, r := range updates {
		next[key] = r
	}
	if len(next) > warmupLedgerLimit {
		return errWarmupLedger
	}
	if err := l.write(warmupCyclesFile, next); err != nil {
		return err
	}
	l.cycles.mu.Lock()
	l.cycles.records = next
	l.cycles.mu.Unlock()
	return nil
}

func (l *warmupLedger) restoreCycle(s *accountState, snap quotaSnapshot) {
	key := snap.warmupAccountKey
	if key == "" || snap.confirmedFree() || s.WarmupWindow.key == key && (!s.WarmupWindow.activeEnds.IsZero() || !s.WarmupWindow.correctedAt.IsZero()) {
		return
	}
	r := l.cycleRecord(key)
	if max(r.ActiveRead, r.CorrectedAt) >= snap.ReadAt.Unix() || r.ActiveRead == 0 {
		return
	}
	// Apply only after identity cleanup, and never restore idle samples.
	s.WarmupWindow.key = key
	s.WarmupWindow.activeRead = time.Unix(r.ActiveRead, 0)
	if r.CorrectedAt != 0 {
		s.WarmupWindow.correctedAt = time.Unix(r.CorrectedAt, 0)
		s.WarmupWindow.correctedEnd = time.Unix(r.ActiveEnd, 0)
	} else {
		s.WarmupWindow.activeEnds = time.Unix(r.ActiveEnd, 0)
	}
}

func (w *warmupWorker) saveCycles(e *engine) error {
	e.mu.RLock()
	updates := make(map[string]warmupCycleRecord)
	for _, s := range e.states {
		a := s.WarmupWindow
		if s.Snapshot == nil || s.Snapshot.confirmedFree() || a.key == "" || a.activeRead.IsZero() {
			continue
		}
		old := w.ledger.cycleRecord(a.key)
		if pending, ok := updates[a.key]; ok {
			old = pending
		}
		if !a.correctedAt.IsZero() {
			if a.correctedAt.Unix() <= max(old.ActiveRead, old.CorrectedAt) || a.correctedAt.Unix() <= a.activeRead.Unix() {
				continue
			}
			old.ActiveRead, old.ActiveEnd, old.CorrectedAt = a.activeRead.Unix(), a.correctedEnd.Unix(), a.correctedAt.Unix()
		} else {
			if a.activeRead.Unix() <= max(old.ActiveRead, old.CorrectedAt) || (a.activeEnds.Unix() == old.ActiveEnd && old.CorrectedAt == 0) ||
				a.activeEnds.Unix() <= a.activeRead.Unix() || a.activeEnds.Sub(a.activeRead) > warmupWindow+warmupResetJitter {
				continue
			}
			old.ActiveRead, old.ActiveEnd, old.CorrectedAt = a.activeRead.Unix(), a.activeEnds.Unix(), 0
		}
		updates[a.key] = old
	}
	e.mu.RUnlock()
	return w.ledger.writeCycles(updates)
}

func (l *warmupLedger) claimAttempt(c warmupCandidate, workspace string, now time.Time) (claimed, catchUp, upgradeHold bool, err error) {
	entries, err := l.read()
	if err != nil {
		return false, false, false, err
	}
	return l.claimPrepared(c, workspace, now, entries)
}

func (l *warmupLedger) claimPrepared(c warmupCandidate, workspace string, now time.Time, entries map[string]int64) (claimed, catchUp, upgradeHold bool, err error) {
	var hasLegacy, hold bool
	if !l.newerMemberCycle(c, entries, workspace) {
		hasLegacy, hold, err = l.workspaceUpgradeHold(entries, workspace, now)
	}
	if hold || err != nil {
		return false, false, hold, err
	}
	if c.corrected {
		// This is evidence of idle, not proof of a new natural reset. Allow
		// one probe per corrected episode, never retry, and age any prior attempt.
		last := entries[c.key]
		r := l.cycleRecord(c.key)
		if r.CorrectedAt != c.cycle.Unix() || last >= r.CorrectedAt {
			return false, false, false, nil
		}
		if last != 0 && r.ActiveRead <= last+int64(warmupResetGrace/time.Second) && now.Sub(time.Unix(last, 0)) < warmupCatchUpAge {
			return false, false, false, nil
		}
		if r, ok := l.retries[c.key]; ok && now.Sub(r.AttemptedAt) < warmupCatchUpAge {
			return false, false, false, nil
		}
		claimed, err = l.claimWithEntries(entries, c.key, c.cycle, now, true)
		return claimed, true, false, err
	}
	if !c.anchored {
		if _, exists := entries[c.key]; !exists {
			// Mark before claiming, so a crash cannot restore a catch-up slot.
			err = l.consumeCatchUp(c.key)
			catchUp = hasLegacy // No verified new boundary; never retry this catch-up.
		} else {
			catchUp, err = l.markCatchUp(c.key, now)
			if err == nil && !catchUp {
				return false, false, false, nil
			}
		}
		if err != nil {
			return false, false, false, err
		}
	}
	claimed, err = l.claimWithEntries(entries, c.key, c.cycle, now, c.anchored || catchUp)
	return claimed, catchUp, false, err
}

// An old legacy claim (which had no durable active boundary) must not block
// warmup forever, but a sliding timer cannot provide a new ID on each poll.
func (l *warmupLedger) markCatchUp(key string, now time.Time) (bool, error) {
	claims, err := l.read()
	if err != nil {
		return false, err
	}
	last, ok := claims[key]
	r := l.cycleRecord(key)
	if !ok || r.CatchUpUsed || r.ActiveEnd != 0 || now.Sub(time.Unix(last, 0)) < warmupCatchUpAge {
		return false, nil
	}
	if retry, ok := l.retries[key]; ok && now.Sub(retry.AttemptedAt) < warmupCatchUpAge {
		return false, nil
	}
	return true, l.consumeCatchUp(key)
}

func (l *warmupLedger) consumeCatchUp(key string) error {
	r := l.cycleRecord(key)
	if r.CatchUpUsed {
		return nil
	}
	r.CatchUpUsed = true
	return l.writeCycles(map[string]warmupCycleRecord{key: r})
}
