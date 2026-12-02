package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

const warmupResponsesURL = "https://chatgpt.com/backend-api/codex/responses"
const warmupCodexVersion = "0.166.0"

// Send without CPA's inference-verification health updates. The upstream
// identity and network policy match the credential used for quota polling.
type warmupProbe struct {
	client   *http.Client
	endpoint string
}

func newWarmupProbe() warmupProbe {
	return warmupProbe{client: newHTTPFetcher().client, endpoint: warmupResponsesURL}
}

func (p warmupProbe) send(ctx context.Context, c credential, model string) string {
	client, cleanup, err := codexClientForProxy(p.client, c.ProxyURL)
	if err != nil {
		return "refused"
	}
	defer cleanup()
	body, _ := json.Marshal(map[string]any{
		"model": model, "input": []any{map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "ping"}}}},
		"instructions": "Reply only with OK.", "tools": []any{}, "stream": true, "store": false, "max_output_tokens": 16,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(body))
	if err != nil {
		return "refused"
	}
	req.Header.Set("Authorization", "Bearer "+c.AccessToken)
	req.Header.Set("ChatGPT-Account-ID", c.AccountID)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("User-Agent", "codex_cli_rs/"+warmupCodexVersion)
	req.Header.Set("Version", warmupCodexVersion)
	req.Header.Set("Originator", "codex_cli_rs")
	resp, err := client.Do(req)
	if err != nil {
		return "unknown"
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusRequestTimeout {
		return "refused"
	}
	if resp.StatusCode != http.StatusOK {
		return "unknown"
	}
	read := bufio.NewScanner(io.LimitReader(resp.Body, warmupHTTPMax))
	read.Buffer(make([]byte, 4096), maxUsageBytes)
	for read.Scan() {
		line, ok := strings.CutPrefix(read.Text(), "data:")
		if !ok {
			continue
		}
		var event struct {
			Type string `json:"type"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(line)), &event) != nil {
			continue
		}
		switch event.Type {
		case "response.completed":
			return "sent" // Only subsequent quota evidence confirms the timer.
		case "response.failed", "response.incomplete", "error":
			return "not_confirmed" // Do not replay an explicit stream result.
		}
	}
	return "unknown"
}

func (e *engine) warmupCredential(c warmupCandidate) (credential, bool) {
	raw, err := e.host.Get(c.index)
	var cred credential
	if err != nil || json.Unmarshal(raw, &cred) != nil || cred.Type != "codex" || cred.Disabled || cred.BaseURL != "" ||
		strings.TrimSpace(cred.AccessToken) == "" || strings.TrimSpace(cred.AccountID) == "" || warmupAccountKey(strings.TrimSpace(cred.AccountID)) != c.key {
		return credential{}, false
	}
	if cred.ProxyURL == "" {
		cred.ProxyURL = e.cfg.ProxyURL
	}
	cred.AccountID = strings.TrimSpace(cred.AccountID)
	return cred, true
}
