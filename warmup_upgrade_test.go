//go:build !windows

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWarmupUpgradeGuardsOldWorkspaceClaimAcrossRestart(t *testing.T) {
	const workspace = "shared-team"
	const legacyKey = "81c651f716984e4097d10de619248be434969b74344295e830ad9c93e1ba9d2a"
	if warmupWorkspaceKey(workspace) != legacyKey {
		t.Fatal("workspace key does not match v0.2.2")
	}
	dir := provisionWarmupState(t)
	// Old ledger format: the value is a cycle marker, not dispatch time. A
	// very old marker still cannot prove the request was not sent recently.
	original := `{"` + legacyKey + `":1999900000}`
	path := filepath.Join(dir, warmupLedgerFile)
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	l, err := openWarmupLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if l != nil {
			l.close()
		}
	})
	firstSeen := time.Unix(2_000_000_000, 0)
	a := warmupCandidate{key: warmupMemberKey(workspace, "a"), cycle: firstSeen.Add(-time.Minute)}
	b := warmupCandidate{key: warmupMemberKey(workspace, "b"), cycle: firstSeen.Add(-time.Minute), anchored: true}
	attempt := func(c warmupCandidate, ws string, now time.Time, wantClaim, wantCatchUp, wantHold bool) {
		t.Helper()
		claim, catchUp, hold, err := l.claimAttempt(c, ws, now)
		if err != nil || claim != wantClaim || catchUp != wantCatchUp || hold != wantHold {
			t.Fatalf("claim = %t, catch-up = %t, hold = %t, error = %v; want %t, %t, %t", claim, catchUp, hold, err, wantClaim, wantCatchUp, wantHold)
		}
	}
	attempt(a, workspace, firstSeen, false, false, true)
	if got, err := os.ReadFile(path); err != nil || string(got) != original {
		t.Fatalf("upgrade rewrote legacy attempts before dispatch: %v", err)
	}
	attempt(b, workspace, firstSeen.Add(time.Minute), false, false, true)
	other := warmupCandidate{key: warmupMemberKey("unrelated", "a"), cycle: firstSeen}
	attempt(other, "unrelated", firstSeen, true, false, false)
	l.close()
	l, err = openWarmupLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	end := firstSeen.Add(warmupCatchUpAge + time.Second)
	attempt(a, workspace, end.Add(-time.Second), false, false, true)
	a.cycle, b.cycle = end.Add(-time.Minute), end.Add(-time.Minute)
	attempt(a, workspace, end, true, true, false) // Unanchored migration catch-up cannot retry.
	attempt(b, workspace, end, true, false, false)
	attempt(a, workspace, end, false, false, false)
	attempt(b, workspace, end, false, false, false)
	claims, err := l.read()
	if err != nil || len(claims) != 4 || claims[legacyKey] != 1_999_900_000 {
		t.Fatalf("did not preserve the old entry and separate member claims: %v, %v", claims, err)
	}
}

func TestWarmupUpgradeHoldRearmsIfOlderBuildWroteAnotherClaim(t *testing.T) {
	l, err := openWarmupLedger(provisionWarmupState(t))
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	now := time.Unix(2_000_000_000, 0)
	workspace, key := "shared-team", warmupMemberKey("shared-team", "a")
	oldKey := warmupWorkspaceKey(workspace)
	setOldClaim := func(mark time.Time) {
		t.Helper()
		if ok, err := l.claim(oldKey, mark, mark, true); !ok || err != nil {
			t.Fatalf("seed workspace claim: %t %v", ok, err)
		}
	}
	setOldClaim(now)
	if _, _, hold, err := l.claimAttempt(warmupCandidate{key: key}, workspace, now); !hold || err != nil {
		t.Fatalf("first hold = %t, %v", hold, err)
	}
	now = now.Add(warmupCatchUpAge + time.Minute)
	c := warmupCandidate{key: key, cycle: now, anchored: true}
	if ok, _, hold, err := l.claimAttempt(c, workspace, now); !ok || hold || err != nil {
		t.Fatalf("after hold: claim=%t hold=%t err=%v", ok, hold, err)
	}
	if err := l.recordUncertain(key, now, now); err != nil {
		t.Fatal(err)
	}
	newMark := now.Add(time.Minute)
	setOldClaim(newMark)
	if hold, err := l.claimRetry(key, workspace, newMark); !hold || err != nil || l.retries[key].Closed {
		t.Fatalf("changed workspace claim did not block pending retry: hold=%t err=%v", hold, err)
	}
}

func TestWarmupInvalidUpgradeStateFailsClosed(t *testing.T) {
	dir := provisionWarmupState(t)
	data, err := json.Marshal(map[string]warmupUpgradeRecord{warmupWorkspaceKey("test"): {Claim: 10, HoldUntil: 9}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, warmupUpgradeFile), data, 0600); err != nil {
		t.Fatal(err)
	}
	if l, err := openWarmupLedger(dir); err == nil {
		l.close()
		t.Fatal("invalid upgrade guard did not pause warmup")
	}
}
