package main

import (
	"encoding/json"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func smartEngine() *engine {
	cfg, _ := decodeConfig(nil)
	e := newEngine(nil, nil, cfg)
	e.now = func() time.Time { return testNow }
	return e
}

func sample(e *engine, id string, minute int, five, week float64, a *hostActivity) {
	now := testNow.Add(time.Duration(minute) * time.Minute)
	e.now = func() time.Time { return now }
	old := e.states[id]
	s := old
	end := testNow.Add(4 * time.Hour)
	if id == "a" {
		end = testNow.Add(90 * time.Minute)
	}
	q := warmupSnapshot(now, end, five)
	q.warmupAccountKey = warmupMemberKey("space", id)
	q.PlanType = "plus"
	q.recoveryFive = &quotaReading{five, end.Unix()}
	we := testNow.Add(3 * 24 * time.Hour)
	q.Weekly = quotaWindow{&week, &we}
	q.weeklyPriorityWindow = &q.Weekly
	q.recoveryWeek = &quotaReading{week, we.Unix()}
	s.Index = id
	s.Provider = "codex"
	s.Snapshot = &q
	s.routingConfirmed = true
	e.learn(&s, old, routingReply{Activity: a}, now.Add(-time.Second))
	e.states[id] = s
}

func TestLearnAndRoute(t *testing.T) {
	for _, window := range []string{"5h", "weekly"} {
		t.Run(window, func(t *testing.T) {
			e := smartEngine()
			a := &hostActivity{Epoch: "boot"}
			for i := 0; i <= 6; i++ {
				sample(e, "a", i, 20, 20, a)
				five, week := 20., 20.
				if window == "5h" {
					five = 60 + float64(i)*4
				} else {
					week = 80 + float64(i)*2
				}
				sample(e, "b", i, five, week, a)
				e.replan()
				r := e.pick(fixtureRequest())
				if i < 5 && r.AuthID != "a" {
					t.Fatalf("premature promotion at %d: %+v", i, e.last)
				}
			}
			v := e.monitor().Accounts[1].Smart
			if e.last.AuthID != "b" || e.last.Reason != "smart_forecast" || v.Status != "observed" || v.Window != window || v.Exhaustion == nil || !v.Exhaustion.After(e.now()) {
				t.Fatalf("forecast %+v choice %+v", v, e.last)
			}
			// Delayed reporting while a local stream is running cannot feed the rate.
			a.Active = 1
			a.Sequence++
			sample(e, "b", 7, 93, 94, a)
			if got := e.monitor().Accounts[1].Smart; got.Rate != v.Rate {
				t.Fatalf("self reinforced %+v", got)
			}
			// A lost host callback discards evidence, even if a cached plan exists.
			sample(e, "b", 8, 95, 95, nil)
			if e.pick(fixtureRequest()).AuthID != "a" || e.monitor().Accounts[1].Smart.Status != "unavailable" {
				t.Fatal("reused unsupported forecast")
			}
		})
	}
}

func TestIgnoreDirtyIntervals(t *testing.T) {
	for _, mode := range []string{"active", "admitted", "probe", "usage", "restart", "gap", "unknown", "refill", "failed", "duplicate"} {
		t.Run(mode, func(t *testing.T) {
			e := smartEngine()
			a := &hostActivity{Epoch: "same"}
			for i := 0; i <= 8; i++ {
				at := i
				usage := float64(i * 5)
				switch mode {
				case "active":
					a.Active = 1
				case "admitted":
					a.Sequence++
				case "probe":
					s := e.states["a"]
					s.learning.local = e.now() // as beginWarmupDispatch records
					e.states["a"] = s
				case "usage":
					e.accountUsage(pluginapi.UsageRecord{AuthID: "a", Failed: true})
				case "restart":
					a.Epoch += "!"
				case "gap":
					at *= 4
				case "unknown":
					a = nil
				case "refill":
					if i%2 == 0 {
						usage = 0
					}
				case "failed":
					s := e.states["a"]
					s.LastError = "quota_http_503"
					e.states["a"] = s
				}
				sample(e, "a", at, usage, 50, a)
			}
			if mode == "duplicate" {
				e.states["b"] = e.states["a"]
			}
			e.replan()
			if len(e.plans) != 0 || e.monitor().Accounts[0].Smart.Status == "observed" {
				t.Fatalf("contaminated evidence: %+v", e.monitor().Accounts[0].Smart)
			}
		})
	}
}

func TestUsageAndReservationLifecycle(t *testing.T) {
	e := smartEngine()
	sample(e, "a", 0, 20, 10, &hostActivity{Epoch: "boot"})
	p := pluginRuntime{}
	p.active.Store(e)
	req := fixtureRequest()
	req.Options.Metadata = map[string]any{pluginapi.SelectionIDMetadataKey: "sid"}
	e.pick(req)
	r := pluginapi.UsageRecord{RequestID: "execution", Provider: "codex", Generate: true, AuthID: "a", AuthIndex: "a", SelectionID: "sid", Detail: pluginapi.UsageDetail{InputTokens: 1000, OutputTokens: 100, CachedTokens: 700, ReasoningTokens: 10}}
	raw, _ := json.Marshal(r)
	p.logUsage(raw)
	p.logUsage(raw)
	if got := e.monitor(); got.Usage != (usageTotals{Completed: 1, Input: 1000, Output: 100, Cached: 700}) || got.Accounts[0].Smart.Reserved != 1 {
		t.Fatalf("bad reported totals %+v", got.Usage)
	}
	if _, typical := e.usage.demand(e.now()); typical != 1100 {
		t.Fatal("double counted cached tokens")
	}
	e.usage.prune(e.now(), e.states["a"].usageKey(), e.now().Add(-time.Second))
	if len(e.usage.pending) != 1 {
		t.Fatal("removed while poll in flight")
	}
	e.usage.prune(e.now(), e.states["a"].usageKey(), e.now().Add(time.Second))
	if len(e.usage.pending) != 0 {
		t.Fatal("did not reconcile")
	}
	sample(e, "a", 1, 22, 10, &hostActivity{Epoch: "boot", Sequence: 1})
	if e.states["a"].learning.points(0, 1100) != 2 {
		t.Fatal("missed cost calibration")
	}
	e.pick(req)
	r.RequestID = "retry"
	r.Failed = true
	raw, _ = json.Marshal(r)
	p.logUsage(raw)
	if len(e.usage.pending) != 0 || e.usage.totals.Failed != 1 || e.usage.totals.Input != 1000 {
		t.Fatal("failed request counted or still reserved")
	}
}

func TestPrivatePriorsDoNotAuthorizePredictions(t *testing.T) {
	requirePrivateState(t)
	e := smartEngine()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	e.manual.root = root
	for i := 0; i < 7; i++ {
		sample(e, "sensitive@example.com", i, float64(5*i), 10, &hostActivity{Epoch: "private"})
	}
	e.saveProfiles()
	data, err := root.ReadFile(profileFile)
	if err != nil || strings.Contains(string(data), "sensitive") || strings.Contains(string(data), "private") {
		t.Fatal("profile missing or contains plaintext identity")
	}
	n := smartEngine()
	n.now = e.now
	n.manual.root = root
	n.loadProfiles()
	if len(n.profiles) != 1 {
		t.Fatal("prior not restored")
	}
	sample(n, "sensitive@example.com", 7, 40, 10, &hostActivity{Epoch: "new"})
	n.replan()
	if len(n.plans) != 0 {
		t.Fatal("prior authorized a choice")
	}
}

func TestForecastExpiryAndRate(t *testing.T) {
	var c consumption
	for i := 0; i < 6; i++ {
		c.observe(testNow.Add(time.Duration(i)*time.Minute), time.Minute, 2, nil, 0)
	}
	if rate, conf := c.prediction(c.lastDrop); math.Abs(rate-120) > .001 || conf != "high" {
		t.Fatal(rate, conf)
	}
	if rate, _ := c.prediction(c.lastDrop.Add(evidenceTTL)); rate != 0 {
		t.Fatal(rate)
	}
}

func BenchmarkSmartPick(b *testing.B) {
	e := smartEngine()
	req := fixtureRequest()
	for _, id := range []string{"a", "b", "d"} {
		for i := 0; i <= 6; i++ {
			sample(e, id, i, float64(i*2), 10, &hostActivity{Epoch: "x"})
		}
	}
	e.replan()
	b.ResetTimer()
	for b.Loop() {
		e.pick(req)
	}
}
