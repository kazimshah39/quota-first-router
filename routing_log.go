package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// A process-local key keeps common credential filenames from being guessed
// from their log fingerprints. Picks and usage share the key until reload.
var routingLogKey = []byte(rand.Text())

func accountFingerprint(id string) string {
	if id == "" {
		return ""
	}
	h := hmac.New(sha256.New, routingLogKey)
	_, _ = h.Write([]byte(id))
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// Only log CPA's opaque trace/selection IDs, not arbitrary metadata strings.
func routingID(id string, allowShort bool) string {
	switch len(id) {
	case 8:
		if !allowShort {
			return ""
		}
	case 36:
	default:
		return ""
	}
	for i, c := range []byte(id) {
		if len(id) == 36 && (i == 8 || i == 13 || i == 18 || i == 23) {
			if c != '-' {
				return ""
			}
		} else if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return ""
		}
	}
	return id
}

func (p *pluginRuntime) logPick(callbackID string, req pluginapi.SchedulerPickRequest, pick pluginapi.SchedulerPickResponse) {
	trace, _ := req.Options.Metadata["trace_id"].(string)
	selection, _ := req.Options.Metadata[pluginapi.SelectionIDMetadataKey].(string)
	fields := map[string]any{
		"model": req.Model, "stream": req.Stream, "handled": pick.Handled,
		"excluded_count": len(pick.ExcludeCandidates),
	}
	if id := accountFingerprint(pick.AuthID); id != "" {
		fields["account"] = id
	}
	p.logRouting(callbackID, "codex pick", trace, selection, fields)
}

func (p *pluginRuntime) logUsage(raw []byte) {
	// Inspect structured quota failures in memory only. Never log or store
	// upstream bodies, headers or client keys.
	var record struct {
		Provider, TraceID, SelectionID, RequestID, AuthID, AuthIndex, Model string
		RequestedAt                                                         time.Time
		Stream, Failed                                                      bool
		TTFT, Latency                                                       time.Duration
		Failure                                                             struct {
			StatusCode int
			Body       string
		}
	}
	if json.Unmarshal(raw, &record) != nil || record.Provider != "codex" || record.AuthID == "" {
		return
	}
	if record.Failed && record.Failure.StatusCode == 429 {
		if e := p.active.Load(); e != nil {
			e.priorityFailure(record.AuthID, record.AuthIndex, record.RequestedAt, record.Failure.Body)
		}
	}
	if routingID(record.TraceID, true) == "" {
		return
	}
	fields := map[string]any{
		"model": record.Model, "stream": record.Stream, "failed": record.Failed,
		"account": accountFingerprint(record.AuthID), "latency_ms": record.Latency.Milliseconds(),
	}
	if record.TTFT > 0 {
		fields["cpa_ttft_ms"] = record.TTFT.Milliseconds()
	}
	if record.Failed && record.Failure.StatusCode >= 400 && record.Failure.StatusCode <= 599 {
		fields["status"] = record.Failure.StatusCode
	}
	if id := routingID(record.RequestID, false); id != "" {
		fields["usage_id"] = id
	}
	p.logRouting("", "codex usage", record.TraceID, record.SelectionID, fields)
}

func (p *pluginRuntime) logRouting(callbackID, event, trace, selection string, fields map[string]any) {
	h, ok := p.host.(interface{ log(map[string]string) })
	if !ok {
		return
	}
	if id := routingID(trace, true); id != "" {
		fields["trace_id"] = id
	}
	if id := routingID(selection, false); id != "" {
		fields["selection_id"] = id
	}
	data, _ := json.Marshal(fields)
	h.log(map[string]string{
		"host_callback_id": callbackID, "level": "info", "message": "quota-first-router: " + event + " " + string(data),
	})
}
