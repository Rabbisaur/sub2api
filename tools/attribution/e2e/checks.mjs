import {spawnSync} from 'node:child_process';
import {writeFileSync,readFileSync} from 'node:fs';
import {isDeepStrictEqual as equal} from 'node:util';
import {clientKeyBody,secret} from './cases.mjs';

const fields=['input_tokens','output_tokens','cache_creation_tokens','cache_read_tokens'];
const check=(ok,name,numbers)=>console.log(`${ok?'PASS':'FAIL'} ${name} ${numbers}`);
const sums=rows=>fields.map(k=>rows.reduce((s,r)=>s+r[k],0));
function reconcile(cfg,file='/tmp/ledger.jsonl') {
  const r=spawnSync(process.execPath,['/attr/reconcile.mjs','--base-url','http://gateway:8099',
    '--start',cfg.start,'--end',cfg.end,'--ledger',file,'--ledger-complete'],{
    env:{...process.env,SUB2API_ADMIN_KEY:cfg.admin},encoding:'utf8'});
  if (r.error) throw r.error;
  return {code:r.status,...JSON.parse(r.stdout)};
}
function scan(cfg,text) {
  const groups={shaped:[secret],client_keys:cfg.keys.map(k=>k.key),
    client_key_bodies:cfg.keys.map(k=>clientKeyBody(k.key)),upstream_keys:cfg.up,admin_key:[cfg.admin],admin_email:[process.env.ADMIN_EMAIL]};
  return Object.fromEntries(Object.entries(groups).map(([k,items])=>[k,items.reduce((hits,needle)=>{
    if (!needle) throw Error('missing scan canary');
    return hits+text.split(needle).length-1;
  },0)]));
}
export function requestLogCheck(text,id) {
  const pattern=new RegExp(`"client_request_id"\\s*:\\s*"${id}"`);
  check(pattern.test(text),'matrix client request ID in gateway logs (after restart)','');
}
export function secretCheck(cfg,source,text,expectedEmail=0) {
  const counts=scan(cfg,text);
  check(counts.admin_email===expectedEmail && counts.client_key_bodies===0 &&
    Object.entries(counts).every(([k,n])=>n===(k==='admin_email'?expectedEmail:0)),
    'secret scan '+source,JSON.stringify(counts));
}
export async function inspect(cfg,ledger,get,endpoint) {
  const result=reconcile(cfg), l=result.ledger;
  check(result.code===0 && l?.matched===ledger.length,'full reconcile --ledger-complete',
    `exit=${result.code} ${JSON.stringify(l ?? result)}`);
  const rows=[], pages=[], summaries=[], cursors=new Set();
  let cursor='';
  do {
    const page=await get(endpoint(cfg.end)+'&limit=7'+(cursor?'&cursor='+encodeURIComponent(cursor):''),pages);
    rows.push(...page.items); cursor=page.next_cursor;
    if (cursor && cursors.has(cursor)) throw Error('repeated export cursor');
    cursors.add(cursor);
  } while (cursor);
  // Raw per-ID comparison is independent of CLI validation (including on a CLI error).
  const misses=[];
  for (const [i,{request_id, model, labels, trust, state, claimed_machine, reason, ...tokens}] of ledger.entries()) {
    const found=rows.filter(r=>r.request_id===request_id);
    const record=state==='historic_gap'?{state}:{v:1,state,trust,...labels,
      ...(claimed_machine?{claimed_machine}:{}),...(reason?{reason}:{})};
    if (found.length!==1 || found[0].model!==model || !equal(record,found[0].attribution) ||
      !fields.every(k=>tokens[k]===found[0][k])) misses.push(i+1);
  }
  check(misses.length===0,'per-call labels, trust, state, model and tokens',
    `matched=${ledger.length-misses.length}/${ledger.length} different_lines=${JSON.stringify(misses)}`);
  for (const reason of ['invalid_value','invalid_version']) {
    const n=rows.filter(r=>r.attribution.state==='invalid' && r.attribution.reason===reason).length;
    check(n===(reason==='invalid_value'?2:1),'invalid row with '+reason,`rows=${n}`);
  }
  const summary=await get(endpoint(cfg.end,'/summary'),summaries);
  const journal=await (await fetch('http://upstream:8000/journal')).json();
  // Normalize actual wire usage: Responses counts cached reads inside input.
  const fake=sums(journal.filter(r=>r.usage).map(({path,usage:u})=>path==='/v1/responses'
    ? {...u,input_tokens:u.input_tokens-u.input_tokens_details.cached_tokens,cache_creation_tokens:0,cache_read_tokens:u.input_tokens_details.cached_tokens}
    : {...u,cache_read_tokens:u.cache_read_input_tokens,cache_creation_tokens:u.cache_creation_input_tokens}));
  const exported=sums(rows), db=fields.map(k=>Number(summary.total[k]));
  check(equal(fake,exported) && equal(exported,db) && journal.length===rows.length && Number(summary.total.rows)===rows.length,
    'three ledgers (rows; input/output/create/read)',
    `upstream=${journal.length};${fake} export=${rows.length};${exported} summary=${summary.total.rows};${db}`);
  const distinct=r=>new Set(r.map(x=>x.request_id)).size;
  check(rows.length===27 && rows.length===ledger.length && distinct(rows)===rows.length && distinct(ledger)===ledger.length,
    'successful calls and unique IDs',`successful=${ledger.length} rows=${rows.length} unique=${distinct(rows)}`);
  const leaks=journal.filter(r=>r.leak).length;
  check(leaks===0 && journal.length===27 && new Set(journal.map(r=>r.n)).size===27,'upstream header inspection',`requests=${journal.length} leaked=${leaks}`);
  secretCheck(cfg,'export',pages.join('\n')); secretCheck(cfg,'summary',summaries.join('\n'));
  const gaps=rows.filter(r=>r.attribution.state==='historic_gap');
  const expected=ledger.filter(r=>r.state==='historic_gap').map(r=>r.request_id);
  check(gaps.length===2 && gaps.every(r=>expected.includes(r.request_id) && equal(r.attribution,{state:'historic_gap'})),
    'historic gaps without labels',`expected=${expected.length} reported=${gaps.length}`);
  // The two complete calls differ in all token fields, but have equal combined totals.
  const swapped=structuredClone(ledger), [a,b]=[398,397].map(x=>swapped.find(r=>r.input_tokens===x));
  const total=r=>fields.reduce((s,k)=>s+r[k],0);
  if (!a || !b || total(a)!==total(b) || equal(a.labels,b.labels)) throw Error('invalid swap fixture');
  [a.labels,b.labels]=[b.labels,a.labels];
  writeFileSync('/tmp/swap.jsonl',swapped.map(r=>JSON.stringify(r)).join('\n')+'\n');
  const swap=reconcile(cfg,'/tmp/swap.jsonl');
  const affected=[a,b].map(r=>swapped.indexOf(r)+1);
  check(swap.code===1 && swap.ledger?.different===l?.different+2 && affected.every(i=>swap.ledger.different_lines.includes(i)),
    'negative control: swap labels',`call_totals=${total(a)},${total(b)} exit=${swap.code} different=${swap.ledger?.different ?? 'not_compared'}`);
  // Also exercise the controls on a complete interval ending before any invalid claim.
  // This distinguishes a schema-validation error from a real join mismatch; it does
  // not replace, filter or repair a row in the full reconciliation above.
  const pair=swapped.slice(0,3);
  writeFileSync('/tmp/pair-swap.jsonl',pair.map(r=>JSON.stringify(r)).join('\n')+'\n');
  const early={...cfg,end:cfg.pairEnd};
  const clean=reconcile(early,'/tmp/pair.jsonl'), bad=reconcile(early,'/tmp/pair-swap.jsonl');
  check(clean.code===0 && bad.code===1 && bad.ledger?.different===2,'first 3 rows, swapped labels',
    `baseline_exit=${clean.code} swapped_exit=${bad.code} different=${bad.ledger?.different ?? 'not_compared'}`);
  writeFileSync('/tmp/baseline.json',JSON.stringify(result));
}
export function tokenControl(cfg,ledger,restored) {
  const old=JSON.parse(readFileSync('/tmp/baseline.json')), now=reconcile(cfg);
  const pair=reconcile({...cfg,end:cfg.pairEnd},'/tmp/pair.jsonl');
  check(restored ? pair.code===0 : pair.code===1 && pair.ledger?.different===1,
    'first 3 rows, '+(restored?'restored':'persisted token changed'),`exit=${pair.code} different=${pair.ledger?.different ?? 'not_compared'}`);
  if (restored) return check(equal(old,now),'restore original DB row',`baseline_exit=${old.code} restored_exit=${now.code}`);
  const line=ledger.findIndex(r=>r.input_tokens===398)+1;
  check(now.code===1 && now.ledger?.different===old.ledger?.different+1 && now.ledger.different_lines.includes(line),
    'negative control: change persisted input tokens',`delta=1 exit=${now.code} different=${now.ledger?.different ?? 'not_compared'}`);
}
