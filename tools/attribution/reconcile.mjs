import { createReadStream } from 'node:fs';
import { createInterface } from 'node:readline';
import { isDeepStrictEqual as equal, parseArgs } from 'node:util';

import { tokens, states, labels } from './contract.mjs';
import { checkRow, Diagnostic, knownKeys, object, requireThat } from './validation.mjs';
import { exportPages } from './pagination.mjs';

const counts = ['rows', ...tokens];
const scope = 'Checks export against database; does not prove that labels are right.';

function parse(text) {
  return JSON.parse(text, (_, value) => {
    if (typeof value === 'number') {
      requireThat(Number.isFinite(value) && (!Number.isInteger(value) || Number.isSafeInteger(value)), 'unsafe_number');
    }
    return value;
  });
}

function options() {
  const names = ['base-url', 'start', 'end', 'ledger'];
  const spec = Object.fromEntries(names.map(k => [k, { type: 'string' }]));
  spec['ledger-complete'] = { type: 'boolean' };
  const { values } = parseArgs({ options: spec });
  const complete = values['ledger-complete'];
  requireThat(!complete || values.ledger, 'ledger_complete_requires_ledger');
  requireThat(values['base-url'] && values.start && values.end, 'missing_argument');
  const url = new URL(values['base-url']);
  requireThat(['https:', 'http:'].includes(url.protocol) && !url.search && !url.hash
    && !url.username && !url.password, 'invalid_base_url');
  url.pathname = `${url.pathname.replace(/\/$/, '')}/api/v1/admin/usage/attribution`;
  url.searchParams.set('start', values.start);
  url.searchParams.set('end', values.end);
  return { url, ledger: values.ledger, complete };
}

async function get(url, key) {
  const response = await fetch(url, { headers: { 'x-api-key': key }, redirect: 'error', signal: AbortSignal.timeout(60000) });
  if (!response.ok) {
    await response.body?.cancel();
    throw new Diagnostic(`http_${response.status}`);
  }
  const envelope = parse(await response.text());
  requireThat(envelope?.code === 0 && object(envelope.data), 'invalid_envelope');
  return envelope.data;
}

function decimalFields(obj, fields) {
  requireThat(object(obj) && fields.every(k => typeof obj[k] === 'string' && /^\d+$/.test(obj[k])), 'invalid_summary');
}

async function getSummary(url, key) {
  const endpoint = new URL(url);
  endpoint.pathname += '/summary';
  const summary = await get(endpoint, key);
  decimalFields(summary.total, counts);
  decimalFields(summary.missing, labels);
  requireThat(object(summary.states), 'invalid_summary');
  for (const [state, bucket] of Object.entries(summary.states)) {
    requireThat(states.includes(state), 'unknown_state');
    decimalFields(bucket, counts);
  }
  return summary;
}

function zeros(fields) {
  return Object.fromEntries(fields.map(k => [k, 0n]));
}

function add(bucket, row) {
  bucket.rows++;
  for (const name of tokens) bucket[name] += BigInt(row[name]);
}

async function collect(url, key, index) {
  const seenIDs = new Set();
  const exportSum = { total: zeros(counts), states: {}, missing: zeros(labels) };
  const endpoint = new URL(url);
  const pages = exportPages(cursor => {
    if (cursor !== undefined) endpoint.searchParams.set('cursor', cursor);
    return get(endpoint, key);
  });
  for await (const items of pages) {
    for (const row of items) {
      checkRow(row);
      requireThat(!seenIDs.has(row.usage_id), 'duplicate_usage_id');
      seenIDs.add(row.usage_id);
      const { state } = row.attribution;
      add(exportSum.total, row);
      add(exportSum.states[state] ??= zeros(counts), row);
      if (state !== 'historic_gap') {
        for (const label of labels) {
          if (!row.attribution[label]) exportSum.missing[label]++;
        }
      }
      if (index && row.request_id !== null) {
        if (!index.has(row.request_id)) index.set(row.request_id, []);
        index.get(row.request_id).push(row);
      }
    }
  }
  return exportSum;
}

function differences(summary, exported) {
  const result = [];
  function compare(prefix, expected, actual, fields) {
    for (const field of fields) {
      if (BigInt(expected?.[field] ?? 0) !== (actual?.[field] ?? 0n)) result.push(`${prefix}.${field}`);
    }
  }
  compare('total', summary.total, exported.total, counts);
  compare('missing', summary.missing, exported.missing, labels);
  for (const state of states) compare(`states.${state}`, summary.states[state], exported.states[state], counts);
  return result;
}

function ledgerOutcome(line, index, used) {
  if (!object(line) || typeof line.request_id !== 'string' || !line.request_id) return 'unmatched';
  const rows = index.get(line.request_id) || [];
  const candidates = rows.filter(row => !used.has(row.usage_id) && ['api_key_id', 'usage_id'].every(k =>
    !Object.hasOwn(line, k) || line[k] === row[k]));
  if (!candidates.length) return 'unmatched';
  if (candidates.length > 1) return 'ambiguous';
  const [row] = candidates;
  used.add(row.usage_id);
  const record = row.attribution;
  const actualLabels = Object.fromEntries(labels.filter(k => Object.hasOwn(record, k)).map(k => [k, record[k]]));
  const matches = ['state', 'claimed_machine', 'reason'].every(k => line[k] === record[k])
    && equal(line.trust, record.trust) && equal(line.labels, actualLabels)
    && line.model === row.model && tokens.every(k => line[k] === row[k]);
  return matches ? 'matched' : 'different';
}

const ledgerKeys = ['request_id', 'usage_id', 'api_key_id', 'labels', 'trust', 'state', 'model',
  ...tokens, 'claimed_machine', 'reason'];

async function checkLedger(file, index, rowCount) {
  const used = new Set();
  const outcomes = { matched: 0, unmatched: 0, ambiguous: 0, different: 0,
    unmatched_lines: [], ambiguous_lines: [], different_lines: [] };
  const groups = [[], [], []];
  let number = 0;
  const stream = createReadStream(file, { encoding: 'utf8' });
  const reader = createInterface({ input: stream, crlfDelay: Infinity });
  try {
    for await (const line of reader) {
      number++;
      if (!line.trim()) continue;
      const entry = parse(line);
      if (object(entry)) {
        requireThat(knownKeys(entry, ledgerKeys), 'unknown_ledger_field');
        for (const k of ['labels', 'trust']) {
          requireThat(!object(entry[k]) || knownKeys(entry[k], labels), 'unknown_ledger_field');
        }
      }
      const priority = entry?.usage_id !== undefined ? 0 : entry?.api_key_id !== undefined ? 1 : 2;
      groups[priority].push({ entry, number });
    }
  } finally {
    reader.close();
    stream.destroy();
  }
  requireThat(groups.some(group => group.length), 'empty_ledger');
  for (const group of groups) {
    for (const { entry, number } of group) {
      const outcome = ledgerOutcome(entry, index, used);
      outcomes[outcome]++;
      const lines = outcomes[`${outcome}_lines`];
      if (lines && lines.length < 20) lines.push(number);
    }
  }
  outcomes.unledgered_rows = Number(rowCount) - used.size;
  return outcomes;
}

async function run() {
  const { url, ledger, complete } = options();
  const key = process.env.SUB2API_ADMIN_KEY;
  requireThat(key, 'missing_admin_key');
  const index = ledger === undefined ? null : new Map();
  const before = await getSummary(url, key);
  const exported = await collect(url, key, index);
  const after = await getSummary(url, key);
  if (!equal(before, after)) return { result: 'unstable' };
  const differencesFound = differences(before, exported);
  const report = { rows: exported.total.rows.toString(), differences: differencesFound };
  let mismatch = differencesFound.length > 0;
  if (index) {
    report.ledger = await checkLedger(ledger, index, exported.total.rows);
    const { unmatched, ambiguous, different } = report.ledger;
    mismatch ||= unmatched + ambiguous + different > 0 || (complete && report.ledger.unledgered_rows > 0);
  }
  return { result: mismatch ? 'mismatch' : 'match', ...report };
}

let report;
try {
  report = await run();
} catch (error) {
  report = { result: 'error', reason: error instanceof Diagnostic ? error.message : 'argument_io_or_json_error' };
}
process.exitCode = { match: 0, mismatch: 1, error: 2, unstable: 3 }[report.result];
console.log(JSON.stringify({ ...report, scope }));
