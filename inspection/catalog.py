"""Read the source routes and their independently addressable inspection points."""

import json
import re
from pathlib import Path

ROOT = Path(__file__).resolve().parent
KEY = re.compile(r'[a-z][a-z0-9-]*\Z')


def read_source(file):
    try:
        return file.read_text(encoding='utf-8')
    except UnicodeDecodeError as error:
        raise ValueError(f'{file}: 文件不是有效的 UTF-8: {error}') from error


def load_catalog(root=ROOT):
    routes = []
    used = set()
    for file in sorted((root / 'routes').glob('*.json')):
        try:
            route = json.loads(read_source(file))
        except json.JSONDecodeError as error:
            raise ValueError(f'{file}: {error}') from error
        if not isinstance(route, dict):
            raise ValueError(f'{file}: 路线需要 JSON 对象')
        if not KEY.fullmatch(file.stem) or not all(isinstance(route.get(k), str) and route[k].strip() for k in ('title', 'area', 'purpose', 'report')):
            raise ValueError(f'{file}: 路线信息不完整')
        if not isinstance(route.get('points'), list):
            raise ValueError(f'{file}: points 需要检查点数组')
        points = []
        for index, ref in enumerate(route['points']):
            if not isinstance(ref, str) or ref.count('/') != 1:
                raise ValueError(f'{file}: points[{index}] 需要 路线/检查点 文本')
            group, name = ref.split('/')
            if group != file.stem or not KEY.fullmatch(name) or ref in used:
                raise ValueError(f'{file}: 无效检查点 {ref}')
            card = read_source(root / 'points' / group / f'{name}.md').strip().split('\n\n')
            prefixes = ('# ', '观察：', '留证：', '跟进：')
            if len(card) != len(prefixes) or any(not part.startswith(prefix) or not part[len(prefix):].strip() for part, prefix in zip(card, prefixes)):
                raise ValueError(f'{ref}: 检查卡缺少内容')
            title, observe, evidence, action = [part[len(prefix):] for part, prefix in zip(card, prefixes)]
            points.append(dict(id=ref, title=title, observe=observe, evidence=evidence, action=action))
            used.add(ref)
        if not points:
            raise ValueError(f'{file}: 空路线')
        routes.append({**route, 'id': file.stem, 'points': points})
    files = {file.relative_to(root / 'points').with_suffix('').as_posix() for file in (root / 'points').rglob('*.md')}
    if files != used or not routes:
        raise ValueError('检查卡与路线引用不一致')
    return routes
