package main

import "time"

// reserveDispatch runs on the single warmup worker. A returned undo is only
// valid before calling the transport. Restore the earlier records in an order
// that never leaves a retry pointing at a missing initial attempt on disk.
func (l *warmupLedger) reserveDispatch(c warmupCandidate, workspace string, now time.Time) (claimed, catchUp, hold bool, undo func() error, err error) {
	entries, err := l.read()
	if err != nil {
		return false, false, false, nil, err
	}
	prior, hadClaim := entries[c.key]
	retry, hadRetry := l.retries[c.key]
	if c.retry {
		if _, hold, err = l.workspaceUpgradeHold(entries, workspace, now); hold || err != nil {
			return false, false, hold, nil, err
		}
		if err = l.closeRetry(c.key); err != nil {
			return false, false, false, nil, err
		}
		return true, false, false, func() error {
			l.retries[c.key] = retry
			return l.write(warmupRetryFile, l.retries)
		}, nil
	}

	cycle := l.cycleRecord(c.key)
	claimed, catchUp, hold, err = l.claimPrepared(c, workspace, now, entries)
	if err != nil || !claimed {
		return claimed, catchUp, hold, nil, err
	}
	return true, catchUp, false, func() error {
		// If interrupted during restore, prefer losing a catch-up slot to
		// reclassifying an existing claim as an unattempted warmup.
		if hadClaim {
			entries[c.key] = prior
		} else {
			delete(entries, c.key)
		}
		if err := l.write(warmupLedgerFile, entries); err != nil {
			return err
		}
		if hadRetry {
			l.retries[c.key] = retry
		}
		if current := l.cycleRecord(c.key); current != cycle {
			return l.writeCycles(map[string]warmupCycleRecord{c.key: cycle})
		}
		return nil
	}, nil
}
