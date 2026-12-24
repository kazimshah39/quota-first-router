package main

import (
	"math/rand/v2"
	"testing"
	"time"
)

// Fixed exogenous demand, not a replay of the router's choices. A unit is
// one equally sized request. Outside users cannot take more than remains.
// Enumerate both possible first moves so the oracle is exact for this fixture.
func TestPolicyComparison(t *testing.T) {
	type trial struct {
		remaining, rate, reset [2]int
		wait, demand           int
	}
	cases := []trial{
		{[2]int{8, 3}, [2]int{2, 1}, [2]int{8, 9}, 3, 2},  // slower account empties first
		{[2]int{7, 9}, [2]int{0, 3}, [2]int{1, 8}, 1, 12}, // imminent reset
		{[2]int{9, 6}, [2]int{0, 3}, [2]int{7, 9}, 2, 9},  // rapid outside drain
		{[2]int{5, 6}, [2]int{1, 1}, [2]int{6, 9}, 2, 4},  // ample room
	}
	// Compare choices without letting the controller see the actual burst.
	rng := rand.New(rand.NewPCG(13, 9))
	for range 256 {
		x := trial{wait: 1 + rng.IntN(5), demand: 1 + rng.IntN(20)}
		for i := range 2 {
			x.remaining[i] = 1 + rng.IntN(10)
			x.rate[i] = rng.IntN(4)
			x.reset[i] = 1 + rng.IntN(15)
		}
		cases = append(cases, x)
	}
	names := []string{"random", "round-robin", "reset", "fastest", "exhaustion", "smart", "oracle"}
	scores := make([]int, len(names))
	for n, x := range cases {
		e := smartEngine()
		now := testNow
		for j, id := range []string{"a", "b"} {
			q := readyState(5*x.reset[j], float64(100-10*x.remaining[j]))
			q.Index = id
			q.Snapshot.warmupAccountKey = warmupMemberKey("pool", id)
			q.Snapshot.recoveryFive = &quotaReading{*q.Snapshot.FiveHour.Utilization, q.Snapshot.FiveHour.ResetsAt.Unix()}
			q.learning.activity.Epoch = "test"
			q.learning.baseline = now
			q.learning.cost[0] = 10
			for i := 1; i >= 0; i-- {
				q.learning.windows[0].observe(now.Add(-time.Duration(i)*time.Minute), time.Minute, 2*float64(x.rate[j]), nil, 0)
			}
			e.states[id] = q
		}
		e.replan()
		smart := 0
		if e.pick(fixtureRequest()).AuthID == "b" {
			smart = 1
		}
		var served [2]int
		for first := range 2 {
			left := x.remaining
			left[first]--
			for slot := 1; slot <= x.wait; slot++ {
				for j := range 2 {
					left[j] = max(0, left[j]-x.rate[j])
					if slot == x.reset[j] {
						left[j] = 10
					}
				}
			}
			served[first] = 1 + min(x.demand, left[0]+left[1])
		}
		if n == 0 && (served[0] != 2 || served[1] != 3) {
			t.Fatal("incorrect simulation")
		}
		if n == 2 && smart != 1 {
			t.Fatal("missed fast drain")
		}
		reset, fast, exhaust, oracle := 0, 0, 0, 0
		if x.reset[1] < x.reset[0] {
			reset = 1
		}
		if x.rate[1] > x.rate[0] {
			fast = 1
		}
		if x.remaining[1]*x.rate[0] < x.remaining[0]*x.rate[1] {
			exhaust = 1
		}
		if served[1] > served[0] {
			oracle = 1
		}
		for i, choice := range []int{rng.IntN(2), n % 2, reset, fast, exhaust, smart, oracle} {
			scores[i] += served[choice]
		}
	}
	for i, name := range names {
		t.Logf("%s: %d equal-size requests served in %d synthetic cases", name, scores[i], len(cases))
	}
	if scores[5] < scores[2] || scores[5] > scores[6] {
		t.Fatal("smart policy regressed or exceeded oracle")
	}
}
