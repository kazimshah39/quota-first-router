package main

import (
	"runtime"
	"testing"
)

// Private state is intentionally disabled on Windows until ACL and durable
// replacement support are available. Keep in-memory routing tests portable.
func requirePrivateState(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("private state requires Unix file permissions")
	}
}

func TestWindowsPrivateStateFailsClosed(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows private-state policy")
	}
	if warmupPrivateMode(0700, true) || warmupPrivateMode(0600, false) {
		t.Fatal("Unix mode bits must not authorize private state on Windows")
	}
	if ledger, err := openWarmupLedger(t.TempDir()); err == nil || ledger != nil {
		t.Fatal("private ledger unexpectedly opened on Windows")
	}
}
