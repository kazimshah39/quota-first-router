package main

import "time"

// Keep a small, self-contained record. New quota reads and expired forecasts
// must not change the explanation of a past scheduler pick.
type comparison struct {
	Selected       pickEvidence  `json:"selected"`
	Alternative    *pickEvidence `json:"alternative,omitempty"`
	HorizonMinutes int           `json:"horizon_minutes,omitempty"`
	Basis          string        `json:"basis"`
}

type pickEvidence struct {
	ID         string     `json:"auth_id"`
	FiveLeft   *float64   `json:"five_left,omitempty"`
	WeeklyLeft *float64   `json:"weekly_left,omitempty"`
	Reset      *time.Time `json:"reset_at,omitempty"`
	Exhaustion *time.Time `json:"exhaustion_at,omitempty"`
	Rate       float64    `json:"rate,omitempty"`
	Window     string     `json:"window,omitempty"`
	Confidence string     `json:"confidence,omitempty"`
	Tight      bool       `json:"tight,omitempty"`
	Pending    int        `json:"pending,omitempty"`
	Overloaded bool       `json:"overloaded,omitempty"`
}

func cloneValue[T any](x *T) *T {
	if x == nil {
		return nil
	}
	v := *x
	return &v
}
func (p pickEvidence) copy() pickEvidence {
	p.ID = safeLabel(p.ID)
	p.FiveLeft = cloneValue(p.FiveLeft)
	p.WeeklyLeft = cloneValue(p.WeeklyLeft)
	p.Reset = cloneValue(p.Reset)
	p.Exhaustion = cloneValue(p.Exhaustion)
	return p
}
func (c *comparison) copy() *comparison {
	if c == nil {
		return nil
	}
	out := *c
	out.Selected = c.Selected.copy()
	if c.Alternative != nil {
		alt := c.Alternative.copy()
		out.Alternative = &alt
	}
	return &out
}

func (x ranked) evidence(s accountState) pickEvidence {
	v := x.estimate
	item := pickEvidence{ID: safeLabel(x.note.ID), Exhaustion: v.Exhaustion, Rate: v.Rate, Window: v.Window, Confidence: v.Confidence, Tight: x.tight, Pending: x.pending, Overloaded: x.overloaded}
	if end := realReset(s); !end.IsZero() {
		item.Reset = &end
	}
	left := func(w *quotaWindow) *float64 {
		if w == nil || w.Utilization == nil {
			return nil
		}
		remaining := 100 - *w.Utilization
		return &remaining
	}
	item.FiveLeft = left(s.Snapshot.FiveHour)
	item.WeeklyLeft = left(s.Snapshot.weeklyPriorityWindow)
	return item
}

// Four of 32 scenarios differing by one typical request is a small lead.
// Compare everyone to the same best gain and earliest comparable deadline:
// 60, 74 and 88 minutes must not form a chain that promotes 88 over 60.
const similarGain = 4.0 / scenarioCount

type finalists struct {
	tight, overloaded, allowStable bool
	bestGain                       float64
	first, cutoff, now             time.Time
}

func (f finalists) comparable(x ranked) bool {
	return x.tight == f.tight && x.overloaded == f.overloaded && f.bestGain-x.gain <= similarGain
}
func (f finalists) near(x ranked) bool {
	return f.comparable(x) && !x.deadline.IsZero() && !x.deadline.After(f.cutoff)
}

func newFinalists(options []ranked, now time.Time, skip int) finalists {
	f := finalists{tight: true, overloaded: true, now: now}
	for i, x := range options {
		if i == skip {
			continue
		}
		if f.tight && !x.tight {
			f.tight = false
			f.overloaded = true
			f.bestGain = 0
		}
		if x.tight != f.tight {
			continue
		}
		if f.overloaded && !x.overloaded {
			f.overloaded = false
			f.bestGain = 0
		}
		if x.overloaded == f.overloaded {
			f.bestGain = max(f.bestGain, x.gain)
		}
	}
	for i, x := range options {
		if i != skip && f.comparable(x) && earlier(x.deadline, f.first) {
			f.first = x.deadline
		}
	}
	f.allowStable = f.first.Sub(now) > 5*time.Minute
	f.cutoff = f.first.Add(min(15*time.Minute, max(0, f.first.Sub(now)/4)))
	return f
}

// A drop in a window that will refill before depletion isn't a reason to
// abandon an earlier reset. Rank only credible pressure on the actual deadline.
func (x ranked) pressure() float64 {
	v := x.estimate
	if v.Exhaustion == nil || !v.Exhaustion.Equal(x.deadline) || (v.Confidence != "medium" && v.Confidence != "high") {
		return 0
	}
	return v.Rate
}

func (f finalists) better(a, b ranked) (bool, string) {
	if a.tight != b.tight {
		return !a.tight, "capacity"
	}
	if a.overloaded != b.overloaded {
		return !a.overloaded, "overload"
	}
	if (!f.comparable(a) || !f.comparable(b)) && a.gain != b.gain {
		return a.gain > b.gain, "gain"
	}
	if f.near(a) && f.near(b) {
		if a.pressure() != b.pressure() {
			return a.pressure() > b.pressure(), "outside"
		}
		// Recovery is only a tie-break between otherwise comparable choices.
		imminent := func(x ranked) bool { return !x.reset.IsZero() && x.reset.Sub(f.now) <= 5*time.Minute }
		if f.allowStable && !imminent(a) && !imminent(b) && a.recovering != b.recovering {
			return !a.recovering, "recovery"
		}
		// Keep a recent selection only within the first two minutes of the
		// group. Anchoring this too avoids order-dependent pairwise ties.
		stable := func(x ranked) bool { return f.allowStable && x.recent && x.deadline.Sub(f.first) <= 2*time.Minute }
		if stable(a) != stable(b) {
			keepA := stable(a)
			if !a.deadline.Equal(b.deadline) && keepA == a.deadline.Before(b.deadline) {
				return keepA, "deadline"
			}
			return keepA, "stable"
		}
	}
	if a.deadline.Equal(b.deadline) {
		return a.note.ID < b.note.ID, "tie"
	}
	return earlier(a.deadline, b.deadline), "deadline"
}

func selectRank(options []ranked, now time.Time, manual int, pinned bool, states map[string]accountState) (ranked, *comparison) {
	f := newFinalists(options, now, manual)
	first, second := -1, -1
	for i, x := range options {
		if i == manual {
			continue
		}
		if first < 0 {
			first = i
			continue
		}
		if wins, _ := f.better(x, options[first]); wins {
			second, first = first, i
			continue
		}
		if second < 0 {
			second = i
			continue
		}
		if wins, _ := f.better(x, options[second]); wins {
			second = i
		}
	}
	if manual >= 0 {
		second, first = first, manual
	}
	best := options[first]
	c := &comparison{Selected: best.evidence(states[best.note.ID]), HorizonMinutes: best.horizonMinutes, Basis: "only"}
	if second >= 0 {
		other := options[second]
		evidence := other.evidence(states[other.note.ID])
		c.Alternative = &evidence
		_, c.Basis = f.better(best, other)
	}
	if manual >= 0 {
		c.Basis = "manual"
	} else if pinned {
		c.Basis = "pin"
	}
	if manual >= 0 || pinned || second < 0 {
		c.HorizonMinutes = 0
	}
	return best, c
}
