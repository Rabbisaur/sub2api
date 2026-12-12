import { hasSecretPattern, validLabel } from './attribution.mjs';
import { labels, tokens, states, invalidReasons, unavailableReasons, trustValues, recordKeys, rowKeys } from './contract.mjs';

// Only fixed diagnostics may cross the CLI output boundary.
export class Diagnostic extends Error {}

export function requireThat(condition, code) {
  if (!condition) throw new Diagnostic(code);
}

export function object(value) {
  return value !== null && typeof value === 'object' && !Array.isArray(value);
}

export function knownKeys(obj, keys) {
  return Object.keys(obj).every(k => keys.includes(k));
}

function validBindingName(value) {
  return typeof value === 'string' && /^[A-Za-z0-9._-]{1,64}$/.test(value) && !hasSecretPattern(value);
}

function checkRecord(record) {
  requireThat(object(record), 'invalid_attribution');
  requireThat(knownKeys(record, recordKeys), 'unknown_attribution_field');
  const { state, trust } = record;
  requireThat(states.includes(state), 'unknown_state');
  if (state === 'historic_gap') {
    requireThat(Object.keys(record).length === 1, 'invalid_historic_gap');
    return;
  }
  requireThat(record.v === 1, 'invalid_version');
  const present = labels.filter(k => Object.hasOwn(record, k));
  for (const k of present) {
    const bound = k === 'machine' && (trust?.machine === 'key_bound' || trust?.machine === 'conflict');
    requireThat(bound ? validBindingName(record[k]) : validLabel(record[k]), 'invalid_label');
  }
  if (Object.hasOwn(record, 'claimed_machine')) requireThat(validLabel(record.claimed_machine), 'invalid_label');
  if (state === 'unavailable') {
    requireThat(unavailableReasons.includes(record.reason), 'invalid_reason');
    requireThat(!present.length, 'invalid_state_labels');
  } else if (state === 'invalid') {
    requireThat(invalidReasons.includes(record.reason), 'invalid_reason');
    requireThat(present.every(k => k === 'machine' && trust?.machine === 'key_bound'), 'invalid_state_labels');
  } else {
    requireThat(!Object.hasOwn(record, 'reason'), 'invalid_reason');
    const expected = present.length === 0 ? 'unlabelled' : present.length === labels.length ? 'complete' : 'partial';
    requireThat(state === expected, 'invalid_state_labels');
  }
  if (state !== 'unavailable' || Object.hasOwn(record, 'trust')) {
    requireThat(object(trust) && knownKeys(trust, labels), 'invalid_trust');
    for (const k of labels) {
      requireThat(trustValues[k].includes(trust[k]) && (trust[k] !== 'missing') === present.includes(k), 'invalid_trust');
    }
  }
  requireThat(Object.hasOwn(record, 'claimed_machine') === (trust?.machine === 'conflict'), 'invalid_claim');
}

export function checkRow(row) {
  requireThat(object(row), 'invalid_row');
  requireThat(knownKeys(row, rowKeys), 'unknown_row_field');
  requireThat(rowKeys.every(k => Object.hasOwn(row, k)), 'invalid_row');
  requireThat(['usage_id', 'api_key_id', ...tokens].every(k => Number.isSafeInteger(row[k]) && row[k] >= 0), 'invalid_row_integer');
  for (const k of ['request_id', 'model', 'requested_model', 'upstream_model']) {
    if (k === 'request_id' && row[k] === null) continue;
    requireThat(typeof row[k] === 'string' && !hasSecretPattern(row[k]), 'invalid_row');
  }
  requireThat(typeof row.created_at === 'string' && Number.isFinite(row.actual_cost) && Number.isFinite(row.total_cost)
    && Number.isSafeInteger(row.billing_type), 'invalid_row');
  checkRecord(row.attribution);
}
