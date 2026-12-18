# HQ issue 251: Restart gap fix close evidence

## Summary

Both fixes are in fork branch `gptcc/v0.2.28`:

- PR 5 merged as `84f040b90`: `server.shutdown_timeout` (`SERVER_SHUTDOWN_TIMEOUT`) defaults to 30 s; Compose `stop_grace_period` is 45 s.
- PR 6 merged as `8cb0ab6ca`: `activate.ps1 -FromSha`.

## Evidence

- **2026-12-14 15:03 — NIN998 activation:** Binary `b0f24375...`; no forced shutdown; `/health` OK.
- **2026-12-18 — NIN998 re-check:** Gateway `http://127.0.0.1:8080/health` returned `{"status":"ok"}`. Container `sub2api` was healthy.
- **Live binary at re-check:** Sub2API 0.2.30 (commit `bbdd6de93857`, built 2026-12-17), after an update on 2026-12-18 at 08:50 UTC. The live binary and both backups contain the `shutdown_timeout` key; upstream `main` does not.
- **2026-12-18 — Tests:** `python -m pytest deploy/nin998/test_activate.py -q` returned 75 passed on `gptcc/v0.2.28`.

## Notes

- Do not use `-Rollback`; it goes to stock 0.2.27. If the image is recreated, re-run `activate.ps1 -NewSha <sha> -FromSha <live sha>`.
- The SUPERMICRO-VC canonical deploy remains open and out of scope.
