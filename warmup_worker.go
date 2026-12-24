package main

import (
	"context"
	"sort"
	"time"
)

const warmupSendGap = 3 * time.Second
const warmupCheckWarningThreshold = 3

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
	first, expires        time.Time
	retry                 bool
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
		candidates := w.candidates(e)
		for _, c := range candidates {
			if ctx.Err() != nil {
				return
			}
			taken, usable := w.process(ctx, e, c)
			if !usable {
				return
			}
			if taken {
				break
			}
		}
		if len(candidates) > 0 {
			w.next = e.now().Add(warmupSendGap)
		}
	}
}

func (w *warmupWorker) process(ctx context.Context, e *engine, c warmupCandidate) (sent, usable bool) {
	model := e.cfg.WarmupModel
	if !w.stillReady(e, c) {
		return false, true
	}
	check, cancel := context.WithTimeout(ctx, e.cfg.RequestTimeout)
	reason, retryAt, err := w.cpa.eligible(check, warmupPinnedAccount{c.id, c.index}, model, e.now())
	cancel()
	cred := credential{}
	if err == nil && reason == "" {
		cred, reason = e.warmupCredential(c)
	}
	if ctx.Err() != nil {
		return false, true
	}
	if err != nil {
		e.deferWarmup(c, "cpa_unavailable")
		return false, true
	}
	if reason != "" {
		e.deferWarmupUntil(c, reason, retryAt)
		return false, true
	}
	if ctx.Err() != nil || !w.stillReady(e, c) {
		return false, true
	}
	// Bound the entire handoff, not just transport. Starting our monotonic
	// deadline before acquire keeps it no later than the host's grant.
	probe, stop := context.WithTimeout(ctx, warmupPriorityLimit)
	defer stop()
	status, grant := w.cpa.acquire(probe, c, cred, model)
	if status == "busy" {
		e.deferWarmup(c, "traffic_in_flight")
		return false, true // A busy member must not stop the scan for B.
	}
	if status != "granted" || grant == "" {
		e.deferWarmup(c, "cpa_unavailable")
		return false, true
	}
	release := false
	finish := func() {
		if release {
			return
		}
		release = true
		// Cancellation of the caller must not prevent a timely release. An
		// unreachable host still expires the grant on its own deadline.
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 250*time.Millisecond)
		defer cancel()
		w.cpa.handoff(releaseCtx, warmupHandoffRequest{Action: "release", Grant: grant})
	}
	defer finish()
	undo, err := w.ledger.reserve(c, e.now())
	if err != nil {
		e.pauseWarmup()
		return false, false
	}
	if undo == nil {
		return false, true
	}
	unsent := func() (bool, bool) {
		finish()
		// Transport was never called. Restore the claim outside engine.mu.
		if err := undo(); err != nil {
			e.pauseWarmup()
			return false, false
		}
		return false, true
	}
	if !e.prepareWarmupDispatch(probe, c, cred) {
		return unsent()
	}
	outcome, sent, attemptedAt := func() (string, bool, time.Time) {
		defer func() {
			e.finishWarmupDispatch(c)
			stop()
			finish() // Release CPA before the rollback or later journal writes.
		}()
		if !e.warmupDispatchStillReady(probe, c, cred) {
			return "", false, time.Time{}
		}
		if commit, _ := w.cpa.handoff(probe, warmupHandoffRequest{Action: "commit", Grant: grant}); commit != "ready" {
			e.deferWarmup(c, "cpa_unavailable")
			return "", false, time.Time{}
		}
		attemptedAt, ready := e.beginWarmupDispatch(probe, c, cred)
		if !ready {
			return "", false, time.Time{}
		}
		// A panic here skips the undo: it is not proof of an unsent request.
		outcome, sent := w.probe.send(probe, cred, model)
		return outcome, sent, attemptedAt
	}()
	if !sent && outcome != "refused" {
		return unsent() // cancelled or blocked before transport
	}
	// Keep the journal claim for a local refusal, as before, so a persistent
	// configuration error does not take a new CPA grant every minute.
	if outcome == "unknown" {
		outcome = "not_confirmed"
		if !c.retry && ctx.Err() == nil {
			r := w.ledger.record(c.key)
			r.AttemptedAt = attemptedAt.Unix()
			r.RetryPending = true
			if err := w.ledger.put(c.key, r); err != nil {
				e.pauseWarmup()
				return true, false
			}
			outcome = "checking"
		}
	}
	e.setWarmupResult(c, outcome)
	if outcome == "sent" {
		e.wakeWarmupQuota(c)
	}
	return true, true
}

// Read once after an accepted reply; the normal poller supplies later
// confirmation samples. Never do a second inference to check a reply.
func (e *engine) wakeWarmupQuota(c warmupCandidate) {
	e.mu.Lock()
	s, ok := e.states[c.id]
	if !ok || s.Index != c.index || s.Snapshot == nil || s.Snapshot.warmupAccountKey != c.key || s.LastError != "" || s.WarmupStatus != "sent" {
		e.mu.Unlock()
		return
	}
	s.NextRefresh = time.Time{}
	e.states[c.id] = s
	e.mu.Unlock()
	select {
	case e.quotaWake <- struct{}{}:
	default:
	}
}

func (e *engine) pauseWarmup() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.warmupError = "state_unavailable"
}

// Save only durable active evidence, never idle samples. One batched write per
// wakeup, not one fsync per account. The worker is the sole journal writer.
func (w *warmupWorker) saveCycles(e *engine) error {
	changes := make(map[string]warmupRecord)
	now := e.now()
	e.mu.RLock()
	for _, s := range e.states {
		a := s.WarmupWindow
		if s.Snapshot == nil || s.Snapshot.confirmedFree() || a.key == "" || a.key != s.Snapshot.warmupAccountKey {
			continue
		}
		r := w.ledger.record(a.key)
		if pending, ok := changes[a.key]; ok {
			r = pending
		}
		if a.activeRead.Unix() > r.ActiveRead && a.activeEnds.Unix() > a.activeRead.Unix() &&
			(a.activeEnds.Unix() != r.ActiveEnd || r.ActiveRead <= r.AttemptedAt && a.activeRead.Unix() > r.AttemptedAt) {
			r.ActiveRead, r.ActiveEnd = a.activeRead.Unix(), a.activeEnds.Unix()
			if r.ActiveRead > r.AttemptedAt {
				r.RetryPending = false
			}
			changes[a.key] = r
		}
		if r.RetryPending && !now.Before(time.Unix(r.AttemptedAt, 0).Add(warmupRetryExpires)) {
			r.RetryPending = false
			changes[a.key] = r
		}
	}
	e.mu.RUnlock()
	return w.ledger.update(changes)
}

func (w *warmupWorker) candidates(e *engine) []warmupCandidate {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if !e.cfg.WarmupEnabled || e.failed.Load() || e.listErr != "" || e.warmupError != "" {
		return nil
	}
	now := e.now()
	var result []warmupCandidate
	for id, s := range e.states {
		if !warmupAccountReady(s, now, e.cfg) {
			continue
		}
		key := s.Snapshot.warmupAccountKey
		r := w.ledger.record(key)
		c := warmupCandidate{id: id, index: s.Index, stamp: s.Stamp, key: key, cycle: s.WarmupCycle, first: s.WarmupWindow.idlePairStart}
		if r.retryReady(c.first, now) {
			c.retry = true
			c.cycle = time.Unix(r.Claim, 0)
			c.expires = time.Unix(r.AttemptedAt, 0).Add(warmupRetryExpires)
		} else if !r.available() || c.cycle.Unix() <= r.Claim {
			continue
		}
		result = append(result, c)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].cycle.Equal(result[j].cycle) {
			return result[i].id < result[j].id
		}
		return result[i].cycle.Before(result[j].cycle)
	})
	return result
}

func (w *warmupWorker) stillReady(e *engine, c warmupCandidate) bool {
	r := w.ledger.record(c.key)
	if c.retry {
		if r.Claim != c.cycle.Unix() || !r.retryReady(c.first, e.now()) {
			return false
		}
	} else if !r.available() || c.cycle.Unix() <= r.Claim {
		return false
	}
	return e.warmupStillReady(c)
}

func (e *engine) warmupStillReady(c warmupCandidate) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	_, ready := e.warmupReadyStateLocked(c, e.now())
	return ready
}

func (e *engine) warmupReadyStateLocked(c warmupCandidate, now time.Time) (accountState, bool) {
	s, ok := e.states[c.id]
	if !ok || !e.cfg.WarmupEnabled || e.failed.Load() || e.listErr != "" || e.warmupError != "" || e.resetBusy[c.key] ||
		s.resetConfirmation != nil || s.Index != c.index || s.Stamp != c.stamp ||
		c.retry && !now.Before(c.expires) || !warmupAccountReady(s, now, e.cfg) || s.Snapshot.warmupAccountKey != c.key || !s.WarmupWindow.idlePairStart.Equal(c.first) ||
		(!c.retry && !s.WarmupCycle.Equal(c.cycle)) {
		return s, false
	}
	return s, e.uniquePriorityLocked(c.id, s)
}

func warmupAccountReady(s accountState, now time.Time, cfg config) bool {
	first := s.WarmupWindow.idlePairStart
	age := min(cfg.MaxAge, 2*time.Minute)
	return s.Snapshot != nil && s.LastError == "" && !s.WarmupCycle.IsZero() && !now.Before(s.WarmupCycle) &&
		!s.WarmupFirstReady.IsZero() && !first.Before(s.WarmupFirstReady) && now.Sub(first) < age &&
		s.Snapshot.ReadAt.Sub(first) >= warmupMinSample && !now.Before(s.WarmupRetryAt) &&
		warmupQuotaReady(*s.Snapshot, cfg.WarmupModel, now, age)
}

func (e *engine) deferWarmup(c warmupCandidate, status string) {
	e.deferWarmupUntil(c, status, time.Time{})
}

func (e *engine) deferWarmupUntil(c warmupCandidate, status string, retryAt time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	s, ok := e.states[c.id]
	if !ok || s.Index != c.index || s.Stamp != c.stamp || (!c.retry && !s.WarmupCycle.Equal(c.cycle)) {
		return
	}
	if status == "cpa_unavailable" {
		s.warmupCheckFailures = min(s.warmupCheckFailures+1, warmupCheckWarningThreshold)
	} else {
		s.warmupCheckFailures = 0
	}
	s.WarmupStatus = status
	s.WarmupCooldown = retryAt
	delay := time.Minute
	if status == "traffic_in_flight" {
		delay = warmupSendGap
	}
	s.WarmupRetryAt = e.now().Add(delay)
	e.states[c.id] = s
}

func (e *engine) setWarmupResult(c warmupCandidate, status string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	s, ok := e.states[c.id]
	if !ok || s.Index != c.index || (s.Snapshot != nil && s.Snapshot.warmupAccountKey != c.key) || (s.Snapshot == nil && s.WarmupWindow.key != c.key) {
		return
	}
	s.warmupCheckFailures = 0
	s.WarmupHandled = c.cycle
	s.WarmupStatus = status
	s.WarmupCooldown = time.Time{}
	s.WarmupSentAt = e.now()
	s.WarmupConfirmEnd, s.WarmupConfirmRead = time.Time{}, time.Time{}
	e.states[c.id] = s
}

func (s *accountState) carryWarmupAcrossCredentialWrite(previous accountState) {
	// The cache and reset detector still reset; keep only attribution for a
	// completed/uncertain send. A fresh quota read must match this account key.
	s.WarmupWindow.key = previous.WarmupWindow.key
	s.WarmupWindow.activeRead = previous.WarmupWindow.activeRead
	s.WarmupWindow.activeEnds = previous.WarmupWindow.activeEnds
	s.WarmupHandled = previous.WarmupHandled
	s.WarmupSentAt = previous.WarmupSentAt
	s.WarmupConfirmEnd = previous.WarmupConfirmEnd
	s.WarmupConfirmRead = previous.WarmupConfirmRead
	if previous.WarmupStatus != "cpa_unavailable" {
		s.WarmupStatus = previous.WarmupStatus
	}
	s.WarmupCooldown = previous.WarmupCooldown
}

func (s *accountState) observeWarmup(snap quotaSnapshot, now time.Time, cfg config) {
	s.observeWarmupWithLedger(snap, now, cfg, nil)
}

func (s *accountState) observeWarmupWithLedger(snap quotaSnapshot, now time.Time, cfg config, ledger *warmupLedger) {
	if s.WarmupWindow.key != "" && s.WarmupWindow.key != snap.warmupAccountKey {
		s.WarmupHandled, s.WarmupSentAt, s.WarmupConfirmEnd, s.WarmupConfirmRead, s.WarmupRetryAt = time.Time{}, time.Time{}, time.Time{}, time.Time{}, time.Time{}
		s.WarmupStatus = ""
		s.WarmupCooldown = time.Time{}
		s.WarmupWindow = warmupWindowState{}
		s.WarmupFirstReady = time.Time{}
	}
	var r warmupRecord
	if ledger != nil {
		r = ledger.record(snap.warmupAccountKey)
		if r.ActiveRead > 0 && r.ActiveRead > s.WarmupWindow.activeRead.Unix() && r.ActiveRead < snap.ReadAt.Unix() {
			s.WarmupWindow.key = snap.warmupAccountKey
			s.WarmupWindow.activeRead = time.Unix(r.ActiveRead, 0)
			s.WarmupWindow.activeEnds = time.Unix(r.ActiveEnd, 0)
		}
	}
	maxAge := min(cfg.MaxAge, 2*time.Minute)
	quotaReady := warmupQuotaReady(snap, cfg.WarmupModel, now, maxAge)
	if !quotaReady {
		s.WarmupFirstReady = time.Time{}
	} else if s.WarmupFirstReady.IsZero() {
		s.WarmupFirstReady = snap.ReadAt
	}
	s.WarmupCycle = s.WarmupWindow.observe(snap, now, maxAge)
	if !quotaReady || s.WarmupCycle.IsZero() {
		s.warmupCheckFailures = 0
		if s.WarmupStatus == "cpa_unavailable" {
			s.WarmupStatus = ""
		}
	}
	if s.WarmupWindow.activeRead.Equal(snap.ReadAt) && s.WarmupSentAt.IsZero() {
		s.WarmupStatus = ""
		s.WarmupCooldown, s.WarmupRetryAt = time.Time{}, time.Time{}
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
		} else if !r.available() {
			if r.RetryPending {
				s.WarmupStatus = "checking"
			} else if s.WarmupSentAt.IsZero() {
				s.WarmupStatus = "already_attempted"
			}
		} else if s.WarmupStatus != "cpa_unavailable" && (s.WarmupStatus != "account_cooldown" || !s.WarmupCooldown.After(now)) {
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
