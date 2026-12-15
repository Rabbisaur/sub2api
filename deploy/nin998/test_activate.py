"""Exercise only a disposable copy of activate.ps1, with no gateway access."""
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import time

import pytest

pytestmark = pytest.mark.skipif(sys.platform != 'win32', reason='Windows PowerShell 5.1')
SCRIPT = Path(__file__).with_name('activate.ps1')
STOCK, NEW = b'stock binary', b'new binary'
HEADER = '  sl  local_address rem_address st tx_queue rx_queue tr tm->when retrnsmt uid timeout inode'
HEADER6 = HEADER.replace('rem_address', 'remote_address')
V6 = '0000000000000000FFFF0000'


def row(peer='010012AC', port='1F90', state='01'):
    return (f"  1: {'0' * len(peer)}:{port} {peer}:A123 {state} "
            '00000000:00000000 00:00000000 00000000 1000 0 23457 1 0000000000000000 20 4 30 10 -1')


def table(*peers):
    return '\n'.join([HEADER, *(r for r in peers if len(r.split()[1]) == 13),
                      HEADER6, row('0' * 32, state='0A'),
                      *(r for r in peers if len(r.split()[1]) != 13)])


QUIET = table()
BUSY = table(row(V6 + '010012AC'))
PROBE = ['exec', 'sub2api', 'cat', '/proc/net/tcp', '/proc/net/tcp6']
STAGE = '/app/sub2api.new'
RM = ['exec', 'sub2api', 'rm', '-f', STAGE]
MV = ['exec', 'sub2api', 'mv', '-f', STAGE, '/app/sub2api']
RESTART = ['restart', '-t', '45', 'sub2api']

FAKE = r'''import json, os, sys, time
a = sys.argv[1:]
with open('scenario') as f:
    s = json.load(f)
with open('calls', 'a') as f:
    print(json.dumps(a), file=f)
op = a[2] if a[0] == 'exec' else a[0]
if op in s['stderr']:
    print(op + ' diagnostic', file=sys.stderr)
if op in s['fail']:
    if op == 'cp' and a[2] == 'sub2api:/app/sub2api.new':
        with open('staged', 'wb') as f:
            f.write(b'partial copy')
    print(op + ' failed', file=sys.stderr)
    sys.exit(1)
if a == ['exec', 'sub2api', 'cat', '/proc/net/tcp', '/proc/net/tcp6']:
    with open('calls') as f:
        i = sum(json.loads(line) == a for line in f) - 1
    answers = s['answers']
    answer = answers[i % len(answers) if s['cycle'] else min(i, len(answers)-1)]
    if answer == 'hang':
        with open('pid', 'w') as f:
            print(os.getpid(), file=f)
        time.sleep(45)
    print(answer)
    sys.exit(0)

import hashlib
from pathlib import Path
live, staged = Path('live'), Path('staged')
if a[:3] == ['exec', 'sub2api', 'sha256sum']:
    src = {'/app/sub2api': live, '/app/sub2api.new': staged}[a[3]]
    if src == live and os.environ['CRASH_LOOP'] == '1':
        with open('calls') as f:
            if ['restart', '-t', '45', 'sub2api'] in map(json.loads, f):
                sys.exit(1)
    print(hashlib.sha256(src.read_bytes()).hexdigest(), a[3])
elif op == 'cp' and a[2] == 'sub2api:/app/sub2api.new':
    staged.write_bytes(Path(a[1]).read_bytes())
elif a == ['exec', 'sub2api', 'mv', '-f', '/app/sub2api.new', '/app/sub2api']:
    staged.replace(live)
elif a == ['exec', 'sub2api', 'rm', '-f', '/app/sub2api.new']:
    staged.unlink(missing_ok=True)
elif a == ['exec', 'sub2api', 'chmod', '755', '/app/sub2api.new'] and s['lose_shim']:
    os.remove(os.environ['EXPECTED_SHIM'])
elif op not in ('chown', 'chmod', 'restart'):
    sys.exit(95)
'''

WRAPPER = r'''$ErrorActionPreference = 'Stop'
if ((Get-Command docker).Path -ne $env:EXPECTED_SHIM) { exit 99 }
function Invoke-RestMethod {
    if ($env:CRASH_LOOP -eq '1') { throw 'unhealthy' }
    'healthy'
}
if ($env:CRASH_LOOP -eq '1') { function Start-Sleep { param($Seconds) } }
$script = Get-Command (Join-Path $PSScriptRoot activate.ps1)
$p = @{}
if ($env:MODE -eq 'rollback') { $p.Rollback = $true } else { $p.NewSha = $env:NEW_SHA }
if ($env:FROM_SHA) { $p.FromSha = $env:FROM_SHA }
foreach ($k in 'QuietTimeoutSec','PollSeconds','ProbeTimeoutSec') {
    if ($script.Parameters.ContainsKey($k)) { $p[$k] = [int][Environment]::GetEnvironmentVariable($k) }
}
# An enclosing catch would intercept the mv launch error on the script's behalf.
# Like powershell -File, let an uncaught throw exit 1; keep the health mock in scope.
if ($env:LOSE_SHIM -eq '1') { & $script @p; exit 0 }
try {
    if ($env:DIRECT_FILE -eq '1') {
        $cli = foreach ($key in $p.Keys) { "-$key"; [string]$p[$key] }
        & "$PSHOME\powershell.exe" -NoProfile -NonInteractive -ExecutionPolicy Bypass -File $script.Path @cli
        exit $LASTEXITCODE
    }
    if ($env:REDIRECT_SCRIPT -eq '1') { & $script @p *> script.log }
    else { & $script @p }
    exit 0
} catch { Write-Output $_.Exception.Message; exit 1 }
'''


@pytest.fixture(scope='session')
def shim(tmp_path_factory):
    p = tmp_path_factory.mktemp('shim')
    (p / 'docker.cmd').write_text(f'@echo off\n"{sys.executable}" -I -S -B "%~dp0fake.py" %*\nexit /b %errorlevel%\n')
    (p / 'fake.py').write_text(FAKE)
    return p


@pytest.fixture(params=['activate', 'rollback'])
def run(tmp_path, request, shim):
    p = tmp_path
    text, n = re.subn(r"(\$expected\s*=\s*')[a-fA-F0-9]{64}(')",
                      r'\g<1>' + hashlib.sha256(STOCK).hexdigest() + r'\2', SCRIPT.read_text())
    assert n == 1
    (p / 'activate.ps1').write_text(text)
    (p / 'wrapper.ps1').write_text(WRAPPER)
    for name, data in [('sub2api.new', NEW), ('sub2api.live-0.2.27', STOCK),
                       ('pg_backup_pre.dump', b'dump'), ('live', NEW if request.param == 'rollback' else STOCK)]:
        (p / name).write_bytes(data)
    system = Path(os.environ['SystemRoot']) / 'System32'
    ps = system / 'WindowsPowerShell' / 'v1.0'

    def invoke(answers=(QUIET,), *, limit=10, probe_limit=10, cycle=False, fail=(), stderr=(),
               redirect=False, direct=False, lose_shim=False, crash_loop=False,
               new_sha=hashlib.sha256(NEW).hexdigest(), from_sha=''):
        bin_dir = shim
        if lose_shim:
            bin_dir = shutil.copytree(shim, p / 'shim')
            # cmd must have read its exit before the fake removes this batch file.
            (bin_dir / 'docker.cmd').write_text(f'@"{sys.executable}" -I -S -B "%~dp0fake.py" %* & exit\n')
        (p / 'scenario').write_text(json.dumps(dict(answers=answers, cycle=cycle, fail=fail,
                                                    stderr=stderr, lose_shim=lose_shim)))
        env = dict(os.environ, PATH=os.pathsep.join(map(str, (bin_dir, system, ps))),
                   EXPECTED_SHIM=str(bin_dir / 'docker.cmd'), REDIRECT_SCRIPT=str(int(redirect)),
                   CRASH_LOOP=str(int(crash_loop)), LOSE_SHIM=str(int(lose_shim)),
                   DOCKER_HOST='tcp://127.0.0.1:1', MODE=request.param,
                   DIRECT_FILE=str(int(direct)), NEW_SHA=new_sha, FROM_SHA=from_sha, QuietTimeoutSec=str(limit),
                   PollSeconds='0', ProbeTimeoutSec=str(probe_limit))
        result = subprocess.run([ps / 'powershell.exe', '-NoProfile', '-NonInteractive',
                                 '-ExecutionPolicy', 'Bypass', '-File', p / 'wrapper.ps1'],
                                cwd=p, env=env, capture_output=True, text=True, timeout=45)
        assert result.returncode != 99, 'docker did not resolve to the shim'
        log = p / 'calls'
        calls = [json.loads(line) for line in log.read_text().splitlines()] if log.exists() else []
        return result.returncode, result.stdout + result.stderr, calls

    return invoke


def refused(result, reason):
    code, output, calls = result
    changed = [a for a in calls if a[0] in ('cp', 'restart') or a[2] not in ('sha256sum', 'cat')]
    assert not changed, changed
    assert code == 1 and reason in output.lower(), output
    assert PROBE in calls
    return calls


def success(result):
    code, output, calls = result
    assert code == 0, output
    cp = next(i for i, a in enumerate(calls) if a[0] == 'cp')
    assert calls[cp-3:cp] == [PROBE] * 3
    assert calls.count(MV) == calls.count(RESTART) == 1
    assert calls[cp][2] == 'sub2api:' + STAGE
    assert calls[cp+1:cp+6] == [
        ['exec', 'sub2api', 'sha256sum', STAGE],
        ['exec', 'sub2api', 'chown', 'sub2api:sub2api', STAGE],
        ['exec', 'sub2api', 'chmod', '755', STAGE],
        MV, RESTART,
    ]
    return calls


@pytest.mark.parametrize('answers', [[BUSY], [QUIET, BUSY], [table(row(state='08'))]],
                         ids=['busy', 'alternating', 'close-wait'])
def test_remain(run, answers):
    result = run(answers, limit=8, cycle=True)
    calls = refused(result, 'connections remain')
    count = calls.count(PROBE)
    assert count >= (6 if len(answers) > 1 else 1)
    last = int(answers[(count-1) % len(answers)] != QUIET)
    assert re.search(rf'connections remain[^\n]*\b{last}\b', result[1], re.I)


@pytest.mark.parametrize('answer,fail', [(QUIET, ['cat']), ('', []), (QUIET.split('\n', 1)[1], []),
                                         (QUIET + '\nbad row', []), (HEADER + '\n' + HEADER6, [])],
                         ids=['exit-1', 'empty', 'one-header', 'garbage', 'no-listener'])
def test_unknown(run, answer, fail):
    assert refused(run([answer, QUIET], fail=fail), 'connection state unknown').count(PROBE) == 1


def test_hung(run, tmp_path):
    import _winapi
    start = time.monotonic()
    result = run(['hang'], probe_limit=4)
    refused(result, 'connection state unknown')
    assert time.monotonic() - start < 15
    pid = int((tmp_path / 'pid').read_text())
    try:
        handle = _winapi.OpenProcess(0x100001, False, pid)  # SYNCHRONIZE | PROCESS_TERMINATE
    except OSError as exc:
        assert exc.winerror == 87  # process no longer exists
    else:
        try:
            if _winapi.WaitForSingleObject(handle, 0) != 0:
                _winapi.TerminateProcess(handle, 1)
                pytest.fail('hung shim child survived')
        finally:
            _winapi.CloseHandle(handle)


def test_quiet(run):
    success(run())


@pytest.mark.parametrize('answer,fail', [(BUSY, []), ('bad', []), (QUIET, ['cat'])],
                         ids=['busy', 'unknown', 'probe-error'])
def test_late(run, tmp_path, answer, fail):
    before = (tmp_path / 'live').read_bytes()
    result = run([answer], limit=8 if answer == BUSY else 30, fail=fail)
    refused(result, 'connections remain' if answer == BUSY else 'connection state unknown')
    assert (tmp_path / 'live').read_bytes() == before
    assert not (tmp_path / 'staged').exists()


@pytest.mark.parametrize('answers,options,reason', [
    ([BUSY], {'limit': 8}, 'connections remain: last count 1'),
    ([QUIET, QUIET, BUSY], {'limit': 8}, 'connections remain'),
    (['bad row'], {}, 'connection state unknown: malformed tcp row'),
    (['hang'], {'probe_limit': 4}, 'connection state unknown: probe timed out'),
], ids=['busy', 'timeout', 'malformed', 'hung'])
def test_refusal_leaves_container_untouched(run, answers, options, reason):
    code, output, calls = run(answers, **options)
    live_sha = ['exec', 'sub2api', 'sha256sum', '/app/sub2api']
    assert all(a in (live_sha, PROBE) for a in calls), calls
    assert PROBE in calls
    assert code == 1 and reason in output.lower(), output


@pytest.mark.parametrize('answers,options', [
    ([BUSY], {'limit': 8}),
    ([BUSY, QUIET, QUIET, BUSY], {'limit': 8}),
    (['bad row'], {}),
    (['hang'], {'probe_limit': 4}),
], ids=['busy', 'timeout', 'malformed', 'hung'])
def test_no_check_after_quiet(run, answers, options):
    calls = success(run([QUIET] * 3 + answers, **options))
    assert calls.count(PROBE) == 3


def test_staging_only_after_final_check(run):
    code, output, calls = run()
    assert code == 0, output
    last_probe = max(i for i, a in enumerate(calls) if a == PROBE)
    first_stage = next(i for i, a in enumerate(calls) if a[0] == 'cp' and a[2] == 'sub2api:' + STAGE)
    assert last_probe < first_stage, calls
    assert not any(a[0] == 'cp' or a[:3] in (['exec', 'sub2api', 'chown'], ['exec', 'sub2api', 'chmod'])
                   for a in calls[:last_probe]), calls


def test_single_wait_quiet_call():
    text = re.sub(r'<#.*?#>', '', SCRIPT.read_text(), flags=re.S)
    calls = re.findall(r'(?im)^[ \t]*(?:&[ \t]+)?Wait-Quiet(?=[ \t;#\n]|$)', text)
    assert len(calls) == 1, calls


def test_recovers(run):
    calls = success(run([QUIET, QUIET, BUSY, QUIET]))
    assert calls[:next(i for i, a in enumerate(calls) if a[0] == 'cp')].count(PROBE) == 6


def test_ignored(run):
    success(run([table(row('0807067F'), row('0' * 24 + '01000000'), row(V6 + '0302017F'),
                       row(state='06'), row(state='07'), row(port='1F91'))]))


@pytest.mark.parametrize('op', ['chown', 'chmod', 'mv'])
def test_native_failure(run, op):
    code, output, calls = run(fail=[op])
    assert RESTART not in calls and code == 1, (calls, output)
    assert any(a[:3] == ['exec', 'sub2api', op] for a in calls)


def test_cleanup_error_keeps_original_error(run):
    code, output, calls = run(fail=['chmod', 'rm'])
    assert code == 1, output
    assert MV not in calls
    assert RESTART not in calls
    assert 'chmod' in output.lower(), output
    assert 'rm -f' not in output.lower(), output


def test_missing_docker_at_mv(run, tmp_path):
    before = (tmp_path / 'live').read_bytes()
    code, output, calls = run(lose_shim=True)
    assert calls.count(PROBE) == 3
    assert calls[-1] == ['exec', 'sub2api', 'chmod', '755', STAGE]
    assert MV not in calls
    assert not (tmp_path / 'shim' / 'docker.cmd').exists()
    assert RESTART not in calls and (tmp_path / 'live').read_bytes() == before
    assert code != 0 and 'binary replaced' not in output.lower(), output


def test_crash_loop(run):
    code, output, calls = run(crash_loop=True)
    assert MV in calls and RESTART in calls and code != 0, output
    assert '-rollback' in output.lower() and 'manual recovery' in output.lower(), output


def test_partial_cp(run, tmp_path):
    before = (tmp_path / 'live').read_bytes()
    code, output, calls = run(fail=['cp'])
    assert code == 1 and 'exited 1' in output, output
    assert MV not in calls and RESTART not in calls
    assert (tmp_path / 'live').read_bytes() == before
    assert calls[-2][0] == 'cp' and calls[-2][2] == 'sub2api:' + STAGE and calls[-1] == RM
    assert not (tmp_path / 'staged').exists()


def test_restart_failure(run):
    code, output, calls = run(fail=['restart'])
    assert code == 1 and calls[-2:] == [MV, RESTART], (calls, output)
    for phrase in ('binary replaced but restart failed', 'old process may still run',
                   'rerun will say already active', 'restart the container by hand'):
        assert phrase in output.lower(), output


def test_redirected_stderr(run, tmp_path):
    success(run(stderr=['cp', 'sha256sum'], redirect=True))
    log = (tmp_path / 'script.log').read_text(encoding='utf-16')
    assert 'cp diagnostic' in log and 'OK after' in log


@pytest.mark.parametrize('run', ['activate'], indirect=True)
def test_already_active(run, tmp_path):
    (tmp_path / 'live').write_bytes(NEW)
    code, output, calls = run()
    assert code == 0 and 'already active' in output, output
    assert calls == [['exec', 'sub2api', 'sha256sum', '/app/sub2api']]


@pytest.fixture
def custom_live_sha(run, tmp_path):
    custom = b'0.2.28-gptcc binary'
    (tmp_path / 'live').write_bytes(custom)
    return hashlib.sha256(custom).hexdigest()


def assert_live_refused(result, live_sha):
    code, output, calls = result
    expected = hashlib.sha256(STOCK).hexdigest()
    assert code == 1 and f'live binary {live_sha} is not the expected {expected}; stopping' in output, output
    assert calls == [['exec', 'sub2api', 'sha256sum', '/app/sub2api']]


@pytest.mark.parametrize('run', ['activate'], indirect=True)
def test_from_sha_missing(run, custom_live_sha):
    assert_live_refused(run(), custom_live_sha)


@pytest.mark.parametrize('run', ['activate'], indirect=True)
def test_from_sha_matches(run, custom_live_sha):
    result = run(from_sha=custom_live_sha)
    success(result)
    assert 'OK after' in result[1] and result[1].strip().endswith(hashlib.sha256(NEW).hexdigest())


@pytest.mark.parametrize('run', ['activate'], indirect=True)
def test_from_sha_mismatch(run, custom_live_sha):
    assert_live_refused(run(from_sha='0' * 64), custom_live_sha)


@pytest.mark.parametrize('run', ['activate'], indirect=True)
def test_wrong_new_sha(run):
    code, output, calls = run(new_sha='0' * 64)
    assert code == 1 and 'sub2api.new hash mismatch' in output, output
    assert calls == []


@pytest.mark.parametrize('run', ['activate'], indirect=True)
def test_direct_file_refusal(run):
    # The child has no health mock. Even without a guard the failed cp leaves
    # the wrong staged hash, so the pre-guard script also stops before health.
    code, output, calls = run(['bad'], fail=['cp'], direct=True)
    assert code == 1 and 'connection state unknown' in output.lower(), output
    assert calls == [['exec', 'sub2api', 'sha256sum', '/app/sub2api'], PROBE]


def test_no_bypass():
    params = re.search(r'(?ims)^param\s*\((.*?)\)\s*\n\s*\$', SCRIPT.read_text())[1]
    assert not re.search(r'\$\w*(force|skip|bypass)\w*', params, re.I)


def test_grace_period_covers_default_shutdown_drain():
    root = Path(__file__).resolve().parents[2]
    config = root / 'backend/internal/config/config.go'
    defaults = re.findall(r'viper\.SetDefault\("server\.shutdown_timeout",\s*(\d+)\)',
                          config.read_text(encoding='utf-8'))
    assert len(defaults) == 1, f'{config.name}: expected one shutdown_timeout default'
    minimum = int(defaults[0]) + 15  # 10 s cleanup + 5 s margin

    for name in ('docker-compose.yml', 'docker-compose.dev.yml',
                 'docker-compose.local.yml', 'docker-compose.standalone.yml'):
        text = (root / 'deploy' / name).read_text(encoding='utf-8')
        service = re.search(r'(?ms)^  sub2api:[ \t]*\n(.*?)(?=^ {0,2}[^ \t\n#]|\Z)', text)
        assert service, f'{name}: missing sub2api service'
        block = service[1]
        assert len(re.findall(r'(?m)^    stop_grace_period:', block)) == 1, (
            f'{name}: expected one stop_grace_period for sub2api')
        grace = re.search(r'(?m)^    restart:[^\n]*\n(?:[ \t]*#[^\n]*\n)*'
                          r'^    stop_grace_period:[ \t]*(\d+)s[ \t]*$', block)
        assert grace, f'{name}: expected stop_grace_period in seconds after sub2api restart'
        assert int(grace[1]) >= minimum, f'{name}: {grace[1]} s < required {minimum} s'

    script = root / 'deploy/nin998/activate.ps1'
    timeouts = re.findall(r'(?m)^[^#\n]*\bInvoke-Docker[ \t]+restart[ \t]+-t[ \t]+(\d+)\b',
                          script.read_text(encoding='utf-8'))
    assert len(timeouts) == 1, f'{script.name}: expected one Invoke-Docker restart timeout'
    assert int(timeouts[0]) >= minimum, f'{script.name}: {timeouts[0]} s < required {minimum} s'
