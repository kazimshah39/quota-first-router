# Codex reset warmup: feasibility results

The worker sends a small, cancelable Codex request independently of CPA's scheduler. It uses the same credential and outbound proxy policy as quota polling. The matched standalone CPA build provides a loopback-only account handoff. The worker can warm one account while another is serving traffic. A new normal request may wait at most three seconds for the chosen account. See `host/README.md` for building the matched pair. The former CPA credential-verification path was replaced because it records results in shared account state. Warmup is off by default.

## Native host test

`tests/host_integration.py --warmup-probe` compiles the synthetic `tests/warmup_host_probe.c` adapter, loads it in a disposable CPA container without a network, and simulates a Codex server on loopback. It confirms model discovery, exact-account pinning, a completed response, and no fallback when the pinned account is missing or disabled or its model is unavailable. It holds a subsequent upstream response before headers, then asks CPA to disable or reconfigure the test plugin. The test only releases the synthetic response after checking whether the background call ended on its own.

| CPA | RPC | Change | Stalled model call ended before the fixture released it? |
| --- | --- | --- | --- |
| 8.1.3 (`8cd6817b`) | `host.model.execute` | Disable | No |
| 8.1.3 | `host.model.execute_stream` | Disable | Yes |
| 8.1.3 | `host.model.execute_stream` | Reconfigure | No |
| 8.1.0 (`69607634`) | `host.model.execute_stream` | Reconfigure | No |

Run the reconfigure check with a disposable copy of the target CPA binary (currently expected to fail the cancellation assertion):

```sh
make build
python3 tests/host_integration.py --cpa /absolute/path/to/cli-proxy-api \
  --library dist/quota-first-router.so \
  --warmup-probe execute_stream --probe-lifecycle reconfigure
```

The native ABI starts a background call with no host-issued request context. The [stream call](https://github.com/router-for-me/CLIProxyAPI/blob/8cd6817b/internal/pluginhost/host_model_stream_callbacks.go#L44-L73) does not return a stream ID until model execution starts; `stream_close` therefore cannot cancel a request stalled before that point. CPA closes streams when it unloads the plugin, which explains why streaming passed the disable case but not reconfigure. A Go timeout without a way to cancel and join the native call would only stop waiting on our side. The HTTP operation cancellation API does not cancel the model API.

## Previous credential-verification path

`--warmup-probe verify` runs the exact CPA verification endpoint against the fake Codex upstream. On disposable CPA 8.1.3, the endpoint confirmed the target credential's completed response. In the stalled case, closing the HTTP request disconnected the provider connection before headers, without switching accounts. This demonstrated cancellation, but the CPA verifier also records the result in normal account state. The current worker does not call this verifier. [Operator provisioning](operations.md#optional-codex-warmup) keeps the management key in a protected file.

## Current isolation checks

`--warmup-probe feature` exercises active → reset → idle → warmup → confirmed timer for two members of the same Team workspace with no reported credit balance, checking one separate claim for each member. It also checks that the short prompt has no token cap. `--warmup-probe safe-failure` gives warmup the first turn, then returns a synthetic warmup-only 429. The waiting normal request and future requests still use the same account with unchanged cooldowns. `--warmup-probe priority` checks that B waits while it already has a stream, warms while A is still streaming, and lets the next request through on B when the stalled probe ends. It also checks that A can serve another request without waiting. The standalone aggregate CPA counter was a snapshot; the older router used it instead of a handoff.

`--warmup-probe upgrade` starts with a populated member journal and checks that startup does not repeat either claim. This is a restart test, not a runtime migration. `--early-recovery` leaves warmup off. The fake provider reports a weekly block, then an early refill. A normally selected request completes while another uses an alternative. A second member refuses the request and stays blocked. The fixture verifies that no extra prompt or redemption went upstream. See the [matched build](../host/README.md) for commands.
