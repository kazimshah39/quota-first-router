package main

import (
	"errors"
	"testing"
	"time"
)

func TestWeeklyPriorityHoursConfig(t *testing.T) {
	for _, tt := range []struct {
		yaml string
		want weeklyPriorityHours
	}{
		{"", 12}, {"1", 1}, {"6", 6}, {"24", 24}, {"48", 48},
		{"0", 0}, {"-1", 0}, {"49", 0}, {"1.5", 0}, {"'12'", 0}, {"true", 0}, {"[12]", 0},
	} {
		t.Run(tt.yaml, func(t *testing.T) {
			raw := "weekly_reset_priority: true\n"
			if tt.yaml != "" {
				raw += "weekly_reset_priority_hours: " + tt.yaml
			}
			cfg, err := decodeConfig([]byte(raw))
			if tt.want == 0 {
				if !errors.Is(err, errWeeklyPriorityHours) {
					t.Fatalf("expected validation error, got %v", err)
				}
				return
			}
			if err != nil || cfg.WeeklyResetPriorityHours != tt.want || cfg.weeklyPriorityWindow() != time.Duration(tt.want)*time.Hour {
				t.Fatalf("config = %+v, error = %v", cfg, err)
			}
		})
	}
	// Management PATCH uses null to remove the override and restore the default.
	cfg, err := decodeConfig([]byte("weekly_reset_priority_hours: null\n"))
	if err != nil || cfg.WeeklyResetPriorityHours != 12 || cfg.weeklyPriorityWindow() != 0 {
		t.Fatalf("reset hours with switch off: %+v, %v", cfg, err)
	}
}

func TestConfiguredWeeklyPriorityWindowSelection(t *testing.T) {
	for _, tt := range []struct {
		name   string
		cfg    string
		until  time.Duration
		winner string
	}{
		{"six-hour too soon", "weekly_reset_priority: true\nweekly_reset_priority_hours: 6", 8 * time.Hour, "a"},
		{"24-hour within window", "weekly_reset_priority: true\nweekly_reset_priority_hours: 24", 8 * time.Hour, "d"},
		{"24-hour exact boundary", "weekly_reset_priority: true\nweekly_reset_priority_hours: 24", 24 * time.Hour, "d"},
		{"24-hour outside boundary", "weekly_reset_priority: true\nweekly_reset_priority_hours: 24", 24*time.Hour + time.Nanosecond, "a"},
		{"switch off ignores number", "weekly_reset_priority_hours: 48", 8 * time.Hour, "a"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := decodeConfig([]byte(tt.cfg))
			if err != nil {
				t.Fatal(err)
			}
			e := newEngine(nil, nil, cfg)
			e.now = func() time.Time { return testNow }
			e.states = map[string]accountState{"a": readyState(20, 30), "b": readyState(120, 20), "d": readyState(240, 10)}
			for _, state := range e.states {
				state.Snapshot.Weekly.ResetsAt = ptrTime(testNow.Add(72 * time.Hour))
				state.Snapshot.weeklyPriorityWindow = &state.Snapshot.Weekly
			}
			e.states["d"].Snapshot.Weekly.ResetsAt = ptrTime(testNow.Add(tt.until))
			if got := e.pick(fixtureRequest()); !got.Handled || got.AuthID != tt.winner {
				t.Fatalf("pick = %+v, want %q", got, tt.winner)
			}
		})
	}
}
