import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { mkdtemp, rm, writeFile } from 'node:fs/promises';
import http from 'node:http';
import path from 'node:path';
import { once } from 'node:events';
import test from 'node:test';

const admin = 'stub-only-unique-credential';
const endpoint = '/api/v1/admin/usage/attribution';
const start = '2026-01-01T00:00:00Z';
const end = '2026-01-02T00:00:00Z';
const cursor = 'a/+==&';
const tokenFields = ['input_tokens', 'output_tokens', 'cache_creation_tokens', 'cache_read_tokens'];
const trust = { machine: 'key_bound', project: 'asserted', session: 'asserted', caller: 'allowlisted' };
const rows = ['one', 'two'].map((project, i) => ({
  usage_id: i + 1, api_key_id: 7, request_id: `request-${i}`, created_at: start,
  model: 'model', upstream_model: 'upstream', requested_model: 'requested',
  input_tokens: i ? 2 : Number.MAX_SAFE_INTEGER, output_tokens: 3, cache_creation_tokens: 4, cache_read_tokens: 5,
  actual_cost: 0.1, total_cost: 0.2, billing_type: 0,
  attribution: { v: 1, project, machine: 'host', caller: 'launcher', session: 'task-1', state: 'complete', trust },
}));
const total = { rows: '2', input_tokens: '9007199254740993', output_tokens: '6',
  cache_creation_tokens: '8', cache_read_tokens: '10' };
const summary = { total, states: { complete: total }, missing: { machine: '0', project: '0', session: '0', caller: '0' } };

function entry(row) {
  const { machine, project, session, caller, state, trust } = row.attribution;
  return { request_id: row.request_id, labels: { machine, project, session, caller }, state, trust, model: row.model,
    ...Object.fromEntries(tokenFields.map(k => [k, row[k]])) };
}

// Only the spawned CLI sees the stub credential. Never put it in assertion output.
async function exercise(t, expected, options = {}) {
  const calls = [];
  const server = http.createServer((req, res) => {
    const url = new URL(req.url, 'http://localhost');
    const isSummary = url.pathname === `${endpoint}/summary`;
    calls.push({ path: url.pathname, cursor: url.searchParams.get('cursor'), start: url.searchParams.get('start'),
      end: url.searchParams.get('end'), auth: req.headers['x-api-key'] === admin });
    if (options.http) {
      res.writeHead(options.http, { location: '/forbidden' });
      res.end(`UNSAFE_BODY ${admin}`);
      return;
    }
    const page = calls.filter(c => c.path === endpoint).length - 1;
    const exported = options.rows || rows;
    const data = isSummary ? (calls.length > 1 && options.after || options.summary || summary) : {
      items: exported.slice(page, page + 1), next_cursor: options.repeat && page < 2 ? cursor
        : page + 1 < exported.length ? (page ? `page-${page}` : cursor) : '',
    };
    res.end(JSON.stringify({ code: 0, message: 'success', data }));
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  t.after(() => server.close());
  const base = `http://127.0.0.1:${server.address().port}`;
  const args = ['tools/attribution/reconcile.mjs', '--base-url', base, '--start', start, '--end', end];
  if (options.ledger) {
    const dir = await mkdtemp(path.join(import.meta.dirname, '.ledger-'));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const file = path.join(dir, 'ledger.jsonl');
    await writeFile(file, options.ledger.map(line => typeof line === 'string' ? line : JSON.stringify(line)).join('\n'));
    args.push('--ledger', file);
  }
  if (options.complete) args.push('--ledger-complete');
  const child = spawn(process.execPath, args, { env: { ...process.env, SUB2API_ADMIN_KEY: admin },
    windowsHide: true, timeout: 10000 });
  let out = '';
  let err = '';
  child.stdout.on('data', chunk => { out += chunk; });
  child.stderr.on('data', chunk => { err += chunk; });
  const [code] = await once(child, 'close');
  assert.ok(![admin, 'UNSAFE_BODY', 'x-api-key'].some(x => (out + err).includes(x)), 'unsafe CLI output');
  assert.equal(code, expected);
  const report = JSON.parse(out);
  if (expected === 2) {
    assert.equal(typeof options.reason, 'string');
    assert.equal(report.reason, options.reason);
  }
  assert.match(report.scope, /export against database/i);
  assert.match(report.scope, /does not prove/i);
  assert.equal(err, '');
  assert.ok(calls.every(call => call.auth && call.start === start && call.end === end));
  if (options.http) assert.equal(calls.length, 1);
  if (expected !== 2) {
    const count = Math.max(1, (options.rows || rows).length);
    assert.deepEqual(calls.map(c => c.path), [`${endpoint}/summary`, ...Array(count).fill(endpoint), `${endpoint}/summary`]);
    const cursors = Array.from({ length: count }, (_, n) => n === 0 ? null : n === 1 ? cursor : `page-${n - 1}`);
    assert.deepEqual(calls.map(c => c.cursor), [null, ...cursors, null]);
  }
  return report;
}

test('two-page match sums past Number.MAX_SAFE_INTEGER', t => exercise(t, 0));
test('total differs', t => exercise(t, 1, { summary: { ...summary, total: { ...total, output_tokens: '7' } } }));
test('per-state mismatch despite matching total', t => exercise(t, 1, {
  summary: { ...summary, states: { partial: total } },
}));
test('second summary changes only missing count: unstable', t => exercise(t, 3, {
  after: { ...summary, missing: { ...summary.missing, machine: '1' } },
}));
test('repeated cursor is an error', t => exercise(t, 2, { repeat: true, reason: 'repeated_cursor' }));
test('duplicate usage ID is an error', t => exercise(t, 2, { rows: [rows[0], rows[0]], reason: 'duplicate_usage_id' }));
test('unsafe row integer is an error', t => exercise(t, 2, {
  reason: 'unsafe_number', rows: [{ ...rows[0], input_tokens: 2 ** 53 }, rows[1]],
}));
test('redirect never followed', t => exercise(t, 2, { http: 307, reason: 'argument_io_or_json_error' }));
test('HTTP error never includes credentials or body', t => exercise(t, 2, { http: 403, reason: 'http_403' }));
test('ledger matches', t => exercise(t, 0, { ledger: rows.map(entry) }));
test('swapped per-call labels fail with unchanged totals', t => {
  const [a, b] = rows.map(entry);
  return exercise(t, 1, { ledger: [{ ...a, labels: b.labels }, { ...b, labels: a.labels }] });
});
const firstTotal = { rows: '1', input_tokens: '9007199254740991', output_tokens: '3', cache_creation_tokens: '4', cache_read_tokens: '5' };
test('two identical calls cannot use one persisted match twice', async t => {
  const report = await exercise(t, 1, { rows: [rows[0]],
    summary: { ...summary, total: firstTotal, states: { complete: firstTotal } },
    ledger: [entry(rows[0]), entry(rows[0])],
  });
  assert.deepEqual(report.differences, []);
  assert.equal(report.ledger.matched, 1);
  assert.equal(report.ledger.unmatched, 1);
});
test('historic gaps count towards sums but not missing labels', t => exercise(t, 0, {
  rows: [{ ...rows[0], attribution: { state: 'historic_gap' } },
    { ...rows[1], attribution: { v: 1, state: 'unavailable', reason: 'batch_image' } }],
  summary: { total, states: { historic_gap: firstTotal, unavailable: { ...firstTotal, input_tokens: '2' } },
    missing: { machine: '1', project: '1', session: '1', caller: '1' } },
}));
test('missing request ID mismatches', t => exercise(t, 1, { ledger: [{ ...entry(rows[0]), request_id: undefined }] }));
const colliding = [rows[0], { ...rows[1], request_id: rows[0].request_id, api_key_id: 8 }];
test('ambiguous join cannot pick by label', t => exercise(t, 1, { rows: colliding, ledger: [entry(rows[0])] }));
test('usage or key ID disambiguates a request', t => exercise(t, 0, { rows: colliding,
  ledger: [{ ...entry(colliding[0]), usage_id: 1 }, { ...entry(colliding[1]), api_key_id: 8 }] }));

for (const [name, ledger] of [['zero bytes', []], ['only whitespace', ['', '  ', '']]]) {
  test(`empty ledger: ${name}`, t => exercise(t, 2, { ledger, reason: 'empty_ledger' }));
}
test('skip blank lines between ledger entries', t => exercise(t, 0, {
  ledger: ['', entry(rows[0]), ' \t', entry(rows[1]), ''],
}));
test('missing differs across summary and export only', async t => {
  const report = await exercise(t, 1, { summary: { ...summary, missing: { ...summary.missing, caller: '1' } } });
  assert.deepEqual(report.differences, ['missing.caller']);
});
for (const k of ['model', ...tokenFields, 'state', ...Object.keys(trust).flatMap(k => [`trust.${k}`, `labels.${k}`])]) {
  test(`ledger compares ${k} alone`, async t => {
    const line = structuredClone(entry(rows[1]));
    const [field, child] = k.split('.');
    if (child) line[field][child] = child === 'session' && field === 'trust' ? 'client_header' : 'missing';
    else line[field] = field === 'model' ? 'other' : field === 'state' ? 'partial' : line[field] + 1;
    const report = await exercise(t, 1, { ledger: [line] });
    assert.equal(report.ledger.different, 1);
  });
}
for (const complete of [false, true]) {
  test(`subset ledger, complete=${complete}`, async t => {
    const report = await exercise(t, complete ? 1 : 0, { complete, ledger: [entry(rows[0])] });
    assert.equal(report.ledger.unledgered_rows, 1);
  });
}
test('complete ledger flag requires a ledger', t => exercise(t, 2, {
  complete: true, reason: 'ledger_complete_requires_ledger',
}));
test('complete ledger covers the export', t => exercise(t, 0, { complete: true, ledger: rows.map(entry) }));
const missingTrust = Object.fromEntries(Object.keys(trust).map(k => [k, 'missing']));
const unavailable = { v: 1, state: 'unavailable', reason: 'batch_image' };
const invalid = { v: 1, state: 'invalid', trust: missingTrust, reason: 'invalid_pair' };
const completeRecord = rows[0].attribution;
const conflict = { ...completeRecord, claimed_machine: 'other', trust: { ...trust, machine: 'conflict' } };
const asserted = { ...completeRecord, trust: { ...trust, machine: 'asserted' } };
for (const record of [completeRecord, conflict]) {
  test(`machine rule: accept _host with ${record.trust.machine}`, t => acceptRecord(t, { ...record, machine: '_host' }));
}
for (const [name, reason, changes] of [
  ['extra row key', 'unknown_row_field', { account: 'private' }],
  ['extra record key', 'unknown_attribution_field', { attribution: { ...completeRecord, claim: 'x' } }],
  ['wrong version', 'invalid_version', { attribution: { ...completeRecord, v: '1' } }],
  ...Object.keys(trust).map(k => [`bad ${k} trust`, 'invalid_trust',
    { attribution: { ...completeRecord, trust: { ...trust, [k]: 'unknown' } } }]),
  ['extra trust field', 'invalid_trust', { attribution: { ...completeRecord, trust: { ...trust, key: 'missing' } } }],
  ['missing trust', 'invalid_trust', { attribution: { ...completeRecord, trust: undefined } }],
  ...Object.keys(trust).map(k => [`bad ${k} syntax`, 'invalid_label', { attribution: { ...asserted, [k]: '.bad' } }]),
  ['machine rule: asserted _host', 'invalid_label', { attribution: { ...asserted, machine: '_host' } }],
  ['machine rule: secret binding', 'invalid_label', { attribution: { ...completeRecord, machine: 'host.GHP_x' } }],
  ['machine rule: long binding', 'invalid_label', { attribution: { ...completeRecord, machine: 'a'.repeat(65) } }],
  ['machine rule: label-only binding syntax', 'invalid_label', { attribution: { ...conflict, machine: 'a/b' } }],
  ['machine rule: operator-only claim syntax', 'invalid_label', { attribution: { ...conflict, claimed_machine: '_host' } }],
  ['secret label', 'invalid_label', { attribution: { ...completeRecord, caller: 'a/sk-abc' } }],
  ['secret claim', 'invalid_label', { attribution: { ...conflict, claimed_machine: 'xGHP_x' } }],
  ...['unlabelled', 'partial'].map(state => [`wrong ${state} count`, 'invalid_state_labels',
    { attribution: { ...completeRecord, state } }]),
  ['wrong complete count', 'invalid_state_labels', { attribution: { v: 1, state: 'complete', trust: missingTrust } }],
  ['historic version', 'invalid_historic_gap', { attribution: { state: 'historic_gap', v: 1 } }],
  ['unavailable label', 'invalid_state_labels', { attribution: { ...unavailable, machine: 'x' } }],
  ['invalid asserted machine', 'invalid_state_labels', { attribution: { ...invalid, machine: 'host',
    trust: { ...missingTrust, machine: 'asserted' } } }],
  ['invalid other label', 'invalid_state_labels', { attribution: { ...invalid, caller: 'x',
    trust: { ...missingTrust, caller: 'asserted' } } }],
  ['claim without conflict', 'invalid_claim', { attribution: { ...completeRecord, claimed_machine: 'other' } }],
  ['conflict without claim', 'invalid_claim', { attribution: { ...conflict, claimed_machine: undefined } }],
  ['present but missing trust', 'invalid_trust', { attribution: { ...completeRecord, trust: { ...trust, machine: 'missing' } } }],
  ['absent but asserted', 'invalid_trust', { attribution: { ...invalid, trust: { ...missingTrust, caller: 'asserted' } } }],
  ['missing invalid reason', 'invalid_reason', { attribution: { ...invalid, reason: undefined } }],
  ['missing unavailable reason', 'invalid_reason', { attribution: { ...unavailable, reason: undefined } }],
  ['invalid with unavailable reason', 'invalid_reason', { attribution: { ...invalid, reason: 'batch_image' } }],
  ['unavailable with invalid reason', 'invalid_reason', { attribution: { ...unavailable, reason: 'invalid_pair' } }],
  ['reason outside enum', 'invalid_reason', { attribution: { ...unavailable, reason: 'bad' } }],
  ['reason outside unavailable', 'invalid_reason', { attribution: { ...completeRecord, reason: 'batch_image' } }],
]) {
  test(`reject export: ${name}`, t => exercise(t, 2, { rows: [{ ...rows[0], ...changes }, rows[1]], reason }));
}
for (const [field, record] of [['claimed_machine', conflict], ['reason', unavailable]]) {
  const row = { ...rows[0], attribution: record };
  const bucket = { total: firstTotal, states: { [record.state]: firstTotal }, missing: field === 'reason'
    ? Object.fromEntries(Object.keys(trust).map(k => [k, '1'])) : summary.missing };
  for (const [name, expected, value] of [['match', 0, record[field]], ['omit', 1, undefined], ['change', 1, 'other_value']]) {
    test(`ledger ${name} ${field}`, t => exercise(t, expected, { rows: [row], summary: bucket,
      ledger: [{ ...entry(row), [field]: value }] }));
  }
  test(`ledger alone has ${field}`, t => exercise(t, 1, { ledger: [{ ...entry(rows[0]), [field]: record[field] }] }));
}
test('unknown ledger key', t => exercise(t, 2, {
  ledger: [{ ...entry(rows[0]), unrelated: 5 }], reason: 'unknown_ledger_field',
}));
test('gateway null, redacted and empty strings still count', async t => {
  const exported = [{ ...rows[0], request_id: null, requested_model: '', upstream_model: '', model: '[redacted]' },
    { ...rows[1], request_id: '[redacted]', requested_model: '[redacted]', upstream_model: '[redacted]' }];
  const report = await exercise(t, 1, { rows: exported, ledger: exported.map(entry) });
  assert.deepEqual(report.differences, []);
  assert.equal(report.ledger.matched, 1);
  assert.equal(report.ledger.unmatched, 1);
  assert.equal(report.ledger.unledgered_rows, 1);
});
test('most specific ledger joins precede key-only and request-only lines', t => {
  const third = { ...colliding[1], usage_id: 3, api_key_id: 7 };
  const exported = [...colliding, third];
  const three = { rows: '3', input_tokens: '9007199254740995', output_tokens: '9', cache_creation_tokens: '12', cache_read_tokens: '15' };
  return exercise(t, 0, { rows: exported, summary: { ...summary, total: three, states: { complete: three } },
    ledger: [entry(colliding[1]), { ...entry(third), api_key_id: 7 }, { ...entry(colliding[0]), usage_id: 1 }] });
});
test('line numbers preserve physical positions and cap each group', async t => {
  const entries = Array.from({ length: 22 }, (_, i) => ({ ...rows[0], usage_id: i + 10 }));
  const exported = [...colliding, ...entries];
  const ledger = ['', ...entries.map(() => ({})), ...entries.map(() => entry(rows[0])),
    ...entries.map(row => ({ ...entry(row), usage_id: row.usage_id, model: 'wrong' }))];
  const report = await exercise(t, 1, { rows: exported, ledger });
  for (const [field, start] of [['unmatched', 2], ['ambiguous', 24], ['different', 46]]) {
    assert.equal(report.ledger[field], 22);
    assert.deepEqual(report.ledger[`${field}_lines`], Array.from({ length: 20 }, (_, i) => i + start));
  }
});
test('pagination accepts 100000 pages but refuses to fetch page 100001', async () => {
  const { exportPages } = await import('./pagination.mjs');
  for (const more of [false, true]) {
    let calls = 0;
    async function consume() {
      for await (const _ of exportPages(() => {
        calls++;
        assert.ok(calls <= 100000);
        return { items: [], next_cursor: calls === 100000 && !more ? '' : String(calls) };
      })) { /* exhaust iterator */ }
    }
    if (more) await assert.rejects(consume, { message: 'too_many_pages' });
    else await consume();
    assert.equal(calls, 100000);
  }
});

// Wire shapes from ResolveAttribution and UnavailableAttribution (Go omitempty),
// plus the export sentinel for a row without stored attribution.
function acceptRecord(t, record) {
  const row = { ...rows[0], attribution: record };
  return exercise(t, 0, { rows: [row], ledger: [{ ...entry(row), reason: record.reason, claimed_machine: record.claimed_machine }],
    summary: { total: firstTotal, states: { [record.state]: firstTotal },
      missing: Object.fromEntries(Object.keys(trust).map(k => [k,
        record.state === 'historic_gap' || Object.hasOwn(record, k) ? '0' : '1'])) },
  });
}
for (const record of [
  ...['multiple_headers', 'header_too_long', 'invalid_pair', 'invalid_value', 'invalid_version'].map(reason => ({ ...invalid, reason })),
  { ...invalid, machine: 'NIN998', trust: { ...missingTrust, machine: 'key_bound' } },
  { v: 1, state: 'unlabelled', trust: missingTrust },
  { v: 1, state: 'partial', session: 'task-1', trust: { ...missingTrust, session: 'client_header' } },
  completeRecord, unavailable, { ...unavailable, reason: 'unreadable_record' }, { state: 'historic_gap' },
]) {
  test(`gateway row: ${[record.state, record.reason, record.machine].filter(Boolean).join(' ')}`, t => acceptRecord(t, record));
}
test('accept valid unavailable with trust', t => acceptRecord(t, { ...unavailable, trust: missingTrust }));
