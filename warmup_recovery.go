package main

import "time"

// A weekly reset can reopen an account without giving an idle five-hour timer
// a new cycle ID. Keep the provider's old weekly boundary as the durable ID.
type warmupWeeklyRecovery struct {
	blockedUntil time.Time
	readyRead    time.Time
}

func (r *warmupWeeklyRecovery) observe(s quotaSnapshot, now time.Time, maxAge time.Duration, model string) {
	if !warmupFresh(s, now, maxAge) || s.confirmedFree() || s.warmupAccountKey == "" {
		*r = warmupWeeklyRecovery{}
		return
	}
	w := s.weeklyPriorityWindow // Only an explicitly reported standard seven-day window.
	if w == nil || w.ResetsAt == nil || w.Utilization == nil {
		*r = warmupWeeklyRecovery{}
		return
	}
	if *w.Utilization >= 100 {
		r.readyRead = time.Time{}
		if w.ResetsAt.After(s.ReadAt) {
			// Keep the latest exhausted observation, but never treat it as ready.
			*r = warmupWeeklyRecovery{blockedUntil: *w.ResetsAt}
		}
		return
	}
	if r.blockedUntil.IsZero() {
		return
	}
	if now.Sub(r.blockedUntil) > warmupMaxLateness || s.ReadAt.Before(r.blockedUntil) ||
		!w.ResetsAt.After(r.blockedUntil.Add(24*time.Hour)) {
		*r = warmupWeeklyRecovery{} // Quota changed without a confirmed rollover.
		return
	}
	if !warmupQuotaReady(s, model, now, maxAge) {
		r.readyRead = time.Time{}
		return
	}
	if r.readyRead.IsZero() {
		r.readyRead = s.ReadAt
	}
}

func (r warmupWeeklyRecovery) waiting(now time.Time) bool {
	return !r.readyRead.IsZero() && !now.Before(r.blockedUntil) && now.Sub(r.blockedUntil) <= warmupMaxLateness
}

func (r warmupWeeklyRecovery) cycle(w warmupWindowState, now time.Time) time.Time {
	if !r.waiting(now) || w.idlePairStart.Before(r.readyRead) ||
		w.activeRead.After(r.blockedUntil) || w.activeEnds.After(now) {
		return time.Time{}
	}
	return r.blockedUntil
}
