package main

import (
	"encoding/json"
	"io"
	"math"
	"os"
	"time"
)

const (
	localGrace  = 3 * time.Minute
	evidenceTTL = 15 * time.Minute
	profileFile = "smart-profiles.json"
)

// Only historical rates and sample counts survive a reload. They cannot
// authorize a prediction without new, independent evidence in this window.
type hourProfile struct {
	Rate float64 `json:"rate"`
	Last int64   `json:"last"`
	Days int     `json:"days"`
}
type memberProfile struct {
	Hours   [2][24]hourProfile `json:"hours"`
	Plan    string             `json:"plan"`
	Updated int64              `json:"updated"`
}

func (e *engine) loadProfiles() {
	if e.manual.root == nil {
		return
	}
	if _, err := e.manual.root.Lstat(profileFile); os.IsNotExist(err) {
		return
	}
	f, err := openWarmupRegular(e.manual.root, profileFile)
	if err == nil {
		defer f.Close()
		const limit = 8 << 20
		data, err := io.ReadAll(io.LimitReader(f, limit+1))
		var records map[string]*memberProfile
		if err == nil && len(data) <= limit && json.Unmarshal(data, &records) == nil && records != nil && len(records) <= monitorAccountLimit {
			for k, p := range records {
				if !validWarmupKey(k) || p == nil || p.Updated > e.now().Unix() || p.Updated < e.now().Add(-14*24*time.Hour).Unix() {
					delete(records, k)
				}
			}
			e.profiles = records
			return
		}
	}
	e.observations.incident("codex", "", "smart", "profile_read_failed", e.now())
}

// Only the sequential quota worker touches profiles. Reuse the exclusive
// private state directory lock; never do disk work under the scheduler lock.
func (e *engine) saveProfiles() {
	if e.manual.root == nil || !e.dirtyProfiles {
		return
	}
	data, err := json.Marshal(e.profiles)
	if err != nil || len(data) > 8<<20 || writePrivateState(e.manual.root, profileFile, data) != nil {
		e.observations.incident("codex", "", "smart", "profile_write_failed", e.now())
		return
	}
	e.dirtyProfiles = false
	e.savedProfiles = e.now()
}

func (e *engine) profile(q *quotaSnapshot) *memberProfile {
	key := q.warmupAccountKey
	if !validWarmupKey(key) {
		return nil
	}
	if e.profiles == nil {
		e.profiles = make(map[string]*memberProfile)
	}
	p := e.profiles[key]
	plan := monitorPlan(q.PlanType)
	if p == nil || p.Plan != plan {
		if len(e.profiles) >= monitorAccountLimit {
			return nil
		}
		p = &memberProfile{Plan: plan}
		e.profiles[key] = p
	}
	return p
}

type consumption struct {
	fast, medium, slow   float64 // percentage points/hour
	samples, drops       int
	points, minutes      float64
	lastDrop, lastSample time.Time
	prior                float64
}

func smooth(old, v, minutes, scale float64) float64 {
	return old + (v-old)*(-math.Expm1(-minutes/scale))
}

func (c *consumption) observe(now time.Time, elapsed time.Duration, delta float64, profile *memberProfile, window int) {
	if now.Sub(c.lastSample) >= evidenceTTL || (!c.lastDrop.IsZero() && now.Sub(c.lastDrop) >= evidenceTTL) {
		*c = consumption{}
	}
	rate := delta / elapsed.Hours()
	// A single large jump must not be extrapolated indefinitely. Include
	// quiet intervals, but never treat unknown or local work as zero usage.
	if c.samples == 0 {
		c.fast, c.medium, c.slow = rate, rate, rate
	} else {
		c.fast = smooth(c.fast, rate, elapsed.Minutes(), 5)
		c.medium = smooth(c.medium, rate, elapsed.Minutes(), 15)
		c.slow = smooth(c.slow, rate, elapsed.Minutes(), 60)
	}
	if c.samples < 5 {
		// Start each filter from the same short sample mean instead of
		// allowing one initial spike to dominate a full hour.
		if c.samples > 0 {
			mean := (c.points + delta) / (c.minutes + elapsed.Minutes()) * 60
			c.fast, c.medium, c.slow = mean, mean, mean
		}
	}
	c.minutes += elapsed.Minutes()
	c.samples++
	c.lastSample = now
	if delta > 0 {
		c.drops++
		c.points += delta
		c.lastDrop = now
	}
	if profile != nil {
		h := &profile.Hours[window][now.UTC().Hour()]
		if h.Last <= 0 || h.Last > now.Unix() || now.Unix()-h.Last > 14*86400 || h.Rate < 0 || h.Rate > 12000 {
			*h = hourProfile{Rate: rate}
		}
		if h.Last/86400 != now.Unix()/86400 {
			h.Days++
		}
		h.Rate = smooth(h.Rate, rate, elapsed.Minutes(), 60)
		h.Last = now.Unix()
		profile.Updated = h.Last
		if h.Days >= 3 {
			c.prior = h.Rate
		}
	}
}

func (c consumption) prediction(now time.Time) (float64, string) {
	age := now.Sub(c.lastDrop)
	if c.drops < 2 || c.points < 3 || age < 0 || age >= evidenceTTL {
		return 0, "low"
	}
	v := .55*c.fast + .3*c.medium + .15*c.slow
	if c.prior > 0 {
		v = .9*v + .1*min(2*v, c.prior)
	}
	confidence := "medium"
	if c.drops >= 4 && c.samples >= 5 && math.Abs(c.fast-c.medium) < max(1, v*.5) {
		confidence = "high"
	}
	if age > 5*time.Minute {
		v *= float64(evidenceTTL-age) / float64(10*time.Minute)
		confidence = "medium"
	}
	return v, confidence
}

type memberLearning struct {
	activity        hostActivity
	local, baseline time.Time
	calls, tokens   float64
	windows         [2]consumption
	// Estimated points per completed request and its typical token size.
	cost, size [2]float64
	// Busy-interval estimates are limited to the exact window and expire.
	capacityCost, capacityCalls [2]float64
	capacityEnd                 [2]int64
	capacityAt                  [2]time.Time
}

func readings(q *quotaSnapshot) [2]*quotaReading {
	return [2]*quotaReading{q.recoveryFive, q.recoveryWeek}
}

// Called after both quota and the host's member-bound activity have been
// sampled. A poll racing dispatch becomes a dirty interval, not a clean one.
func (e *engine) learn(s *accountState, prev accountState, reply routingReply, started time.Time) {
	q, old := s.Snapshot, prev.Snapshot
	l := &s.learning
	a := reply.Activity
	if q == nil || s.LastError != "" || !s.routingConfirmed || a == nil || a.Epoch == "" || a.Active < 0 || q.ambiguous || !validWarmupKey(q.warmupAccountKey) || q.confirmedFree() || !q.warmupProviderAllows || e.resetBusy[q.warmupAccountKey] || s.RoutingStatus != "" || (q.recoveryFive == nil && q.recoveryWeek == nil) {
		*l = memberLearning{}
		return
	}
	elapsed := q.ReadAt.Sub(l.baseline)
	if old == nil || old.warmupAccountKey != q.warmupAccountKey || old.tokenDigest != q.tokenDigest || old.PlanType != q.PlanType || l.activity.Epoch != a.Epoch || l.activity.Sequence > a.Sequence || !old.ReadAt.Equal(l.baseline) || elapsed < 20*time.Second || elapsed > min(e.cfg.MaxAge, 3*time.Minute) {
		*l = memberLearning{activity: *a, baseline: q.ReadAt, local: q.ReadAt}
		return
	}
	completedBeforePoll := !started.Before(l.local)
	busy := a.Active != 0 || l.activity.Active != 0 || a.Sequence != l.activity.Sequence
	if busy {
		l.local = q.ReadAt
	}
	clean := !busy && started.Sub(l.local) >= localGrace && old.ReadAt.Sub(l.local) >= localGrace
	before := readings(old)
	for i, w := range readings(q) {
		b := before[i]
		c := &l.windows[i]
		if w == nil || b == nil || w.End != b.End || w.End <= q.ReadAt.Unix() || w.Used < b.Used || w.Used >= 100 {
			*c = consumption{}
			l.capacityCost[i], l.capacityCalls[i], l.capacityEnd[i], l.capacityAt[i] = 0, 0, 0, time.Time{}
			continue
		}
		delta := w.Used - b.Used
		if busy && l.calls > 0 && l.tokens > 0 && delta > 0 && completedBeforePoll {
			// The quota delta may include other traffic; it is an upper
			// estimate for these completed calls, not an outside-use sample.
			cost := min(10, delta/l.calls)
			if l.capacityEnd[i] != w.End || l.capacityCost[i] <= 0 || q.ReadAt.Sub(l.capacityAt[i]) >= evidenceTTL {
				l.capacityCost[i], l.capacityCalls[i] = cost, l.calls
			} else {
				weight := min(100, l.capacityCalls[i])
				l.capacityCost[i] = (l.capacityCost[i]*weight + cost*l.calls) / (weight + l.calls)
				l.capacityCalls[i] = weight + l.calls
			}
			l.capacityEnd[i], l.capacityAt[i] = w.End, q.ReadAt
		}
		if clean && l.calls == 0 {
			c.observe(q.ReadAt, elapsed, delta, e.profile(q), i)
			e.dirtyProfiles = true
		} else if l.calls > 0 && l.tokens > 0 && delta > 0 && busy && a.Active == 0 && a.Sequence > l.activity.Sequence && c.drops == 0 {
			// This is a conservative reservation estimate, never evidence
			// of outside use. Avoid calibrating on known contested intervals.
			cost := min(10, delta/l.calls)
			size := l.tokens / l.calls
			if l.cost[i] == 0 {
				l.cost[i], l.size[i] = cost, size
			} else {
				l.cost[i] = .8*l.cost[i] + .2*cost
				l.size[i] = .8*l.size[i] + .2*size
			}
		}
	}
	l.activity = *a
	l.baseline = q.ReadAt
	l.calls, l.tokens = 0, 0
}

type smartView struct {
	Status     string     `json:"status"`
	Rate       float64    `json:"rate,omitempty"`
	Window     string     `json:"window,omitempty"`
	Exhaustion *time.Time `json:"exhaustion_at,omitempty"`
	Confidence string     `json:"confidence,omitempty"`
	Reserved   int        `json:"reserved,omitempty"`
}

func (s accountState) view(now time.Time, maxAge time.Duration) smartView {
	l, q := s.learning, s.Snapshot
	if l.activity.Epoch == "" || q == nil || !warmupFresh(*q, now, min(maxAge, 2*time.Minute)) || q.availability("", now, maxAge) != "ready" || s.LastError != "" || !l.baseline.Equal(q.ReadAt) {
		return smartView{Status: "unavailable"}
	}
	v := smartView{Status: "learning"}
	soonest := math.Inf(1)
	// A faster window that resets before depletion must not hide a real
	// exhaustion forecast for the other window.
	quiet := true
	for i, w := range readings(q) {
		if w == nil || w.End <= now.Unix() {
			continue
		}
		c := l.windows[i]
		rate, confidence := c.prediction(now)
		if rate <= 0 {
			if c.samples < 2 || now.Sub(c.lastSample) >= 3*time.Minute || now.Sub(c.lastDrop) < evidenceTTL {
				quiet = false
			}
			continue
		}
		hours := (100 - w.Used) / rate
		depletes := hours < time.Unix(w.End, 0).Sub(q.ReadAt).Hours()
		if v.Exhaustion != nil && !depletes {
			continue
		}
		if depletes == (v.Exhaustion != nil) && hours >= soonest {
			continue
		}
		soonest = hours
		v = smartView{Status: "observed", Rate: rate, Window: [2]string{"5h", "weekly"}[i], Confidence: confidence}
		if depletes {
			end := q.ReadAt.Add(time.Duration(hours * float64(time.Hour)))
			if end.After(now) {
				v.Exhaustion = &end
			}
		}
	}
	if quiet && v.Status == "learning" {
		v.Status = "quiet"
	}
	return v
}
