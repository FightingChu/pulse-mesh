import errno
import hashlib
import io
import json
from contextlib import closing, redirect_stdout
from decimal import Decimal, ROUND_HALF_UP
from pathlib import Path
import shutil
import sqlite3
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from catalog import load_catalog
from journal import load_copy
from reports import load_reports, run_report
from workbench import main, render


class WorkbenchTest(unittest.TestCase):
    def setUp(self):
        self.folder = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.reports = load_reports()
        self.start = '2026-12-02T08:00:00+08:00'
        self.sample = dict(device_id='motor', metric='v', value=4.8, level='critical', ts=self.start)
        self.alert = dict(id='a1', device_id='motor', metric='v', value=4.8, level='critical', created_at=self.start)
        self.write('samples', [self.sample, {**self.sample, 'device_id':'other', 'value':9}])
        self.write('diagnoses', [dict(device_id='motor', event_id='d', fault='normal', dominant_hz=25, peak_amplitude=1, low_band=0, mid_band=1, high_band=0, diagnosed_at=self.start)])
        self.write('alerts', [dict(type='create', alert=self.alert), dict(type='ack', id='a1', seen_at='2026-12-02T00:00:05Z'), dict(type='dedup', event_key='already-seen')])

    def write(self, name, records):
        (self.folder / (name+'.jsonl')).write_text(''.join(json.dumps(r)+'\n' for r in records), encoding='utf-8')

    def test_every_card_and_report_is_reachable(self):
        routes = load_catalog()
        self.assertEqual({r['report'] for r in routes}, set(self.reports))
        used = [p['id'] for r in routes for p in r['points']]
        self.assertCountEqual(used, [p.relative_to(ROOT/'points').with_suffix('').as_posix() for p in (ROOT/'points').rglob('*.md')])
        self.assertEqual(len(used), len(set(used)))

    def test_invalid_route_shapes_identify_the_source_without_creating_output(self):
        root = self.folder / 'catalog'
        (root / 'routes').mkdir(parents=True)
        (root / 'points' / 'pump').mkdir(parents=True)
        card = root / 'points' / 'pump' / 'bearing.md'
        card.write_text('# 轴承\n\n观察：振动\n\n留证：读数\n\n跟进：复核', encoding='utf-8')
        file = root / 'routes' / 'pump.json'
        route = dict(title='泵', area='动力站', purpose='检查轴承', report='inventory')
        cases = [
            (None, '路线需要 JSON 对象'),
            ([], '路线需要 JSON 对象'),
            (route, 'points 需要检查点数组'),
            ({**route, 'points': None}, 'points 需要检查点数组'),
            ({**route, 'points': 'pump/bearing'}, 'points 需要检查点数组'),
            ({**route, 'points': {'pump/bearing': True}}, 'points 需要检查点数组'),
            ({**route, 'points': []}, '空路线'),
            *[({**route, 'points': ['pump/bearing', ref]}, 'points[1]')
              for ref in (7, None, 'bearing', 'pump/extra/bearing')],
        ]
        for index, (content, expected) in enumerate(cases):
            with self.subTest(content=content):
                output = self.folder / f'invalid-route-{index}.html'
                file.write_text(json.dumps(content), encoding='utf-8')
                hashes = {p: hashlib.sha256(p.read_bytes()).digest() for p in (file, card)}
                stdout = io.StringIO()
                with patch('workbench.load_catalog', side_effect=lambda: load_catalog(root)), redirect_stdout(stdout):
                    with self.assertRaises(ValueError) as error:
                        main(['--output', str(output)])
                self.assertIn(str(file), str(error.exception))
                self.assertIn(expected, str(error.exception))
                self.assertEqual(stdout.getvalue(), '')
                self.assertFalse(output.exists())
                self.assertTrue(all(hashlib.sha256(p.read_bytes()).digest() == digest for p, digest in hashes.items()))
        file.write_text(json.dumps({**route, 'points': ['pump/bearing']}), encoding='utf-8')
        loaded, = load_catalog(root)
        self.assertEqual(loaded, {**route, 'id': 'pump', 'points': [
            dict(id='pump/bearing', title='轴承', observe='振动', evidence='读数', action='复核'),
        ]})

    def test_source_parse_errors_identify_files_before_creating_output(self):
        root = self.folder / 'sources'
        (root / 'routes').mkdir(parents=True)
        (root / 'reports').mkdir()
        (root / 'points' / 'pump').mkdir(parents=True)
        route = root / 'routes' / 'pump.json'
        card = root / 'points' / 'pump' / 'bearing.md'
        report = root / 'reports' / 'inventory.sql'
        valid = {
            route: json.dumps(dict(title='泵', area='动力站', purpose='检查轴承', report='inventory', points=['pump/bearing'])).encode(),
            card: '# 轴承\n\n观察：振动\n\n留证：读数\n\n跟进：复核'.encode(),
            report: '-- 设备清单\nSELECT :device AS 设备;\n'.encode(),
        }
        for file, content in valid.items():
            file.write_bytes(content)
        cases = [
            (route, b'{"title":"pump",\n"points":[}', 'line 2 column 11', json.JSONDecodeError),
            (route, b'{"title":"\xff"}', 'UTF-8', UnicodeDecodeError),
            (card, b'# \xff\n\n', 'UTF-8', UnicodeDecodeError),
            (report, b'-- title\n', '无效报表', None),
            (report, b'', '无效报表', None),
            (report, b'-- \xff\nSELECT :device', 'UTF-8', UnicodeDecodeError),
        ]
        for index, (file, content, expected, cause) in enumerate(cases):
            with self.subTest(file=file.name, content=content):
                file.write_bytes(content)
                hashes = {p: hashlib.sha256(p.read_bytes()).digest() for p in valid}
                output = self.folder / f'invalid-source-{index}.html'
                stdout = io.StringIO()
                with patch('workbench.load_catalog', side_effect=lambda: load_catalog(root)), \
                        patch('workbench.load_reports', side_effect=lambda: load_reports(root)), redirect_stdout(stdout):
                    with self.assertRaises(ValueError) as error:
                        main(['--output', str(output)])
                self.assertIn(str(file), str(error.exception))
                self.assertIn(expected, str(error.exception))
                if cause is not None:
                    self.assertIsInstance(error.exception.__cause__, cause)
                self.assertEqual(stdout.getvalue(), '')
                self.assertFalse(output.exists())
                self.assertTrue(all(hashlib.sha256(p.read_bytes()).digest() == digest for p, digest in hashes.items()))
            file.write_bytes(valid[file])
        self.assertEqual(load_catalog(root)[0]['points'][0]['title'], '轴承')
        self.assertEqual(load_reports(root), {'inventory': ('设备清单', 'SELECT :device AS 设备;')})

    def test_report_execution_errors_identify_the_report_before_creating_output(self):
        root = self.folder / 'query-errors'
        (root / 'routes').mkdir(parents=True)
        (root / 'reports').mkdir()
        (root / 'points' / 'pump').mkdir(parents=True)
        for name in ('workbench.py', 'catalog.py', 'journal.py', 'reports.py'):
            shutil.copyfile(ROOT / name, root / name)
        (root / 'routes' / 'pump.json').write_text(json.dumps({
            'title': '泵', 'area': '动力站', 'purpose': '检查轴承', 'report': 'broken', 'points': ['pump/bearing'],
        }), encoding='utf-8')
        (root / 'points' / 'pump' / 'bearing.md').write_text('# 轴承\n\n观察：振动\n\n留证：读数\n\n跟进：复核', encoding='utf-8')
        cases = [
            ('execute', '查询错误', 'SELECT missing_column FROM samples WHERE :device IS NULL', 'no such column: missing_column'),
            ('fetch', '数值溢出', 'WITH readings(value) AS (VALUES(1),(-9223372036854775808)) SELECT :device AS 设备, abs(value) AS 读数 FROM readings', 'integer overflow'),
            ('line-comment', '注释报表', '-- SELECT :device AS 设备;', None),
            ('block-comment', '块注释报表', '/* SELECT :device AS 设备; */', None),
        ]
        for phase, title, query, reason in cases:
            with self.subTest(phase=phase):
                file = root / 'reports' / 'broken.sql'
                file.write_text(f'-- {title}\n{query}', encoding='utf-8')
                sources = [*self.folder.glob('*.jsonl'), *(p for p in root.rglob('*') if p.is_file())]
                hashes = {p: hashlib.sha256(p.read_bytes()).digest() for p in sources}
                output = self.folder / f'query-{phase}.html'
                expected = f'报表 {title} 执行失败: {reason}' if reason is not None else f'报表 {title} 未返回结果列，请提供查询语句'
                with closing(load_copy(self.folder)) as db:
                    with self.assertRaises(ValueError) as error:
                        run_report(db, load_reports(root)['broken'], 'motor')
                    self.assertEqual(str(error.exception), expected)
                    if reason is not None:
                        self.assertIsInstance(error.exception.__cause__, sqlite3.OperationalError)
                        self.assertEqual(str(error.exception.__cause__), reason)
                    recovered = run_report(db, ('有效查询', 'SELECT device, value FROM samples WHERE device=:device'), 'motor')
                    self.assertEqual(recovered['rows'], [('motor', 4.8)])
                    empty = run_report(db, ('空结果', 'SELECT device AS 设备 FROM samples WHERE device=:device'), 'missing')
                    self.assertEqual(empty, {'title': '空结果', 'columns': ['设备'], 'rows': [], 'truncated': False})
                completed = subprocess.run([
                    sys.executable, '-X', 'utf8', str(root / 'workbench.py'),
                    '--journals', str(self.folder), '--output', str(output),
                ], capture_output=True, text=True, encoding='utf-8')
                self.assertEqual(completed.returncode, 1)
                self.assertEqual(completed.stdout, '')
                self.assertEqual(completed.stderr.strip(), expected)
                self.assertFalse(output.exists())
                self.assertTrue(all(hashlib.sha256(p.read_bytes()).digest() == digest for p, digest in hashes.items()))

    def test_report_scope_and_ack_replay(self):
        hashes = {p: hashlib.sha256(p.read_bytes()).digest() for p in self.folder.glob('*.jsonl')}
        with closing(load_copy(self.folder)) as db:
            def rows(key): return run_report(db, self.reports[key], 'motor')['rows']
            for key in self.reports:
                with self.subTest(key=key):
                    self.assertTrue(all(row[0]=='motor' for row in rows(key)))
                    self.assertEqual(run_report(db,self.reports[key],"' OR 1=1 --")['rows'], [])
            self.assertEqual(rows('inventory')[0][:4], ('motor',1,1,1))
            self.assertEqual(rows('alerts-open'), [])
            self.assertEqual(rows('ack-turnaround')[0][-1], 5)
            self.assertEqual(rows('temperature-range')[0][1:5], (1,0,None,None))
        self.assertTrue(all(hashlib.sha256(p.read_bytes()).digest()==digest for p,digest in hashes.items()))

    def test_row_limit_and_empty_result(self):
        self.write('samples', [{**self.sample, 'event_id':str(i)} for i in range(501)])
        with closing(load_copy(self.folder)) as db:
            result = run_report(db, self.reports['critical-samples'], None)
            self.assertEqual(len(result['rows']),500)
            self.assertTrue(result['truncated'])
            self.assertEqual(run_report(db,self.reports['metric-range'],None)['rows'][0][2],501)

    def test_latest_reports_preserve_nanosecond_order(self):
        newer = '2026-12-03T08:00:00.123456900+08:00'
        older = '2026-12-02T19:00:00.1234561-05:00'
        expected = '2026-12-03T00:00:00.123456900Z'
        self.write('samples', [
            {**self.sample, 'event_id': 'newer', 'ts': newer},
            {**self.sample, 'event_id': 'older', 'ts': older},
            {**self.sample, 'device_id': 'legacy', 'ts': '2026-12-03T00:00:00Z'},
            {**self.sample, 'device_id': 'micros', 'ts': '2026-12-03T00:00:00.123456Z'},
        ])
        self.write('diagnoses', [
            dict(device_id='motor', event_id=event, fault='normal', dominant_hz=25,
                 peak_amplitude=1, low_band=0, mid_band=1, high_band=0, diagnosed_at=timestamp)
            for event, timestamp in [('newer', newer), ('older', older)]
        ])
        self.write('alerts', [
            dict(type='create', alert={**self.alert, 'created_at': older}),
            dict(type='ack', id='a1', seen_at=newer),
        ])
        with closing(load_copy(self.folder)) as db:
            for key in ['sample-last', 'diagnosis-latest']:
                with self.subTest(report=key):
                    row, = run_report(db, self.reports[key], 'motor')['rows']
                    self.assertEqual(row[-2:], (expected, 'newer'))
            inventory, = run_report(db, self.reports['inventory'], 'motor')['rows']
            self.assertEqual(inventory[-2:], ('2026-12-03T00:00:00.123456100Z', expected))
            acknowledgment, = run_report(db, self.reports['ack-turnaround'], 'motor')['rows']
            self.assertEqual(acknowledgment[3:5], ('2026-12-03T00:00:00.123456100Z', expected))
            for device, timestamp in [('legacy', '2026-12-03T00:00:00.000000000Z'),
                                      ('micros', '2026-12-03T00:00:00.123456000Z')]:
                with self.subTest(device=device):
                    row, = run_report(db, self.reports['sample-last'], device)['rows']
                    self.assertEqual(row[-2], timestamp)

    def test_render_escapes_log_text(self):
        value = '</script><h1>设备</h1>'
        page = render({'routes':[], 'reports':{}, 'device':value})
        self.assertNotIn(value, page)
        embedded = page.split('id="dataset">',1)[1].split('</script>',1)[0]
        self.assertEqual(json.loads(embedded)['device'],value)

    def test_go_timestamp_year_boundaries_remain_ordered_in_reports(self):
        cases = [
            ('early', '0000-01-01T00:00:00.123456789+23:59', '-0001-12-31T00:01:00.123456789Z'),
            ('zero', '0000-01-01T00:00:00Z', '0000-01-01T00:00:00.000000000Z'),
            ('leap', '0000-02-29T12:00:00.123456789Z', '0000-02-29T12:00:00.123456789Z'),
            ('offset', '0001-01-01T00:00:00+23:59', '0000-12-31T00:01:00.000000000Z'),
            ('comma', '2026-12-05T04:00:00,123456789+08:00', '2026-12-04T20:00:00.123456789Z'),
            ('extended', '2026-12-05T04:00:00.123456789012Z', '2026-12-05T04:00:00.123456789Z'),
            ('last', '9999-12-31T23:59:59Z', '9999-12-31T23:59:59.000000000Z'),
            ('late', '9999-12-31T23:59:59.123456789-23:59', '10000-01-01T23:58:59.123456789Z'),
        ]
        self.write('samples', [{**self.sample, 'event_id':event, 'ts':source, 'temp_c':20}
                               for event, source, _ in reversed(cases)])
        self.write('diagnoses', [dict(device_id='motor', event_id=event, fault='normal', dominant_hz=25,
                                     peak_amplitude=1, low_band=0, mid_band=1, high_band=0, diagnosed_at=source)
                                 for event, source, _ in reversed(cases)])
        alerts = [dict(type='create', alert={**self.alert, 'id':event, 'event_id':event, 'created_at':source})
                  for event, source, _ in reversed(cases)]
        alerts.extend([dict(type='ack', id='early', seen_at=cases[1][1]),
                       dict(type='ack', id='last', seen_at=cases[-1][1]),
                       dict(type='ack', id='late', seen_at=cases[-2][1])])
        self.write('alerts', alerts)
        hashes = {p: hashlib.sha256(p.read_bytes()).digest() for p in self.folder.glob('*.jsonl')}
        with closing(load_copy(self.folder)) as db:
            actual = {key: run_report(db, report, 'motor') for key, report in self.reports.items()}
        for key in ['sample-last', 'diagnosis-latest']:
            self.assertEqual(actual[key]['rows'][0][-2:], (cases[-1][2], 'late'))
        self.assertEqual(actual['inventory']['rows'][0][-2:], (cases[0][2], cases[-1][2]))
        self.assertEqual(actual['temperature-range']['rows'][0][-1], cases[-1][2])
        self.assertEqual([row[-1] for row in actual['critical-samples']['rows']],
                         [event for event, _, _ in reversed(cases)])
        for key, column in [('daily-counts', 1), ('daily-range', 2), ('alert-daily', 1)]:
            self.assertEqual([row[column] for row in actual[key]['rows']],
                             [timestamp.split('T')[0] for _, _, timestamp in reversed(cases)])
        gaps = {row[-1]: row[4] for row in actual['sample-gaps']['rows']}
        self.assertEqual(gaps['zero'], 86339.877)
        self.assertEqual(gaps['late'], 86340.123)
        acknowledgments = {row[1]: row[-1] for row in actual['ack-turnaround']['rows']}
        self.assertEqual(acknowledgments, {'early':86339.877, 'last':86340.123, 'late':-86340.123})
        output = self.folder/'year-boundaries.html'
        subprocess.run([sys.executable, str(ROOT/'workbench.py'), '--journals', str(self.folder),
                        '--output', str(output)], capture_output=True, check=True)
        embedded = output.read_text(encoding='utf-8').split('id="dataset">', 1)[1].split('</script>', 1)[0]
        self.assertEqual(json.loads(embedded)['reports'], json.loads(json.dumps(actual)))
        self.assertTrue(all(hashlib.sha256(p.read_bytes()).digest()==digest for p,digest in hashes.items()))

    def test_invalid_calendar_dates_are_rejected_without_changing_logs(self):
        for timestamp in ['0000-02-30T00:00:00Z', '0100-02-29T00:00:00Z',
                          '0000-13-01T00:00:00Z', '0000-01-01T00:00:00',
                          '9999-12-31T24:00:00Z', '2026-02-29T00:00:00Z',
                          '2026-12-05T04:00:00.123456789+00:00:30',
                          '2026-12-05T04:00Z', '2026-12-05 04:00:00Z',
                          '20261205T040000Z', '2026-12-05T04:00:00+23:60']:
            with self.subTest(timestamp=timestamp):
                self.write('samples', [{**self.sample, 'ts':timestamp}])
                path = self.folder/'samples.jsonl'
                original = path.read_bytes()
                with self.assertRaisesRegex(ValueError, r'samples\.jsonl:1:'):
                    load_copy(self.folder)
                self.assertEqual(path.read_bytes(), original)

    def test_timestamp_format_validation_covers_all_journal_fields(self):
        invalid = '2026-12-05T04:00:00.123456789+00:00:30'
        diagnosis = json.loads((self.folder/'diagnoses.jsonl').read_text(encoding='utf-8'))
        cases = [
            ('samples', 'ts', [{**self.sample, 'ts': invalid}], 1),
            ('diagnoses', 'diagnosed_at', [{**diagnosis, 'diagnosed_at': invalid}], 1),
            ('alerts', 'created_at', [dict(type='create', alert={**self.alert, 'created_at': invalid})], 1),
            ('alerts', 'acked_at', [dict(type='create', alert={**self.alert, 'acked': True, 'acked_at': invalid})], 1),
            ('alerts', 'seen_at', [dict(type='create', alert=self.alert), dict(type='ack', id='a1', seen_at=invalid)], 2),
        ]
        for name, field, records, line in cases:
            with self.subTest(journal=name, field=field):
                path = self.folder/(name+'.jsonl')
                original = path.read_bytes()
                self.write(name, records)
                hashes = {p: hashlib.sha256(p.read_bytes()).digest() for p in self.folder.glob('*.jsonl')}
                with self.assertRaisesRegex(ValueError, rf'{name}\.jsonl:{line}: {field}'):
                    load_copy(self.folder)
                output = self.folder/f'{name}-{field}.html'
                result = subprocess.run([sys.executable, '-X', 'utf8', str(ROOT/'workbench.py'),
                                         '--journals', str(self.folder), '--output', str(output)],
                                        capture_output=True, text=True, encoding='utf-8')
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(f'{name}.jsonl:{line}: {field}', result.stderr)
                self.assertNotIn('Traceback', result.stderr)
                self.assertFalse(output.exists())
                self.assertTrue(all(hashlib.sha256(p.read_bytes()).digest() == digest for p, digest in hashes.items()))
                path.write_bytes(original)

    def test_duration_reports_round_the_elapsed_nanoseconds(self):
        cases = [
            ('down', '2026-12-04T06:54:51.097091500Z', '2026-12-04T06:54:51.111502900Z', '0.0144114'),
            ('up', '2026-12-04T06:54:51.128710400Z', '2026-12-04T06:54:51.143254600Z', '0.0145442'),
            ('below-half', '2026-12-04T00:00:00.123456900Z', '2026-12-04T00:00:00.123956899Z', '0.000499999'),
            ('half', '2026-12-04T00:00:00.123456900Z', '2026-12-04T00:00:00.123956900Z', '0.0005'),
            ('day', '2026-12-04T23:59:59.9998Z', '2026-12-05T00:00:00.0002Z', '0.0004'),
            ('zone', '2026-12-04T08:00:00.0970915+08:00', '2026-12-03T19:00:00.1115029-05:00', '0.0144114'),
            ('whole', '2026-12-04T00:00:00Z', '2026-12-04T00:00:05Z', '5'),
            ('equal', '2026-12-04T00:00:00.123456789Z', '2026-12-04T00:00:00.123456789Z', '0'),
        ]
        samples, alerts, expected = [], [], {}
        for device, start, end, seconds in cases:
            samples.extend({**self.sample, 'device_id': device, 'event_id': event, 'ts': ts}
                           for event, ts in [('start', start), ('end', end)])
            for suffix, created, acked, duration in [('', start, end, Decimal(seconds)),
                                                     ('-backward', end, start, -Decimal(seconds))]:
                identity = device + suffix
                alerts.extend([
                    dict(type='create', alert={**self.alert, 'id': identity, 'device_id': identity, 'created_at': created}),
                    dict(type='ack', id=identity, seen_at=acked),
                ])
                expected[identity] = float(duration.quantize(Decimal('0.001'), rounding=ROUND_HALF_UP))
        alerts.extend([dict(type='create', alert={**self.alert, 'id':'missing', 'device_id':'missing'}),
                       dict(type='ack', id='missing')])
        self.write('samples', samples)
        self.write('alerts', alerts)
        hashes = {p: hashlib.sha256(p.read_bytes()).digest() for p in self.folder.glob('*.jsonl')}
        with closing(load_copy(self.folder)) as db:
            for device, _, _, _ in cases:
                with self.subTest(report='sample-gaps', device=device):
                    row, = run_report(db, self.reports['sample-gaps'], device)['rows']
                    self.assertEqual(row[4], expected[device])
            for device, duration in expected.items():
                with self.subTest(report='ack-turnaround', device=device):
                    row, = run_report(db, self.reports['ack-turnaround'], device)['rows']
                    self.assertEqual(row[-1], duration)
            missing, = run_report(db, self.reports['ack-turnaround'], 'missing')['rows']
            self.assertEqual(missing[-2:], (None, None))
        output = self.folder / 'durations.html'
        subprocess.run([sys.executable, str(ROOT/'workbench.py'), '--journals', str(self.folder),
                        '--output', str(output)], capture_output=True, check=True)
        embedded = output.read_text(encoding='utf-8').split('id="dataset">', 1)[1].split('</script>', 1)[0]
        reports = json.loads(embedded)['reports']
        self.assertEqual({row[0]: row[-1] for row in reports['ack-turnaround']['rows']}, {**expected, 'missing': None})
        self.assertEqual({row[0]: row[4] for row in reports['sample-gaps']['rows']},
                         {device: expected[device] for device, _, _, _ in cases})
        for report in ['ack-turnaround', 'sample-gaps']:
            devices = [row[0] for row in reports[report]['rows']]
            self.assertLess(devices.index('up'), devices.index('down'))
        self.assertTrue(all(hashlib.sha256(p.read_bytes()).digest()==digest for p,digest in hashes.items()))

    def test_optional_ack_times_reject_false_values_but_preserve_unknown_times(self):
        path = self.folder/'alerts.jsonl'
        for field, line in [('seen_at', 2), ('acked_at', 1)]:
            def records(fields):
                if field == 'seen_at':
                    return [dict(type='create', alert=self.alert), dict(type='ack', id='a1', **fields)]
                return [dict(type='create', alert={**self.alert, 'acked': True, **fields})]

            for index, invalid in enumerate([False, 0, '', [], {}]):
                with self.subTest(field=field, invalid=invalid):
                    self.write('alerts', records({field: invalid}))
                    hashes = {p: hashlib.sha256(p.read_bytes()).digest() for p in self.folder.glob('*.jsonl')}
                    with self.assertRaisesRegex(ValueError, rf'alerts\.jsonl:{line}: {field}'):
                        load_copy(self.folder)
                    output = self.folder/f'{field}-invalid-{index}.html'
                    result = subprocess.run([sys.executable, '-X', 'utf8', str(ROOT/'workbench.py'),
                                             '--journals', str(self.folder), '--output', str(output)],
                                            capture_output=True, text=True, encoding='utf-8')
                    self.assertNotEqual(result.returncode, 0)
                    self.assertIn(f'alerts.jsonl:{line}: {field}', result.stderr)
                    self.assertNotIn('Traceback', result.stderr)
                    self.assertFalse(output.exists())
                    self.assertTrue(all(hashlib.sha256(p.read_bytes()).digest() == digest for p, digest in hashes.items()))

            for fields in [{}, {field: None}, {field: '2026-12-02T00:00:05.123456789Z'}]:
                with self.subTest(field=field, valid=fields):
                    self.write('alerts', records(fields))
                    original = path.read_bytes()
                    with closing(load_copy(self.folder)) as db:
                        row, = run_report(db, self.reports['ack-turnaround'], 'motor')['rows']
                        expected = (fields[field], 5.123) if fields.get(field) else (None, None)
                        self.assertEqual(row[-2:], expected)
                        self.assertEqual(run_report(db, self.reports['alerts-open'], 'motor')['rows'], [])
                    self.assertEqual(path.read_bytes(), original)

    def test_finite_means_survive_large_values_and_cancellation(self):
        maximum = sys.float_info.max
        tiny = float.fromhex('0x0.0000000000001p-1022')
        cases = {
            'positive': ([maximum, maximum], maximum),
            'negative': ([-maximum, -maximum], -maximum),
            'cancel': ([maximum, 1.0, -maximum], 1.0 / 3),
            'tiny': ([tiny, tiny], tiny),
            'zero': ([0.0, 0.0], 0.0),
            'ordinary': ([1.0, 2.0, 3.0], 2.0),
        }
        self.write('samples', [
            {**self.sample, 'device_id': device, 'value': value}
            for device, (values, expected) in cases.items() for value in values
        ])
        with closing(load_copy(self.folder)) as db:
            report = self.reports['metric-range']
            for device, (values, expected) in cases.items():
                with self.subTest(device=device):
                    row, = run_report(db, report, device)['rows']
                    self.assertEqual(row[2:], (len(values), min(values), max(values), expected))
            self.assertEqual(run_report(db, report, 'missing')['rows'], [])
        output = self.folder / 'finite-means.html'
        subprocess.run([
            sys.executable, str(ROOT / 'workbench.py'), '--journals', str(self.folder),
            '--output', str(output),
        ], capture_output=True, check=True)
        embedded = output.read_text(encoding='utf-8').split('id="dataset">', 1)[1].split('</script>', 1)[0]
        rows = json.loads(embedded)['reports']['metric-range']['rows']
        self.assertEqual({row[0]: row[-1] for row in rows}, {key: case[1] for key, case in cases.items()})

    def test_journals_reject_non_json_constants_even_in_unused_fields(self):
        for name in ('samples', 'diagnoses', 'alerts'):
            path = self.folder / (name + '.jsonl')
            original = path.read_bytes()
            record = original.splitlines()[0].decode('utf-8')
            for constant in ('NaN', 'Infinity', '-Infinity'):
                with self.subTest(journal=name, constant=constant):
                    invalid = record[:-1] + ',"metadata":{"readings":[' + constant + ']}}'
                    path.write_text('\n' + invalid + '\n', encoding='utf-8')
                    hashes = {p: hashlib.sha256(p.read_bytes()).digest() for p in self.folder.glob('*.jsonl')}
                    expected = f'{name}.jsonl:2: JSON 不允许数值常量 {constant}'
                    with self.assertRaises(ValueError) as error:
                        with closing(load_copy(self.folder)):
                            pass
                    self.assertEqual(str(error.exception), expected)
                    output = self.folder / f'{name}-{constant}.html'
                    completed = subprocess.run([
                        sys.executable, '-X', 'utf8', str(ROOT/'workbench.py'),
                        '--journals', str(self.folder), '--output', str(output),
                    ], capture_output=True, text=True, encoding='utf-8')
                    self.assertNotEqual(completed.returncode, 0)
                    self.assertEqual(completed.stderr.strip(), expected)
                    self.assertFalse(output.exists())
                    self.assertTrue(all(hashlib.sha256(p.read_bytes()).digest() == digest for p, digest in hashes.items()))
            with self.subTest(journal=name, valid='quoted constants and null'):
                valid = json.loads(record)
                valid['metadata'] = {'NaN': ['NaN', 'Infinity', '-Infinity', None, 1.25]}
                if name == 'alerts':
                    valid['alert']['device_id'] = 'NaN'
                    valid['alert']['message'] = 'Infinity -Infinity'
                else:
                    valid['device_id'] = 'NaN'
                self.write(name, [valid])
                before = path.read_bytes()
                with closing(load_copy(self.folder)) as db:
                    self.assertEqual(db.execute(f'SELECT device FROM {name}').fetchall(), [('NaN',)])
                    if name == 'alerts':
                        self.assertEqual(db.execute('SELECT message FROM alerts').fetchone(), ('Infinity -Infinity',))
                self.assertEqual(path.read_bytes(), before)
            path.write_bytes(original)

    def test_journals_reject_unpaired_surrogates_before_ignoring_fields(self):
        invalid_fields = [
            r'"unused":"\ud800"',
            r'"unused":"\udc00"',
            r'"metadata":{"readings":[["\ud800"]]}',
            r'"metadata":{"\udc00":"value"}',
            r'"unused":"\ud800","unused":"replacement"',
            r'"metadata":["\ud800"],"metadata":null',
            r'"unused":"\ud800x\udc00"',
            r'"device_id":"\ud800","device_id":"motor"',
        ]
        for name in ('samples', 'diagnoses', 'alerts'):
            path = self.folder / (name + '.jsonl')
            original = path.read_bytes()
            record = original.splitlines()[0].decode('utf-8')
            for index, fields in enumerate(invalid_fields):
                with self.subTest(journal=name, fields=fields):
                    path.write_text('\n' + record[:-1] + ',' + fields + '}\n', encoding='utf-8')
                    hashes = {p: hashlib.sha256(p.read_bytes()).digest() for p in self.folder.glob('*.jsonl')}
                    expected = f'{name}.jsonl:2: JSON 含未配对的 Unicode 代理项'
                    with self.assertRaises(ValueError) as error:
                        with closing(load_copy(self.folder)):
                            pass
                    self.assertEqual(str(error.exception), expected)
                    if index == 0:
                        output = self.folder / f'{name}-unpaired.html'
                        completed = subprocess.run([
                            sys.executable, '-X', 'utf8', str(ROOT/'workbench.py'),
                            '--journals', str(self.folder), '--output', str(output),
                        ], capture_output=True, text=True, encoding='utf-8')
                        self.assertEqual(completed.returncode, 1)
                        self.assertEqual(completed.stderr.strip(), expected)
                        self.assertFalse(output.exists())
                    self.assertTrue(all(hashlib.sha256(p.read_bytes()).digest() == digest for p, digest in hashes.items()))
            with self.subTest(journal=name, valid='paired and literal escapes'):
                identity = '电机-😀-�-' + r'\ud800'
                valid = json.loads(record)
                valid['metadata'] = {'😀': [['😀', '�', r'\ud800', None, 1.25]]}
                if name == 'alerts':
                    valid['alert']['device_id'] = identity
                else:
                    valid['device_id'] = identity
                for ascii_only in (True, False):
                    encoded = json.dumps(valid, ensure_ascii=ascii_only)
                    path.write_text(encoded[:-1] + ',"unused":"first","unused":"last"}\n', encoding='utf-8')
                    before = path.read_bytes()
                    with closing(load_copy(self.folder)) as db:
                        self.assertEqual(db.execute(f'SELECT device FROM {name}').fetchall(), [(identity,)])
                    self.assertEqual(path.read_bytes(), before)
            path.write_bytes(original)

    def test_invalid_lines_and_output_collision(self):
        output = self.folder/'report.html'
        command = [sys.executable, str(ROOT/'workbench.py'), '--journals',str(self.folder),'--output',str(output)]
        bad = self.folder/'samples.jsonl'
        with bad.open('ab') as f: f.write(b'null\n')
        self.assertNotEqual(subprocess.run(command, capture_output=True).returncode,0)
        self.assertFalse(output.exists())
        with self.assertRaisesRegex(ValueError, r'samples\.jsonl:3'):
            load_copy(self.folder)
        self.write('samples', [self.sample])
        subprocess.run(command, capture_output=True, check=True)
        existing = output.read_bytes()
        self.assertNotEqual(subprocess.run(command, capture_output=True).returncode,0)
        self.assertEqual(output.read_bytes(), existing)

    def test_failed_output_write_or_close_removes_only_its_own_file(self):
        original_open = Path.open
        hashes = {p: hashlib.sha256(p.read_bytes()).digest() for p in self.folder.glob('*.jsonl')}
        for failure in ('write', 'close', 'replaced'):
            with self.subTest(failure=failure):
                output = self.folder / f'failed-{failure}.html'
                partial = self.folder / f'partial-{failure}.html'
                replacement = b'another process owns this file'

                class FailingOutput:
                    def __init__(self, stream):
                        self.stream = stream

                    def __enter__(self):
                        return self

                    def fileno(self):
                        return self.stream.fileno()

                    def write(self, page):
                        if failure == 'write':
                            self.stream.write(page[:64])
                            self.stream.flush()
                            raise OSError(errno.ENOSPC, 'simulated disk full')
                        return self.stream.write(page)

                    def __exit__(self, *args):
                        self.stream.close()
                        if failure == 'replaced':
                            output.rename(partial)
                            output.write_bytes(replacement)
                        if failure != 'write':
                            raise OSError(errno.ENOSPC, 'simulated disk full')

                def open_file(path, *args, **kwargs):
                    stream = original_open(path, *args, **kwargs)
                    if path == output and args and args[0] == 'x':
                        return FailingOutput(stream)
                    return stream

                arguments = ['--journals', str(self.folder), '--output', str(output)]
                stdout = io.StringIO()
                with patch.object(Path, 'open', open_file), redirect_stdout(stdout):
                    with self.assertRaisesRegex(OSError, 'simulated disk full'):
                        main(arguments)
                self.assertEqual(stdout.getvalue(), '')
                if failure == 'replaced':
                    self.assertEqual(output.read_bytes(), replacement)
                    self.assertTrue(partial.exists())
                else:
                    self.assertFalse(output.exists())
                    with redirect_stdout(stdout):
                        main(arguments)
                    page = output.read_text(encoding='utf-8')
                    self.assertTrue(page.rstrip().endswith('</html>'))
                    embedded = page.split('id="dataset">', 1)[1].split('</script>', 1)[0]
                    self.assertEqual(set(json.loads(embedded)['reports']), set(self.reports))
        self.assertTrue(all(hashlib.sha256(p.read_bytes()).digest() == digest for p, digest in hashes.items()))

    def test_empty_device_scope_is_rejected_instead_of_meaning_all_devices(self):
        command = [sys.executable, '-X', 'utf8', str(ROOT/'workbench.py')]
        for with_journals in (False, True):
            with self.subTest(with_journals=with_journals):
                output = self.folder / f'empty-device-{with_journals}.html'
                arguments = ['--journals', str(self.folder)] if with_journals else []
                result = subprocess.run(command + arguments + ['--device', '', '--output', str(output)],
                                        capture_output=True, text=True, encoding='utf-8')
                self.assertEqual(result.returncode, 2)
                self.assertIn('--device 不能为空', result.stderr)
                self.assertFalse(output.exists())
        devices = ['motor', 'other', ' motor ', ' ']
        self.write('samples', [{**self.sample, 'device_id':device} for device in devices])
        hashes = {p: hashlib.sha256(p.read_bytes()).digest() for p in self.folder.glob('*.jsonl')}
        for index, device in enumerate([None, *devices]):
            with self.subTest(device=device):
                output = self.folder / f'device-{index}.html'
                arguments = [] if device is None else ['--device', device]
                subprocess.run(command + ['--journals', str(self.folder), '--output', str(output)] + arguments,
                               capture_output=True, check=True)
                embedded = output.read_text(encoding='utf-8').split('id="dataset">', 1)[1].split('</script>', 1)[0]
                data = json.loads(embedded)
                self.assertEqual(data['device'], '全部设备' if device is None else device)
                self.assertEqual({row[0] for row in data['reports']['inventory']['rows']},
                                 set(devices) if device is None else {device})
                if device is not None:
                    self.assertTrue(all(row[0] == device for report in data['reports'].values()
                                        for row in report['rows']))
        self.assertTrue(all(hashlib.sha256(p.read_bytes()).digest()==digest for p,digest in hashes.items()))
