# Isolated token attribution contract test

From the repository root, with Node and a Linux Docker engine:

    node tools/attribution/e2e/run.mjs --work-dir <absolute-directory-outside-repo>

The driver builds this worktree using `golang:1.27.5-alpine` and the shared Go caches.
It needs `postgres:18-alpine`, `redis:8-alpine`, `node:24-alpine` and `alpine:3.20`.
The client and both synthetic API protocols run on an internal network; nothing is published.
A unique subdirectory holds the temporary binary. Credentials and ledgers die with the containers.
A FAIL line or setup error exits 1. Negative controls must detect the specified differences.

The matrix reconciles 27 calls, including two historic gaps. One call puts its
own client key body (without `sk-`) in `session`; it must have no labels and
report `invalid` / `invalid_value`. The other `invalid_value` is a secret-pattern
claim. The label-swap and persisted-token controls must both fail reconciliation.

The full gateway log (stdout and stderr, including setup) must contain the admin
e-mail exactly once, on first-time setup. After restart the count must be zero.
Both log scans, export pages, summary and stored attribution must contain no
client key or client key body, upstream key, admin key, or secret-shaped test
value. Upstream header inspection also checks for all client key bodies.
