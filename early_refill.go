package main

import (
	"math"
	"time"
)

const (
	earlyRefillDrop      = 20 // percentage points
	earlyRefillLow       = 5  // percent used
	earlyRefillMinGap    = 45 * time.Second
	earlyRefillMaxGap    = 3 * time.Minute
	earlyRefillClock     = 5 * time.Second
	earlyRefillFullSlack = 90 * time.Second
)

var refillWindows = [...]string{"five_hour", "weekly"}

var quotaWindowDurations = [...]time.Duration{5 * time.Hour, 7 * 24 * time.Hour}

// Kept in memory only: a reload starts again with a new baseline.
type earlyRefillWatch struct {
	member, digest, plan string
	resetRevision        uint64
	credits              int
	hasCredits           bool
	windows              [2]earlyRefillWindow
}

type earlyRefillWindow struct {
	baseline    quotaBaseline
	anchor      int64
	trustedEnd  int64 // deadline at the last meaningful use
	trustedRead int64
	blocked     bool // a known reset or plan change rules out this anchor as early evidence
	first       earlyRefillSample
}

// quotaBaseline is one window's original deadline and high-water mark.
type quotaBaseline struct {
	end, read   int64
	used        float64
	reportedEnd int64
	drift       bool
}

type earlyRefillSample struct {
	read time.Time
	end  int64
	used float64
}

type earlyRefillEvent struct {
	before, after float64
}

func (w *earlyRefillWatch) breakPairs() {
	for i := range w.windows {
		w.windows[i].first = earlyRefillSample{}
	}
}

func (w *earlyRefillWatch) blockAnchors() {
	for i := range w.windows {
		w.windows[i].blocked = true
		w.windows[i].first = earlyRefillSample{}
	}
}

func (w *earlyRefillWindow) bind(old quotaBaseline) {
	if old.end != w.anchor {
		w.anchor, w.trustedEnd, w.trustedRead = old.end, old.reportedEnd, old.read
		w.blocked, w.first = false, earlyRefillSample{}
	}
}

// sample receives only distinct fetches, not copied snapshots or results of
// routing observations. The stored anchor is not moved by either candidate.
func (w *earlyRefillWindow) sample(old quotaBaseline, r *quotaReading, read time.Time, duration time.Duration) bool {
	first := w.first
	deadline := old.end
	if w.trustedEnd != 0 {
		deadline = min(deadline, w.trustedEnd)
	}
	if read.Unix() >= old.reportedEnd && old.reportedEnd != 0 {
		// An already elapsed report is not evidence of an early refill,
		// even if earlier jitter left the original anchor later.
		w.blocked = true
	}
	if w.blocked || read.Unix() >= deadline || r.Used > earlyRefillLow || r.End <= old.end+int64(earlyRefillFullSlack/time.Second) {
		w.first = earlyRefillSample{}
		return false
	}
	full := warmupClose(time.Unix(r.End, 0).Sub(read)-duration, earlyRefillFullSlack)
	if !first.read.IsZero() {
		gap := read.Sub(first.read)
		shift := time.Unix(r.End, 0).Sub(time.Unix(first.end, 0))
		fixed := warmupClose(shift, earlyRefillClock)
		sliding := first.used == 0 && r.Used == 0 && full && warmupClose(shift-gap, earlyRefillClock)
		if gap > 0 && gap <= earlyRefillMaxGap && old.used-r.Used >= earlyRefillDrop && r.Used >= first.used && (fixed || sliding) {
			// The second read can include a few points of new work,
			// but must still prove a substantial drop from the old high.
			if gap < earlyRefillMinGap {
				return false
			}
			w.first = earlyRefillSample{}
			return true
		}
	}
	w.first = earlyRefillSample{}
	// The new deadline implies a full window beginning after the last
	// trusted use, not a slightly adjusted deadline on the same cycle.
	if full && old.used-r.Used >= earlyRefillDrop && r.End-int64(duration/time.Second) >= w.trustedRead-int64(earlyRefillClock/time.Second) {
		w.first = earlyRefillSample{read: read, end: r.End, used: r.Used}
	}
	return false
}

func (w *earlyRefillWindow) observe(r *quotaReading, read int64, reset bool) {
	before := w.baseline
	if before.end == 0 || reset {
		before = quotaBaseline{end: r.End, used: r.Used}
	} else {
		before.drift = before.drift || r.End != before.reportedEnd
		before.used = max(before.used, r.Used)
	}
	before.read, before.reportedEnd = read, r.End
	w.baseline = before
}

func refillReadingValid(r *quotaReading, read, now time.Time, duration time.Duration) bool {
	return r != nil && !math.IsNaN(r.Used) && !math.IsInf(r.Used, 0) && r.Used >= 0 && r.Used <= 100 && !read.IsZero() && !read.After(now) && r.End > read.Unix() && r.End <= read.Add(duration+time.Hour).Unix()
}

// Keep the original deadline across jitter. A natural successor requires
// that boundary to have passed and a full-duration later deadline.
func (w quotaBaseline) naturalSuccessor(r *quotaReading, read int64, duration time.Duration) bool {
	if w.end == 0 || read < w.end || r.End < w.end+int64((duration-5*time.Minute)/time.Second) || r.Used > w.used || r.Used != 0 && !w.drift {
		return false
	}
	if r.Used == w.used && r.Used <= earlyRefillLow {
		oldRemaining := time.Duration(w.reportedEnd-w.read) * time.Second
		newRemaining := time.Duration(r.End-read) * time.Second
		if warmupClose(oldRemaining-duration, earlyRefillFullSlack) && warmupClose(newRemaining-duration, earlyRefillFullSlack) &&
			warmupClose(newRemaining-oldRemaining, earlyRefillClock) {
			// A sliding, near-empty deadline can pass our anchor without
			// the counter resetting. Keep the existing baseline.
			return false
		}
	}
	return true
}

// Called under engine.mu only on successful provider GETs.
func (e *engine) observeRefillQuotaLocked(id string, s *accountState, prev accountState, started, now time.Time) (events [2]earlyRefillEvent) {
	q := s.Snapshot
	key := s.usageKey()
	watch := &s.earlyRefill
	if q == nil || q.Provider != "codex" || !validWarmupKey(key) || q.tokenDigest == "" {
		*watch = earlyRefillWatch{}
		return events
	}
	planChanged := watch.member == key && watch.plan != q.PlanType
	manualReset := e.resetBusy[key] || prev.resetConfirmation != nil && prev.resetConfirmation.member == key ||
		watch.member == key && watch.resetRevision != s.resetRefresh
	if watch.member != key {
		*watch = earlyRefillWatch{member: key}
	} else if watch.digest != q.tokenDigest || planChanged {
		watch.breakPairs()
	}
	watch.digest, watch.plan, watch.resetRevision = q.tokenDigest, q.PlanType, s.resetRefresh
	if q.ResetCredits != nil {
		// A reduction could be an operator redemption. Missing credit
		// counts do not erase the last count for this verified member.
		manualReset = manualReset || (watch.hasCredits && *q.ResetCredits < watch.credits)
		watch.credits, watch.hasCredits = *q.ResetCredits, true
	}
	valid := !q.ambiguous && !q.confirmedFree() && s.RoutingStatus != "sign_in" && !q.ReadAt.Before(started) &&
		warmupFresh(*q, now, min(e.cfg.MaxAge, earlyRefillMaxGap))
	for i, r := range readings(q) {
		duration := quotaWindowDurations[i]
		w := &watch.windows[i]
		before := w.baseline
		w.bind(before)
		w.blocked = w.blocked || manualReset || planChanged
		if !valid || r == nil || q.ReadAt.Unix() <= before.read {
			w.first = earlyRefillSample{}
			continue
		}
		if r.End <= now.Unix() {
			w.blocked, w.first = true, earlyRefillSample{}
			continue
		}
		if !refillReadingValid(r, q.ReadAt, now, duration) {
			w.first = earlyRefillSample{}
			continue
		}
		reset := before.naturalSuccessor(r, q.ReadAt.Unix(), duration)
		if reset || !q.warmupProviderAllows || !w.first.read.IsZero() && started.Before(w.first.read) {
			w.first = earlyRefillSample{}
		}
		if !reset && q.warmupProviderAllows && w.sample(before, r, q.ReadAt, duration) && e.uniquePriorityLocked(id, *s) {
			events[i] = earlyRefillEvent{before: before.used, after: r.Used}
			reset = true
		}
		w.observe(r, q.ReadAt.Unix(), reset)
		w.bind(w.baseline)
		if r.Used > earlyRefillLow {
			w.trustedEnd, w.trustedRead = r.End, q.ReadAt.Unix()
		}
	}
	return events
}
