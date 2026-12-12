# Token attribution v1

## Launch a client with attribution

Launcher inputs are `SUB2API_ATTR_MACHINE`, `SUB2API_ATTR_PROJECT`,
`SUB2API_ATTR_SESSION`, and `SUB2API_ATTR_CALLER`. An empty variable is absent.
`labelsFromEnv` returns raw, non-empty values without validating them. This
lets the launcher replace even an invalid inherited caller. Validate the final
labels with `buildHeader` or `withAttribution` before starting the child:

```js
import { labelsFromEnv, withAttribution } from './attribution.mjs';

const labels = { ...labelsFromEnv(process.env), caller: 'gpt-build' };
const env = withAttribution(process.env, labels); // pass env to the child
```

`withAttribution` returns a copy. Other newline-separated headers survive;
there will be exactly one `X-Sub2api-Attribution` line. `buildHeader(labels,
{ apiKey })` returns just the value, beginning with `v=1`. All four labels are
optional. A supplied label must be 1-128 ASCII characters, starting with a
letter or digit; the other allowed characters are `.`, `_`, `:`, `/`, and `-`.
Both builders reject control characters and secret patterns. `buildHeader`
checks the optional API key; `withAttribution` checks `ANTHROPIC_AUTH_TOKEN`,
`ANTHROPIC_API_KEY`, and credentials in custom `x-api-key` and `Authorization:
Bearer` lines. Key comparisons ignore surrounding whitespace and empty keys. A label must not contain the full key or share 16 consecutive characters with it. For a lower-case `sk-` key, the label must not contain the body if it is at least 8 characters long. These comparisons are case-sensitive.
Unsafe labels throw instead of being logged or silently omitted. Neither
helper prints the environment. Do not log the resulting headers yourself.

A label is a claim, not an identity. A gateway key binding can supply or
correct the machine. When `trust.machine` is `key_bound` or `conflict`, the
exported `machine` is an operator name: it must match `^[A-Za-z0-9._-]{1,64}$`
and pass the secret check. For example, `_host` is a valid binding but not a
valid client claim. An `asserted` machine and the `claimed_machine` preserved
on conflict both follow the client label rules above. A caller allowlist
checks the claim but does not replace it. A session can come
from a client session header. Read `trust` for provenance, independently of
`state`: even a `complete` record can have conflicts. `historic_gap` on export
means there was no stored attribution record, not that the request asserted
no labels. See `contract-v1.schema.json` (`$defs.record` and `$defs.exportRow`).

## Reconcile a half-open usage interval

Supply the admin credential via `SUB2API_ADMIN_KEY`, not on the command line.
Use an admin key with `usage.read` access and a trusted gateway base URL
(including any deployment prefix, **excluding** `/api/v1`). Use HTTPS outside
local stub tests. The command appends the admin attribution endpoint itself.

```sh
node tools/attribution/reconcile.mjs --base-url "$GATEWAY_BASE_URL" \
  --start 2026-01-01T00:00:00Z --end 2026-01-02T00:00:00Z
```

The gateway validates the RFC3339 interval (at most 31 days). The CLI uses
`x-api-key`, refuses redirects, and reads the summary on either side of the
paginated export. It rejects a repeated cursor and stops before requesting page
100001 (`too_many_pages`). Each row is checked against the v1 field lists,
version, labels, state, trust and reason rules:

| Exported state | `reason` in the record and on a matching ledger line |
| --- | --- |
| `invalid` | Required: `multiple_headers`, `header_too_long`, `invalid_pair`, `invalid_value`, or `invalid_version`. A bound machine does not remove the parse reason. |
| `unavailable` | Required: `batch_image`, `live_finalisation`, `missing_request_context`, `writer_unspecified`, or `unreadable_record` (non-NULL stored record that cannot be read as v1, including a wrong JSON type for a label, `claimed_machine`, `reason`, or a trust value). |
| All other states, including `historic_gap` | Omit `reason`. |

The CLI compares exact integer totals, per-state counts and missing-label counts. Historic gaps contribute to totals but not missing
counts. One JSON report goes to stdout; it contains no request or key values.

| Exit | Result | Meaning |
| ---: | --- | --- |
| 0 | `match` | All comparisons agreed. |
| 1 | `mismatch` | `differences` names disagreeing aggregate fields, or ledger entries did not match. |
| 2 | `error` | No reliable comparison (e.g. HTTP failure, unsafe integer, duplicate ID or pagination loop). |
| 3 | `unstable` | Summaries changed during pagination. Retry on a settled interval. |

This checks export against database. It does not prove that labels are right,
that the readers saw an atomic snapshot, or that unrecorded calls never occurred.

### Compare expected calls

Add `--ledger <file.jsonl>` for a per-call check after the summaries are
stable. Each nonblank UTF-8 line is a JSON object; blank lines are ignored,
and a file with no entries is an error (`empty_ledger`). For example:

```jsonl
{"request_id":"r-123","api_key_id":7,"labels":{"machine":"NIN998","caller":"gpt-build"},"trust":{"machine":"key_bound","project":"missing","session":"missing","caller":"allowlisted"},"state":"partial","model":"example","input_tokens":20,"output_tokens":8,"cache_creation_tokens":0,"cache_read_tokens":4}
```

Use the exported `request_id`: it is the per-call ID as stored. For WebSocket
turns it is the **upstream response ID**. It is not necessarily a unique join
key. Include numeric `api_key_id` or `usage_id` (or both) when needed. A
null ID on an old row still counts in the sums but cannot join. Absent model
variants export as empty strings; `[redacted]` in a request ID or model is the
gateway's replacement for a secret-pattern match. Costs are JSON numbers.

The CLI processes entries with `usage_id` first, then entries with `api_key_id`,
then the remaining entries (file order within each group). A missing request
ID, no remaining candidate or multiple remaining candidates is a
mismatch; the checker does not use expected labels to break a tie. A unique
candidate is consumed once, even if its fields differ. Token counts are safe
JSON integers. Compare `labels` as an exact object (omit absent labels) and
`trust` as stored (omit it if absent). Include top-level `claimed_machine` and
`reason` exactly when present in the record. Unknown ledger fields are errors.

`ledger.unmatched_lines`, `ambiguous_lines` and `different_lines` each give up
to 20 physical, one-based line numbers in processing order; the corresponding
counts include every entry. No line content is printed. `ledger.unledgered_rows`
counts exported rows not consumed by a unique join. By default a ledger can
cover a subset of the interval. Use `--ledger <file.jsonl> --ledger-complete`
to require every row to be consumed (otherwise exit 1). The flag alone is an
argument error.

## Local verification

Run `node --test tools/attribution/` from the repository root with a current
Node release. The CLI tests launch real Node processes against loopback stub
servers, not the gateway. No packages or client credentials are required.
