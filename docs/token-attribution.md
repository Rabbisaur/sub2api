# Token attribution v1

Count one **persisted usage event**, not one command, request attempt or model reply. Attribution describes the event. It does not change the price, scheduling, deduplication or choice of writer.

## Send claims

```http
X-Sub2api-Attribution: v=1; machine=NIN998; project=sub2api; session=run-42; caller=gpt-build
```

Send one header value, at most 1024 bytes. Use `v=1` exactly once. The four labels are optional. Each key may appear only once. Values must match `^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`. An empty value, malformed pair, extra key or second header invalidates the whole claim.

The gateway removes all spellings of the header before logging or forwarding. A bad claim does not reject the call. Only a fixed reason survives: `multiple_headers`, `header_too_long`, `invalid_pair`, `invalid_value` or `invalid_version`.

The same secret check covers claims, session fallback and operator names. A label must not contain the full non-empty request API key, or the body of a lower-case `sk-` key when that body is at least 8 characters long. Regardless of prefix, any run of 16 consecutive characters shared with the key is also rejected. Key comparisons are case-sensitive. It must not contain `sk-`, `ghp_`, `gho_`, `ghs_`, `github_pat_`, `xoxb-` or `xoxp-` in any letter case. `sk-` must start the value or follow a non-alphanumeric character to trigger the rule. `task-1` is safe. The prefixes `eyJ`, `AIza` and `AKIA` are also rejected anywhere, case-sensitively. These checks recognise patterns, not every possible secret. Use non-sensitive identifiers.

## What the row means

`gateway.attribution_key_bindings` (env `GATEWAY_ATTRIBUTION_KEY_BINDINGS`) defaults to empty. Example: `5=NIN998:gpt-build|gpt-bypass,7=SUPERMICRO`. Use positive key IDs and names matching `[A-Za-z0-9._-]{1,64}`. Invalid entries, duplicate IDs or callers, empty entries and secret-shaped names fail startup. Errors do not quote the setting.

For a Compose deployment, set `gateway.attribution_key_bindings` in the gateway's `config.yaml` (`/app/data/config.yaml` inside the container), then restart the gateway container. Adding `GATEWAY_ATTRIBUTION_KEY_BINDINGS` to `deploy/.env` alone has no effect: the Compose file passes only listed variables. The environment override works only if the container actually receives it.

| Condition, first match wins | State | Labels |
|---|---|---|
| Row predates the contract (SQL NULL) | `historic_gap` on export | Unknown; no backfill |
| No request record, or unreadable stored record | `unavailable` | None; reason below |
| Header supplied but invalid | `invalid` | Ignore all claims and session fallback; apply safe binding |
| No labels resolved | `unlabelled` | None |
| One to three labels resolved | `partial` | Only those present |
| All four resolved | `complete` | All four, even on conflict |

Request records have `v: 1`, `state` and four `trust` entries. Empty labels are omitted. For a bound key, store the operator's machine (`key_bound`) even without a claim. Compare machine names case-insensitively. On disagreement, keep the bound name and store the claim in `claimed_machine` (`conflict`). If the bound name fails the same secret check against the actual key, omit the machine (`missing`). An unbound machine is `asserted` or `missing`.

A claimed caller is `allowlisted` on an exact list match. With a list but no match, keep the caller as `conflict`. Without a list it is `asserted`. Without a claim it is always `missing`. Project and session are `asserted` or `missing`. If no session was claimed, a safe session from `ExtractClientSessionID` is `client_header`. For a composite group, the resolver runs before the target group is known. A Grok call that supplies its session only in `X-Grok-Conv-Id` therefore has session trust `missing`.

A binding shows which machine the operator gave the key to. It does not prove which machine ran the call. Anyone holding the key can claim labels inside its binding.

`batch_image` and `live_finalisation` identify known off-request writers. `missing_request_context` means a repository insert had no record. It warns once without labels. `writer_unspecified` is the database default when an insert omits the column. `unreadable_record` means a non-NULL stored record could not be read as v1. Export and summary require `v` to be the JSON number 1 and `state` to be one of the five stored states above. A present label, `claimed_machine` or `reason` must be a JSON string. If present, `trust` must be an object and its machine, project, session and caller values must be strings. A wrong type (including JSON null) makes the record `unreadable_record`; it contributes no labels. Only SQL NULL is a historic gap.

## Accounting and coverage

For ordinary HTTP calls, read the server's `X-Client-Request-ID`. Its UUID maps to `request_id = client:<uuid>`. Do not substitute a caller-generated UUID. For Responses WebSockets, attribution is fixed at the handshake. Each turn uses its upstream response ID. If it has none, it falls back to the connection's `client:<uuid>`. A second turn with that same ID is dropped by the unique key `(request_id, api_key_id)`. Forced IDs (`web_search:`, `grok-video:`, `grok_audio:`, `grok_realtime:`, `gcache:`) keep their own event identity.

Each auth chain below resolves after authentication. “Request” means the header, binding and fallback determine the state in the table above. A route may finish without writing a row.

| Route or protocol | Auth chain | Usage writer | Expected attribution |
|---|---|---|---|
| `/v1` messages, Responses, chat, embeddings, images, search, Grok media and voice | gateway / API key | Gateway or OpenAI `RecordUsage` worker | Request |
| `/v1beta` model actions and cached content charges | gemini / Google key auth | Gateway usage worker; mandatory worker for cache charges | Request |
| Root aliases, including media and Ark task completion polls | rootRoute / API key | Same protocol writer as `/v1`; completion uses the billing poll | Request |
| `/backend-api/codex` Responses and search | codexDirect / API key | OpenAI usage worker | Request |
| `/antigravity/v1/messages` | antigravity v1 / API key | Gateway usage worker | Request |
| `/antigravity/v1beta/models/*` | antigravity v1beta / Google key auth | Gemini handler to Gateway usage worker | Request |
| `/antigravity/models` | standalone / API key | Model listing; no usage write | Resolved in request only |
| Responses WebSocket turns | gateway, rootRoute or codexDirect / API key | OpenAI turn usage worker | Handshake record |
| Cyber-policy forwarding error | OpenAI HTTP or WS auth chain | `recordCyberPolicyIfMarked` → `RecordCyberPolicyUsageLog`; takes billing ID from response `X-Request-Id`, not `X-Client-Request-ID` | Request record copied before goroutine |
| Async image generation or edit | gateway or rootRoute / API key | Detached request runs the image gateway | Request |
| Batch image settlement | gateway / API key at submission | Batch settlement worker | `unavailable: batch_image` |
| Live finalisation | gateway or codexDirect / API key at setup | Live call finaliser | `unavailable: live_finalisation` |

For Grok video on `/v1` and its root aliases, the row uses the attribution of the poll call that triggers billing, not the submission.

A failed call with no usage row is invisible here. So is a task discarded by an operator's drop policy. Old rows, off-request rows and WS ID collisions cannot be reconstructed from labels. Live gptcc launchers do not all send labels yet.

## Export and reconcile

Both reads require admin usage access (`usage.read`). Supply RFC3339 `start` and `end`. The range is `[start, end)`, at most 31 days. Use a closed **accounting interval**: pick a fixed end in the past and wait for pending writes. Do not slide the end while paging.

- `GET /api/v1/admin/usage/attribution` returns `data.items` in `(created_at, id)` order. `limit` is 1–1000; default 500. Pass `data.next_cursor` unchanged with the same range until it is absent or empty.
- `GET /api/v1/admin/usage/attribution/summary` independently sums the rows and input, output, cache creation and cache read tokens. `data.total` and each entry in `data.states` contain these five counts. `data.missing` counts absent labels, excluding historic gaps. Summary counts are decimal strings; row token counts are JSON numbers.

The export contains usage and key IDs, the stored per-call request ID, creation time, three model fields, four token counts, total and actual cost, billing type and attribution. It excludes key text, key name, user and account data, e-mail, IP, user agent and the `upstream_request_id` column. A WS `request_id` can itself be an upstream response ID. Recognised secret patterns in IDs and model strings become `[redacted]`. Export does not look up key text for comparisons.

For gptcc adoption, read `labelsFromEnv(env)` from the client helper. Its inputs are `SUB2API_ATTR_MACHINE`, `SUB2API_ATTR_PROJECT`, `SUB2API_ATTR_SESSION` and `SUB2API_ATTR_CALLER`. The last is launcher input: replace the caller with the launcher's own name. Use `buildHeader(labels, {apiKey})` to build the request header, or `withAttribution(env, labels)` for the child environment. Do not put credentials in the labels or the ledger.

Set `SUB2API_ADMIN_KEY` in the environment. Compare export totals against the independent summary, optionally also checking a local JSONL ledger:

```sh
node tools/attribution/reconcile.mjs --base-url <url> --start <t> --end <t> [--ledger <jsonl>]
```

Exit codes: **0** match, **1** mismatch, **2** error, **3** unstable. For an unstable interval, let writes settle and repeat with the same bounds.
