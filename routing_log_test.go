package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type logHost struct {
	authHost
	logs []map[string]string
}

func (h *logHost) log(fields map[string]string) { h.logs = append(h.logs, fields) }

func TestRoutingLogsCorrelateWithoutPrivateData(t *testing.T) {
	host := &logHost{}
	p := &pluginRuntime{host: host}
	trace, selection := "0f1e2d3c", "123e4567-e89b-12d3-a456-426614174000"
	p.logPick("callback", pluginapi.SchedulerPickRequest{Model: "gpt-6.2-sol", Stream: true, Options: pluginapi.SchedulerOptions{Metadata: map[string]any{
		"trace_id": trace, pluginapi.SelectionIDMetadataKey: selection, "prompt": "private prompt",
	}}}, pluginapi.SchedulerPickResponse{AuthID: "private-account.json", Handled: true})
	raw, _ := json.Marshal(pluginapi.UsageRecord{
		RequestID: "123e4567-e89b-12d3-a456-426614174001", TraceID: trace, SelectionID: selection,
		Provider: "codex", Model: "gpt-6.2-sol", APIKey: "private-client-key", AuthID: "private-account.json",
		Stream: true, TTFT: 1250 * time.Millisecond, Latency: 2 * time.Second,
		Failed: true, Failure: pluginapi.UsageFailure{StatusCode: 502, Body: "private upstream body"},
	})
	p.logUsage(raw)
	if len(host.logs) != 2 || host.logs[0]["host_callback_id"] != "callback" || host.logs[1]["host_callback_id"] != "" {
		t.Fatalf("unexpected logs: %#v", host.logs)
	}
	var pick, usage map[string]any
	for i, out := range []*map[string]any{&pick, &usage} {
		message := host.logs[i]["message"]
		if strings.Contains(message, "private") || json.Unmarshal([]byte(message[strings.Index(message, "{"):]), out) != nil {
			t.Fatalf("unsafe or invalid log: %s", message)
		}
	}
	if pick["account"] == "" || pick["account"] != usage["account"] || pick["trace_id"] != trace || usage["selection_id"] != selection ||
		usage["cpa_ttft_ms"] != float64(1250) || usage["status"] != float64(502) || pick["handled"] != true {
		t.Fatalf("logs do not correlate: pick=%v usage=%v", pick, usage)
	}
}

func TestRoutingIDsOnlyAcceptsOpaqueHostIDs(t *testing.T) {
	for _, id := range []string{"private1", "0f1e2d3", "123e4567-e89b-12d3-a456-42661417400Z"} {
		if routingID(id, true) != "" {
			t.Fatalf("accepted %q", id)
		}
	}
	if routingID("0f1e2d3c", false) != "" || routingID("0f1e2d3c", true) == "" {
		t.Fatal("short ID handling changed")
	}
}
