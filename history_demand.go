package main

import "time"

type resetDemand struct {
	Picks      int  `json:"picks"`
	Selected   int  `json:"selected"`
	Eligible   int  `json:"eligible"`
	Excluded   int  `json:"excluded"`
	NotOffered int  `json:"not_offered"`
	Unknown    int  `json:"unknown"`
	Partial    bool `json:"partial"`
}

// Events stored before providers were recorded are Codex.
func eventProvider(x *routeEvent) string {
	if x.Provider == "" {
		return "codex"
	}
	return x.Provider
}

// The recent index is bounded by the archive capacity and retained for 20
// minutes, including the up-to-three-minute rollover observation delay.
func (a *routingArchive) demandForReset(x routeEvent) *resetDemand {
	d := &resetDemand{}
	if x.ResetAt == nil || x.Account == "" {
		d.Partial = true
		return d
	}
	start, end := x.ResetAt.Add(-15*time.Minute), *x.ResetAt
	d.Partial = a.coverageStart.IsZero() || a.coverageStart.After(start) || a.storageError
	for _, event := range a.recentPicks[a.recentHead:] {
		if event.At.Before(start) || !event.At.Before(end) || eventProvider(event) != eventProvider(&x) {
			continue
		}
		d.Picks++
		if event.Account == x.Account {
			d.Selected++
		}
		if event.CandidatesTruncated || event.Candidates == nil {
			d.Partial = true
		}
		found := false
		for _, c := range event.Candidates {
			if c.Account != x.Account {
				continue
			}
			found = true
			switch c.Reason {
			case "ready":
				d.Eligible++
			case "exhausted", "free_plan_excluded", "disabled":
				d.Excluded++
			case "not_offered":
				d.NotOffered++
			default:
				d.Unknown++
				d.Partial = true
			}
			break
		}
		if !found {
			d.Unknown++
			d.Partial = true
		}
	}
	return d
}
