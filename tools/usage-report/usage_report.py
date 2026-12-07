#!/usr/bin/env python3
"""Summarize gateway and local Claude Code token usage for a time window."""

import argparse
from collections import Counter, defaultdict
import csv
from dataclasses import dataclass, replace
from datetime import datetime, timedelta, timezone
from functools import lru_cache
import io
import json
import os
from pathlib import Path
import re
import subprocess
import sys
from zoneinfo import ZoneInfo, ZoneInfoNotFoundError


UTC = timezone.utc
COUNTERS = ('input', 'output', 'cache_read', 'cache_write')
TOTALS = ('total', 'total_excl_cache_read')
METRICS = (*COUNTERS, *TOTALS)
ATTRIBUTION_SOURCES = ('transcript', 'gpt-build-ledger', 'none')
GATEWAY_FIELDS = ('input_tokens', 'output_tokens', 'cache_read_tokens', 'cache_creation_tokens')
TRANSCRIPT_FIELDS = ('input_tokens', 'output_tokens', 'cache_read_input_tokens',
                     'cache_creation_input_tokens')
CACHE_NOTE = (
    'The four counters are input, output, cache_read, and cache_write. Gateway '
    'cache_write is 0 for OpenAI upstream. Totals with and without cache reads are both shown.'
)


class ReportError(Exception):
    """An input or execution error safe to display without source data."""


@dataclass(frozen=True)
class Window:
    start: datetime
    end: datetime
    tz: ZoneInfo
    clamped_end: datetime | None = None

    @property
    def bounded_end(self):
        return self.clamped_end or self.end

    def contains(self, timestamp):
        return self.start <= timestamp.astimezone(UTC) < self.bounded_end


def parse_timestamp(text, default_zone=None):
    # The time separator guard prevents treating the day in a date as an offset.
    if len(text) > 10:
        text = re.sub(r'([+-]\d{2})$', r'\1:00', text)
    value = datetime.fromisoformat(text)
    if value.tzinfo is None:
        if default_zone is None:
            raise ValueError('Offset required')
        value = value.replace(tzinfo=default_zone)
    return value.astimezone(UTC)


def make_window(tz_name, week=None, start=None, end=None):
    zone = ZoneInfo(tz_name)
    if week is not None:
        if start is not None or end is not None:
            raise ValueError('Use --week or --start with --end, not both')
        match = re.fullmatch(r'(\d{4})-W(\d{2})', week)
        if match is None:
            raise ValueError('Use an ISO week such as 2026-W49')
        monday = datetime.fromisocalendar(*map(int, match.groups()), 1).replace(tzinfo=zone)
        bounds = tuple(day.astimezone(UTC) for day in (monday, monday + timedelta(days=7)))
    else:
        if start is None or end is None:
            raise ValueError('Provide --week or both --start and --end')
        bounds = (parse_timestamp(start, zone), parse_timestamp(end, zone))
    if bounds[0] >= bounds[1]:
        raise ValueError('Window start must precede end')
    return Window(*bounds, zone)


def gateway_where(window, column):
    start, end = (bound.astimezone(UTC).isoformat() for bound in (window.start, window.bounded_end))
    return f"WHERE {column} >= '{start}' AND {column} < '{end}'"


def psql_command(sql, *options):
    return ['docker', 'exec', 'sub2api-postgres', 'psql', '-U', 'sub2api', '-d', 'sub2api',
            '-v', 'ON_ERROR_STOP=1', *options, '-c', sql]


def gateway_command(window):
    sql = (
        'COPY (SELECT to_char(u.created_at AT TIME ZONE \'UTC\',\'YYYY-MM-DD"T"HH24:MI:SS.US\') '
        "|| '+00:00' AS created_at, u.api_key_id, k.name AS api_key_name, "
        "coalesce(u.session_id,'') AS session_id, u.model, "
        "coalesce(u.requested_model,'') AS requested_model, u.input_tokens, u.output_tokens, "
        "u.cache_read_tokens, u.cache_creation_tokens, coalesce(u.user_agent,'') AS user_agent, "
        "coalesce(u.inbound_endpoint,'') AS inbound_endpoint FROM usage_logs u "
        "LEFT JOIN api_keys k ON k.id = u.api_key_id "
        f"{gateway_where(window, 'u.created_at')} ORDER BY u.id) TO STDOUT WITH CSV HEADER"
    )
    return psql_command(sql)


def control_sql(window):
    sums = ', '.join(f'coalesce(sum({field}),0)' for field in GATEWAY_FIELDS)
    return f"SELECT count(*), {sums} FROM usage_logs {gateway_where(window, 'created_at')}"


def read_control(text, *, has_header):
    fields = ('rows', *COUNTERS)
    rows = csv.reader(io.StringIO(text, newline=''), strict=True)
    try:
        if has_header and next(rows, None) != list(fields):
            raise ValueError
        values = next(rows, ())
        if len(values) != len(fields) or next(rows, None) is not None:
            raise ValueError
        return dict(zip(fields, map(int, values)))
    except (ValueError, csv.Error):
        raise ReportError('Invalid gateway control: expected one row of integer counts '
                          '(CSV header: rows,input,output,cache_read,cache_write)') from None


def family(model):
    return next((name for name in ('claude', 'gpt', 'gemini') if model.startswith(name)), 'other')


def project_label(cwd):
    path = cwd.replace('\\', '/').split('/.claude/worktrees/', 1)[0].rstrip('/')
    label = path.rsplit('/', 1)[-1]
    match = re.fullmatch(r'(.+)-wt-.+', label)
    return match[1] if match else label


@lru_cache(maxsize=None)
def default_git_resolver(path):
    try:
        if Path(path).is_dir():
            result = subprocess.run(
                ['git', '-C', path, 'rev-parse', '--path-format=absolute', '--git-common-dir'],
                capture_output=True, check=True, encoding='utf-8', timeout=10,
                env={key: value for key, value in os.environ.items() if not key.startswith('GIT_')},
            )
            return result.stdout.strip() or None
    except (OSError, ValueError, subprocess.SubprocessError):
        pass
    return None


def fallback_project(path, label_maps):
    path = path.replace('\\', '/')
    for pattern, label in label_maps:
        if pattern.search(path):
            return label
    parts = [part for part in path.split('/') if part]
    for part in parts[:-1]:
        match = re.fullmatch(r'(.+)-wt', part)
        if match:
            return match[1]
    if '/.feng-memory/worktrees/' in path:
        return 'Obsidian-Vault'
    return project_label(path)


def project_from_common_dir(common_dir):
    common_dir = common_dir.replace('\\', '/').rstrip('/')
    if common_dir.endswith('/.git'):
        return common_dir[:-5].rsplit('/', 1)[-1]
    return common_dir.rsplit('/', 1)[-1].removesuffix('.git')


def resolve_project(path, git_resolver, label_maps=()):
    common_dir = git_resolver(path)
    if not common_dir:
        return fallback_project(path, label_maps)
    return project_from_common_dir(common_dir)


def tokens(record, fields):
    return Counter({name: int(record.get(field) or 0) for name, field in zip(COUNTERS, fields)})


def metrics(counts):
    result = {name: counts.get(name, 0) for name in COUNTERS}
    result['total'] = sum(result.values())
    result['total_excl_cache_read'] = result['total'] - result['cache_read']
    return result


def scan_transcripts(root, window, git_resolver=default_git_resolver, label_maps=()):
    sessions = {}
    session_ranks = {}
    fallback_sessions = {}
    examples = defaultdict(list)
    seen = set()
    native = defaultdict(Counter)
    gpt = defaultdict(Counter)
    skipped = 0
    cutoff = (window.start - timedelta(days=1)).timestamp()
    for path in sorted(root.rglob('*.jsonl')):
        if not path.is_file() or path.stat().st_mtime < cutoff:
            continue
        fallback = path.relative_to(root).parts[0]
        with path.open(encoding='utf-8', errors='replace') as lines:
            for line in lines:
                try:
                    record = json.loads(line)
                except ValueError:
                    skipped += 1
                    continue
                if not isinstance(record, dict):
                    continue
                cwd = record.get('cwd')
                project = (resolve_project(cwd, git_resolver, label_maps) if cwd
                           else project_label(fallback))
                session = record.get('sessionId')
                message = record.get('message')
                is_usage = (record.get('type') == 'assistant' and isinstance(message, dict)
                            and isinstance(message.get('usage'), dict))
                timestamp = None
                if record.get('timestamp') and ((session and cwd) or is_usage):
                    try:
                        timestamp = parse_timestamp(record['timestamp'])
                    except (ValueError, TypeError):
                        pass
                if session:
                    if cwd:
                        rank = (timestamp is None, timestamp)
                        # Strict comparison preserves sorted file and line order for ties.
                        if session not in session_ranks or rank < session_ranks[session]:
                            session_ranks[session] = rank
                            sessions[session] = project
                    else:
                        fallback_sessions.setdefault(session, project)
                if cwd and cwd not in examples[project] and len(examples[project]) < 5:
                    examples[project].append(cwd)
                if not is_usage or timestamp is None or not window.contains(timestamp):
                    continue
                model = message.get('model') or ''
                if model == '<synthetic>':
                    continue
                if message.get('id'):
                    key = (message['id'], record.get('requestId'))
                    if key in seen:
                        continue
                    seen.add(key)
                name = family(model)
                if name == 'claude':
                    native[project].update(tokens(message['usage'], TRANSCRIPT_FIELDS))
                elif name == 'gpt' and session:
                    gpt[session].update(tokens(message['usage'], TRANSCRIPT_FIELDS))
    return fallback_sessions | sessions, dict(examples), native, gpt, skipped


def stream_session(lines):
    for line in lines:
        try:
            record = json.loads(line)
        except ValueError:
            continue
        session = record.get('session_id') if isinstance(record, dict) else None
        if isinstance(session, str) and session:
            return session
    return None


def valid_ledger_text(value):
    return isinstance(value, str) and bool(value) and '\0' not in value


def scan_ledger(path, transcript_sessions, git_resolver, label_maps=()):
    sessions = {}
    coverage = dict(ledger_lines=0, streams_found=0, sessions_added=0,
                    bad_lines=0, missing_streams=0, child_id_fields=0, repo_fields=0)
    if path is None:
        return sessions, coverage
    with path.open(encoding='utf-8-sig', errors='replace') as lines:
        for line in lines:
            coverage['ledger_lines'] += 1
            try:
                record = json.loads(line)
            except ValueError:
                record = None
            if not isinstance(record, dict):
                coverage['bad_lines'] += 1
                continue
            session = record.get('child_session_id')
            repo = record.get('repo')
            has_child_id = valid_ledger_text(session)
            has_repo = valid_ledger_text(repo) and (
                repo.startswith(('/', '\\\\')) or re.match(r'^[A-Za-z]:[/\\]', repo) is not None
            )
            if (not (has_child_id or valid_ledger_text(record.get('out')))
                    or not (has_repo or valid_ledger_text(record.get('workdir')))):
                coverage['bad_lines'] += 1
                continue
            # Count source choices for valid records, including duplicates and transcript matches.
            coverage['child_id_fields'] += has_child_id
            coverage['repo_fields'] += has_repo
            if not has_child_id:
                stream_path = Path(record['out']) / 'stream.jsonl'
                try:
                    with stream_path.open(encoding='utf-8-sig', errors='replace') as stream:
                        coverage['streams_found'] += 1
                        session = stream_session(stream)
                except (OSError, UnicodeError):
                    coverage['missing_streams'] += 1
                    continue
            if session and session not in transcript_sessions and session not in sessions:
                sessions[session] = (project_from_common_dir(repo) if has_repo else
                                     resolve_project(record['workdir'], git_resolver, label_maps))
    coverage['sessions_added'] = len(sessions)
    return sessions, coverage


def launcher(agent):
    if 'agent-sdk' in agent:
        return 'hq-agent-sdk'
    if agent.startswith('claude-cli/'):
        return 'claude-code'
    if agent.startswith('codex-tui'):
        return 'codex'
    if not agent:
        return 'none'
    return 'other:' + re.split(r'[/\s]', agent, maxsplit=1)[0]


def reconcile(totals, projects):
    subtotals = defaultdict(Counter)
    for (host, name, _project), counts in projects.items():
        subtotals[host, name].update(counts)
    differences = []
    for host, name in sorted(totals.keys() | subtotals.keys()):
        expected = totals.get((host, name), {})
        actual = subtotals.get((host, name), {})
        delta = {key: actual.get(key, 0) - expected.get(key, 0) for key in COUNTERS}
        if any(delta.values()):
            differences.append({'host': host, 'family': name, 'difference': metrics(delta)})
    return differences


def family_split(hosts, transcript_host, gateway_totals, native):
    def measures(counts):
        usage = metrics(counts)
        return {key: usage[key] for key in TOTALS}

    def compare(host, claude, gpt):
        share = {key: f'{gpt[key] / (gpt[key] + claude[key]):.1%}'
                 if claude is not None and gpt[key] + claude[key] else None for key in TOTALS}
        return {'host': host, 'claude': claude, 'gpt': gpt, 'gpt_share': share}

    native_counts = Counter()
    for counts in native.values():
        native_counts.update(counts)
    claude = measures(native_counts)
    all_gpt = Counter()
    by_host = []
    for host in sorted(hosts):
        counts = gateway_totals.get((host, 'gpt'), Counter())
        all_gpt.update(counts)
        by_host.append(compare(host, claude if host == transcript_host else None, measures(counts)))
    total = compare(f'Total (Claude: {transcript_host} only)', claude, measures(all_gpt))
    if any(row['host'] != transcript_host and row['gpt']['total'] > 0 for row in by_host):
        total['gpt_share'] = dict.fromkeys(TOTALS)
    return {'by_host': by_host, 'total': total}


def build_report(args, window, csv_text, git_resolver=default_git_resolver, *, control=None):
    if args.no_git_resolve:
        git_resolver = lambda path: None
    sessions, examples, native, gpt, skipped = scan_transcripts(
        args.transcripts, window, git_resolver, args.label_map)
    ledger_sessions, ledger_coverage = scan_ledger(
        args.gpt_build_ledger, sessions, git_resolver, args.label_map)
    totals = defaultdict(Counter)
    projects = defaultdict(Counter)
    host_rows = Counter()
    family_rows = Counter()
    rows_read = rows_outside_window = 0
    workload = {}
    matched = defaultdict(Counter)
    matched_ids = defaultdict(set)
    rows = csv.DictReader(io.StringIO(csv_text, newline=''))
    required = {'created_at', 'api_key_id', 'session_id', 'model', 'requested_model',
                'user_agent', *GATEWAY_FIELDS}
    if not required.issubset(rows.fieldnames or ()):
        raise ReportError('Gateway CSV is missing required columns')
    for row in rows:
        rows_read += 1
        try:
            timestamp = parse_timestamp(row['created_at'])
            if not window.contains(timestamp):
                rows_outside_window += 1
                continue
            counts = tokens(row, GATEWAY_FIELDS)
        except (ValueError, TypeError):
            raise ReportError(f'Invalid timestamp or token count on gateway CSV line {rows.line_num}') from None
        key = row['api_key_id']
        host = args.key_host.get(key, f'unknown-key-{key}')
        name = family(row['requested_model'] or row['model'] or '')
        session = row['session_id']
        attribution = 'none'
        if session in sessions:
            project = sessions[session]
            attribution = 'transcript'
            matched[name].update(counts)
            matched_ids[name].add(session)
        elif session in ledger_sessions:
            project = ledger_sessions[session]
            attribution = 'gpt-build-ledger'
        elif not session:
            project = 'unattributed:no-session-id'
        else:
            project = f'unattributed:no-transcript-on-{args.host}'
        totals[host, name].update(counts)
        projects[host, name, project].update(counts)
        host_rows[host] += 1
        family_rows[name] += 1
        if name == 'gpt':
            item = workload.setdefault((host, project), {
                'sessions': set(), 'rows': 0, 'first': timestamp, 'last': timestamp,
                'launcher_rows': Counter(), 'attribution_rows': Counter(),
            })
            if session:
                item['sessions'].add(session)
            item['rows'] += 1
            item['first'] = min(item['first'], timestamp)
            item['last'] = max(item['last'], timestamp)
            item['launcher_rows'][launcher(row['user_agent'] or '')] += 1
            item['attribution_rows'][attribution] += 1
    differences = reconcile(totals, projects)
    control_status = 'not available'
    if control is not None:
        used = {'rows': rows_read - rows_outside_window,
                **{key: sum(counts[key] for counts in totals.values()) for key in COUNTERS}}
        delta = {key: used[key] - control[key] for key in used}
        control_status = 'FAIL' if any(delta.values()) else 'PASS'
        if control_status == 'FAIL':
            differences.append({'check': 'independent control', 'difference': delta})
    status = ('PASS (internal only, no independent control)' if control is None
              else 'PASS (independent control)')
    warnings = [f"gateway family {name}: {count:,} {'row' if count == 1 else 'rows'}; not in Family split"
                for name, count in sorted(family_rows.items()) if name != 'gpt']
    cross_check = []
    for name in sorted(matched):
        transcript_counts = Counter()
        for session in matched_ids[name]:
            transcript_counts.update(gpt.get(session, {}))
        gateway, transcript = metrics(matched[name]), metrics(transcript_counts)
        cross_check.append({'family': name, 'gateway': gateway, 'transcripts': transcript,
                            'gateway_to_transcripts_ratio': {
                                key: gateway[key] / transcript[key] if transcript[key] else None
                                for key in METRICS
                            }})
    statuses = {(True, True): 'covered', (True, False): 'gateway-only',
                (False, True): 'transcripts-only', (False, False): 'NOT COVERED'}
    gpt_by_project = [{'host': h, 'project': p, **metrics(c)}
                      for (h, f, p), c in projects.items() if f == 'gpt']
    gpt_by_project.sort(key=lambda row: (row['host'], row['project'].startswith('unattributed:'),
                                         -row['total'], row['project']))
    window_info = {'start': window.start.astimezone(window.tz).isoformat(),
                   'end': window.end.astimezone(window.tz).isoformat(), 'tz': window.tz.key}
    if window.clamped_end is not None:
        window_info['clamped_end'] = window.clamped_end.isoformat()
    return {
        'window': window_info,
        'transcript_host': args.host,
        'coverage': [
            {'host': host, 'gateway_rows': host_rows[host], 'transcripts': host == args.host,
             'status': statuses[bool(host_rows[host]), host == args.host]}
            for host in sorted(set(args.expect_host))
        ],
        'ledger_coverage': ledger_coverage,
        'unexpected_gateway_hosts': sorted(host_rows.keys() - set(args.expect_host)),
        'skipped_lines': skipped,
        'rows_read': rows_read,
        'rows_outside_window': rows_outside_window,
        'warnings': warnings,
        'project_cwd_examples': examples,
        'gateway_totals': [{'host': h, 'family': f, **metrics(c)} for (h, f), c in sorted(totals.items())],
        'family_split': family_split(host_rows.keys() | set(args.expect_host) | {args.host},
                                     args.host, totals, native),
        'gpt_by_project': gpt_by_project,
        'gateway_by_project': [{'host': h, 'family': f, 'project': p, **metrics(c)}
                               for (h, f, p), c in sorted(projects.items())],
        'reconciliation': {'status': 'FAIL' if differences else status,
                           'control': control_status, 'differences': differences},
        'cross_check': cross_check,
        'native_claude': sorted(({'project': p, **metrics(c)} for p, c in native.items()),
                                key=lambda item: (-item['total'], item['project'])),
        'gpt_workload': [
            {'host': h, 'project': p, 'sessions': len(item['sessions']), 'rows': item['rows'],
             'first': item['first'].isoformat(), 'last': item['last'].isoformat(),
             'launcher_rows': dict(item['launcher_rows']),
             'attribution_rows': {source: item['attribution_rows'][source]
                                  for source in ATTRIBUTION_SOURCES}}
            for (h, p), item in sorted(workload.items())
        ],
        'cache_accounting_note': CACHE_NOTE,
    }


def markdown_cell(value):
    if value is None:
        return 'n/a'
    if isinstance(value, bool):
        return 'yes' if value else 'no'
    if isinstance(value, int):
        return f'{value:,}'
    if isinstance(value, float):
        return f'{value:,.4g}'
    return ' '.join(str(value).splitlines()).replace('\\', '\\\\').replace('|', '\\|')


def table(columns, rows):
    def line(values):
        return '| ' + ' | '.join(map(markdown_cell, values)) + ' |'

    return '\n'.join([line(columns), line(['---'] * len(columns)), *(line(row) for row in rows)])


def item_table(rows, *columns):
    return table(columns, ([item[key] for key in columns] for item in rows))


def markdown(report, top):
    window = report['window']
    cross = ((row['family'], key, row['gateway'][key], row['transcripts'][key],
              row['gateway_to_transcripts_ratio'][key])
             for row in report['cross_check'] for key in METRICS)
    split = report['family_split']
    families = ((row['host'], *(row['claude'][key] if row['claude'] is not None else None
                               for key in TOTALS),
                 *(row[group][key] for group in ('gpt', 'gpt_share') for key in TOTALS))
                for row in [*split['by_host'], split['total']])
    ledger = report['ledger_coverage']
    workloads = ((row['host'], row['project'], row['sessions'], row['rows'], row['first'], row['last'],
                  ', '.join(f'{name}: {count:,}' for name, count in sorted(row['launcher_rows'].items())),
                  *(row['attribution_rows'][source] for source in ATTRIBUTION_SOURCES))
                 for row in report['gpt_workload'])
    unexpected = ', '.join(map(markdown_cell, report['unexpected_gateway_hosts'])) or 'none'
    sections = [
        '# Weekly token usage',
        '## Window and coverage',
        f"{window['start']} (inclusive) to {window['end']} (exclusive), {window['tz']}.",
    ]
    if 'clamped_end' in window:
        sections.append(f"Window end clamped to {window['clamped_end']} (week still open)")
    sections += [
        f"Transcript host: {markdown_cell(report['transcript_host'])}. "
        f"Bad JSON lines skipped: {report['skipped_lines']:,}.",
        item_table(report['coverage'], 'host', 'gateway_rows', 'transcripts', 'status'),
        f'Gateway hosts not listed in --expect-host: {unexpected}.',
        f"Gateway rows read: {report['rows_read']:,}; outside window: {report['rows_outside_window']:,}.",
        f"GPT-build ledger: {ledger['ledger_lines']:,} ledger lines, "
        f"{ledger['streams_found']:,} streams found, {ledger['sessions_added']:,} sessions added. "
        f"Bad ledger lines: {ledger['bad_lines']:,}; missing or unreadable streams: "
        f"{ledger['missing_streams']:,}. Launcher fields: {ledger['child_id_fields']:,} child_session_id, "
        f"{ledger['repo_fields']:,} repo.",
        '## Warnings',
        '\n'.join(f'- {warning}' for warning in report['warnings']) or 'None.',
        '## Gateway totals by host and family',
        item_table(report['gateway_totals'], 'host', 'family', *METRICS),
        '## Family split',
        f"Claude totals include only native transcripts from {markdown_cell(report['transcript_host'])}; "
        'GPT totals include gateway usage from all hosts.',
        table(('Host', 'Claude total', 'Claude excl. cache read', 'GPT total', 'GPT excl. cache read',
               'GPT share', 'GPT share excl. cache read'), families),
        '## GPT by host and project',
        item_table(report['gpt_by_project'], 'host', 'project', *METRICS),
        '## Reconciliation',
        report['reconciliation']['status'],
        '## Cross-check',
        'Matched sessions only. Gateway tokens by family vs. GPT transcript tokens for the same sessions.',
        table(('Gateway family', 'Counter', 'Gateway', 'Transcripts', 'Gateway / transcripts'), cross),
        '## Native Claude ranking',
        item_table(report['native_claude'][:top], 'project', *METRICS),
        '## GPT workload counts',
        table(('Host', 'Project', 'Sessions', 'Rows', 'First (UTC)', 'Last (UTC)', 'Launcher (rows)',
               *ATTRIBUTION_SOURCES), workloads),
        '## Cache accounting note',
        report['cache_accounting_note'],
    ]
    return '\n\n'.join(sections) + '\n'


def key_host(value):
    key, separator, host = value.partition('=')
    if not separator or not key.isascii() or not key.isdecimal() or not host.strip():
        raise argparse.ArgumentTypeError('Expected numeric ID=HOST')
    return key, host


def label_map(value):
    pattern, separator, label = value.rpartition('=')
    if not separator or not pattern or not label.strip():
        raise argparse.ArgumentTypeError('Expected REGEX=LABEL')
    try:
        return re.compile(pattern), label
    except re.error as error:
        raise argparse.ArgumentTypeError(f'Invalid label-map regex: {error}') from None


def utc_now():
    return datetime.now(UTC)


def main(argv=None, *, git_resolver=default_git_resolver, now=utc_now):
    parser = argparse.ArgumentParser(description=__doc__)
    source = parser.add_mutually_exclusive_group(required=True)
    source.add_argument('--gateway-csv', type=Path)
    source.add_argument('--gateway', choices=['docker'])
    parser.add_argument('--control-csv', type=Path, help='Independent totals for --gateway-csv')
    parser.add_argument('--label-map', metavar='REGEX=LABEL', type=label_map, action='append',
                        default=[], help='Override fallback project labels (first match wins)')
    parser.add_argument('--week')
    parser.add_argument('--start')
    parser.add_argument('--end')
    parser.add_argument('--tz', default='Europe/Amsterdam')
    parser.add_argument('--transcripts', type=Path, required=True)
    parser.add_argument('--gpt-build-ledger', type=Path,
                        help='JSONL ledger for gpt-build runs without transcripts')
    parser.add_argument('--no-git-resolve', action='store_true',
                        help='Label projects from paths without consulting git')
    parser.add_argument('--host', required=True)
    parser.add_argument('--key-host', type=key_host, action='append', default=[])
    parser.add_argument('--expect-host', action='append', default=[])
    parser.add_argument('--json', type=Path)
    parser.add_argument('--md', type=Path)
    parser.add_argument('--top', type=int, default=20)
    args = parser.parse_args(argv)
    try:
        window = make_window(args.tz, args.week, args.start, args.end)
    except (ValueError, OverflowError, ZoneInfoNotFoundError) as error:
        parser.error(str(error))
    if args.top < 0:
        parser.error('--top must be non-negative')
    if args.control_csv is not None and args.gateway_csv is None:
        parser.error('--control-csv requires --gateway-csv')
    args.key_host = dict(args.key_host)
    try:
        if not args.transcripts.is_dir():
            raise ReportError('--transcripts must be a readable directory')
        outputs = [path for path in (args.json, args.md) if path is not None]
        resolved = [path.resolve() for path in outputs]
        if len(set(resolved)) != len(resolved):
            raise ReportError('--json and --md must be different files')
        inputs = [path for path in (args.gateway_csv, args.control_csv, args.gpt_build_ledger)
                  if path is not None]
        if any(path.suffix.lower() == '.jsonl' or any(
            path == source.resolve() or (path.exists() and source.exists() and path.samefile(source))
            for source in inputs
        ) for path in resolved):
            raise ReportError('Output paths must not overwrite input files or use .jsonl')
        control = None
        if args.gateway_csv is not None:
            csv_text = args.gateway_csv.read_text(encoding='utf-8-sig')
            if args.control_csv is not None:
                control = read_control(args.control_csv.read_text(encoding='utf-8-sig'), has_header=True)
        else:
            cutoff = now().astimezone(UTC)
            if cutoff < window.end:
                window = replace(window, clamped_end=cutoff)
            options = dict(capture_output=True, check=True, encoding='utf-8', errors='replace')
            csv_text = subprocess.run(gateway_command(window), **options).stdout
            command = psql_command(control_sql(window), '-tA', '-F,')
            control = read_control(subprocess.run(command, **options).stdout, has_header=False)
        report = build_report(args, window, csv_text, git_resolver, control=control)
        for warning in report['warnings']:
            print(f'Warning: {warning}')
        check = report['reconciliation']
        if check['differences']:
            print('Reconciliation FAIL (project sums minus gateway totals; gateway totals minus control): '
                  + json.dumps(check['differences']), file=sys.stderr)
            return 3
        if args.json is not None:
            args.json.write_text(json.dumps(report, indent=2, ensure_ascii=False) + '\n', encoding='utf-8')
        if args.md is not None:
            args.md.write_text(markdown(report, args.top), encoding='utf-8')
    except ReportError as error:
        print(str(error), file=sys.stderr)
        return 2
    except (OSError, ValueError, TypeError, csv.Error, subprocess.SubprocessError):
        print('Could not read usage sources or write the report; check paths, source formats, '
              'and gateway availability.', file=sys.stderr)
        return 2
    rows = sum(item['rows'] for item in report['gpt_workload'])
    print(f"Reconciliation {check['status']} | GPT gateway rows: {rows:,} | "
          f"Gateway rows read: {report['rows_read']:,}; outside window: {report['rows_outside_window']:,} | "
          f"Native Claude projects: {len(report['native_claude']):,} | "
          f"Bad JSON lines skipped: {report['skipped_lines']:,}")
    return 0


if __name__ == '__main__':
    sys.exit(main())
