package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"
)

const warmupUpgradeFile = "warmup-upgrade.json"
const warmupUpgradeWaiting = "upgrade_wait"

type warmupUpgradeRecord struct {
	Claim     int64 `json:"claim"`
	HoldUntil int64 `json:"hold_until"`
}

func warmupWorkspaceKey(workspace string) string {
	// The original v0.2.2 ledger key. Never use it for a new attempt.
	sum := sha256.Sum256([]byte("codex\x00" + workspace))
	return hex.EncodeToString(sum[:])
}

func (l *warmupLedger) readUpgrade() (map[string]warmupUpgradeRecord, error) {
	if _, err := l.root.Lstat(warmupUpgradeFile); errors.Is(err, os.ErrNotExist) {
		return make(map[string]warmupUpgradeRecord), nil
	}
	f, err := openWarmupRegular(l.root, warmupUpgradeFile)
	if err != nil {
		return nil, errWarmupLedger
	}
	defer f.Close()
	limit := warmupStateBytes(warmupUpgradeFile)
	raw, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	var records map[string]warmupUpgradeRecord
	if err != nil || len(raw) > limit || json.Unmarshal(raw, &records) != nil || records == nil || len(records) > warmupLedgerLimit {
		return nil, errWarmupLedger
	}
	for key, r := range records {
		if decoded, err := hex.DecodeString(key); err != nil || len(decoded) != 32 || r.Claim <= 0 ||
			r.HoldUntil > 253402300799 || r.HoldUntil <= r.Claim || r.HoldUntil-r.Claim <= int64(warmupCatchUpAge/time.Second) {
			return nil, errWarmupLedger
		}
	}
	return records, nil
}

func (l *warmupLedger) workspaceUpgradeHold(entries map[string]int64, workspace string, now time.Time) (hasLegacy, hold bool, err error) {
	key := warmupWorkspaceKey(workspace)
	claim, ok := entries[key]
	if !ok {
		return false, false, nil
	}
	hold, err = l.holdWorkspace(key, claim, now)
	return true, hold, err
}

// Only bypass the old workspace hold when the member has its own newer
// claim and a fixed five-hour timer observed after that claim, followed by
// a natural reset or fresh proof that the fixed timer has become idle. An
// unproven idle episode or weekly-only rollover is not enough.
func (l *warmupLedger) newerMemberCycle(c warmupCandidate, entries map[string]int64, workspace string) bool {
	if c.recovery || (!c.anchored && !c.corrected) {
		return false
	}
	legacy, exists := entries[warmupWorkspaceKey(workspace)]
	member := entries[c.key]
	r := l.cycleRecord(c.key)
	if !exists || member <= legacy+int64(warmupResetJitter/time.Second) || r.ActiveRead <= member+int64(warmupResetGrace/time.Second) {
		return false
	}
	if c.corrected {
		return r.CorrectedAt == c.cycle.Unix() && r.ActiveRead < r.CorrectedAt
	}
	return r.CorrectedAt == 0 && r.ActiveEnd == c.cycle.Unix()
}

// A legacy claim stores a cycle marker, not the time the request was sent.
// In particular, an unanchored marker can be much older than the dispatch.
// Wait a full window from first sight of that claim, across reloads, without
// attributing it to either member. Only the worker reads/writes these guards.
func (l *warmupLedger) holdWorkspace(key string, claim int64, now time.Time) (bool, error) {
	if r, ok := l.upgrade[key]; ok && r.Claim == claim {
		return now.Unix() < r.HoldUntil, nil
	}
	base := max(claim, now.Unix())
	l.upgrade[key] = warmupUpgradeRecord{Claim: claim, HoldUntil: base + int64(warmupCatchUpAge/time.Second) + 1}
	return true, l.write(warmupUpgradeFile, l.upgrade)
}
