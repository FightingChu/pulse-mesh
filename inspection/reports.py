import re
import sqlite3

from catalog import ROOT, read_source


def load_reports(root=ROOT):
    reports = {}
    for file in sorted((root/'reports').glob('*.sql')):
        header, _, query = read_source(file).strip().partition('\n')
        if not header.startswith('-- ') or ':device' not in query or not re.fullmatch('[a-z][a-z0-9-]*', file.stem):
            raise ValueError(f'{file}: 无效报表')
        reports[file.stem] = (header[3:].strip(), query)
    return reports


def run_report(db, report, device):
    try:
        cursor = db.execute(report[1], {'device': device})
        if cursor.description is None:
            raise ValueError(f'报表 {report[0]} 未返回结果列，请提供查询语句')
        rows = cursor.fetchmany(501)
    except sqlite3.Error as error:
        raise ValueError(f'报表 {report[0]} 执行失败: {error}') from error
    return dict(title=report[0], columns=[col[0] for col in cursor.description], rows=rows[:500], truncated=len(rows)>500)
