package main

import (
	"sort"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const weeklyPriorityHorizon = 12 * time.Hour

func selectionPolicy(weeklyPriority bool) string {
	if weeklyPriority {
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

// Only fresh, known-ready accounts can win the optional weekly override.
// Otherwise unknown quota in the highest usable tier delegates to CPA as before.
func choose(req pluginapi.SchedulerPickRequest, states map[string]accountState, now time.Time, maxAge time.Duration, weeklyPriority bool) decision {
	d := decision{Reason: "provider_not_exclusively_supported"}
	if !providerOnly(req, "codex") {
		return d
	}
	candidates := append([]pluginapi.SchedulerAuthCandidate(nil), req.Candidates...)
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].Priority != candidates[j].Priority {
			return candidates[i].Priority > candidates[j].Priority
		}
		return candidates[i].ID < candidates[j].ID
	})
	var tierSet, unknown bool
	var tier int
	var best string
	var bestReset *time.Time
	var weeklyBest candidateNote
	weeklyCutoff := now.Add(weeklyPriorityHorizon)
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
			if identity != "" && identity != s.Identity {
				n.Reason = "identity_changed"
			} else if s.confirmedFree() {
				n.Reason = "free_plan_excluded"
			} else {
				n.Reason = s.availability(req.Model, now, maxAge)
			}
			if s.FiveHour != nil {
				n.Reset = s.FiveHour.ResetsAt
			}
			if n.Reason == "ready" && s.weeklyPriorityWindow != nil {
				n.WeeklyReset = s.weeklyPriorityWindow.ResetsAt
			}
		}
		d.Candidates = append(d.Candidates, n)
		if weeklyPriority && n.WeeklyReset != nil && n.WeeklyReset.After(now) && !n.WeeklyReset.After(weeklyCutoff) {
			if weeklyBest.WeeklyReset == nil || n.WeeklyReset.Before(*weeklyBest.WeeklyReset) ||
				(n.WeeklyReset.Equal(*weeklyBest.WeeklyReset) && n.Priority == weeklyBest.Priority && earlierReset(n.Reset, weeklyBest.Reset)) {
				weeklyBest = n
			}
		}
		if n.Reason == "exhausted" || n.Reason == "free_plan_excluded" {
			d.Excluded = append(d.Excluded, c.ID)
			continue
		}
		if !tierSet {
			tier = c.Priority
			tierSet = true
		}
		if c.Priority != tier {
			continue
		}
		if n.Reason != "ready" {
			unknown = true
			continue
		}
		if best == "" || earlierReset(n.Reset, bestReset) {
			best = c.ID
			bestReset = n.Reset
		}
	}
	if weeklyBest.ID != "" {
		d.AuthID, d.Priority = weeklyBest.ID, weeklyBest.Priority
		d.Reset, d.WeeklyReset = weeklyBest.Reset, weeklyBest.WeeklyReset
		d.Reason = "near_weekly_reset"
		return d
	}
	d.Priority = tier
	if !tierSet {
		d.Reason = "no_usable_quota"
		return d
	}
	if unknown {
		d.Reason = "tier_quota_unknown_delegate"
		return d
	}
	if best == "" {
		d.Reason = "no_known_usable_quota"
		return d
	}
	d.AuthID = best
	d.Reset = bestReset
	d.Reason = "earliest_five_hour_reset"
	if bestReset == nil {
		d.Reason = "usable_unknown_reset"
	}
	return d
}

func earlierReset(a, b *time.Time) bool {
	return a != nil && (b == nil || a.Before(*b))
}
