# Matched native development pair

Use [cpa-v8.1.13-refill.patch](cpa-v8.1.13-refill.patch) with CPA `2609fdf2c93df26c4178528166f14f9248c4f1b2` and Quota First Router `0.2.3-preview.21`. This is a single patch for both quota recovery and warmup priority. Do not stack earlier prototypes on top. Apply the native service's separate `native-codex-stream-timing-v8.1.13.2.patch` first to preserve stream diagnostics. For a WebSocket 429 delivered after output, the turn forwarder owns the terminal frame. A competing disconnect must not close the client before the error arrives.

## Build and check

From the router checkout with Go 1.26.10, set `CPA_SRC` to a clean checkout of that commit and `TIMING_PATCH` to the absolute path of the native timing patch.

```sh
test "$(git -C "$CPA_SRC" rev-parse HEAD)" = 2609fdf2c93df26c4178528166f14f9248c4f1b2
git -C "$CPA_SRC" apply --check "$TIMING_PATCH" "$PWD/host/cpa-v8.1.13-refill.patch"
git -C "$CPA_SRC" apply "$TIMING_PATCH" "$PWD/host/cpa-v8.1.13-refill.patch"
mkdir -p dist/cpa
host="$PWD/dist/cpa/cli-proxy-api-v8.1.13-stream-timing.2-refill.2"
lib="$PWD/dist/quota-first-router-v0.2.3-preview.21.so"
(cd "$CPA_SRC" && go test -race ./sdk/cliproxy/auth -run 'TestWarmupPriority|TestCodexRefill|TestManager_InFlightSnapshot' &&
 go build -trimpath -buildvcs=false -ldflags '-s -w -X main.Version=8.1.13 -X main.Commit=2609fdf2-native-stream-timing.2-refill.2' -o "$host" ./cmd/server)
CGO_ENABLED=1 GOOS=linux GOARCH=amd64 GOAMD64=v1 CGO_CFLAGS='-O2 -march=x86-64 -mtune=generic' go build -trimpath -buildvcs=false -buildmode=c-shared -ldflags='-X main.buildVersion=0.2.3-preview.21' -o "$lib" .
make test
fixture() { python3 tests/host_integration.py --cpa "$host" --library "$lib" "$@"; }
fixture
fixture --early-recovery
fixture --reset-credits
for mode in priority safe-failure feature upgrade; do fixture --warmup-probe "$mode"; done
```

The fixtures use fake credentials and an isolated provider with Docker networking off. The native service itself does not run in Docker. Never use a controlled live request, redemption or cooldown clear to test this rollout.

## Contract

Both calls require authenticated loopback management. `POST /v8/management/routing/codex-quota` receives member-bound results of the regular quota poll. CPA projects only the matching quota layer out of a **copy** for this scheduler. The actual hold stays in force. Dispatch rechecks the live member, registration, token, resolved model, deadline and restrictions. One execution sequence can own the attempt. Only a completed success from that sequence can release the quota layer. Other models' independent cooldowns survive. A separately confirmed manual redemption uses a pre-redemption guard plus a new usable reading, not CPA's general reset callback.

`POST /v8/management/routing/warmup-priority` grants a brief account-local turn to an idle member. CPA checks the real model and deadlines both before and after the journal claim. Expired quota flags alone do not block warmup, and warmup never clears a hold. Normal work admitted first wins. A committed probe can briefly delay a new unpinned request for the same member only. See [operations](../docs/operations.md) for timing, journal setup, limitations and rollback.
