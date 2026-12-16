package main

import "time"

const (
	warmupWindow       = 5 * time.Hour
	warmupResetGrace   = 30 * time.Second
	warmupMinSample    = 45 * time.Second
	warmupResetJitter  = 5 * time.Second
	warmupIdleSlack    = 90 * time.Second
	warmupMaxLateness  = 10 * time.Minute
	warmupRetryDelay   = 10 * time.Minute
	warmupRetryExpires = 20 * time.Minute
)

type warmupWindowState struct {
	key           string
	lastRead      time.Time
	activeEnds    time.Time
	sampleRead    time.Time
	sampleEnds    time.Time
	idleSince     time.Time
	idlePairStart time.Time
	activeRead    time.Time
}

// Two sliding readings prove idle. A saved deadline identifies an earlier
// active window, but never overrides current quota evidence.
func (w *warmupWindowState) observe(s quotaSnapshot, now time.Time, maxAge time.Duration) time.Time {
	if s.warmupAccountKey == "" || s.warmupAccountKey != w.key {
		*w = warmupWindowState{key: s.warmupAccountKey}
	}
	if w.key == "" || s.Provider != "codex" || !s.ReadAt.After(w.lastRead) {
		return time.Time{}
	}
	if !warmupFresh(s, now, maxAge) {
		w.breakIdleEvidence()
		return time.Time{}
	}
	w.lastRead = s.ReadAt
	five := s.FiveHour
	if !s.warmupFiveHourReported || !s.warmupAbsoluteReset || five == nil || five.Utilization == nil || five.ResetsAt == nil {
		w.breakIdleEvidence()
		return time.Time{}
	}
	ends := *five.ResetsAt
	remaining := ends.Sub(s.ReadAt)
	if *five.Utilization > 0 && remaining > 0 && remaining <= warmupWindow+warmupResetJitter {
		// Preserve the original cycle key across small timestamp jitter, but
		// learn a new active boundary as soon as actual usage shows up.
		if w.activeEnds.IsZero() || !w.activeEnds.After(s.ReadAt) || !warmupClose(ends.Sub(w.activeEnds), warmupResetJitter) {
			w.activeEnds = ends
		}
		w.activeRead = s.ReadAt
		w.breakIdleEvidence()
		return time.Time{}
	}
	if *five.Utilization != 0 || remaining <= 0 || remaining > warmupWindow+warmupIdleSlack {
		w.breakIdleEvidence()
		return time.Time{}
	}
	elapsed, drift := s.ReadAt.Sub(w.sampleRead), ends.Sub(w.sampleEnds)
	if w.sampleRead.IsZero() || elapsed >= maxAge {
		w.breakIdleEvidence()
		w.sampleRead, w.sampleEnds = s.ReadAt, ends
		return time.Time{}
	}
	looksIdle := warmupClose(w.sampleEnds.Sub(w.sampleRead)-warmupWindow, warmupIdleSlack) &&
		warmupClose(remaining-warmupWindow, warmupIdleSlack) && drift > 0 && warmupClose(drift-elapsed, warmupResetJitter)
	if !looksIdle {
		w.idleSince, w.idlePairStart = time.Time{}, time.Time{}
	}
	if elapsed >= warmupMinSample {
		if looksIdle {
			w.idlePairStart = w.sampleRead
			if w.idleSince.IsZero() {
				w.idleSince = w.sampleRead
			}
		}
		if !looksIdle && remaining <= warmupWindow+warmupResetJitter && warmupClose(drift, warmupResetJitter) {
			w.activeRead = s.ReadAt
			// A window can be active even when its usage rounds to zero.
			w.activeEnds = ends
		}
		w.sampleRead, w.sampleEnds = s.ReadAt, ends
	}
	if w.idleSince.IsZero() {
		return time.Time{}
	}
	if !w.activeEnds.IsZero() && !w.idlePairStart.Before(w.activeEnds.Add(warmupResetGrace)) {
		return w.activeEnds
	}
	return w.idleSince
}

// A failed read breaks the two-sample idle proof, not the known active cycle.
func (w *warmupWindowState) breakIdleEvidence() {
	w.sampleRead, w.sampleEnds, w.idleSince, w.idlePairStart = time.Time{}, time.Time{}, time.Time{}, time.Time{}
}

func warmupFresh(s quotaSnapshot, now time.Time, maxAge time.Duration) bool {
	return !s.ReadAt.IsZero() && !now.Before(s.ReadAt) && now.Sub(s.ReadAt) < maxAge
}

func warmupClose(delta, tolerance time.Duration) bool {
	return delta >= -tolerance && delta <= tolerance
}

func warmupQuotaReady(s quotaSnapshot, model string, now time.Time, maxAge time.Duration) bool {
	return s.Provider == "codex" && !s.confirmedFree() && s.warmupAccountKey != "" && s.warmupFiveHourReported &&
		s.warmupAbsoluteReset && s.warmupProviderAllows &&
		s.FiveHour != nil && s.FiveHour.Utilization != nil && *s.FiveHour.Utilization == 0 &&
		s.Weekly.Utilization != nil && s.Weekly.ResetsAt != nil && model != "" &&
		s.availability(model, now, maxAge) == "ready"
}
