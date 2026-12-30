package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestObservationSwitchCauseScoped(t *testing.T) {
	now := time.Now()
	o := newObservation(now)
	d := decision{AuthID: "winner", switchBasis: "capacity", Comparison: &comparison{Basis: "deadline"}}
	o.recordDecision("codex", d, "model", false, now)
	d.switchBasis = ""
	o.recordDecision("codex", d, "model", false, now)
	d.switchBasis = "capacity"
	o.recordDecision("claude", d, "model", false, now)
	d.AuthID = ""
	o.recordDecision("codex", d, "model", false, now)
	for i, want := range []string{"capacity", "", "", ""} {
		r := o.decisions[i]
		if r.SwitchCause != want {
			t.Fatalf("record %d: got %q, want %q", i, r.SwitchCause, want)
		}
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), `"switch_cause"`) != (want != "") {
			t.Fatalf("record %d: %s", i, b)
		}
		if r.Decision.Comparison.Basis != "deadline" {
			t.Fatal("comparison changed")
		}
	}
}
