import csv
from datetime import timedelta
import io
import json
import os

import pytest

import usage_report as report


HEADER = ('created_at,api_key_id,api_key_name,session_id,model,requested_model,'
          'input_tokens,output_tokens,cache_read_tokens,cache_creation_tokens,user_agent,inbound_endpoint')
STAMP = '2026-12-02T10:00:00Z'


def csv_text(*rows):
    out = io.StringIO(newline='')
    writer = csv.writer(out)
    writer.writerow(HEADER.split(','))
    for overrides in rows:
        row = dict(created_at=STAMP, api_key_id='1', api_key_name='ignore-key-name',
                   session_id='known', model='other', requested_model='gpt-example',
                   input_tokens=1000, output_tokens=20, cache_read_tokens=3000,
                   cache_creation_tokens=4, user_agent='', inbound_endpoint='/test')
        writer.writerow((row | overrides)[name] for name in HEADER.split(','))
    return out.getvalue()


def assistant(id='m', req='r', model='gpt-example', **overrides):
    return dict(type='assistant', timestamp=STAMP, sessionId='known', cwd='/work/fmem-wt-goal',
                requestId=req, message=dict(id=id, model=model, usage=dict(input_tokens=2,
                output_tokens=3, cache_read_input_tokens=10, cache_creation_input_tokens=None))) | overrides


def transcript(root, path, *records):
    file = root / path
    file.parent.mkdir(parents=True, exist_ok=True)
    file.write_bytes(b'\n'.join(line if isinstance(line, bytes) else json.dumps(line).encode('utf-8')
                                for line in records) + b'\n')
    mtime = report.parse_timestamp(STAMP).timestamp()
    os.utime(file, (mtime, mtime))
    return file


def cli_args(tmp_path, text, *extra):
    csv_path = tmp_path / 'gateway.csv'
    csv_path.write_text(text, encoding='utf-8', newline='')
    root = tmp_path / 'transcripts'
    root.mkdir(exist_ok=True)
    return root, ['--gateway-csv', str(csv_path), '--week', '2026-W49', '--transcripts', str(root),
                  '--host', 'local', '--key-host', '1=local', '--key-host', '2=remote', *extra]


def test_a1_week_boundary(tmp_path):
    old = report.make_window('Europe/Amsterdam', '2026-W48')
    new = report.make_window('Europe/Amsterdam', '2026-W49')
    edge = report.parse_timestamp('2026-11-29 23:00:00+00')
    before = report.parse_timestamp('2026-11-30T00:59:59+02:00')
    assert edge == new.start == old.end
    assert old.contains(before) and not new.contains(before)
    assert not old.contains(edge) and new.contains(edge)
    for week, expected in [('2026-W48', 8), ('2026-W49', 11)]:
        output = tmp_path / 'result.json'
        _, args = cli_args(tmp_path, csv_text(dict(created_at='2026-11-29 22:59:59+00', input_tokens=8),
                                             dict(created_at='2026-11-30T00:00:00+01:00', input_tokens=11)),
                           '--json', str(output))
        args[args.index('--week') + 1] = week
        assert report.main(args) == 0
        assert json.loads(output.read_text())['gateway_totals'][0]['input'] == expected


def test_a1_explicit_dates_and_dst(tmp_path):
    window = report.make_window('Europe/Amsterdam', start='2026-12-01T10:00', end='2026-12-01T11:00+01')
    assert window.start.isoformat() == '2026-12-01T09:00:00+00:00'
    assert window.end - window.start == timedelta(hours=1)
    with pytest.raises(ValueError, match='both'):
        report.make_window('UTC', start='2026-12-01')
    with pytest.raises(ValueError, match='not both'):
        report.make_window('UTC', '2026-W49', start='2026-12-01', end='2026-12-02')
    dst = report.make_window('Europe/Amsterdam', '2026-W13')
    assert dst.end - dst.start == timedelta(days=7, hours=-1)


@pytest.mark.parametrize(('path', 'label'), [
    (r'C:\Users\wang\Documents\GitHub\fmem-wt-goallogic', 'fmem'),
    (r'Z:\Claude\claude-bot\.claude\worktrees\agent-a1', 'claude-bot'),
    (r'C:\Users\wang\AppData\Local\claude-bot\chat-cwd', 'chat-cwd'),
])
def test_a6_project_label(path, label):
    assert report.project_label(path) == label


def test_a3_a5_a6_a7_transcript_scan(tmp_path):
    root = tmp_path
    original = assistant()
    stale = {'type': 'user', 'timestamp': '2026-10-01T10:00:00Z', 'sessionId': 'known',
             'cwd': '/work/first'}
    transcript(root, 'encoded/main.jsonl', stale, original, original, assistant(req='different'),
               assistant(id=None), assistant(id=None), assistant(model='<synthetic>'),
               assistant(id='before', timestamp='2026-11-29T22:59:59Z'),
               assistant(id='end', timestamp='2026-12-06T23:00:00Z'),
               assistant(id='not-assistant', type='user'), assistant(id='missing', timestamp=None),
               {'type': 'assistant', 'timestamp': STAMP, 'message': {'model': 'gpt-test'}},
               {'type': 'user', 'sessionId': 'fallback'}, b'bad json',
               b'{"cwd":"/tmp/byte-\xff","sessionId":"encoding"}',
               *[{'cwd': f'/another/{i}/fmem'} for i in range(7)])
    claude = assistant(id='native', model='claude-test', cwd=None)
    claude['message']['usage'] = dict(cache_creation_input_tokens=5, cache_read_input_tokens=7)
    transcript(root, 'encoded/subagents/child.jsonl', original, claude)
    excluded = transcript(root, 'old/file.jsonl', b'skip me', {'sessionId': 'old'})
    start = report.make_window('Europe/Amsterdam', '2026-W49')
    os.utime(excluded, ((start.start - timedelta(days=1, seconds=1)).timestamp(),) * 2)
    sessions, examples, native, gpt, skipped = report.scan_transcripts(root, start, lambda path: None)
    assert sessions == {'known': 'first', 'fallback': 'encoded', 'encoding': 'byte-\ufffd'}
    assert skipped == 1
    assert examples['fmem'] == ['/work/fmem-wt-goal', *[f'/another/{i}/fmem' for i in range(4)]]
    assert report.metrics(gpt['known']) == dict(input=8, output=12, cache_read=40, cache_write=0,
                                                total=60, total_excl_cache_read=20)
    assert report.metrics(native['encoded']) == dict(input=0, output=0, cache_read=7, cache_write=5,
                                                     total=12, total_excl_cache_read=5)


def test_a9_direct_reconciliation_and_cli_exit(tmp_path, monkeypatch, capsys):
    def mismatch(totals, projects):
        projects['local', 'gpt', 'unattributed:no-transcript-on-local']['cache_read'] -= 1
        projects['local', 'gpt', 'unattributed:no-transcript-on-local']['cache_write'] += 1
        return real_reconcile(totals, projects)

    real_reconcile = report.reconcile
    monkeypatch.setattr(report, 'reconcile', mismatch)
    output = tmp_path / 'result.json'
    _, args = cli_args(tmp_path, csv_text({}), '--json', str(output))
    assert report.main(args) == 3
    captured = capsys.readouterr()
    assert not output.exists() and not captured.out
    assert 'Reconciliation FAIL' in captured.err
    detail = json.loads(captured.err.split(': ', 1)[1])[0]
    assert (detail['host'], detail['family']) == ('local', 'gpt')
    assert detail['difference'] == dict(input=0, output=0, cache_read=-1, cache_write=1,
                                        total=0, total_excl_cache_read=1)


def test_a2_a4_a8_a10_a11_a12_a13_a14_csv_cli(tmp_path, monkeypatch, capsys):
    def forbidden(*args, **kwargs):
        pytest.fail('CSV mode must not run a subprocess')

    monkeypatch.setattr(report.subprocess, 'run', forbidden)
    results, md = tmp_path / 'result.json', tmp_path / 'report.md'
    text = csv_text(dict(user_agent='claude-cli/1'),
                    dict(user_agent='claude-cli/2 agent-sdk', created_at='2026-12-01T10:00:00+01'),
                    dict(api_key_id='2', session_id='', user_agent='codex-tui/5'),
                    dict(api_key_id='9', session_id='absent', user_agent='script/v2 stuff'),
                    dict(session_id='absent'),
                    dict(model='gemini-x', requested_model='', session_id=''),
                    dict(model='gpt-x', requested_model='claude-x', session_id=''),
                    dict(model='x', requested_model='', session_id=''))
    root, args = cli_args(tmp_path, text, '--json', str(results), '--md', str(md), '--top', '1',
                          '--expect-host', 'local', '--expect-host', 'remote', '--expect-host', 'missing')
    transcript(root, 'encoded/main.jsonl', assistant(),
               assistant(id='c1', model='claude-test', cwd='/work/first-place'),
               assistant(id='c2', model='claude-test', cwd='/work/first-place'),
               assistant(id='c3', model='claude-test', cwd='/work/second-place'))
    assert report.main(args, git_resolver=lambda _: None) == 0
    assert ('Reconciliation PASS (internal only, no independent control) | GPT gateway rows: 5'
            in capsys.readouterr().out)
    data = json.loads(results.read_text(encoding='utf-8'))
    rendered = md.read_text(encoding='utf-8')
    assert {row['family'] for row in data['gateway_totals']} == {'gpt', 'claude', 'gemini', 'other'}
    by_project = {(row['host'], row['project']): row for row in data['gpt_by_project']}
    assert set(by_project) == {('local', 'fmem'), ('local', 'unattributed:no-transcript-on-local'),
                               ('remote', 'unattributed:no-session-id'),
                               ('unknown-key-9', 'unattributed:no-transcript-on-local')}
    assert by_project['local', 'fmem'] == dict(host='local', project='fmem', input=2000, output=40,
                                               cache_read=6000, cache_write=8, total=8048,
                                               total_excl_cache_read=2048)
    assert data['reconciliation'] == {'status': 'PASS (internal only, no independent control)',
                                      'control': 'not available', 'differences': []}
    cross, = data['cross_check']
    assert cross['family'] == 'gpt' and cross['gateway']['cache_read'] == 6000
    assert cross['transcripts']['cache_read'] == 10
    assert cross['gateway_to_transcripts_ratio']['cache_read'] == 600
    assert cross['gateway_to_transcripts_ratio']['cache_write'] is None
    assert [(r['project'], r['total'], r['total_excl_cache_read'], r['output'])
            for r in data['native_claude']] == [('first-place', 30, 10, 6), ('second-place', 15, 5, 3)]
    workload = {(row['host'], row['project']): row for row in data['gpt_workload']}
    assert workload['local', 'fmem'] == dict(host='local', project='fmem', rows=2, sessions=1,
                                            first='2026-12-01T09:00:00+00:00',
                                            last='2026-12-02T10:00:00+00:00',
                                            launcher_rows={'claude-code': 1, 'hq-agent-sdk': 1},
                                            attribution_rows={'transcript': 2, 'gpt-build-ledger': 0, 'none': 0})
    assert workload['remote', 'unattributed:no-session-id']['sessions'] == 0
    assert workload['remote', 'unattributed:no-session-id']['launcher_rows'] == {'codex': 1}
    assert workload['local', 'unattributed:no-transcript-on-local']['launcher_rows'] == {'none': 1}
    assert workload['unknown-key-9', 'unattributed:no-transcript-on-local']['launcher_rows'] == {'other:script': 1}
    assert {row['host']: (row['gateway_rows'], row['transcripts'], row['status'])
            for row in data['coverage']} == {'local': (6, True, 'covered'),
                                            'remote': (1, False, 'gateway-only'),
                                            'missing': (0, False, 'NOT COVERED')}
    assert data['unexpected_gateway_hosts'] == ['unknown-key-9']
    assert data['project_cwd_examples']['fmem'] == ['/work/fmem-wt-goal']
    for heading in ('Window and coverage', 'Gateway totals by host and family', 'GPT by host and project',
                    'Reconciliation', 'Cross-check', 'Native Claude ranking', 'GPT workload counts',
                    'Cache accounting note'):
        assert f'## {heading}\n' in rendered
    assert '8,048' in rendered and 'unattributed:no-session-id' in rendered
    assert 'first-place' in rendered and 'second-place' not in rendered
    assert ('The four counters are input, output, cache_read, and cache_write. Gateway '
            'cache_write is 0 for OpenAI upstream. Totals with and without cache reads are both shown.') in rendered
    assert 'ignore-key-name' not in rendered + results.read_text()


def test_a13_transcripts_only(tmp_path):
    out = tmp_path / 'result.json'
    _, args = cli_args(tmp_path, csv_text(), '--expect-host', 'local', '--json', str(out))
    assert report.main(args) == 0
    assert json.loads(out.read_text())['coverage'] == [
        dict(host='local', gateway_rows=0, transcripts=True, status='transcripts-only')]


def test_a15_sql_and_injected_docker_stdout(tmp_path, monkeypatch, capsys):
    root, args = cli_args(tmp_path, csv_text())
    args[:2] = ['--gateway', 'docker']
    argv = report.gateway_command(report.make_window('Europe/Amsterdam', '2026-W49'))
    assert argv[:-1] == ['docker', 'exec', 'sub2api-postgres', 'psql', '-U', 'sub2api', '-d',
                         'sub2api', '-v', 'ON_ERROR_STOP=1', '-c']
    sql = argv[-1]
    assert sql == (
        'COPY (SELECT to_char(u.created_at AT TIME ZONE \'UTC\',\'YYYY-MM-DD"T"HH24:MI:SS.US\') '
        "|| '+00:00' AS created_at, u.api_key_id, k.name AS api_key_name, "
        "coalesce(u.session_id,'') AS session_id, u.model, coalesce(u.requested_model,'') AS requested_model, "
        'u.input_tokens, u.output_tokens, u.cache_read_tokens, u.cache_creation_tokens, '
        "coalesce(u.user_agent,'') AS user_agent, coalesce(u.inbound_endpoint,'') AS inbound_endpoint "
        'FROM usage_logs u LEFT JOIN api_keys k ON k.id = u.api_key_id '
        "WHERE u.created_at >= '2026-11-29T23:00:00+00:00' AND u.created_at < '2026-12-06T23:00:00+00:00' "
        'ORDER BY u.id) TO STDOUT WITH CSV HEADER'
    )

    control = (
        'SELECT count(*), coalesce(sum(input_tokens),0), coalesce(sum(output_tokens),0), '
        'coalesce(sum(cache_read_tokens),0), coalesce(sum(cache_creation_tokens),0) FROM usage_logs '
        "WHERE created_at >= '2026-11-29T23:00:00+00:00' AND created_at < '2026-12-06T23:00:00+00:00'"
    )
    assert report.control_sql(report.make_window('Europe/Amsterdam', '2026-W49')) == control
    responses = iter([(argv, csv_text({})),
                      ([*argv[:-2], '-tA', '-F,', '-c', control], '1,1000,20,3000,4\n')])

    def fake_run(command, **kwargs):
        expected, stdout = next(responses)
        assert command == expected and not kwargs.get('shell')
        return report.subprocess.CompletedProcess(command, 0, stdout=stdout, stderr='secret-stderr')

    monkeypatch.setattr(report.subprocess, 'run', fake_run)
    assert report.main(args, now=lambda: report.parse_timestamp('2026-12-07T00:00:00Z')) == 0
    assert next(responses, None) is None
    output = capsys.readouterr()
    assert 'Reconciliation PASS (independent control) | GPT gateway rows: 1' in output.out
    assert 'secret-stderr' not in output.out + output.err


@pytest.mark.parametrize(('now_stamp', 'clamped'), [
    ('2026-12-03T11:30:00.123456+01:00', True),
    ('2026-12-06T23:00:00Z', False),
    ('2026-12-07T00:00:00Z', False),
])
def test_docker_window_end(tmp_path, monkeypatch, now_stamp, clamped):
    out, md = tmp_path / 'report.json', tmp_path / 'report.md'
    root, args = cli_args(tmp_path, csv_text(), '--json', str(out), '--md', str(md), '--no-git-resolve')
    args[:2] = ['--gateway', 'docker']
    cutoff = '2026-12-03T10:30:00.123456+00:00'
    transcript(root, 'encoded/main.jsonl', assistant(model='claude-test'),
               assistant(id='edge', model='claude-test', timestamp=cutoff),
               assistant(id='later', model='claude-test', timestamp='2026-12-04T10:00:00Z'))
    expected_end = cutoff if clamped else '2026-12-06T23:00:00+00:00'
    responses = iter([('COPY', 'u.created_at', csv_text({})),
                      ('SELECT', 'created_at', '1,1000,20,3000,4\n')])
    clock_calls = []

    def now():
        clock_calls.append(now_stamp)
        return report.parse_timestamp(now_stamp)

    def fake_run(command, **kwargs):
        assert clock_calls == [now_stamp]
        statement, column, stdout = next(responses)
        sql = command[-1]
        assert sql.startswith(statement + ' ')
        assert (f"WHERE {column} >= '2026-11-29T23:00:00+00:00' "
                f"AND {column} < '{expected_end}'") in sql
        return report.subprocess.CompletedProcess(command, 0, stdout=stdout)

    monkeypatch.setattr(report.subprocess, 'run', fake_run)
    assert report.main(args, now=now) == 0
    assert clock_calls == [now_stamp] and next(responses, None) is None
    data = json.loads(out.read_text(encoding='utf-8'))
    assert data['window']['end'] == '2026-12-07T00:00:00+01:00'
    coverage_section = md.read_text(encoding='utf-8').split('## Window and coverage\n')[1].split('## ')[0]
    if clamped:
        assert data['window']['clamped_end'] == cutoff
        assert f'Window end clamped to {cutoff} (week still open)' in coverage_section.splitlines()
    else:
        assert 'clamped_end' not in data['window']
        assert 'Window end clamped' not in coverage_section
    native, = data['native_claude']
    assert native['input'] == (2 if clamped else 6)


def test_docker_control_row_count_mismatch(tmp_path, monkeypatch, capsys):
    out, md = tmp_path / 'report.json', tmp_path / 'report.md'
    _, args = cli_args(tmp_path, csv_text(), '--json', str(out), '--md', str(md))
    args[:2] = ['--gateway', 'docker']
    responses = iter([csv_text({}), '2,1000,20,3000,4\n'])

    def fake_run(command, **kwargs):
        return report.subprocess.CompletedProcess(command, 0, stdout=next(responses))

    monkeypatch.setattr(report.subprocess, 'run', fake_run)
    assert report.main(args, now=lambda: report.parse_timestamp('2026-12-03T00:00:00Z')) == 3
    assert next(responses, None) is None
    assert not out.exists() and not md.exists()
    error = capsys.readouterr().err
    assert 'Reconciliation FAIL' in error
    assert json.loads(error.split(': ', 1)[1]) == [
        {'check': 'independent control', 'difference': dict(rows=-1, input=0, output=0,
                                                            cache_read=0, cache_write=0)}]


def test_a15_gateway_csv_cannot_be_overwritten(tmp_path, capsys):
    text = csv_text({})
    _, args = cli_args(tmp_path, text, '--md', str(tmp_path / 'gateway.csv'))
    assert report.main(args) == 2
    assert 'must not overwrite input' in capsys.readouterr().err
    assert (tmp_path / 'gateway.csv').read_bytes() == text.encode('utf-8')


def test_f1_first_cwd_wins_after_metadata(tmp_path):
    transcript(tmp_path, 'encoded/main.jsonl',
               {'type': 'atis-latch', 'sessionId': 'known'},
               {'type': 'queue-operation', 'sessionId': 'fallback'},
               {'type': 'user', 'timestamp': STAMP, 'sessionId': 'known', 'cwd': '/work/fmem'},
               assistant(cwd='/work/other'))
    transcript(tmp_path, 'later/main.jsonl', {'type': 'session-owner', 'sessionId': 'known'})
    window = report.make_window('UTC', '2026-W49')
    sessions, *_ = report.scan_transcripts(tmp_path, window, lambda path: None)
    assert sessions == {'known': 'fmem', 'fallback': 'encoded'}


@pytest.mark.parametrize(('common_dir', 'expected'), [
    ('//NESTOR.local/feng/Claude/claude-bot/.git', 'claude-bot'),
    ('C:/Users/wang/Documents/GitHub/fmem/.git', 'fmem'),
    ('Z:\\some\\repo\\.git\\', 'repo'),
    ('/srv/repos/tool.git', 'tool'),
    ('/srv/repos/plain/', 'plain'),
    (None, 'scratch'),
])
def test_f3_resolve_project(common_dir, expected):
    path = r'D:\tmp\wang\scratch-wt-review'

    def git_resolver(cwd):
        assert cwd == path
        return common_dir

    assert report.resolve_project(path, git_resolver) == expected


def test_f3_default_git_resolver_caches_result_and_uses_argv(tmp_path, monkeypatch):
    calls = []

    def fake_run(command, **kwargs):
        assert command == ['git', '-C', str(tmp_path), 'rev-parse', '--path-format=absolute',
                           '--git-common-dir']
        assert kwargs['timeout'] == 10 and kwargs['check'] and not kwargs.get('shell')
        calls.append(command)
        return report.subprocess.CompletedProcess(command, 0, stdout='/srv/repos/tool.git\n')

    monkeypatch.setattr(report.subprocess, 'run', fake_run)
    for _ in range(2):
        assert report.default_git_resolver(str(tmp_path)) == '/srv/repos/tool.git'
    assert report.default_git_resolver(str(tmp_path / 'missing')) is None
    assert len(calls) == 1


def test_f2_ledger_attribution_and_coverage(tmp_path):
    ledger_id = '5e3a9d11-2b44-45ec-8b05-1c3e3da17031'
    results, md, ledger = (tmp_path / name for name in ('result.json', 'report.md', 'runs.jsonl'))
    root, args = cli_args(tmp_path, csv_text({}, dict(session_id=ledger_id),
                                             dict(session_id=ledger_id), dict(session_id='absent')),
                          '--gpt-build-ledger', str(ledger), '--json', str(results), '--md', str(md))
    transcript(root, 'encoded/main.jsonl', assistant(cwd='/scratch/transcript'))
    transcript(tmp_path, 'outA/stream.jsonl', b'bad json', {'nested': {'session_id': 'nested'}},
               {'session_id': None}, {'session_id': 123}, {'session_id': ledger_id},
               {'session_id': 'too-late'})
    transcript(tmp_path, 'outB/stream.jsonl', {'session_id': 'known'})
    transcript(tmp_path, 'outC/stream.jsonl', {'session_id': ''})

    def run(out, workdir):
        return dict(out=str(tmp_path / out), workdir=workdir, session_id='ignore-ledger-field')

    transcript(tmp_path, ledger.name, run('outA', '/scratch/ledger'), run('outB', '/wrong'),
               run('outA', '/duplicate'), run('outC', '/empty'), run('missing', '/missing'),
               b'invalid json', {'out': 'outA'})

    def git_resolver(path):
        assert path in {'/scratch/transcript', '/scratch/ledger'}
        return '//NESTOR.local/feng/Claude/claude-bot/.git'

    assert report.main(args, git_resolver=git_resolver) == 0
    data = json.loads(results.read_text(encoding='utf-8'))
    assert data['ledger_coverage'] == dict(ledger_lines=7, streams_found=4, sessions_added=1,
                                           bad_lines=2, missing_streams=1,
                                           child_id_fields=0, repo_fields=0)
    workloads = {row['project']: row for row in data['gpt_workload']}
    mixed = workloads['claude-bot']
    assert mixed['attribution_rows'] == {'transcript': 1, 'gpt-build-ledger': 2, 'none': 0}
    assert (mixed['sessions'], mixed['rows']) == (2, 3)
    assert workloads['unattributed:no-transcript-on-local']['attribution_rows']['none'] == 1
    cross, = data['cross_check']
    assert cross['gateway']['input'] == 1000 and cross['transcripts']['input'] == 2
    rendered = md.read_text(encoding='utf-8')
    assert ('7 ledger lines, 4 streams found, 1 sessions added. Bad ledger lines: 2; '
            'missing or unreadable streams: 1. Launcher fields: 0 child_session_id, 0 repo.') in rendered
    assert '| transcript | gpt-build-ledger | none |' in rendered
    assert '| none: 3 | 1 | 2 | 0 |' in rendered

    assert report.main([*args, '--no-git-resolve'], git_resolver=lambda _: pytest.fail('git disabled')) == 0
    data = json.loads(results.read_text(encoding='utf-8'))
    assert [row['project'] for row in data['gpt_by_project']] == [
        'ledger', 'transcript', 'unattributed:no-transcript-on-local']


def test_launcher_ledger_fields_and_legacy_fallback(tmp_path):
    results, md, ledger, control = (tmp_path / name for name in
                                    ('result.json', 'report.md', 'runs.jsonl', 'control.csv'))
    projects = dict(new='windows-repo', workdir='from-workdir', stream='from-stream',
                    invalid='invalid-fallback', bare='foo', old='old-project', minimal='minimal')
    _, args = cli_args(tmp_path, csv_text(*(dict(session_id=session) for session in projects)),
                       '--gpt-build-ledger', str(ledger), '--json', str(results), '--md', str(md),
                       '--control-csv', str(control))
    control.write_text('rows,input,output,cache_read,cache_write\n7,7000,140,21000,28\n',
                       encoding='utf-8')

    def legacy(session, **fields):
        transcript(tmp_path, f'{session}/stream.jsonl', {'session_id': session})
        return dict(out=str(tmp_path / session), workdir=f'/scratch/{session}') | fields

    missing = str(tmp_path / 'missing')
    transcript(tmp_path, ledger.name,
               dict(child_session_id='new', repo=r'C:\repos\windows-repo\.git', out=missing,
                    workdir='/must-not-resolve', session_id='continued', project='ignored', host='other'),
               dict(child_session_id='workdir', repo=None, workdir='/scratch/workdir'),
               legacy('stream', child_session_id=None, repo='//server/share/from-stream/.git/'),
               legacy('invalid', child_session_id=123, repo='relative/x'),
               dict(child_session_id='bare', repo='D:/repos/foo.git'),
               legacy('old'),
               dict(child_session_id='minimal', repo='/srv/minimal/.git'),
               dict(child_session_id='bad\0id', repo='/srv/no-session.git', session_id='continued'),
               dict(child_session_id='new', repo=r'\\server\share\duplicate.git'),
               dict(child_session_id='no-project', repo=[], workdir='bad\0path'),
               [],
               dict(child_session_id='', repo='/srv/no-stream.git', out=missing))

    def git_resolver(path):
        return {'/scratch/workdir': '/repos/from-workdir/.git',
                '/scratch/invalid': '/repos/invalid-fallback/.git',
                '/scratch/old': '/repos/old-project/.git'}[path]

    assert report.main(args, git_resolver=git_resolver) == 0
    data = json.loads(results.read_text(encoding='utf-8'))
    assert {row['project'] for row in data['gpt_by_project']} == set(projects.values())
    assert data['ledger_coverage'] == dict(ledger_lines=12, streams_found=3, sessions_added=7,
                                           bad_lines=3, missing_streams=1,
                                           child_id_fields=5, repo_fields=6)
    assert ('missing or unreadable streams: 1. Launcher fields: 5 child_session_id, 6 repo.'
            in md.read_text(encoding='utf-8'))
    assert data['reconciliation'] == {'status': 'PASS (independent control)',
                                      'control': 'PASS', 'differences': []}
    assert sum(row['total'] for row in data['gpt_by_project']) == sum(
        row['total'] for row in data['gateway_totals'] if row['family'] == 'gpt') == 28168


def test_launcher_ledger_fields_keep_transcript_priority_with_git_disabled(tmp_path):
    results, ledger = tmp_path / 'result.json', tmp_path / 'runs.jsonl'
    root, args = cli_args(tmp_path, csv_text({}, dict(session_id='ledger-only')),
                          '--gpt-build-ledger', str(ledger), '--json', str(results), '--no-git-resolve')
    transcript(root, 'encoded/main.jsonl', assistant(cwd='/scratch/transcript'))
    transcript(tmp_path, ledger.name,
               dict(child_session_id='known', repo='/srv/not-the-transcript.git'),
               dict(child_session_id='ledger-only', repo=r'\\server\share\ledger-project\.git'))

    assert report.main(args, git_resolver=lambda _: pytest.fail('git disabled')) == 0
    data = json.loads(results.read_text(encoding='utf-8'))
    assert {row['project']: row['attribution_rows'] for row in data['gpt_workload']} == {
        'transcript': {'transcript': 1, 'gpt-build-ledger': 0, 'none': 0},
        'ledger-project': {'transcript': 0, 'gpt-build-ledger': 1, 'none': 0},
    }
    assert data['ledger_coverage'] == dict(ledger_lines=2, streams_found=0, sessions_added=1,
                                           bad_lines=0, missing_streams=0,
                                           child_id_fields=2, repo_fields=2)


def test_f4_family_split_and_project_order(tmp_path):
    results, md = tmp_path / 'result.json', tmp_path / 'report.md'

    def usage(session, input_tokens, cache_read_tokens=0, **extra):
        return dict(session_id=session, input_tokens=input_tokens, cache_read_tokens=cache_read_tokens,
                    output_tokens=0, cache_creation_tokens=0) | extra

    text = csv_text(usage('a', 5), usage('z', 10, 5), usage('', 60),
                    usage('z', 30, 10, api_key_id='2'), usage('a', 900, requested_model='claude-test'))
    root, args = cli_args(tmp_path, text, '--json', str(results), '--md', str(md),
                          '--expect-host', 'missing')
    transcript(root, 'encoded/main.jsonl', assistant(model='claude-test'),
               dict(sessionId='a', cwd='/work/alpha'), dict(sessionId='z', cwd='/work/zulu'))
    assert report.main(args, git_resolver=lambda _: None) == 0
    data = json.loads(results.read_text(encoding='utf-8'))

    def totals(total, excluding):
        return dict(total=total, total_excl_cache_read=excluding)

    split = data['family_split']
    assert split['total'] == dict(host='Total (Claude: local only)', claude=totals(15, 5),
                                  gpt=totals(120, 105), gpt_share=totals(None, None))
    assert split['by_host'] == [
        dict(host='local', claude=totals(15, 5), gpt=totals(80, 75), gpt_share=totals('84.2%', '93.8%')),
        dict(host='missing', claude=None, gpt=totals(0, 0), gpt_share=totals(None, None)),
        dict(host='remote', claude=None, gpt=totals(40, 30), gpt_share=totals(None, None)),
    ]
    expected_order = [('local', 'zulu'), ('local', 'alpha'),
                      ('local', 'unattributed:no-session-id'), ('remote', 'zulu')]
    assert [(row['host'], row['project']) for row in data['gpt_by_project']] == expected_order
    rendered = md.read_text(encoding='utf-8')
    assert rendered.index('## Gateway totals') < rendered.index('## Family split') < rendered.index(
        '## GPT by host and project')
    assert '| remote | n/a | n/a | 40 | 30 | n/a | n/a |' in rendered
    assert '| Total (Claude: local only) | 15 | 5 | 120 | 105 | n/a | n/a |' in rendered
    table = rendered.split('## GPT by host and project')[1].split('## Reconciliation')[0]
    assert [tuple(line.removeprefix('| ').split(' | ')[:2]) for line in table.strip().splitlines()[2:]] == expected_order


@pytest.mark.parametrize('control_row', ['2,2000,40,6000,8', '3,1999,38,5997,4'])
def test_r1_control_csv_uses_all_in_window_families(tmp_path, capsys, control_row):
    out, md, control = (tmp_path / name for name in ('report.json', 'report.md', 'control.csv'))
    _, args = cli_args(tmp_path, csv_text({}, dict(requested_model='claude-test', api_key_id='2'),
                                         dict(created_at='2026-12-06T23:00:00Z')),
                       '--json', str(out), '--md', str(md), '--control-csv', str(control))
    control.write_text(f'rows,input,output,cache_read,cache_write\n{control_row}\n', encoding='utf-8')
    result = report.main(args)
    captured = capsys.readouterr()
    if control_row.startswith('2,'):
        assert result == 0
        data = json.loads(out.read_text(encoding='utf-8'))
        assert (data['rows_read'], data['rows_outside_window']) == (3, 1)
        assert data['reconciliation'] == {'status': 'PASS (independent control)',
                                          'control': 'PASS', 'differences': []}
        rendered = md.read_text(encoding='utf-8')
        for text in (rendered, captured.out):
            assert 'PASS (independent control)' in text
            assert 'Gateway rows read: 3; outside window: 1' in text
    else:
        assert result == 3
        assert not out.exists() and not md.exists()
        assert 'Reconciliation FAIL' in captured.err
        assert json.loads(captured.err.split(': ', 1)[1]) == [
            {'check': 'independent control', 'difference': dict(rows=-1, input=1, output=2,
                                                                cache_read=3, cache_write=4)}]


def test_r1_rejects_bad_control_header(tmp_path, capsys):
    control = tmp_path / 'control.csv'
    control.write_text('rows,input,output,cache_read,cache_creation\n0,0,0,0,0\n', encoding='utf-8')
    _, args = cli_args(tmp_path, csv_text(), '--control-csv', str(control))
    assert report.main(args) == 2
    assert 'Invalid gateway control' in capsys.readouterr().err


@pytest.mark.parametrize(('path', 'label'), [
    (r'Z:\Claude\claude-bot-wt\wt-inbox', 'claude-bot'),
    ('Z:/Claude/claude-bot-wt/wt-prune', 'claude-bot'),
    ('Z:/Vault/.feng-memory/worktrees/20261205T155722Z-a0ed4b31', 'Obsidian-Vault'),
])
def test_r2_deleted_worktree_labels(path, label):
    assert report.resolve_project(path, lambda _: None) == label


def test_r2_cli_label_map_precedence(tmp_path):
    out = tmp_path / 'report.json'
    root, args = cli_args(tmp_path, csv_text({}), '--json', str(out),
                          '--label-map', 'claude-bot-wt/WT-=wrong-case',
                          '--label-map', 'claude-bot-wt/wt-inbox=Inbox',
                          '--label-map', 'claude-bot-wt/=Later')
    transcript(root, 'encoded/main.jsonl', assistant(cwd=r'Z:\Claude\claude-bot-wt\wt-inbox'))
    for git_result, expected in [(None, 'Inbox'), ('/repos/repo/.git', 'repo')]:
        assert report.main(args, git_resolver=lambda _: git_result) == 0
        project, = json.loads(out.read_text(encoding='utf-8'))['gpt_by_project']
        assert project['project'] == expected


def test_r3_total_share_ignores_remote_host_with_zero_gpt_tokens(tmp_path):
    out = tmp_path / 'report.json'
    root, args = cli_args(tmp_path, csv_text({}, dict(api_key_id='2', input_tokens=0, output_tokens=0,
                                                     cache_read_tokens=0, cache_creation_tokens=0)),
                          '--json', str(out))
    transcript(root, 'encoded/main.jsonl', assistant(model='claude-test'))
    assert report.main(args, git_resolver=lambda _: None) == 0
    split = json.loads(out.read_text(encoding='utf-8'))['family_split']
    assert split['total'] == dict(split['by_host'][0], host='Total (Claude: local only)')
    assert split['total']['gpt_share'] == dict(total='99.6%', total_excl_cache_read='99.5%')


def test_r4_earliest_cwd_across_main_and_subagent_files(tmp_path):
    child = transcript(tmp_path, 'encoded/known/subagents/agent-child.jsonl',
                       dict(sessionId='known', cwd='/work/undated'), assistant(cwd='/work/child'),
                       dict(sessionId='tie', cwd='/work/first', timestamp=STAMP))
    main = transcript(tmp_path, 'encoded/known.jsonl',
                      dict(sessionId='known', timestamp='2026-12-01T10:00:00Z'),
                      dict(sessionId='known', cwd='/work/main', timestamp='2026-12-02T10:59:59+01:00'),
                      dict(sessionId='tie', cwd='/work/second', timestamp=STAMP))
    assert child < main
    window = report.make_window('UTC', '2026-W49')
    sessions, *_ = report.scan_transcripts(tmp_path, window, lambda _: None)
    assert sessions == {'known': 'main', 'tie': 'first'}


def test_r5_warns_for_each_in_window_non_gpt_family(tmp_path, capsys):
    out, md = (tmp_path / name for name in ('report.json', 'report.md'))
    _, args = cli_args(tmp_path, csv_text({}, dict(requested_model='claude-x'),
                                         dict(requested_model='claude-y', api_key_id='2'),
                                         dict(requested_model='gemini-x'),
                                         dict(requested_model='other', created_at='2026-11-01T10:00:00Z')),
                       '--json', str(out), '--md', str(md))
    assert report.main(args) == 0
    expected = ['gateway family claude: 2 rows; not in Family split',
                'gateway family gemini: 1 row; not in Family split']
    assert json.loads(out.read_text(encoding='utf-8'))['warnings'] == expected
    assert '## Warnings\n\n' + '\n'.join(f'- {warning}' for warning in expected) in md.read_text(encoding='utf-8')
    assert [line for line in capsys.readouterr().out.splitlines() if line.startswith('Warning:')] == [
        f'Warning: {warning}' for warning in expected]


def test_r6_pre_window_mtime_keeps_session_attribution_but_not_usage(tmp_path):
    out = tmp_path / 'report.json'
    root, args = cli_args(tmp_path, csv_text(dict(created_at='2026-11-29T23:00:01Z')), '--json', str(out))
    window = report.make_window('Europe/Amsterdam', '2026-W49')
    before = window.start - timedelta(days=1)
    path = transcript(root, 'encoded/main.jsonl', assistant(timestamp=before.isoformat(), cwd='/work/older'))
    os.utime(path, (before.timestamp(),) * 2)
    assert report.main(args, git_resolver=lambda _: None) == 0
    data = json.loads(out.read_text(encoding='utf-8'))
    project, = data['gpt_by_project']
    assert project['project'] == 'older'
    check, = data['cross_check']
    assert check['transcripts']['total'] == 0


def test_r7_git_subprocess_gets_filtered_environment_copy(tmp_path, monkeypatch):
    monkeypatch.setenv('GIT_DIR', '/wrong/.git')
    monkeypatch.setenv('GIT_WORK_TREE', '/wrong')
    monkeypatch.setenv('GIT_CONFIG_COUNT', '1')
    monkeypatch.setenv('USAGE_REPORT_TEST_ENV', 'preserve')

    def fake_run(command, **kwargs):
        env = kwargs['env']
        assert env is not os.environ
        assert env == {key: value for key, value in os.environ.items() if not key.startswith('GIT_')}
        return report.subprocess.CompletedProcess(command, 0, stdout='/repos/project/.git\n')

    monkeypatch.setattr(report.subprocess, 'run', fake_run)
    assert report.default_git_resolver(str(tmp_path)) == '/repos/project/.git'
    assert os.environ['GIT_DIR'] == '/wrong/.git'
    assert os.environ['USAGE_REPORT_TEST_ENV'] == 'preserve'
