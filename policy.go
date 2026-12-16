package main

import (
	"sort"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func (c config) selectionPolicy() string {
	if c.RoutingMode == earliestReset {
		if c.WeeklyResetPriority {
			return "near_weekly_reset_then_earliest_reset"
		}
		return earliestReset
	}
	if c.WeeklyResetPriority {
		return "near_weekly_reset_then_tier_then_five_hour_reset"
	}
	return "tier_then_five_hour_reset"
}

type candidateNote struct {
	ID          string     `json:"auth_id"`
	Priority    int        `json:"priority"`
	Reason      string     `json:"reason"`
	Reset       *time.Time `json:"five_hour_reset,omitempty"`
	WeeklyReset *time.Time `json:"weekly_reset,omitempty"`
}

type decision struct {
	AuthID      string          `json:"auth_id,omitempty"`
	Priority    int             `json:"priority"`
	Reason      string          `json:"reason"`
	Reset       *time.Time      `json:"five_hour_reset,omitempty"`
	WeeklyReset *time.Time      `json:"weekly_reset,omitempty"`
	Excluded    []string        `json:"excluded,omitempty"`
	Candidates  []candidateNote `json:"candidates,omitempty"`
}

type ranking struct {
	maxAge, weekly time.Duration
	flat           bool
	preferred      string
}

// In flat mode a sliding idle horizon is not an expiring allowance.
// A missing timestamp comes last in both modes. Input is sorted by ID
// within each effective tier, so equal deadlines retain a stable winner.
func (r ranking) sooner(a, b candidateNote, states map[string]accountState) bool {
	if b.ID == "" {
		return true
	}
	if !r.flat && a.Priority != b.Priority {
		return a.Priority > b.Priority
	}
	if a.Reset == nil || b.Reset == nil {
		return a.Reset != nil
	}
	if r.flat {
		idleA := !states[a.ID].WarmupWindow.idleSince.IsZero()
		idleB := !states[b.ID].WarmupWindow.idleSince.IsZero()
		if idleA != idleB {
			return !idleA
		}
		if idleA {
			return false
		}
	}
	return a.Reset.Before(*b.Reset)
}

func choose(req pluginapi.SchedulerPickRequest, states map[string]accountState, now time.Time, r ranking) decision {
	d := decision{Reason: "provider_not_exclusively_supported"}
	if !providerOnly(req, "codex") {
		return d
	}
	candidates := append([]pluginapi.SchedulerAuthCandidate(nil), req.Candidates...)
	sort.Slice(candidates, func(i, j int) bool {
		if !r.flat && candidates[i].Priority != candidates[j].Priority {
			return candidates[i].Priority > candidates[j].Priority
		}
		return candidates[i].ID < candidates[j].ID
	})
	pinned, _ := req.Options.Metadata["pinned_auth_id"].(string)
	var tierSet, unknown bool
	var preferred, weeklyBest, best candidateNote
	weeklyCutoff := now.Add(r.weekly)
	for _, c := range candidates {
		if c.ID == "" {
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
		n.Reason = "unknown"
		if s != nil && state.Provider == "codex" {
			identity := candidateIdentity(c)
			member := c.Attributes["qfr_member"]
			if identity != "" && identity != s.Identity || member != "" && (len(member) == 64 || s.warmupAccountKey != "") && member != s.warmupAccountKey {
				n.Reason = "identity_changed"
			} else if c.Attributes["qfr_trial"] == "1" && (member == "" || member != s.warmupAccountKey || state.LastError != "" || state.RoutingStatus != "trial_ready" || s.ambiguous) {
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
		if !tierSet {
			d.Priority, tierSet = c.Priority, true
		}
		if n.Reason != "ready" {
			if r.flat || c.Priority == d.Priority {
				unknown = true
			}
			continue
		}
		// Only a normal offer of the exact observed member may override
		// ranking. In particular, never promote a conditional refill trial.
		if pinned == "" && c.ID == r.preferred && c.Attributes["qfr_trial"] != "1" && c.Attributes["qfr_member"] != "" && c.Attributes["qfr_member"] == s.warmupAccountKey {
			preferred = n
		}
		if r.weekly > 0 && n.WeeklyReset != nil && n.WeeklyReset.After(now) && !n.WeeklyReset.After(weeklyCutoff) &&
			(weeklyBest.ID == "" || n.WeeklyReset.Before(*weeklyBest.WeeklyReset) || n.WeeklyReset.Equal(*weeklyBest.WeeklyReset) && r.sooner(n, weeklyBest, states)) {
			weeklyBest = n
		}
		if (r.flat || c.Priority == d.Priority) && r.sooner(n, best, states) {
			best = n
		}
	}
	switch {
	case preferred.ID != "":
		best, d.Reason = preferred, "manual_priority"
	case weeklyBest.ID != "":
		best, d.Reason, d.WeeklyReset = weeklyBest, "near_weekly_reset", weeklyBest.WeeklyReset
	case !tierSet:
		d.Reason = "no_usable_quota"
		return d
	case !r.flat && unknown:
		d.Reason = "tier_quota_unknown_delegate"
		return d
	case best.ID == "":
		d.Reason = "quota_unknown_delegate"
		return d
	case best.Reset == nil:
		d.Reason = "usable_unknown_reset"
	case r.flat:
		d.Reason = earliestReset
	default:
		d.Reason = "earliest_five_hour_reset"
	}
	d.AuthID, d.Priority, d.Reset = best.ID, best.Priority, best.Reset
	return d
}
