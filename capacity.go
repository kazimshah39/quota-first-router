package main

import (
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// A pass-over is remembered for at most a minute, not renewed by the margin.
// Capture both reset boundaries so a fresh window ends the preference.
type capacityRecovery struct {
	until                          time.Time
	index, stamp, identity, member string
	fiveReset, weeklyReset         time.Time
}

// Activity belongs to its quota reading. Keep it while that reading is
// eligible for routing; the shorter learning freshness limit is not a
// capacity expiry. Stale, failed or mismatched readings provide no activity.
func capacityActive(s accountState, now time.Time, maxAge time.Duration) int {
	q := s.Snapshot
	if q == nil || s.LastError != "" || s.learning.activity.Epoch == "" || !s.learning.baseline.Equal(q.ReadAt) || !warmupFresh(*q, now, maxAge) {
		return 0
	}
	return max(0, s.learning.activity.Active)
}

// Completed reservations can use a recent same-window measurement. Active
// work and missing or invalid measurements retain the normal full estimate.
func capacityLoad(s accountState, total, completed, active, i int, typical float64, now time.Time) float64 {
	count := max(total, active)
	completed = min(max(0, completed), max(0, count-active))
	cost := s.learning.points(i, typical)
	measured := s.learning.capacityCost[i]
	w := readings(s.Snapshot)[i]
	age := now.Sub(s.learning.capacityAt[i])
	if w == nil || w.End <= now.Unix() || w.End != s.learning.capacityEnd[i] || age < 0 || age >= evidenceTTL || measured <= 0 || s.LastError != "" || !s.routingConfirmed || s.RoutingStatus != "" || !s.learning.baseline.Equal(s.Snapshot.ReadAt) {
		measured = cost
	}
	return float64(count-completed)*cost + float64(completed)*measured
}

func capacityReset(w *quotaWindow) time.Time {
	if w == nil || w.ResetsAt == nil {
		return time.Time{}
	}
	return *w.ResetsAt
}

func (h capacityRecovery) applies(s accountState, count, completed, active int, typical float64, now time.Time) bool {
	q := s.Snapshot
	if !now.Before(h.until) || q == nil || s.Index != h.index || s.Stamp != h.stamp || q.Identity != h.identity || q.warmupAccountKey != h.member || capacityReset(q.FiveHour) != h.fiveReset || capacityReset(q.weeklyPriorityWindow) != h.weeklyReset || (!h.fiveReset.IsZero() && !now.Before(h.fiveReset)) || (!h.weeklyReset.IsZero() && !now.Before(h.weeklyReset)) {
		return false
	}
	for i, w := range []*quotaWindow{q.FiveHour, q.weeklyPriorityWindow} {
		if w != nil && w.Utilization != nil && 100-*w.Utilization < capacityLoad(s, count, completed, active, i, typical, now)+2*s.learning.points(i, typical) {
			return true
		}
	}
	return false
}

func (e *engine) updateCapacityRecovery(req pluginapi.SchedulerPickRequest, d decision, now time.Time, r ranking) {
	// Clear stale entries on every pick, including unavailable members.
	for key, h := range e.recovery {
		found := false
		for _, s := range e.states {
			if s.usageKey() == key.member {
				active := capacityActive(s, now, r.maxAge)
				found = h.applies(s, max(r.pending[key.member], active), r.completed[key.member], active, r.typical, now)
				break
			}
		}
		if !found {
			delete(e.recovery, key)
		}
	}
	if !providerOnly(req, "codex") || r.model == "" || d.Comparison == nil || d.Comparison.Basis != "capacity" || d.Comparison.Alternative == nil {
		return
	}
	id := d.Comparison.Alternative.ID
	s, ok := e.states[id]
	if !ok || s.Snapshot == nil {
		return
	}
	key := routeKey{s.usageKey(), r.model}
	if key.member == "index:" {
		return
	}
	if _, exists := e.recovery[key]; exists {
		return
	}
	// Bound memory even when callers supply many model names.
	if len(e.recovery) >= 4096 {
		return
	}
	if e.recovery == nil {
		e.recovery = make(map[routeKey]capacityRecovery)
	}
	q := s.Snapshot
	e.recovery[key] = capacityRecovery{until: now.Add(time.Minute), index: s.Index, stamp: s.Stamp, identity: q.Identity, member: q.warmupAccountKey, fiveReset: capacityReset(q.FiveHour), weeklyReset: capacityReset(q.weeklyPriorityWindow)}
}
