import argparse
import json
import os
from contextlib import closing
from pathlib import Path
import sqlite3
import sys

from catalog import ROOT, load_catalog
from journal import load_copy
from reports import load_reports, run_report


def render(data):
    template = (ROOT/'ui/index.html').read_text(encoding='utf-8')
    # JSON data in a script element must never contain a literal closing tag.
    encoded = json.dumps(data, ensure_ascii=True, allow_nan=False).replace('<', r'\u003c')
    return template.replace('/* STYLES */', (ROOT/'ui/styles.css').read_text(encoding='utf-8')).replace('/* APP */', (ROOT/'ui/app.js').read_text(encoding='utf-8')).replace('<!-- DATA -->', encoded)


def main(argv=None):
    parser = argparse.ArgumentParser(description='生成可离线打开的 PulseMesh 巡检工作台')
    parser.add_argument('--output', required=True, type=Path, help='新的 HTML 文件路径')
    parser.add_argument('--journals', type=Path, help='已停止写入的三个云端 JSONL 日志的副本目录')
    parser.add_argument('--device', help='仅汇总该设备的日志')
    args = parser.parse_args(argv)
    if args.device == '':
        parser.error('--device 不能为空；省略 --device 可汇总全部设备')
    if args.device is not None and not args.journals:
        parser.error('--device 需要 --journals')
    routes = load_catalog()
    reports = load_reports()
    for route in routes:
        if route['report'] not in reports:
            raise ValueError(f"路线 {route['id']} 的报表不存在")
    results = {}
    if args.journals:
        with closing(load_copy(args.journals)) as db:
            results = {key: run_report(db, report, args.device) for key, report in reports.items()}
    page = render(dict(routes=routes, reports=results, device=args.device or '全部设备'))
    created = None
    try:
        with args.output.open('x', encoding='utf-8', newline='\n') as stream:
            created = os.fstat(stream.fileno())
            stream.write(page)
    except OSError:
        if created is not None:
            try:
                if os.path.samestat(created, args.output.lstat()):
                    args.output.unlink()
            except OSError:
                pass  # Keep the original write error if cleanup also fails.
        raise
    print(f'{args.output}  路线 {len(routes)}  检查点 {sum(len(r["points"]) for r in routes)}  报表 {len(results)}')


if __name__ == '__main__':
    try:
        main()
    except (OSError, ValueError, sqlite3.Error) as exc:
        sys.exit(str(exc))
