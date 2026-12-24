package main

import (
	"testing"
	"time"
)

func TestRecoveryTrialIsNotPromotedByPriority(t *testing.T) {
	e, req := pairedRoutes()
	s := e.states["a"]
	s.RoutingStatus, s.RoutingUntil = "trial_ready", e.now().Add(12*time.Hour)
	e.states["a"] = s
	req.Candidates[0].Attributes = map[string]string{"qfr_member": s.usageKey(), "qfr_trial": "1"}

	// The trial account has the earlier reset, so it ranks first on time alone.
	d := choose(req, e.states, e.now(), ranking{maxAge: e.cfg.MaxAge, preferred: "a"})
	if d.AuthID != "a" || d.Comparison.Basis == "manual" {
		t.Fatalf("a preferred ID must not promote a trial: %+v", d)
	}
	req.Candidates = req.Candidates[:1]
	if got := e.pick(req); !got.Handled || got.Reject || got.AuthID != "a" {
		t.Fatalf("sole trial not offered: %+v %+v", got, e.last)
	}
	// Without a verified member the trial is left to CPA.
	delete(req.Candidates[0].Attributes, "qfr_member")
	if got := e.pick(req); got.AuthID != "" || got.Reject {
		t.Fatalf("unverified trial picked: %+v", got)
	}
}
