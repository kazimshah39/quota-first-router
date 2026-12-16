//go:build !windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func provisionWarmupState(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{warmupLedgerLock: "", warmupLedgerFile: "{}", warmupKeyFile: "synthetic-test-key\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestWarmupLedgerExclusiveAndDurable(t *testing.T) {
	dir := provisionWarmupState(t)
	l, err := openWarmupLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	if second, err := openWarmupLedger(dir); !errors.Is(err, errWarmupLedger) {
		second.close()
		t.Fatalf("second owner: %v", err)
	}
	now := time.Unix(2_000_000_000, 0)
	key := warmupMemberKey("account", "test-user")
	c := warmupCandidate{key: key, cycle: now.Add(-time.Minute)}
	if undo, err := l.reserve(c, now); err != nil || undo == nil {
		t.Fatalf("reserve: %v", err)
	}
	l.close()
	l, err = openWarmupLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	r := l.record(key)
	if r.Claim != c.cycle.Unix() || r.AttemptedAt != now.Unix() || r.RetryPending {
		t.Fatalf("bad claim: %+v", r)
	}
	c.cycle = now.Add(48 * time.Hour)
	if undo, err := l.reserve(c, c.cycle); err != nil || undo != nil {
		t.Fatalf("replayed after restart: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, warmupLedgerFile)); err != nil {
		t.Fatal(err)
	}
	if err := l.put(key, r); err == nil {
		t.Fatal("recreated missing journal")
	}
}

func TestWarmupLedgerFailsClosed(t *testing.T) {
	for _, name := range []string{"missing", "corrupt", "public", "symlink", "directory"} {
		t.Run(name, func(t *testing.T) {
			dir := provisionWarmupState(t)
			p := filepath.Join(dir, warmupLedgerFile)
			var err error
			switch name {
			case "missing":
				err = os.Remove(p)
			case "corrupt":
				err = os.WriteFile(p, []byte(`{"account":123}`), 0600)
			case "public":
				err = os.Chmod(p, 0644)
			case "symlink":
				if err = os.Rename(p, p+".real"); err == nil {
					err = os.Symlink(p+".real", p)
				}
			case "directory":
				err = os.Chmod(dir, 0755)
			}
			if err != nil {
				t.Fatal(err)
			}
			if l, err := openWarmupLedger(dir); !errors.Is(err, errWarmupLedger) {
				l.close()
				t.Fatalf("unsafe state accepted: %v", err)
			}
		})
	}
}
