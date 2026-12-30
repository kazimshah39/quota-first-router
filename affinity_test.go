package main

import (
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestAffinityScopedIsolationAndExpiry(t *testing.T) {
	var m affinityMemory
	request := func(model, scope, session string) pluginapi.SchedulerPickRequest {
		return pluginapi.SchedulerPickRequest{Model: model, Options: pluginapi.SchedulerOptions{Metadata: map[string]any{"caller_scope": scope, "canonical_session_id": session}}}
	}
	base, ok := affinityDigest("gpt-5", request("gpt-5", "caller", "session"))
	if !ok {
		t.Fatal("missing digest")
	}
	m.put(base, "account", testNow)
	for _, req := range []pluginapi.SchedulerPickRequest{request("gpt-6", "caller", "session"), request("gpt-5", "other", "session"), request("gpt-5", "caller", "other")} {
		d, ok := affinityDigest(routeModel(req.Model), req)
		if !ok || m.get(d, testNow) != "" {
			t.Fatal("scope crossed")
		}
	}
	fallback, ok := affinityDigest("gpt-5", request("gpt-5", "", "session"))
	if !ok || fallback == base || m.get(fallback, testNow) != "" {
		t.Fatal("scoped affinity leaked to fallback")
	}
	m.put(fallback, "fallback", testNow)
	if m.get(base, testNow) != "account" {
		t.Fatal("fallback overwrote scoped affinity")
	}
	if m.get(fallback, testNow.Add(10*time.Minute)) != "" {
		t.Fatal("fallback did not expire")
	}
	if m.get(base, testNow.Add(9*time.Minute)) != "account" || m.get(base, testNow.Add(10*time.Minute)) != "" {
		t.Fatal("wrong expiry")
	}
}

func TestAffinityCloseAndUrgent(t *testing.T) {
	for _, tc := range []struct {
		first, second int
		want          bool
	}{{60, 74, true}, {60, 76, false}, {5, 6, false}, {55, 60, true}} {
		a := ranked{deadline: testNow.Add(time.Duration(tc.first) * time.Minute)}
		b := ranked{deadline: testNow.Add(time.Duration(tc.second) * time.Minute), recent: true}
		f := newFinalists([]ranked{a, b}, testNow, -1)
		won, _ := f.better(b, a)
		if won != tc.want {
			t.Fatalf("%+v: got %v", tc, won)
		}
	}
}
