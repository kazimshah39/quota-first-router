package main

import (
	"context"
	"sort"
	"time"
)

const warmupSendGap = 3 * time.Second
const warmupProbeTimeout = 12 * time.Second

// Warmup has its own worker and at most one in-flight request. No scheduler or
// management read waits for it. Wakeups coalesce; candidates are never queued.
type warmupWorker struct {
	ledger *warmupLedger
	cpa    *warmupCPA
	probe  warmupProbe
	wake   chan struct{}
	next   time.Time
}

type warmupCandidate struct {
	id, index, stamp, key string
	cycle                 time.Time
	anchored              bool
	retry                 bool
	recovery              bool
}

func openWarmupWorker(cfg config) (*warmupWorker, error) {
	ledger, err := openWarmupLedger(cfg.WarmupDirectory)
	if err != nil {
		return nil, err
	}
	cpa, err := newWarmupCPA(cfg.WarmupEndpoint, ledger.root)
	if err != nil {
		ledger.close()
		return nil, err
	}
	return &warmupWorker{ledger: ledger, cpa: cpa, probe: newWarmupProbe(), wake: make(chan struct{}, 1)}, nil
}

func (w *warmupWorker) run(ctx context.Context, e *engine) {
	defer w.ledger.close()
	defer w.cpa.client.CloseIdleConnections()
	defer w.probe.client.CloseIdleConnections()
	ticker := time.NewTicker(warmupSendGap)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.wake:
		case <-ticker.C:
		}
		if ctx.Err() != nil {
			return
		}
		if err := w.saveCycles(e); err != nil {
			e.pauseWarmup()
			return
		}
		if e.now().Before(w.next) {
			continue
		}
		retries, err := w.retryCandidates(e)
		if err != nil {
			e.pauseWarmup()
			return
		}
		candidates := retries
		for _, c := range e.warmupCandidates() {
			// Keep an old/duplicate idle marker from replacing the outcome of a
			// recorded retry. A confirmed later cycle can start a new attempt.
			if r, ok := w.ledger.retries[c.key]; ok {
				if c.anchored && c.cycle.Unix() <= r.Cycle+int64(warmupResetJitter/time.Second) ||
					!c.anchored && (!r.Closed || e.now().Sub(r.AttemptedAt) < warmupCatchUpAge || w.ledger.cycleRecord(c.key).CatchUpUsed) {
					continue
				}
			}
			candidates = append(candidates, c)
		}
		var sent bool
		for _, c := range candidates {
			if ctx.Err() != nil {
				return
			}
			taken, usable := w.process(ctx, e, c)
			if !usable {
				return
			}
			if taken {
				sent = true
				break
			}
		}
		if sent || len(candidates) > 0 {
			w.next = e.now().Add(warmupSendGap)
		}
	}
}

func (w *warmupWorker) process(ctx context.Context, e *engine, c warmupCandidate) (sent, usable bool) {
	model := e.cfg.WarmupModel
	if !w.stillReady(e, c, true) {
		return false, true
	}
	picks := e.picks.Load()
	check, cancel := context.WithTimeout(ctx, e.cfg.RequestTimeout)
	reason, err := w.cpa.eligible(check, warmupPinnedAccount{c.id, c.index}, model)
	cred := credential{}
	if err == nil && reason == "" {
		cred, reason = e.warmupCredential(c)
		if reason == "" {
			if busy, checkErr := w.cpa.busy(check); checkErr != nil {
				err = checkErr
			} else if busy {
				reason = "traffic_in_flight"
			}
		}
	}
	cancel()
	if ctx.Err() != nil {
		return false, true
	}
	if err != nil {
		e.deferWarmup(c, "cpa_unavailable")
		return true, true
	}
	if reason != "" {
		e.deferWarmup(c, reason)
		return true, true
	}
	if e.picks.Load() != picks {
		e.deferWarmup(c, "traffic_in_flight")
		return false, true
	}
	if !w.stillReady(e, c, true) {
		return false, true
	}
	claimed, catchUp, upgradeHold := true, false, false
	if c.retry {
		upgradeHold, err = w.ledger.claimRetry(c.key, cred.AccountID, e.now())
	} else {
		claimed, catchUp, upgradeHold, err = w.ledger.claimAttempt(c, cred.AccountID, e.now())
	}
	if err != nil {
		e.pauseWarmup()
		return false, false
	}
	if upgradeHold {
		e.deferWarmup(c, warmupUpgradeWaiting)
		return false, true
	}
	if !claimed {
		if !c.anchored && !w.ledger.cycleRecord(c.key).CatchUpUsed {
			// A recent legacy claim can age into the one-time catch-up.
			e.deferWarmup(c, "already_attempted")
		} else {
			e.setWarmupResult(c, "already_attempted", false)
		}
		return false, true
	}
	if ctx.Err() != nil {
		return true, true
	}
	if e.picks.Load() != picks || !w.stillReady(e, c, false) {
		e.setWarmupResult(c, "warmup_skipped", false)
		return true, true
	}
	attemptedAt := e.now()
	probe, cancel := context.WithTimeout(ctx, warmupProbeTimeout)
	outcome := w.probe.send(probe, cred, model)
	cancel()
	if !c.retry && !c.recovery && !catchUp && outcome == "unknown" && ctx.Err() == nil {
		if err := w.ledger.recordUncertain(c.key, c.cycle, attemptedAt); err != nil {
			e.pauseWarmup()
			return true, false
		}
	}
	if outcome == "unknown" {
		outcome = "checking"
	}
	e.setWarmupResult(c, outcome, true)
	return true, true
}

func (e *engine) warmupCandidates() []warmupCandidate {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.listErr != "" || e.warmupError != "" {
		return nil
	}
	var result []warmupCandidate
	now := e.now()
	for id, s := range e.states {
		if warmupAccountReady(s, now, e.cfg) {
			result = append(result, warmupCandidate{id: id, index: s.Index, stamp: s.Stamp, key: s.Snapshot.warmupAccountKey, cycle: s.WarmupCycle, anchored: s.warmupCycleAnchored(), recovery: s.WarmupRecovery})
		}
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].cycle.Equal(result[j].cycle) {
			return result[i].id < result[j].id
		}
		return result[i].cycle.Before(result[j].cycle)
	})
	return result
}

func (e *engine) warmupStillReady(c warmupCandidate) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	s, ok := e.states[c.id]
	now := e.now()
	if !ok || e.listErr != "" || e.warmupError != "" || e.resetBusy[c.key] || s.Index != c.index || s.Stamp != c.stamp ||
		!warmupAccountReady(s, now, e.cfg) || s.Snapshot.warmupAccountKey != c.key || !s.WarmupCycle.Equal(c.cycle) ||
		c.anchored != s.warmupCycleAnchored() || c.recovery != s.WarmupRecovery {
		return false
	}
	for id, other := range e.states {
		if id != c.id && other.Snapshot != nil && other.Snapshot.warmupAccountKey == c.key {
			return false
		}
	}
	return true
}

func (s accountState) warmupCycleAnchored() bool {
	return !s.WarmupWindow.activeEnds.IsZero() || s.WarmupRecovery
}

func warmupAccountReady(s accountState, now time.Time, cfg config) bool {
	return s.Snapshot != nil && s.LastError == "" && !s.WarmupCycle.IsZero() && !now.Before(s.WarmupCycle) &&
		(!s.WarmupRecovery || now.Sub(s.WarmupCycle) <= warmupMaxLateness) &&
		!s.WarmupFirstReady.IsZero() && !s.WarmupWindow.idlePairStart.Before(s.WarmupFirstReady) &&
		(s.WarmupHandled.IsZero() || s.WarmupHandled.Before(s.WarmupCycle)) && !now.Before(s.WarmupRetryAt) &&
		warmupQuotaReady(*s.Snapshot, cfg.WarmupModel, now, min(cfg.MaxAge, 2*time.Minute))
}

func (e *engine) deferWarmup(c warmupCandidate, status string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	s, ok := e.states[c.id]
	if !ok || s.Index != c.index || s.Stamp != c.stamp || (!c.retry && !s.WarmupCycle.Equal(c.cycle)) {
		return
	}
	if !c.retry || status == warmupIdentityUnclear || status == warmupUpgradeWaiting {
		s.WarmupStatus = status
	}
	s.WarmupRetryAt = e.now().Add(time.Minute)
	e.states[c.id] = s
}

func (e *engine) setWarmupResult(c warmupCandidate, status string, attempted bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	s, ok := e.states[c.id]
	if !ok || s.Index != c.index || (s.Snapshot != nil && s.Snapshot.warmupAccountKey != c.key) || (s.Snapshot == nil && s.WarmupWindow.key != c.key) {
		return
	}
	s.WarmupHandled = c.cycle
	s.WarmupStatus = status
	if attempted {
		s.WarmupSentAt = e.now()
		s.WarmupConfirmEnd, s.WarmupConfirmRead = time.Time{}, time.Time{}
		// The next scheduled quota read confirms whether a new window started.
	}
	e.states[c.id] = s
}

func (s *accountState) carryWarmupAcrossCredentialWrite(previous accountState) {
	// The cache and reset detector still reset; keep only attribution for a
	// completed/uncertain send. A fresh quota read must match this account key.
	s.WarmupWindow.key = previous.WarmupWindow.key
	s.WarmupWindow.activeRead = previous.WarmupWindow.activeRead
	s.WarmupWindow.activeEnds = previous.WarmupWindow.activeEnds
	s.WarmupWeekly.blockedUntil = previous.WarmupWeekly.blockedUntil
	s.WarmupHandled = previous.WarmupHandled
	s.WarmupSentAt = previous.WarmupSentAt
	s.WarmupConfirmEnd = previous.WarmupConfirmEnd
	s.WarmupConfirmRead = previous.WarmupConfirmRead
	s.WarmupStatus = previous.WarmupStatus
}

func (s *accountState) observeWarmup(snap quotaSnapshot, now time.Time, cfg config) {
	s.observeWarmupWithLedger(snap, now, cfg, nil)
}

func (s *accountState) observeWarmupWithLedger(snap quotaSnapshot, now time.Time, cfg config, ledger *warmupLedger) {
	if s.WarmupWindow.key != "" && s.WarmupWindow.key != snap.warmupAccountKey {
		s.WarmupHandled, s.WarmupSentAt, s.WarmupConfirmEnd, s.WarmupConfirmRead, s.WarmupRetryAt = time.Time{}, time.Time{}, time.Time{}, time.Time{}, time.Time{}
		s.WarmupStatus = ""
		s.WarmupWindow = warmupWindowState{}
		s.WarmupWeekly = warmupWeeklyRecovery{}
		s.WarmupFirstReady = time.Time{}
	}
	if ledger != nil {
		ledger.restoreCycle(s, snap)
	}
	maxAge := min(cfg.MaxAge, 2*time.Minute)
	quotaReady := warmupQuotaReady(snap, cfg.WarmupModel, now, maxAge)
	if !quotaReady {
		s.WarmupFirstReady = time.Time{}
	} else if s.WarmupFirstReady.IsZero() {
		s.WarmupFirstReady = snap.ReadAt
	}
	s.WarmupCycle = s.WarmupWindow.observe(snap, now, maxAge)
	s.WarmupWeekly.observe(snap, now, maxAge, cfg.WarmupModel)
	s.WarmupRecovery = false
	if s.WarmupWindow.activeEnds.IsZero() && s.WarmupWeekly.waiting(now) && !s.WarmupWindow.activeRead.After(s.WarmupWeekly.blockedUntil) {
		s.WarmupCycle = s.WarmupWeekly.cycle(s.WarmupWindow, now)
		s.WarmupRecovery = !s.WarmupCycle.IsZero()
	}
	if s.WarmupStatus == "quota_blocked" && quotaReady {
		s.WarmupStatus = ""
	}
	if snap.confirmedFree() {
		s.WarmupCycle = time.Time{}
		s.WarmupStatus = ""
		return
	}
	if !s.WarmupCycle.IsZero() && s.WarmupHandled.Before(s.WarmupCycle) && !now.Before(s.WarmupRetryAt) {
		if !quotaReady {
			s.WarmupStatus = "quota_blocked"
		} else if s.WarmupFirstReady.IsZero() || s.WarmupWindow.idlePairStart.Before(s.WarmupFirstReady) {
			s.WarmupStatus = "awaiting_idle"
		} else {
			s.WarmupStatus = "pending"
		}
	}
	if s.WarmupSentAt.IsZero() || s.WarmupStatus == "confirmed" || s.WarmupStatus == "refused" {
		return
	}
	confirmFor := warmupMaxLateness
	if s.WarmupStatus == "checking" {
		confirmFor = warmupRetryExpires
	}
	if now.Sub(s.WarmupSentAt) > confirmFor {
		if s.WarmupStatus == "checking" || s.WarmupStatus == "sent" {
			s.WarmupStatus = "not_confirmed"
		}
		s.WarmupSentAt, s.WarmupConfirmEnd, s.WarmupConfirmRead = time.Time{}, time.Time{}, time.Time{}
		return
	}
	five := snap.FiveHour
	if !snap.ReadAt.After(s.WarmupSentAt) || !snap.warmupFiveHourReported || !snap.warmupAbsoluteReset || five == nil || five.Utilization == nil || five.ResetsAt == nil {
		return
	}
	end := *five.ResetsAt
	if end.Before(s.WarmupSentAt.Add(warmupWindow-time.Minute)) || end.After(s.WarmupSentAt.Add(warmupWindow+time.Minute)) {
		if s.WarmupWindow.activeRead.After(s.WarmupSentAt) {
			s.WarmupStatus = "window_active"
			s.WarmupSentAt, s.WarmupConfirmEnd, s.WarmupConfirmRead = time.Time{}, time.Time{}, time.Time{}
		}
		return
	}
	if !s.WarmupConfirmEnd.IsZero() && warmupClose(end.Sub(s.WarmupConfirmEnd), warmupResetJitter) {
		if snap.ReadAt.Sub(s.WarmupConfirmRead) < warmupMinSample {
			return
		}
		// A tiny probe can round to zero utilization. Two stable absolute
		// observations after dispatch distinguish it from a sliding idle timer.
		s.WarmupWindow.activeEnds, s.WarmupWindow.activeRead = end, snap.ReadAt
		s.WarmupWindow.breakIdleEvidence()
		s.WarmupStatus = "confirmed"
	} else {
		s.WarmupConfirmEnd, s.WarmupConfirmRead = end, snap.ReadAt
	}
}
