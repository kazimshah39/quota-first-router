package main

import (
	"math"
	"math/rand/v2"
	"sort"
	"time"
)

// Costs are estimates for an average incoming request, not exchange rates
// between tokens and subscription percentages. Never use them as exclusions.
func (l memberLearning) points(i int, typical float64) float64 {
	v := l.cost[i]
	if v <= 0 {
		return [2]float64{1, .1}[i]
	}
	if typical > 0 && l.size[i] > 0 {
		v *= min(2, max(.5, typical/l.size[i]))
	}
	return max(.001, v)
}

func realReset(s accountState) time.Time {
	var end time.Time
	q := s.Snapshot
	if q.FiveHour != nil && q.FiveHour.ResetsAt != nil && s.WarmupWindow.idleSince.IsZero() {
		end = *q.FiveHour.ResetsAt
	}
	if w := q.weeklyPriorityWindow; w != nil && w.ResetsAt != nil && (end.IsZero() || w.ResetsAt.Before(end)) {
		end = *w.ResetsAt
	}
	return end
}

func earlier(a, b time.Time) bool { return !a.IsZero() && (b.IsZero() || a.Before(b)) }

// Publish only against the exact immutable snapshot used for the forecast.
type projection struct {
	snapshot       *quotaSnapshot
	until          time.Time
	deadline       time.Time
	estimate       smartView
	horizonMinutes int
	// Expected additional served requests vs the worst first move.
	gain float64
}

type scenarioWindow struct {
	room, cost, perSlot float64
	reset               int
}
type option struct {
	id      string
	windows [2]scenarioWindow
	projection
}

func project(id string, s accountState, now time.Time, typical float64, reserved, completed, active int) option {
	q := s.Snapshot
	o := option{id: id, projection: projection{snapshot: q, until: q.ReadAt.Add(2 * time.Minute), deadline: realReset(s), estimate: s.view(now, 2*time.Minute)}}
	if end := o.estimate.Exhaustion; end != nil && earlier(*end, o.deadline) {
		o.deadline = *end
	}
	if !o.deadline.IsZero() {
		o.until = minTime(o.until, o.deadline)
	}
	for i, w := range readings(q) {
		if w == nil {
			continue
		}
		rate, _ := s.learning.windows[i].prediction(now)
		left := 100 - w.Used
		if rate > 0 {
			o.until = minTime(o.until, s.learning.windows[i].lastDrop.Add(evidenceTTL))
		}
		cost := s.learning.points(i, typical)
		o.windows[i] = scenarioWindow{
			room: max(0, left-capacityLoad(s, reserved, completed, active, i, typical, now)-rate*now.Sub(q.ReadAt).Hours()),
			cost: cost, perSlot: rate * slotDuration.Hours(),
			reset: int(math.Ceil(float64(time.Unix(w.End, 0).Sub(now)) / float64(slotDuration))),
		}
	}
	return o
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

const (
	shortlist     = 12
	scenarioCount = 32
	slotDuration  = 5 * time.Minute
	minSlots      = 12
	maxSlots      = 24
)

// Simulate on both sides of a nearby reset or projected exhaustion, including
// events just beyond an hour. Ignore distant weekly windows, and bound work
// even for large pools. All alternative first moves use the same horizon.
func planningSlots(pool []option, now time.Time) int {
	n := minSlots
	for _, o := range pool {
		for _, w := range o.windows {
			if w.reset > 0 && w.reset <= maxSlots {
				n = max(n, w.reset+3)
			}
		}
		if end := o.estimate.Exhaustion; end != nil && end.After(now) {
			steps := int((end.Sub(now) + slotDuration - 1) / slotDuration)
			if steps <= maxSlots {
				n = max(n, steps+3)
			}
		}
	}
	return min(n, maxSlots)
}

type scenario struct {
	load    [maxSlots]float64
	outside [shortlist]float64
}

// Common random numbers: every first move faces exactly the same bursts,
// stops and demand shocks. Fixed seed avoids routing churn between polls.
func scenarios(demand float64) [scenarioCount]scenario {
	r := rand.New(rand.NewPCG(7, 41))
	var out [scenarioCount]scenario
	for i := range out {
		s := &out[i]
		for j := range s.outside {
			s.outside[j] = [6]float64{0, .5, 1, 1, 1.25, 2}[r.IntN(6)]
		}
		for j := range s.load {
			s.load[j] = math.Floor(demand*[5]float64{0, .5, 1, 1.5, 2}[r.IntN(5)] + r.Float64())
		}
	}
	return out
}

// Receding-horizon rollout: take one alternative action now, then serve
// future demand in deadline order. Every request draws on both applicable
// windows. A simulated refill never changes live quota or clears a hold.
func rollout(pool []option, first int, s *scenario, steps int) float64 {
	var stock [shortlist][2]scenarioWindow
	for j := range pool {
		stock[j] = pool[j].windows
	}
	take := func(j int, n float64) float64 {
		for _, w := range stock[j] {
			if w.cost > 0 {
				n = min(n, math.Floor(w.room/w.cost+1e-9))
			}
		}
		for k, w := range stock[j] {
			stock[j][k].room = max(0, w.room-n*w.cost)
		}
		return n
	}
	served := take(first, 1)
	for slot, load := range s.load[:steps] {
		for j := range pool {
			for k, w := range stock[j] {
				if w.cost == 0 {
					continue
				}
				if w.reset == slot+1 {
					w.room = 100
				} else {
					w.room = max(0, w.room-s.outside[j]*w.perSlot)
				}
				stock[j][k] = w
			}
			if load > 0 {
				n := take(j, load)
				served += n
				load -= n
			}
		}
	}
	return served
}

func optimize(pool []option, demand float64, now time.Time) {
	sort.Slice(pool, func(i, j int) bool {
		if pool[i].deadline.Equal(pool[j].deadline) {
			return pool[i].id < pool[j].id
		}
		return earlier(pool[i].deadline, pool[j].deadline)
	})
	pool = pool[:min(len(pool), shortlist)]
	if len(pool) < 2 {
		return
	}
	steps := planningSlots(pool, now)
	cases := scenarios(demand)
	low := math.Inf(1)
	for i := range pool {
		var total float64
		for j := range cases {
			total += rollout(pool, i, &cases[j], steps)
		}
		pool[i].horizonMinutes = steps * int(slotDuration/time.Minute)
		pool[i].gain = total / float64(len(cases))
		low = min(low, pool[i].gain)
	}
	for i := range pool {
		pool[i].gain -= low
	}
}

func (e *engine) replan() {
	e.mu.Lock()
	if e.cfg.RoutingStrategy == earliestResetMode {
		e.plans = nil
		e.mu.Unlock()
		return
	}
	now := e.now()
	e.usage.prune(now, "", time.Time{})
	demand, typical := e.usage.demand(now)
	pending, completed := e.usage.counts(now)
	pool := make([]option, 0, len(e.states))
	hasForecast := false
	keys := make(map[string]int)
	for _, s := range e.states {
		if s.Snapshot != nil {
			keys[s.usageKey()]++
		}
	}
	for id, s := range e.states {
		q := s.Snapshot
		if q == nil || q.confirmedFree() || s.LastError != "" || s.RoutingStatus != "" || s.learning.activity.Epoch == "" || keys[s.usageKey()] != 1 || e.resetBusy[q.warmupAccountKey] || q.availability("", now, min(e.cfg.MaxAge, 2*time.Minute)) != "ready" {
			continue
		}
		active := capacityActive(s, now, e.cfg.MaxAge)
		o := project(id, s, now, typical, max(pending[s.usageKey()], active), completed[s.usageKey()], active)
		for _, w := range o.windows {
			if w.perSlot > 0 {
				hasForecast = true
			}
		}
		pool = append(pool, o)
	}
	e.mu.Unlock()
	plans := make(map[string]projection)
	if hasForecast {
		optimize(pool, demand, now)
		// Gains compare a common pool; expire them together when its first
		// input stops being trustworthy.
		until := now.Add(2 * time.Minute)
		for _, o := range pool {
			until = minTime(until, o.until)
		}
		for _, o := range pool {
			o.until = until
			plans[o.id] = o.projection
		}
	}
	e.mu.Lock()
	e.plans = plans
	e.mu.Unlock()
}
