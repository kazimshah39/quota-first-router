# Quota First Router

## Purpose
Most subscriptions are shared. Maximize useful tokens served before quota resets or others consume it. Prefer quota likely to disappear first. Treat outside use as an estimate, not proof. When the benefit of switching is small, stay on the current account to preserve cache reuse.

Respect pins and provider limits. Route from cached data without waiting for quota checks. Keep requests moving and recover automatically when eligible. Keep the design simple; justify provider differences and complexity with traffic and tests. No legacy interfaces during development; preserve user data.

## Monitor
Show quota left, reset times, the latest pick and why, and anything needing action. Keep diagnostics in activity/history. No settings or extra analytics panels. **Selected** means a plugin pick, not proof of service. **Last read** is the latest successful check across accounts, not a page refresh or a check of every account.

Keep embedded **How it works** (`web/monitor.html`) and `docs/monitor.md` in sync with behavior and labels. Use plain examples. Help must work without private data or network calls, with keyboard and Escape, on phones and in both themes. Test guide changes.

## Native previews
After plugin or monitor changes, qualify a versioned preview and hot reload local native CLIProxyAPI automatically. Follow `docs/operations.md`. Never drain or wait for inference. Guard management writes and unsafe transitions. Keep the previous library and rollback details; never overwrite a loaded library. Verify the version, traffic and unchanged unrelated settings. Leave combos alone. Tell the user where to review. No tag, public release or store update without manual verification and explicit approval.
