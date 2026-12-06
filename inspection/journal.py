"""Build an in-memory reporting database from a stopped cloud service's journal copy."""

import datetime as dt
import json
import math
import re
import sqlite3
from fractions import Fraction
from pathlib import Path

MAX_LINE = 2 * 1024 * 1024


def reject_json_constant(value):
    raise ValueError(f'JSON 不允许数值常量 {value}')


def checked_json_object(pairs):
    pending = [value for pair in pairs for value in pair]
    while pending:
        value = pending.pop()
        if isinstance(value, str):
            try:
                value.encode('utf-8')
            except UnicodeEncodeError as error:
                raise ValueError('JSON 含未配对的 Unicode 代理项') from error
        elif isinstance(value, list):
            pending.extend(value)
    return dict(pairs)


class FiniteMean:
    def __init__(self):
        self.total = Fraction()
        self.count = 0

    def step(self, value):
        if value is not None:
            # Exact accumulation avoids overflow and preserves cancellation.
            self.total += Fraction(value)
            self.count += 1

    def finalize(self):
        return float(self.total / self.count) if self.count else None


def text(record, name, default=None):
    value = record.get(name, default)
    if not isinstance(value, str) or (default is None and not value):
        raise ValueError(f'{name} 需要非空文本')
    return value


def number(record, name, optional=False):
    if optional and name not in record:
        return None
    value = record.get(name)
    if isinstance(value, bool) or not isinstance(value, (int, float)) or not math.isfinite(value):
        raise ValueError(f'{name} 需要有限数值')
    return float(value)


def shifted_time(source):
    boundary = source.index('-', 1)
    cycles, year = divmod(int(source[:boundary]) - 2000, 400)
    return dt.datetime.fromisoformat(f'{year + 2000:04d}' + source[boundary:]), cycles


def compare_timestamps(left, right):
    def key(value):
        boundary = value.index('-', 1)
        return int(value[:boundary]), value[boundary:]
    left_key, right_key = key(left), key(right)
    return (left_key > right_key) - (left_key < right_key)


def stamp(record, name):
    source = text(record, name)
    if not re.fullmatch(r'[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:[.,][0-9]+)?(?:Z|[+-](?:[01][0-9]|2[0-3]):[0-5][0-9])', source):
        raise ValueError(f'{name} 需要带时区的完整日志时间，格式为 YYYY-MM-DDTHH:MM:SS[.小数]Z 或 ±HH:MM 偏移')
    if source[11:13] == '24':
        raise ValueError(f'{name} 小时需要在 00..23 范围内')
    # A 400-year Gregorian cycle preserves leap days while keeping datetime in range.
    value, cycles = shifted_time(source)
    if value.tzinfo is None:
        raise ValueError(f'{name} 缺少时区')
    # datetime truncates the sub-microsecond digits in Go's journal timestamps.
    fraction = re.search(r'[.,](\d+)(?:Z|[+-]\d{2}:\d{2})$', source)
    remainder = fraction.group(1)[6:9].ljust(3, '0') if fraction else '000'
    utc = value.astimezone(dt.timezone.utc)
    year = utc.year + cycles * 400
    prefix = f'{year:05d}' if year < 0 else f'{year:04d}'
    return prefix + utc.isoformat(timespec='microseconds')[4:].replace('+00:00', remainder + 'Z')


def elapsed_seconds(end, start):
    if end is None or start is None:
        return None
    # Imported timestamps are UTC with nine fractional digits; round only the difference.
    end_value, end_cycles = shifted_time(end)
    start_value, start_cycles = shifted_time(start)
    delta = end_value.replace(microsecond=0) - start_value.replace(microsecond=0)
    days = delta.days + (end_cycles - start_cycles) * 146097
    nanos = (days * 86400 + delta.seconds) * 1_000_000_000 + int(end.rsplit('.', 1)[1][:-1]) - int(start.rsplit('.', 1)[1][:-1])
    millis = (abs(nanos) + 500_000) // 1_000_000
    return (millis if nanos >= 0 else -millis) / 1000


def sample(db, obj):
    db.execute('INSERT INTO samples VALUES(?,?,?,?,?,?,?)', (text(obj,'device_id'),text(obj,'event_id',''),text(obj,'metric'),number(obj,'value'),text(obj,'level',''),number(obj,'temp_c',True),stamp(obj,'ts')))


def diagnosis(db, obj):
    db.execute('INSERT INTO diagnoses VALUES(?,?,?,?,?,?,?,?,?)', (text(obj,'device_id'),text(obj,'event_id',''),text(obj,'fault'),*(number(obj,k) for k in ('dominant_hz','peak_amplitude','low_band','mid_band','high_band')),stamp(obj,'diagnosed_at')))


def alert(db, record):
    kind = record.get('type')
    if kind == 'dedup' and text(record, 'event_key'):
        return
    if kind == 'ack':
        changed = db.execute('UPDATE alerts SET acked=1,acked_at=COALESCE(acked_at,?) WHERE id=?', (stamp(record,'seen_at') if record.get('seen_at') is not None else None, text(record,'id')))
        if not changed.rowcount:
            raise ValueError('确认记录找不到对应的创建记录，请提供完整副本')
        return
    obj = record.get('alert')
    if kind != 'create' or not isinstance(obj, dict):
        raise ValueError('无效告警记录')
    acked = obj.get('acked', False)
    if not isinstance(acked, bool):
        raise ValueError('acked 应为布尔值')
    db.execute('INSERT INTO alerts VALUES(?,?,?,?,?,?,?,?,?,?)', (text(obj,'id'),text(obj,'device_id'),text(obj,'event_id',''),text(obj,'metric'),text(obj,'level'),number(obj,'value'),text(obj,'message',''),stamp(obj,'created_at'),acked,stamp(obj,'acked_at') if obj.get('acked_at') is not None else None))


def load_copy(directory):
    directory = Path(directory)
    db = sqlite3.connect(':memory:')
    try:
        db.create_aggregate('finite_mean', 1, FiniteMean)
        db.create_function('elapsed_seconds', 2, elapsed_seconds, deterministic=True)
        db.create_collation('timestamp', compare_timestamps)
        db.executescript('''
            CREATE TABLE samples(device TEXT,event TEXT,metric TEXT,value REAL,level TEXT,temp REAL,ts TEXT COLLATE timestamp);
            CREATE TABLE diagnoses(device TEXT,event TEXT,fault TEXT,hz REAL,peak REAL,low REAL,mid REAL,high REAL,ts TEXT COLLATE timestamp);
            CREATE TABLE alerts(id TEXT PRIMARY KEY,device TEXT,event TEXT,metric TEXT,level TEXT,value REAL,message TEXT,ts TEXT COLLATE timestamp,acked INTEGER,acked_at TEXT COLLATE timestamp);
        ''')
        for name, consume in [('samples',sample),('diagnoses',diagnosis),('alerts',alert)]:
            path = directory / f'{name}.jsonl'
            with path.open('rb') as stream:
                line_number = 0
                while raw := stream.readline(MAX_LINE + 2):
                    line_number += 1
                    try:
                        if len(raw.removesuffix(b'\n')) > MAX_LINE:
                            raise ValueError('记录超过 2 MiB')
                        if raw in (b'\n', b'\r\n'):
                            continue
                        obj = json.loads(raw.decode('utf-8'), parse_constant=reject_json_constant, object_pairs_hook=checked_json_object)
                        if not isinstance(obj, dict):
                            raise ValueError('需要 JSON 对象')
                        consume(db, obj)
                    except (ValueError, OverflowError, sqlite3.Error) as error:
                        raise ValueError(f'{path.name}:{line_number}: {error}') from error
        db.commit()
        db.execute('PRAGMA query_only=ON')
        return db
    except BaseException:
        db.close()
        raise
