import assert from 'node:assert/strict';
import test from 'node:test';
import { readFile } from 'node:fs/promises';
import { labels as labelKeys, states, trustValues, recordKeys, rowKeys } from './contract.mjs';
import { buildHeader, labelsFromEnv, withAttribution } from './attribution.mjs';

const labels = { machine: 'NIN998', project: 'sub2api', session: 'task-1', caller: 'gpt-build' };
const header = 'v=1; machine=NIN998; project=sub2api; session=task-1; caller=gpt-build';

test('canonical value, including version when all labels are absent', () => {
  assert.equal(buildHeader(labels), header);
  assert.equal(buildHeader({}), 'v=1');
});

test('label parity table: accepted', () => {
  for (const value of ['task-1', 'desk-2', 'A'.repeat(128), 'p.a/t:h_2', 'fooeyj', 'aKiA']) {
    assert.equal(buildHeader({ project: value }), `v=1; project=${value}`);
  }
});

test('label parity table: rejected without echoing input', () => {
  for (const value of ['sk-x', 'a/sk-x', 'x.SK-key', 'fooeyJ', 'xGHP_x', 'xgHo_x', 'qGHS_x',
    'xGitHub_PAT_x', 'aXOXB-key', 'axOXp-key', 'xAIza', 'xAKIA', 'a'.repeat(129), '', 'a b',
    ' ', 'a\r', 'a\n', 'a\t', 'a\0', 'a\x7f', '-prefix', '\u00e9', null, 2]) {
    assert.throws(() => buildHeader({ session: value }), error => {
      assert.equal(error.message, 'InvalidLabel');
      return true;
    });
  }
  assert.throws(() => buildHeader({ project: 'xPRIVATEy' }, { apiKey: 'PRIVATE' }), /^Error: InvalidLabel$/);
  assert.throws(() => buildHeader({ extra: 'unexpected' }));
});

test('merge replaces every old attribution header and preserves other lines and env', () => {
  const env = Object.freeze({ KEEP: 'yes', ANTHROPIC_CUSTOM_HEADERS:
    'Other: one\nX-SUB2API-attribution: stale\nAnother: two:three\nx-sub2api-attribution: stale' });
  assert.deepEqual(withAttribution(env, labels), {
    KEEP: 'yes', ANTHROPIC_CUSTOM_HEADERS: `Other: one\nAnother: two:three\nX-Sub2api-Attribution: ${header}`,
  });
  assert.deepEqual(withAttribution({}, {}), { ANTHROPIC_CUSTOM_HEADERS: 'X-Sub2api-Attribution: v=1' });
  for (const key of ['authkey', 'apikey']) {
    assert.throws(() => withAttribution({ ANTHROPIC_AUTH_TOKEN: 'authkey', ANTHROPIC_API_KEY: 'apikey' },
      { machine: `x${key}` }), /^Error: InvalidLabel$/);
  }
});

test('credential checks trim keys, including custom header credentials', () => {
  const claim = { caller: 'prefix-private-suffix' };
  assert.throws(() => buildHeader(claim, { apiKey: ' private ' }), /^Error: InvalidLabel$/);
  assert.doesNotThrow(() => buildHeader(claim, { apiKey: '  ' }));
  for (const env of [{ ANTHROPIC_API_KEY: ' private ' }, { ANTHROPIC_AUTH_TOKEN: ' private ' },
    { ANTHROPIC_CUSTOM_HEADERS: 'Other: ok\nX-aPi-KeY:  private  ' },
    { ANTHROPIC_CUSTOM_HEADERS: 'AUTHORIZATION:  bEaReR  private  ' }]) {
    assert.throws(() => withAttribution(env, claim), /^Error: InvalidLabel$/);
  }
});

test('environment inputs: omit empty, keep raw values until launcher override', () => {
  const env = Object.fromEntries(Object.entries(labels).map(([k, v]) => [`SUB2API_ATTR_${k.toUpperCase()}`, v]));
  assert.deepEqual(labelsFromEnv(env), labels);
  assert.deepEqual(labelsFromEnv({ SUB2API_ATTR_MACHINE: '', UNRELATED: 'unused' }), {});
  const raw = labelsFromEnv({ SUB2API_ATTR_CALLER: 'x\ny' });
  assert.deepEqual(raw, { caller: 'x\ny' });
  assert.throws(() => buildHeader(raw), /^Error: InvalidLabel$/);
  assert.throws(() => withAttribution({}, raw), /^Error: InvalidLabel$/);
  assert.doesNotThrow(() => withAttribution({}, { ...raw, caller: 'launcher' }));
  assert.throws(() => withAttribution({ ANTHROPIC_CUSTOM_HEADERS: 'Other: one\rInjected: bad' }, labels));
});

test('schema and CLI agree on row, record and trust keys and enums', async () => {
  const { $defs: d } = JSON.parse(await readFile(new URL('./contract-v1.schema.json', import.meta.url)));
  function same(list, expected) {
    assert.deepEqual(list.toSorted(), expected.toSorted());
  }
  same(d.exportRow.required, rowKeys);
  same(Object.keys(d.exportRow.properties), rowKeys);
  same(Object.keys(d.record.properties), recordKeys);
  same(Object.keys(d.trust.properties), labelKeys);
  same(d.trust.required, labelKeys);
  for (const k of labelKeys) same(d.trust.properties[k].enum, trustValues[k]);
  same([...d.record.properties.state.enum, d.historicGap.const.state], states);
  const { invalidReasons, unavailableReasons } = await import('./contract.mjs');
  for (const [state, reasons] of [['invalid', invalidReasons], ['unavailable', unavailableReasons]]) {
    const rule = d.record.allOf.find(rule => rule.if.properties?.state?.const === state && rule.then.properties?.reason);
    assert.ok(rule, `missing schema reason rule for ${state}`);
    assert.ok(rule.then.required.includes('reason'));
    same(rule.then.properties.reason.enum, reasons);
  }
  same(d.exportRow.properties.request_id.type, ['string', 'null']);
});

test('machine rule: schema selects operator syntax by trust, not for claims', async () => {
  const { $defs: d } = JSON.parse(await readFile(new URL('./contract-v1.schema.json', import.meta.url)));
  const rule = d.record.allOf.find(rule => rule.then.properties?.machine?.$ref);
  assert.ok(rule, 'missing trust-dependent machine rule');
  assert.deepEqual(rule.if.properties.trust.properties.machine.enum.toSorted(), ['conflict', 'key_bound']);
  assert.equal(rule.then.properties.machine.$ref, '#/$defs/bindingName');
  assert.equal(rule.else.properties.machine.$ref, '#/$defs/label');
  assert.equal(d.record.properties.claimed_machine.$ref, '#/$defs/label');
  assert.equal(d.bindingName.pattern, '^[A-Za-z0-9._-]{1,64}$');
  assert.equal(d.bindingName.$ref, '#/$defs/noSecret');
});

test('reject the eight-character sk- key body from each credential source', () => {
  const claim = { caller: 'prefix-body1234-suffix' };
  assert.doesNotThrow(() => buildHeader(claim, { apiKey: 'sk-' }));
  assert.throws(() => buildHeader(claim, { apiKey: 'sk-body1234' }), /^Error: InvalidLabel$/);
  for (const env of [{ ANTHROPIC_API_KEY: 'sk-body1234' }, { ANTHROPIC_AUTH_TOKEN: 'sk-body1234' },
    { ANTHROPIC_CUSTOM_HEADERS: 'X-Api-Key: sk-body1234' },
    { ANTHROPIC_CUSTOM_HEADERS: 'Authorization: Bearer sk-body1234' }]) {
    assert.throws(() => withAttribution(env, claim), /^Error: InvalidLabel$/);
  }
});

const hexBody = '0123456789abcdef'.repeat(4);
for (const [name, apiKey, session, rejected] of [
  ['custom prefix', 'hq-' + hexBody, hexBody, true],
  ['decorated body', 'hq-' + hexBody, 'run-' + hexBody, true],
  ['mixed case key', 'SK-MyCustomKey12345', 'MyCustomKey12345', true],
  ['15 shared', 'prefix-' + hexBody, 'run:' + hexBody.slice(4, 19), false],
  ['16 shared', 'prefix-' + hexBody, 'run:' + hexBody.slice(4, 20), true],
  ['different case', 'prefix-' + hexBody, 'run:456789ABCDEF0123', false],
  ['placeholder', 'sk-test', 'run-41-test', false],
  ['7 character body', 'sk-1234567', 'run-1234567', false],
  ['13 character body', 'sk-123456789abcd', '123456789abcd', true],
]) {
  test(`credential overlap: ${name}`, () => {
    const build = () => buildHeader({ session }, { apiKey });
    if (rejected) assert.throws(build, /^Error: InvalidLabel$/);
    else assert.doesNotThrow(build);
  });
}
