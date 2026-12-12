import {spawnSync} from 'node:child_process';
import {randomBytes} from 'node:crypto';
import {mkdirSync, mkdtempSync, realpathSync, rmSync} from 'node:fs';
import path from 'node:path';
import {fileURLToPath} from 'node:url';
import {setTimeout as delay} from 'node:timers/promises';
import {markers} from './cases.mjs';

const repo = realpathSync(fileURLToPath(new URL('../../../', import.meta.url)));
if (process.argv.length !== 4 || process.argv[2] !== '--work-dir') throw Error('supply --work-dir <external directory>');
const base = path.resolve(process.argv[3]);
function external(p) {
  const rel = path.relative(repo,p);
  if (!path.isAbsolute(rel) && rel !== '..' && !rel.startsWith('..'+path.sep)) throw Error('work directory must be outside repository');
}
external(base); mkdirSync(base,{recursive:true}); external(realpathSync(base));
const prefix = 'i100e2e-'+randomBytes(8).toString('hex')+'-';
const work = mkdtempSync(path.join(base,prefix));
const net = prefix+'net', owned = new Set();
const mount = (src,dst) => `${src}:${dst}:ro`;
let network = false, cleaned = false;
const gen = () => randomBytes(32).toString('hex');
const database = gen(), redis = gen(), admin = {ADMIN_EMAIL:`e2e-${gen().slice(0,12)}@example.test`, ADMIN_PASSWORD:gen()};
function docker(args,{env,input, optional=false}={}) {
  const r = spawnSync('docker',args,{encoding:'utf8', env:{...process.env,...env},input,maxBuffer:64*1024*1024});
  if (r.error) throw r.error;
  if (r.status !== 0 && !optional) throw Error(`docker ${args[0]} exited ${r.status}: ${(r.stderr || r.stdout).slice(-1800)}`);
  return r;
}
function cleanup() {
  if (cleaned) return;
  cleaned = true;
  for (const name of [...owned].reverse()) {
    const r = docker(['rm','-fv',name],{optional:true});
    if (r.status && !r.stderr.includes('No such container')) { console.error('cleanup failed:',name); process.exitCode=1; }
  }
  if (network && docker(['network','rm',net],{optional:true}).status) { console.error('cleanup failed:',net); process.exitCode=1; }
  rmSync(work,{force:true,recursive:true});
}
for (const sig of ['SIGINT','SIGTERM']) process.on(sig,()=>{cleanup();process.exit(1);});
function start(role,mem,args,env={}) {
  const name=prefix+role; owned.add(name);
  docker(['run','-d','--name',name,'--network',net,'--network-alias',role,'--memory',mem,
    ...Object.keys(env).flatMap(k=>['-e',k]),...args],{env});
}
const exec = (role,args,opts) => docker(['exec','-i',prefix+role,...args],opts);
const client = (phase,...args) => exec('client',['node','/attr/e2e/client.mjs',phase,...args]).stdout.trim();
const sql = q => exec('pg',['psql','-XAtq','-v','ON_ERROR_STOP=1','-U','postgres','-c',q]).stdout.trim();
async function until(test,description,seconds=75) {
  for (let i=0;i<seconds;i++) { if (test()) return; await delay(1000); }
  throw Error(`timeout waiting for ${description}`);
}
function report(output) { console.log(output); if (/^FAIL /m.test(output)) process.exitCode=1; }
async function run() {
  console.log('Building current worktree');
  const builder=prefix+'build'; owned.add(builder);
  docker(['run','--name',builder,'--memory','7g','-v',mount(path.join(repo,'backend'),'/src'),'-w','/src',
    '-v',work+':/out','-v','gptcc-lint-gomod:/go/pkg/mod','-v','gptcc-lint-cache:/root/.cache/go-build',
    '-e','CGO_ENABLED=0','golang:1.27.5-alpine','go','build','-mod=readonly','-buildvcs=false','-p','4','-o','/out/gateway','./cmd/server']);
  docker(['network','create','--internal',net]); network=true;
  const attr=mount(path.join(repo,'tools','attribution'),'/attr');
  start('pg','768m',['postgres:18-alpine'],{POSTGRES_PASSWORD:database});
  start('redis','192m',['redis:8-alpine','sh','-c','exec redis-server --requirepass "$REDIS_PASSWORD"'],{REDIS_PASSWORD:redis});
  start('client','192m',['-v',attr,'node:24-alpine','sleep','infinity'],admin);
  await until(()=>!exec('pg',['pg_isready','-h','127.0.0.1','-U','postgres'],{optional:true}).status,'postgres');
  start('gateway','1200m',['-v',mount(work,'/bin-fixture'),'-v',mount(path.join(repo,'backend/resources'),'/app/resources'),
    '-w','/app','alpine:3.20','sh','-c','mkdir -p /app/data && exec /bin-fixture/gateway'],{
    ...admin,AUTO_SETUP:'true',DATA_DIR:'/app/data',DATABASE_HOST:'pg',DATABASE_USER:'postgres',DATABASE_DBNAME:'postgres',
    DATABASE_PASSWORD:database,DATABASE_SSLMODE:'disable',REDIS_HOST:'redis',REDIS_PASSWORD:redis,JWT_SECRET:gen(),
    TOTP_ENCRYPTION_KEY:gen(),TZ:'UTC',SERVER_HOST:'0.0.0.0',SERVER_PORT:'8099',SECURITY_URL_ALLOWLIST_ENABLED:'false',
    SECURITY_URL_ALLOWLIST_ALLOW_INSECURE_HTTP:'true',SECURITY_URL_ALLOWLIST_ALLOW_PRIVATE_HOSTS:'true'});
  const ready=()=>until(()=>!exec('client',['node','/attr/e2e/client.mjs','health'],{optional:true}).status,'gateway');
  await ready();
  const binding=client('setup');
  if (!/^\d+=lab-machine-A:lab-caller-A,\d+=lab-machine-B$/.test(binding)) throw Error('unexpected bindings');
  start('upstream','128m',['-v',attr,'node:24-alpine','node','/attr/e2e/fake-upstream.mjs'],{LABEL_MARKERS:JSON.stringify([...markers,...JSON.parse(client('bodyCanaries'))])});
  exec('gateway',['sh','-c','cat >> /app/data/config.yaml'],{input:`\ngateway:\n  attribution_key_bindings: "${binding}"\n`});
  docker(['restart',prefix+'gateway']); await ready();
  console.log(client('first'));
  await until(()=>Number(sql('select count(*) from usage_logs'))>=1,'first usage row');
  report(client('firstExport'));
  console.log(client('pair'));
  await until(()=>Number(sql('select count(*) from usage_logs'))>=3,'control interval');
  client('closePair');
  console.log(client('matrix'));
  await until(()=>Number(sql('select count(*) from usage_logs'))>=27,'pending usage rows');
  client('close'); // Freeze one interval after the asynchronous writers drained.
  const ids=JSON.parse(client('ids'));
  if (ids.length!==3 || !ids.every(id=>/^client:[a-f0-9-]{36}$/i.test(id))) throw Error('invalid fixture row IDs');
  sql(`update usage_logs set attribution=null where request_id in ('${ids[0]}','${ids[1]}')`);
  report(client('inspect'));
  const where=`where request_id='${ids[2]}'`, original=sql(`select input_tokens from usage_logs ${where}`);
  if (!/^\d+$/.test(original)) throw Error('expected exactly one row for token control');
  try {
    sql(`update usage_logs set input_tokens=input_tokens+1 ${where}`);
    report(client('control'));
  } finally { sql(`update usage_logs set input_tokens=${original} ${where}`); }
  if (sql(`select input_tokens from usage_logs ${where}`)!==original) throw Error('DB restore failed');
  report(client('restore'));
  const scan=(source,input,expectedEmail=0,...args)=>report(exec('client',['node','/attr/e2e/client.mjs','secrets',source,String(expectedEmail),...args],{input}).stdout.trim());
  scan('attribution column',sql('select attribution::text from usage_logs'));
  const gateway=prefix+'gateway';
  const gatewayLog=(...opts)=>{
    const {stdout,stderr}=docker(['logs',...opts,gateway]);
    return stdout+'\n'+stderr;
  };
  scan('gateway logs (full)',gatewayLog(),1);
  // Use the daemon's start time, not the client clock or the later readiness probe.
  const startedAt=docker(['inspect','--format','{{.State.StartedAt}}',gateway]).stdout.trim();
  const matrixId=client('matrixId');
  if (!/^[\da-f]{8}(?:-[\da-f]{4}){3}-[\da-f]{12}$/i.test(matrixId)) throw Error('invalid matrix client request ID');
  scan('gateway logs (after restart)',gatewayLog('--since',startedAt),0,matrixId);
}
const started=Date.now();
try { await run(); } catch (e) { console.error(e.message); process.exitCode=1; } finally { cleanup(); }
console.log(`Runtime including build and cleanup: ${((Date.now()-started)/1000).toFixed(1)} s`);
