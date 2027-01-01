# Matched native development pair

## 8.1.31 Claude cooldown logging (local preview only)

Apply [cpa-claude-cooldown-log.patch](cpa-claude-cooldown-log.patch) after the stream outcome bridge below, on the same staged host tree. For a single eligible Claude candidate in cooldown, log the first warning per model, account and deadline and at most one per minute thereafter while the key remains cached. The per-manager cache resets at 128 keys. This affects only warning output, not selection, cooldowns or fallback. Test with `go test -race ./sdk/cliproxy/auth -run 'TestRepeatCooldownLog|TestWarnLogAuthUnavailable'`. Build as below with the `-log.1` commit suffix and a new build timestamp and output file. Activation requires a host restart, not a plugin reload.

## 8.1.31 stream outcome bridge (local preview only)

[cpa-stream-outcome.patch](cpa-stream-outcome.patch) is incremental against the **complete staged working tree**, not the upstream commit, saved at `/home/k/backups/cpa-update-20261218.1S7IwOsl/host`. Its staged binary diff SHA-256 is `634fc1c536c8cfb02ec0ed164359e8509ce901194e8517855c58a1734d5c40a6`. Use an independent copy of that tree and its staged index; never alter the backup. The local scratch copy is `.local/efficiency/host`. This patch must be paired with the new Combo and router previews; it is not a release or deployment.

```sh
export PATH="$HOME/.local/share/go/bin:$PATH"
export CPA_SRC="$PWD/.local/efficiency/host"
# On a fresh copy of the saved working tree and staged index:
git -C "$CPA_SRC" apply --check "$PWD/host/cpa-stream-outcome.patch"
git -C "$CPA_SRC" apply "$PWD/host/cpa-stream-outcome.patch"
(cd "$CPA_SRC" && go test -race ./internal/streamdelivery ./internal/pluginhost -run 'TestCorrelation|TestConcurrentTracking|TestDelivery|TestHostModelStream' -count=1 && go test -race ./sdk/cliproxy/auth -run '^TestManagerPluginSchedulerSelectionID$' -count=1)
mkdir -p .local/efficiency/bin
(cd "$CPA_SRC" && CGO_ENABLED=1 GOOS=linux GOARCH=amd64 GOAMD64=v1 go build -trimpath -buildvcs=false -ldflags '-s -w -X main.Version=8.1.31 -X main.Commit=4bcc50d0f-native-stream-timing.2-refill.2-smart.1-delivery.1 -X main.BuildDate=2026-12-18T03:17:30Z' -o "$OLDPWD/.local/efficiency/bin/cli-proxy-api-v8.1.31-delivery.1" ./cmd/server)
```

Combo may add `outcome` to its owned `host.model.stream_close` callback: `empty_stream`, `failed_before_output`, `forwarded`, or `interrupted`. The host sends only `{selection_id,outcome}` to the active `quota-first-router` plugin using the internal `routing.delivery` method. It uses the actual host-generated scheduler selection and an execution-scoped tracker; it does not accept an identity from Combo. Streams with missing ownership, cancellation, missing selection, another scheduler, or more than one upstream attempt do not produce an event. This deliberately drops ambiguous retries rather than guessing. At EOF the stream is released immediately; its owner-scoped receipt expires after five seconds or on callback cleanup. Notification is bounded, nonblocking, best effort, and not retried. `forwarded` does not prove client receipt. No public endpoint or usage event is added. This preview uses the JSON native plugin ABI, not binary ABI v2.

Use CPA `2609fdf2c93df26c4178528166f14f9248c4f1b2` and Quota First Router `0.3.0-preview.5`. The [refill patch](cpa-v8.1.13-refill.patch) includes both quota recovery and warmup priority. Smart Routing activity tracking needs one additional patch. Do not stack earlier prototypes on top. Apply the native service's separate `native-codex-stream-timing-v8.1.13.2.patch` first to preserve stream diagnostics. For a WebSocket 429 delivered after output, the turn forwarder owns the terminal frame. A competing disconnect must not close the client before the error arrives.

## Smart activity host (local build only)

[cpa-smart-activity.patch](cpa-smart-activity.patch) is an **incremental** patch for the exact stream-timing.2-refill.2 source below. Apply it last, not directly to upstream. From the router checkout with Go 1.26.10, set `CPA_SRC` to a clean checkout of that commit and `TIMING_PATCH` to the absolute path of the native timing patch.

```sh
export PATH="$HOME/.local/share/go/bin:$PATH"
test "$(git -C "$CPA_SRC" rev-parse HEAD)" = 2609fdf2c93df26c4178528166f14f9248c4f1b2
git -C "$CPA_SRC" apply --check "$TIMING_PATCH" "$PWD/host/cpa-v8.1.13-refill.patch"
git -C "$CPA_SRC" apply "$TIMING_PATCH" "$PWD/host/cpa-v8.1.13-refill.patch"
git -C "$CPA_SRC" apply --check "$PWD/host/cpa-smart-activity.patch" &&
git -C "$CPA_SRC" apply "$PWD/host/cpa-smart-activity.patch"
mkdir -p dist/cpa
host="$PWD/dist/cpa/cli-proxy-api-v8.1.13-stream-timing.2-refill.2-smart.1"
(cd "$CPA_SRC" &&
 go test -race ./sdk/cliproxy/auth -run 'TestCodexActivity|TestWarmupPriority|TestCodexRefill|TestManager_InFlightSnapshot' &&
 go test ./internal/client/codex/live ./internal/api -run 'TestStandardRealtimeCallMapsModelAndLocation|TestHandleDirectWebsocketRelaysStandardRealtimeFrames|TestHandleSidebandPinsAuthAndRelaysBidirectionally|TestHandleHangupForwardsPinnedOAuthCall|TestCodexAlphaSearchForwardsRequest' &&
 go build -trimpath -buildvcs=false -ldflags '-s -w -X main.Version=8.1.13 -X main.Commit=2609fdf2-native-stream-timing.2-refill.2-smart.1' -o "$host" ./cmd/server)
```

The existing authenticated loopback `POST /v8/management/routing/codex-quota` reply adds `"activity":{"epoch":"…","sequence":42,"active":0}` on a member- and token-matched poll, including when there is **no cooldown**. There is no new endpoint, permission, poll or upstream request. Capture, invalid identity, disabled or sign-in-required accounts and unavailable tracking give no activity evidence.

- `epoch` is random per manager run. `sequence` is a nondecreasing unsigned 64-bit marker for this workspace/user, not a request count. It can jump on admissions, attempts and producer starts. `active` counts outstanding reservations, not unique requests. A canceled stream stays busy while its producer drains. Pins, retries, token counts, operator verification, Alpha Search and retained realtime calls also count, regardless of which scheduler picked the account.
- Unknown Codex member activity counts against every member while running and advances every marker even if it finishes between polls. At 8,192 historical members, new-member churn advances all markers before clearing history; active reservations remain. Clock exhaustion or enabling Home disables the evidence for the rest of the run.
- Only compare two matched samples in the same epoch. Both must have zero active reservations and the same sequence for the interval to look quiet. Missing evidence is **unknown**, never quiet. This describes local CPA work, not usage outside CPA or proof of which request consumed quota.

## Smart Routing plugin and checks

```sh
lib="$PWD/dist/quota-first-router-v0.3.0-preview.5.so"
CGO_ENABLED=1 GOOS=linux GOARCH=amd64 GOAMD64=v1 CGO_CFLAGS='-O2 -march=x86-64 -mtune=generic' go build -trimpath -buildvcs=false -buildmode=c-shared -ldflags='-X main.buildVersion=0.3.0-preview.5' -o "$lib" .
make test
fixture() { python3 tests/host_integration.py --cpa "$host" --library "$lib" "$@"; }
fixture
fixture --manual-priority
fixture --early-recovery
fixture --reset-credits
for mode in priority safe-failure feature upgrade; do fixture --warmup-probe "$mode"; done
```

The fixtures use fake credentials and an isolated provider with Docker networking off. The native service itself does not run in Docker. Never use a controlled live request, redemption or cooldown clear to test this rollout.

## Contract

Both calls require authenticated loopback management. `POST /v8/management/routing/codex-quota` receives member-bound results of the regular quota poll. CPA projects only the matching quota layer out of a **copy** for this scheduler. The actual hold stays in force. Dispatch rechecks the live member, registration, token, resolved model, deadline and restrictions. One execution sequence can own the attempt. Only a completed success from that sequence can release the quota layer. Other models' independent cooldowns survive. A separately confirmed manual redemption uses a pre-redemption guard plus a new usable reading, not CPA's general reset callback.

`POST /v8/management/routing/warmup-priority` grants a brief account-local turn to an idle member. CPA checks the real model and deadlines both before and after the journal claim. Expired quota flags alone do not block warmup, and warmup never clears a hold. Normal work admitted first wins. A committed probe can briefly delay a new unpinned request for the same member only. See [operations](../docs/operations.md) for timing, journal setup, limitations and rollback.
