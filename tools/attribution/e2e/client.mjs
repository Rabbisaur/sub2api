import {inspect,requestLogCheck,secretCheck,tokenControl} from "./checks.mjs";
import {readFileSync as read, writeFileSync as write, appendFileSync as append} from 'node:fs';
import {randomBytes} from 'node:crypto';
import {buildHeader} from '../attribution.mjs';
import {machines,projects,sessions,callers,clientKeyBody,vector} from './cases.mjs';
const base='http://gateway:8099', phase=process.argv[2];
const store=(file,value)=>write('/tmp/'+file,JSON.stringify(value),{mode:0o600});
const load=file=>JSON.parse(read('/tmp/'+file,'utf8'));
let cfg={};
async function api(path,body,headers={},capture) {
  const r=await fetch(base+path,{method:body?'POST':'GET',headers:{'content-type':'application/json',...headers},
    body:body?JSON.stringify(body):undefined,redirect:'error',signal:AbortSignal.timeout(60000)});
  const raw=await r.text(); capture?.push(raw);
  const j=JSON.parse(raw);
  if (!r.ok || j.code !== 0) throw Error(`${path.split('?')[0]} HTTP ${r.status}: ${j.reason ?? j.message}`);
  return j.data;
}
async function setup() {
  const login=await api('/api/v1/auth/login',{email:process.env.ADMIN_EMAIL,password:process.env.ADMIN_PASSWORD});
  const jwt={authorization:`Bearer ${login.access_token}`};
  const post=(path,b)=>api('/api/v1/'+path,b,jwt);
  const compliance=await api("/api/v1/admin/compliance",null,jwt);
  if (compliance.required) await post("admin/compliance/accept",{language:"en",phrase:compliance.ack_phrase_en});
  cfg.admin=(await post('admin/settings/admin-api-keys',{name:'fixture-report',enabled:true,
    policy:{global_permissions:['usage.read']}})).key;
  await post(`admin/users/${login.user.id}/balance`,{operation:'add',balance:1000,notes:'fixture'});
  cfg.keys=[]; cfg.up=[];
  for (const platform of ['openai','anthropic']) {
    const group=await post('admin/groups',{name:'fixture-'+platform,platform,rate_multiplier:1,
      allow_messages_dispatch:platform==='openai',is_exclusive:false});
    const upstreamKey=randomBytes(24).toString('hex'); cfg.up.push(upstreamKey);
    await post('admin/accounts',{name:'fixture-'+platform,platform,type:'apikey',credentials:{api_key:upstreamKey,
      base_url:'http://upstream:8000'},extra:platform==='openai'?{openai_responses_mode:'force_responses'}:{},
      concurrency:10,priority:1,group_ids:[group.id]});
    for (const name of platform==='openai'?['gpt']:['listed','bound','unbound']) {
      const {id,key}=await post('keys',{name,group_id:group.id}); cfg.keys.push({id,key});
    }
  }
  cfg.start=new Date(Date.now()-1000).toISOString(); store('config',cfg);
  console.log(`${cfg.keys[1].id}=${machines[0]}:${callers[0]},${cfg.keys[2].id}=${machines[1]}`);
}
const logFile='/tmp/ledger.jsonl';
async function call(n,keyIndex,headers,expected,stream) {
  const model=n===1?'gpt-5.4':'claude-sonnet-4-5-20250929';
  const row={...expected,model,input_tokens:400-n,output_tokens:80+n,cache_creation_tokens:n-1,cache_read_tokens:101-n};
  // Reserve a ledger line synchronously before dispatch, including parallel calls.
  append(logFile,JSON.stringify(row)+'\n');
  const line=ledger().length-1;
  const r=await fetch(base+'/v1/messages',{method:'POST',headers:{'x-api-key':cfg.keys[keyIndex].key,
    'anthropic-version':'2023-06-01','content-type':'application/json',...headers},redirect:'error',signal:AbortSignal.timeout(90000),
    body:JSON.stringify({model,max_tokens:256,stream,messages:[{role:'user',content:`fixture-call-${n}`}]})});
  const text=await r.text();
  if (!r.ok || (stream?!text.includes('message_stop'):JSON.parse(text).type!=='message')) throw Error(`call ${n} HTTP ${r.status}: ${text.slice(0,320)}`);
  const id=r.headers.get('x-client-request-id');
  if (!/^[\da-f]{8}(?:-[\da-f]{4}){3}-[\da-f]{12}$/i.test(id)) throw Error(`call ${n} missing gateway UUID`);
  const entries=ledger(); entries[line].request_id='client:'+id;
  write(logFile,entries.map(r=>JSON.stringify(r)).join('\n')+'\n');
  return 'client:'+id;
}
const hdr=labels=>({'x-sub2api-attribution':buildHeader(labels)});
const trust=(machine,project,session,caller)=>({machine,project,session,caller});
async function first() {
  const labels={machine:machines[2],project:projects[0],caller:callers[2]};
  await call(1,0,{...hdr(labels),'x-claude-code-session-id':sessions[3]},
    {labels:{...labels,session:sessions[3]},trust:trust('asserted','asserted','client_header','asserted'),state:'complete'},false);
  console.log('GPT Messages client HTTP 200');
}
const ledger=()=>read(logFile,'utf8').trim().split('\n').map(s=>JSON.parse(s));
const endpoint=(end,suffix='')=>`/api/v1/admin/usage/attribution${suffix}?start=${cfg.start}&end=${end}`;
const get=(path,capture)=>api(path,null,{'x-api-key':cfg.admin},capture);
async function firstExport() {
  const j=await get(endpoint(new Date().toISOString()));
  const journal=await (await fetch('http://upstream:8000/journal')).json();
  const ok=j.items.length===1 && j.items[0].request_id===ledger()[0].request_id && journal.length===1 && journal[0].path==='/v1/responses';
  console.log(`${ok?'PASS':'FAIL'} first GPT Messages -> Responses -> export rows=${j.items.length} upstream=${journal.length}`);
}
async function matrix(start,end) {
  const send=async n=>{
    const [key,claims,labels,t,state,extra]=vector(n,cfg.keys);
    const headers=typeof claims==='string'?{'x-sub2api-attribution':claims}:claims?hdr(claims):{};
    await call(n,key,headers,{labels,state,...(t?{trust:trust(...t)}:{}),...extra},n%2===0);
  };
  for (let n=start;n<=end;n+=2) await Promise.all(n===end?[send(n)]:[send(n),send(n+1)]);
  console.log('Matrix successful calls='+ledger().length);
}
if (phase==='health') { if (!(await fetch(base+'/health')).ok) process.exitCode=1; }
else if (phase==='setup') await setup();
else {
  cfg=load('config');
  if (phase==='first') await first();
  else if (phase==='firstExport') await firstExport();
  else if (phase==='pair') await matrix(2,3);
  else if (phase==='closePair') {
    cfg.pairEnd=new Date().toISOString(); store('config',cfg); write('/tmp/pair.jsonl',read(logFile));
  } else if (phase==='matrix') await matrix(4,27);
  else if (phase==='matrixId') console.log(ledger().at(-1).request_id.replace(/^client:/,''));
  else if (phase==='close') { cfg.end=new Date().toISOString(); store('config',cfg); }
  else if (phase==='bodyCanaries') console.log(JSON.stringify(cfg.keys.map(k=>clientKeyBody(k.key))));
  else if (phase==='ids') console.log(JSON.stringify([...ledger().filter(r=>r.state==='historic_gap'),ledger().find(r=>r.input_tokens===398)].map(r=>r.request_id)));
  else if (phase==='inspect') await inspect(cfg,ledger(),get,endpoint);
  else if (phase==='secrets') {
    const text=read(0,'utf8'), [source,expectedEmail,requestId]=process.argv.slice(3);
    if (requestId) requestLogCheck(text,requestId);
    secretCheck(cfg,source,text,Number(expectedEmail));
  }
  else if (phase==='control' || phase==='restore') tokenControl(cfg,ledger(),phase==='restore');
  else throw Error('unknown phase');
}
