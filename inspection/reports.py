import re

from catalog import ROOT


def load_reports(root=ROOT):
    reports = {}
    for file in sorted((root/'reports').glob('*.sql')):
        header, query = file.read_text(encoding='utf-8').strip().split('\n', 1)
        if not header.startswith('-- ') or ':device' not in query or not re.fullmatch('[a-z][a-z0-9-]*', file.stem):
            raise ValueError(f'{file.name}: 无效报表')
        reports[file.stem] = (header[3:].strip(), query)
    return reports


def run_report(db, report, device):
    cursor = db.execute(report[1], {'device': device})
    rows = cursor.fetchmany(501)
    return dict(title=report[0], columns=[col[0] for col in cursor.description], rows=rows[:500], truncated=len(rows)>500)
