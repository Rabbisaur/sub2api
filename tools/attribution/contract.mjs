export const labels = ['machine', 'project', 'session', 'caller'];
export const tokens = ['input_tokens', 'output_tokens', 'cache_creation_tokens', 'cache_read_tokens'];
export const states = ['unavailable', 'invalid', 'unlabelled', 'partial', 'complete', 'historic_gap'];
export const invalidReasons = ['multiple_headers', 'header_too_long', 'invalid_pair', 'invalid_value', 'invalid_version'];
export const unavailableReasons = ['batch_image', 'live_finalisation', 'missing_request_context', 'writer_unspecified', 'unreadable_record'];
export const trustValues = {
  machine: ['key_bound', 'conflict', 'asserted', 'missing'],
  project: ['asserted', 'missing'],
  session: ['asserted', 'client_header', 'missing'],
  caller: ['allowlisted', 'conflict', 'asserted', 'missing'],
};
export const recordKeys = ['v', 'state', ...labels, 'trust', 'claimed_machine', 'reason'];
export const rowKeys = ['usage_id', 'api_key_id', 'request_id', 'created_at', 'model', 'requested_model',
  'upstream_model', ...tokens, 'total_cost', 'actual_cost', 'billing_type', 'attribution'];
