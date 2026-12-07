# Weekly token usage report

`usage_report.py` uses Python 3.11+ and the standard library to report gateway
usage by host and project, and native Claude usage from one host's transcripts.
The host needs IANA time-zone data available to `zoneinfo` (or use `--tz UTC`
if only UTC data is available).

```sh
python tools/usage-report/usage_report.py --week 2026-W49 --gateway-csv gateway.csv --transcripts path/to/.claude/projects --host laptop --key-host 1=laptop --expect-host laptop --json usage.json --md usage.md
```

Use `--start ISO --end ISO` instead of `--week` for a custom half-open window.
Bounds without an offset use `--tz` (default `Europe/Amsterdam`); source
timestamps must have an offset. Use `--gateway docker` in place of `--gateway-csv`
to read from the local `sub2api-postgres` container. Without output paths the CLI
prints the summary and any warnings. `--top` limits the Markdown ranking (default 20).

## Gateway reconciliation

The report always checks project subtotals against gateway totals for each host
and family. Docker mode also runs a separate read-only aggregate query for the
same window. If the Docker window has not ended, both queries and transcript
counts use the same exclusive UTC cutoff captured before the first query, but
an in-window row that commits between the queries can still cause a mismatch.
With `--gateway-csv`, pass `--control-csv PATH` to supply independent aggregates
for that window, with the exact header below and one integer data row:

```csv
rows,input,output,cache_read,cache_write
2,2000,40,6000,8
```

The control compares the row count and all four token sums across every host
and family in the window. An independent match reports `PASS (independent control)`.
Without a control, CSV mode reports `PASS (internal only, no independent control)`.
A mismatch exits with code 3 and prints the signed differences without writing
reports. The summary and reports include gateway rows read and rows outside the window.

## Metadata contract

- Machine = the gateway API key (one key per host; mapping passed by `--key-host`). The docker NAT hides the
  client IP, so the key is the only machine signal.
- Project = Claude Code session id. Claude Code sends it on every call; the gateway stores it in
  `usage_logs.session_id`; the earliest timestamped transcript record for the session with a `cwd`
  gives its label. Undated records rank last; ties use sorted file order, then line order.
  The transcript folder name is used only if no scanned record for the session has a `cwd`.
- `--gpt-build-ledger PATH` optionally adds session attributions not already in the transcripts.
  A valid `child_session_id` takes precedence over reading the first top-level session ID
  string in `<out>/stream.jsonl`. Independently, a valid absolute `repo` (the Git common
  directory) supplies the project name without a Git call; otherwise the report resolves
  `workdir`. Old records use both fallbacks. The ledger's `session_id`, `project`, and `host`
  are not used for attribution. Transcripts take precedence, and the first ledger record
  for a session wins. Coverage includes launcher fields selected per valid record; stream
  counts cover only legacy reads.
- Transcript cwds and ledger workdirs are resolved to the shared Git repository name when
  available, so worktrees use the main project label. The report caches Git results per path
  and ignores inherited `GIT_*` variables during resolution. Deleted worktrees cannot be
  resolved by Git and use the fallback rules: a `<project>-wt/` component with a child maps to
  `<project>`, `/.feng-memory/worktrees/` maps to `Obsidian-Vault`, and other paths use the
  existing path-based label. Pass `--no-git-resolve` to skip Git calls and use fallback
  labels for paths; a valid ledger `repo` still supplies the project name.
- Repeat `--label-map 'REGEX=LABEL'` to override fallback labels (for example,
  `--label-map 'claude-bot-wt/wt-inbox=Inbox'`). The first Python regex search that matches
  wins, before the built-in rules. Paths use `/` separators and keep their original case.
  These rules do not override a resolved Git repository name.
- Calls without a session id (plain scripts) are `unattributed:no-session-id`; a launcher that wants project
  attribution for them must use a per-project key or send a Claude Code style session id.
- Native Claude calls do not pass the gateway; they come only from each host's transcripts.

## Limits

- Only one transcript host is read per run. Coverage indicates source presence,
  not completeness. Files with modification times more than one day before the
  window start are not scanned, even for session attribution. Token counts still
  use only records inside the window.
- GPT-build children keep no transcript (`--no-session-persistence`); attribution
  relies on the ledger. Records without a usable `child_session_id` also need the
  `out` folder and its stream.
- The cross-check is gateway divided by GPT transcript usage for transcript-matched
  sessions only. A zero transcript denominator is `null` in JSON and `n/a` in Markdown.
  Workload counts are per row, broken down by launcher and attribution source.
- Family split compares native Claude usage from `--host` only with gateway GPT
  usage. The Total row has no GPT share if any host with positive gateway GPT
  tokens lacks transcripts. Other hosts have no Claude figure or GPT share. A
  zero combined total also has no share. Shares are shown to one decimal place.
  Non-GPT gateway families stay in the gateway totals but are excluded from the
  Family split; their row counts appear in warnings on stdout and in both reports.
- JSON retains the full ranking and up to five raw cwd examples per project.
  Review those paths before sharing reports. API key names and values are not
  included in the reports.
