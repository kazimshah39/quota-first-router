package main

import (
	"sort"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type candidateNote struct {
	ID          string     `json:"auth_id"`
	Priority    int        `json:"priority"`
	Reason      string     `json:"reason"`
	Reset       *time.Time `json:"five_hour_reset,omitempty"`
	WeeklyReset *time.Time `json:"weekly_reset,omitempty"`
}

type decision struct {
	switchBasis string
	Comparison  *comparison     `json:"comparison,omitempty"`
	AuthID      string          `json:"auth_id,omitempty"`
	Priority    int             `json:"priority"`
	Reason      string          `json:"reason"`
	Reset       *time.Time      `json:"five_hour_reset,omitempty"`
	WeeklyReset *time.Time      `json:"weekly_reset,omitempty"`
	Excluded    []string        `json:"excluded,omitempty"`
	Candidates  []candidateNote `json:"candidates,omitempty"`
}

type ranking struct {
	startup            *startupRestrictions
	model, previous    string
	strategy           string
	overloads          map[routeKey]time.Time
	maxAge             time.Duration
	preferred, recent  string
	plans              map[string]projection
	busy               map[string]bool
	pending, completed map[string]int
	typical            float64
	recovery           map[routeKey]capacityRecovery
}

type ranked struct {
	note                      candidateNote
	deadline, reset           time.Time
	gain                      float64
	estimate                  smartView
	horizonMinutes            int
	tight, recent, overloaded bool
	recovering                bool
	pending                   int
}

func (r ranking) rank(n candidateNote, state accountState, now time.Time, trial bool) ranked {
	q := state.Snapshot
	key := state.usageKey()
	if key == "index:" {
		key = "id:" + n.ID
	}
	result := ranked{note: n, deadline: realReset(state), reset: realReset(state)}
	if trial {
		return result
	}
	result.recent = r.recent == key && state.LastError == "" && state.RoutingStatus == "" && !r.busy[key]
	result.overloaded = now.Before(r.overloads[routeKey{key, r.model}])
	if p, ok := r.plans[n.ID]; r.strategy != earliestResetMode && ok && p.snapshot == q && now.Before(p.until) && state.LastError == "" && state.RoutingStatus == "" && !r.busy[key] && state.learning.activity.Epoch != "" {
		result.gain = p.gain
		result.estimate = p.estimate
		result.horizonMinutes = p.horizonMinutes
		result.deadline = p.deadline
	}
	active := capacityActive(state, now, r.maxAge)
	count := max(r.pending[key], active)
	result.pending = count
	if count > 0 {
		for i, w := range []*quotaWindow{q.FiveHour, q.weeklyPriorityWindow} {
			if w != nil && w.Utilization != nil && 100-*w.Utilization < capacityLoad(state, count, r.completed[key], active, i, r.typical, now)+state.learning.points(i, r.typical) {
				result.tight = true
			}
		}
	}
	if hold, ok := r.recovery[routeKey{key, r.model}]; ok {
		result.recovering = hold.applies(state, count, r.completed[key], active, r.typical, now)
	}
	return result
}

func choose(req pluginapi.SchedulerPickRequest, states map[string]accountState, now time.Time, r ranking) decision {
	d := decision{Reason: "provider_not_exclusively_supported"}
	if !providerOnly(req, "codex") {
		return d
	}
	candidates := append([]pluginapi.SchedulerAuthCandidate(nil), req.Candidates...)
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].ID < candidates[j].ID
	})
	pinned, _ := req.Options.Metadata["pinned_auth_id"].(string)
	var unknown bool
	eligible := make([]ranked, 0, len(candidates))
	preferred := -1
	for _, c := range candidates {
		if c.ID == "" || pinned != "" && c.ID != pinned {
			continue
		}
		n := candidateNote{ID: c.ID, Priority: c.Priority}
		disabled, _ := c.Metadata["disabled"].(bool)
		if disabled || strings.EqualFold(c.Status, "disabled") {
			n.Reason = "disabled"
			d.Excluded = append(d.Excluded, c.ID)
			d.Candidates = append(d.Candidates, n)
			continue
		}
		state := states[c.ID]
		s := state.Snapshot
		member := c.Attributes["qfr_member"]
		trial := c.Attributes["qfr_trial"] == "1"
		n.Reason = "unknown"
		if s == nil && r.startup != nil && pinned == "" && !trial {
			if reason := r.startup.reason(c, now); reason != "" {
				n.Reason = reason
			}
		}
		if s != nil && state.Provider == "codex" {
			identity := candidateIdentity(c)
			if identity != "" && identity != s.Identity || member != "" && (len(member) == 64 || s.warmupAccountKey != "") && member != s.warmupAccountKey {
				n.Reason = "identity_changed"
			} else if trial && (member == "" || member != s.warmupAccountKey || state.LastError != "" || state.RoutingStatus != "trial_ready" || s.ambiguous) {
				n.Reason = "unknown"
			} else if s.confirmedFree() {
				n.Reason = "free_plan_excluded"
			} else {
				n.Reason = s.availability(req.Model, now, r.maxAge)
				if upstream := c.Attributes["qfr_model"]; upstream != "" && n.Reason == "ready" {
					n.Reason = s.availability(upstream, now, r.maxAge)
				}
			}
			if s.FiveHour != nil {
				n.Reset = s.FiveHour.ResetsAt
			}
			if n.Reason == "ready" && s.weeklyPriorityWindow != nil {
				n.WeeklyReset = s.weeklyPriorityWindow.ResetsAt
			}
		}
		d.Candidates = append(d.Candidates, n)
		if n.Reason == "exhausted" || n.Reason == "free_plan_excluded" {
			d.Excluded = append(d.Excluded, c.ID)
			continue
		}
		if n.Reason != "ready" {
			unknown = true
			continue
		}
		// Only a normal offer of the exact observed member may override
		// ranking. In particular, never promote a conditional refill trial.
		if pinned == "" && c.ID == r.preferred && !trial && member != "" && member == s.warmupAccountKey {
			preferred = len(eligible)
		}
		eligible = append(eligible, r.rank(n, state, now, trial))
	}
	if len(eligible) == 0 {
		d.Reason = "no_usable_quota"
		if unknown {
			d.Reason = "quota_unknown_delegate"
		}
		return d
	}
	best, comparison := selectRank(eligible, now, preferred, pinned != "", states)
	d.Comparison = comparison
	if r.previous != "" && r.previous != best.note.ID && preferred < 0 && pinned == "" {
		for _, x := range eligible {
			if x.note.ID == r.previous {
				_, d.switchBasis = newFinalists(eligible, now, -1).better(best, x)
				break
			}
		}
	}
	switch d.Comparison.Basis {
	case "manual":
		d.Reason = "manual_priority"
	case "overload":
		d.Reason = "smart_overload"
	case "outside":
		d.Reason = "smart_outside"
	case "capacity":
		d.Reason = "smart_capacity"
	case "recovery":
		d.Reason = "smart_recovery"
	case "stable":
		d.Reason = "smart_stable"
	case "gain":
		d.Reason = "smart_forecast"
	default:
		d.Reason = "smart_reset"
		if d.Comparison.Basis != "pin" && best.estimate.Exhaustion != nil && best.deadline.Equal(*best.estimate.Exhaustion) {
			d.Reason = "smart_forecast"
		}
	}
	pick := best.note
	d.AuthID, d.Priority, d.Reset, d.WeeklyReset = pick.ID, pick.Priority, pick.Reset, pick.WeeklyReset
	return d
}
