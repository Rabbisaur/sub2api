import http from 'node:http';

// Keep only header names and a detection bit, never credentials/raw values.
const markers = JSON.parse(process.env.LABEL_MARKERS).concat('x-sub2api-attribution');
const requests = [];
http.createServer(async (req, res) => {
  const json = value => res.end(JSON.stringify(value));
  const path = new URL(req.url, 'http://fixture').pathname;
  if (req.url === '/journal' && req.method === 'GET') return json(requests);
  const entry = {path, names:Object.keys(req.headers),
    leak:req.rawHeaders.some(h=>markers.some(m=>h.toLowerCase().includes(m.toLowerCase())))};
  requests.push(entry);
  if (req.method !== 'POST' || !['/v1/messages', '/v1/responses'].includes(path)) {
    res.writeHead(404); return res.end();
  }
  let raw = '';
  for await (const chunk of req) raw += chunk;
  let body;
  try { body = JSON.parse(raw); } catch { res.writeHead(400); return res.end(); }
  const n = Number(/fixture-call-(\d+)\b/.exec(JSON.stringify(body.messages ?? body.input))?.[1]);
  if (!Number.isSafeInteger(n) || n < 1 || n > 27) { res.writeHead(400); return res.end(); }
  const responses = path === '/v1/responses';
  const input_tokens = 400 - n, output_tokens = 80 + n;
  const cache_creation_input_tokens = n - 1, cache_read_input_tokens = 101 - n;
  const usage = {input_tokens, output_tokens, cache_creation_input_tokens, cache_read_input_tokens};
  Object.assign(entry,{n,stream:body.stream===true});
  const sse = (type, payload) => res.write(`event: ${type}\ndata: ${JSON.stringify({type, ...payload})}\n\n`);
  res.writeHead(200, {'content-type': body.stream ? 'text/event-stream' : 'application/json'});
  if (responses) {
    // Responses includes the cached portion in input_tokens; no cache creation on this route.
    const part = {type:'output_text', text:'ok', annotations:[]};
    const item = {id:`item_${n}`, type:'message', role:'assistant', status:'completed', content:[part]};
    const response = {id:`resp_${n}`, object:'response', status:'completed', model:body.model, output:[item],
      usage:{input_tokens:input_tokens + cache_read_input_tokens, output_tokens,
        input_tokens_details:{cached_tokens:cache_read_input_tokens}, total_tokens:input_tokens + cache_read_input_tokens + output_tokens}};
    entry.usage = response.usage;
    if (!body.stream) return json(response);
    sse('response.created', {response:{...response, status:'in_progress', output:[], usage:null}});
    sse('response.output_item.added', {output_index:0, item:{...item, content:[]}});
    sse('response.output_text.delta', {output_index:0, content_index:0, delta:'ok'});
    sse('response.output_item.done', {output_index:0, item});
    sse('response.completed', {response});
  } else {
    const message = {id:`msg_${n}`, type:'message', role:'assistant', model:body.model,
      content:[{type:'text', text:'ok'}], stop_reason:'end_turn', stop_sequence:null, usage};
    entry.usage = message.usage;
    if (!body.stream) return json(message);
    sse('message_start', {message:{...message, content:[], stop_reason:null, usage:{...usage, output_tokens:0}}});
    sse('content_block_start', {index:0, content_block:{type:'text', text:''}});
    sse('content_block_delta', {index:0, delta:{type:'text_delta', text:'ok'}});
    sse('content_block_stop', {index:0});
    sse('message_delta', {delta:{stop_reason:'end_turn', stop_sequence:null}, usage:{output_tokens}});
    sse('message_stop', {});
  }
  res.end();
}).listen(8000, '0.0.0.0');
