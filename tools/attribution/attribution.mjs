import { labels as fields } from './contract.mjs';

const headerName = 'X-Sub2api-Attribution';
const syntax = /^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$/;
const insensitive = /(?:^|[^A-Za-z0-9])sk-|ghp_|gho_|ghs_|github_pat_|xoxb-|xoxp-/i;
const sensitive = /eyJ|AIza|AKIA/;

export function hasSecretPattern(value) {
  return insensitive.test(value) || sensitive.test(value);
}

export function validLabel(value) {
  return typeof value === 'string' && syntax.test(value) && !hasSecretPattern(value);
}

function overlapsKey(value, key) {
  if (value.includes(key) || (key.startsWith('sk-') && key.length >= 3 + 8 && value.includes(key.slice(3)))) return true;
  const run = 16;
  if (key.length >= run) {
    for (let i = 0; i + run <= value.length; i++) {
      if (key.includes(value.slice(i, i + run))) return true;
    }
  }
  return false;
}

function format(labels, secrets) {
  if (Object.keys(labels).some(key => !fields.includes(key))) {
    throw new Error('InvalidLabel');
  }
  const keys = secrets.map(key => key?.trim()).filter(Boolean);
  const pairs = ['v=1'];
  for (const field of fields) {
    if (!Object.hasOwn(labels, field)) continue;
    const value = labels[field];
    if (!validLabel(value) || keys.some(key => overlapsKey(value, key))) throw new Error('InvalidLabel');
    pairs.push(`${field}=${value}`);
  }
  // Four ASCII values of at most 128 bytes plus fixed syntax fit in 1024 bytes.
  return pairs.join('; ');
}

export function buildHeader(labels, { apiKey } = {}) {
  return format(labels, [apiKey]);
}

export function labelsFromEnv(env) {
  const labels = {};
  for (const field of fields) {
    const value = env[`SUB2API_ATTR_${field.toUpperCase()}`];
    if (value === undefined || value === '') continue;
    labels[field] = value;
  }
  return labels;
}

export function withAttribution(env, labels) {
  const secrets = [env.ANTHROPIC_AUTH_TOKEN, env.ANTHROPIC_API_KEY];
  const lines = (env.ANTHROPIC_CUSTOM_HEADERS || '').split('\n');
  const kept = [];
  for (const line of lines) {
    if (!line) continue;
    if (/[\x00-\x1f\x7f-\x9f]/.test(line)) throw new Error('InvalidCustomHeaders');
    const colon = line.indexOf(':');
    if (colon >= 0) {
      const name = line.slice(0, colon).trim().toLowerCase();
      const content = line.slice(colon + 1).trim();
      if (name === headerName.toLowerCase()) continue;
      if (name === 'x-api-key') secrets.push(content);
      if (name === 'authorization') secrets.push(/^Bearer +(.+)$/i.exec(content)?.[1]);
    }
    kept.push(line);
  }
  kept.push(`${headerName}: ${format(labels, secrets)}`);
  return { ...env, ANTHROPIC_CUSTOM_HEADERS: kept.join('\n') };
}
