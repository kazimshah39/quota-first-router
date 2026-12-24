package main

import (
	"sort"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// The bounded fixed-code list keeps a full chunk below the disk read limit.
const historyCandidateLimit = 32

type historyCandidate struct {
	Account string `json:"account"`
	Reason  string `json:"reason"`
}

func historyCandidateReason(reason string) string {
	switch reason {
	case "ready", "exhausted", "free_plan_excluded", "disabled", "identity_changed", "stale", "reset_pending_refresh", "unknown":
		return reason
	default:
		return "unknown"
	}
}

// Only attribute offers to an observed member when CPA proves the member or
// the credential identity. An omitted member says nothing about CPA's reason.
func historyCandidates(req pluginapi.SchedulerPickRequest, d decision, states map[string]accountState) ([]historyCandidate, bool) {
	out := make([]historyCandidate, 0, min(len(states), historyCandidateLimit))
	incomplete := false
	pinned, _ := req.Options.Metadata["pinned_auth_id"].(string)
	offers := make(map[string]pluginapi.SchedulerAuthCandidate, len(req.Candidates))
	for _, c := range req.Candidates {
		if _, exists := offers[c.ID]; exists || c.ID == "" {
			incomplete = true
		}
		offers[c.ID] = c
	}
	notes := make(map[string]string, len(d.Candidates))
	for _, n := range d.Candidates {
		if _, exists := notes[n.ID]; exists {
			incomplete = true
		}
		notes[n.ID] = historyCandidateReason(n.Reason)
	}
	ids := make([]string, 0, len(states))
	for id := range states {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		s := states[id]
		if s.Snapshot == nil || !validWarmupKey(s.Snapshot.warmupAccountKey) {
			incomplete = true
			continue
		}
		if len(out) == historyCandidateLimit {
			incomplete = true
			break
		}
		c, offered := offers[id]
		reason := "not_offered"
		if pinned != "" && pinned != id {
			reason = "pinned_elsewhere"
		} else if offered {
			note, ok := notes[id]
			member, identity := c.Attributes["qfr_member"], candidateIdentity(c)
			proven := member != "" && member == s.Snapshot.warmupAccountKey || identity != "" && s.Snapshot.Identity != "" && identity == s.Snapshot.Identity
			mismatch := member != "" && member != s.Snapshot.warmupAccountKey || identity != "" && identity != s.Snapshot.Identity
			if !ok || !proven || mismatch || note == "identity_changed" {
				reason = "unknown"
				incomplete = true
			} else {
				reason = note
			}
		} else if pinned != "" {
			reason = "unknown"
			incomplete = true
		}
		out = append(out, historyCandidate{Account: accountRef(id, s), Reason: reason})
	}
	for id := range offers {
		if _, ok := states[id]; !ok {
			incomplete = true
		}
	}
	for id := range notes {
		if _, ok := offers[id]; !ok {
			incomplete = true
		}
	}
	return out, incomplete
}
