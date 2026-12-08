'use strict';
const data = JSON.parse(document.querySelector('#dataset').textContent);
const $ = id => document.getElementById(id);
const statuses = ['待检查', '正常', '需跟进', '无法核实'];
const allIds = new Set(data.routes.flatMap(r => r.points.map(p => p.id)));
let sheet = {version: 1, shift: '', asset: '', entries: {}};
let current;
let dirty = false;
let importVersion = 0;
let reportSort;
const reportTextOrder = new Intl.Collator('zh-CN', {numeric:true});
function el(tag, text) { const node = document.createElement(tag); if (text !== undefined) node.textContent = text; return node; }
function routeCounts(route) {
  const entries = route.points.map(p => sheet.entries[p.id]);
  const done = entries.filter(e => e && e.status !== '待检查').length;
  const follow = entries.filter(e => e?.status === '需跟进' || e?.status === '无法核实').length;
  return {total:entries.length, done, follow, started:entries.some(e => e && (e.status !== statuses[0] || e.note))};
}
function updateRouteProgress(route) {
  const detail = $('route-progress-' + route.id); if (!detail) return;
  const {total, done, follow, started} = routeCounts(route);
  detail.hidden = !started;
  detail.textContent = started ? `已选结果 ${done}/${total} · 待检查 ${total - done} · 跟进/复核 ${follow}` : '';
}
function updateProgress() {
  const {total, done, follow} = routeCounts(current);
  $('progress').textContent = `已记录 ${done} / ${total} 项，需跟进或复核 ${follow} 项`;
  const list = $('pending-list'); list.replaceChildren();
  for (const point of current.points) {
    const entry = sheet.entries[point.id];
    if (entry && entry.status !== statuses[0]) continue;
    const link = el('a', point.title); link.href = '#' + point.id;
    const item = el('li'); item.append(link); list.append(item);
  }
  $('pending-count').textContent = `本路线待检查（${total - done}）`;
  if (!list.children.length) list.append(el('li', '本路线没有待检查项；需跟进或复核事项仍见跨路线待办。'));
}
function updateHandoffOverview() {
  const onlyFollowup = $('handoff-followup-only').checked;
  const list = $('followup-list');
  list.replaceChildren();
  const summary = $('handoff-summary-list');
  summary.replaceChildren();
  let recorded = 0, routeCount = 0;
  for (const route of data.routes) {
    const entries = el('ul');
    entries.className = 'summary-entries';
    for (const point of route.points) {
      const entry = sheet.entries[point.id];
      if (!entry || (entry.status === statuses[0] && !entry.note)) continue;
      const status = entry.status;
      const followup = status === '需跟进' || status === '无法核实';
      if (onlyFollowup && !followup) continue;
      const row = el('li'); row.className = 'summary-entry';
      const title = el('a', point.title); title.href = '#' + point.id;
      const result = el('span', status); result.className = 'summary-status'; result.dataset.status = status;
      const note = el('p', entry.note || '未填写备注'); note.className = 'summary-note';
      note.id = 'summary-note-' + point.id;
      row.append(title, result, note); entries.append(row); recorded++;
      if (!followup) continue;
      const link = el('a', `${route.title} / ${point.title} · ${status}`);
      link.href = '#' + point.id;
      const item = el('li');
      item.append(link);
      list.append(item);
    }
    if (entries.children.length) {
      const group = el('section'); group.className = 'summary-route';
      group.append(el('h3', route.title), entries); summary.append(group); routeCount++;
    }
  }
  if (!recorded) summary.append(el('p', onlyFollowup ? '没有需跟进或复核的记录，可取消筛选查看全部已填写记录。' : '暂无已填写记录，请先选择路线填写检查结果或载入交班单。'));
  $('handoff-summary-count').textContent = onlyFollowup ? `仅显示需跟进或复核 ${recorded} 项 · 涉及 ${routeCount} 条路线` : `已填写 ${recorded} 项 · 涉及 ${routeCount} 条路线 · 需跟进或复核 ${list.children.length} 项`;
  $('print-handoff').disabled = recorded === 0;
  $('followup-count').textContent = `跨路线待办（${list.children.length}）`;
}
function selectRoute(route) {
  current = route;
  $('route-title').textContent = route.title; $('area').textContent = route.area; $('purpose').textContent = route.purpose;
  $('points').replaceChildren();
  for (const card of route.points) {
    const row = el('section'); row.className = 'point'; row.id = card.id;
    row.tabIndex = -1; row.setAttribute('aria-labelledby', card.id + '-title');
    const heading = el('h3'); const link = el('a', card.title); link.href = '#' + card.id; heading.append(link);
    heading.id = card.id + '-title';
    const status = el('select'); for (const label of statuses) status.append(new Option(label, label));
    const note = el('textarea'); note.rows = 2; note.maxLength = 4000;
    const saved = sheet.entries[card.id]; status.value = saved?.status || statuses[0]; note.value = saved?.note || '';
    const label = el('label', '检查结果'); label.append(status);
    const evidence = el('label', '现场记录'); evidence.append(note);
    const paper = el('p', note.value); paper.className = 'print-note';
    function changed() {
      const previous = sheet.entries[card.id];
      const onlyRecorded = $('recorded-only').checked;
      const wasStarted = onlyRecorded && routeCounts(current).started;
      if (status.value === statuses[0] && !note.value) delete sheet.entries[card.id];
      else sheet.entries[card.id] = {status:status.value, note:note.value};
      dirty = true; paper.textContent = note.value;
      const statusChanged = (previous?.status || statuses[0]) !== status.value;
      if (statusChanged) updateProgress();
      const summaryNote = $('summary-note-' + card.id);
      if (summaryNote && sheet.entries[card.id] && previous?.status === status.value) summaryNote.textContent = note.value || '未填写备注';
      else if (!$('handoff-followup-only').checked || statusChanged || status.value === '需跟进' || status.value === '无法核实') updateHandoffOverview();
      if ($('search').value.trim() || (onlyRecorded && wasStarted !== routeCounts(current).started)) listRoutes();
      else if (statusChanged || Boolean(previous?.note) !== Boolean(note.value)) updateRouteProgress(current);
    }
    status.onchange = changed; note.oninput = changed;
    row.append(heading, el('p', card.observe), el('p','留证 · '+card.evidence), el('p','跟进 · '+card.action), label, evidence, paper);
    $('points').append(row);
  }
  updateProgress(); updateHandoffOverview(); listRoutes();
  if (data.reports[route.report]) $('reports').value = route.report;
  showReport();
}
function listRoutes() {
  const q = $('search').value.trim().toLocaleLowerCase(); const list = $('routes'); list.replaceChildren();
  const onlyRecorded = $('recorded-only').checked;
  for (const route of data.routes) {
    if (onlyRecorded && !routeCounts(route).started) continue;
    const routeMatch = [route.area, route.title, route.purpose].join(' ').toLocaleLowerCase().includes(q);
    const matches = routeMatch ? [route] : route.points.filter(p => [p.title,p.observe,p.evidence,p.action,sheet.entries[p.id]?.note].join(' ').toLocaleLowerCase().includes(q));
    for (const match of matches) {
      const b = el('button', routeMatch ? route.title : `${route.title} · ${match.title}`);
      b.setAttribute('aria-current', String(current.id === route.id));
      b.onclick = () => { if (location.hash === '#' + match.id) navigate(); else location.hash = match.id; };
      list.append(b);
      if (routeMatch) {
        const detail = el('small'); detail.id = 'route-progress-' + route.id; detail.className = 'route-progress';
        b.setAttribute('aria-describedby', detail.id); list.append(detail); updateRouteProgress(route);
      }
    }
  }
  if (!list.children.length) list.append(el('p',onlyRecorded ? '没有匹配的已填写路线或检查点，可取消筛选查看全部路线' : '没有匹配的路线或检查点'));
}
function navigate(refresh = false) {
  const id = location.hash.slice(1); const route = data.routes.find(r => r.id === id.split('/')[0]);
  if (refresh || current !== (route || data.routes[0])) selectRoute(route || data.routes[0]);
  const target = allIds.has(id) ? id : route ? 'route-workbench' : undefined;
  if (target) { $(target)?.focus({preventScroll:true}); $(target)?.scrollIntoView(); }
}
function csvCell(value) {
  let text = String(value ?? '');
  if (typeof value === 'string' && /^\s*[=+\-@]/.test(value)) text = "'" + text;
  return '"' + text.replaceAll('"', '""') + '"';
}
function showReport() {
  const table = $('table'); table.replaceChildren(); const key = $('reports').value; const report = data.reports[key];
  if (reportSort?.report !== key) reportSort = undefined;
  const device = $('report-device').value;
  const deviceColumn = report?.columns.indexOf('设备') ?? -1;
  $('report-search').disabled = !report; $('report-count').textContent = '';
  $('report-device').disabled = !reportDevices.size || !report || deviceColumn < 0;
  $('export-report').disabled = !report;
  $('print-report').disabled = !report; $('print-report-title').textContent = report?.title || '';
  $('print-report-filter').textContent = `筛选关键词 · ${$('report-search').value.trim() || '未筛选'}` + (device && deviceColumn >= 0 ? ` · 设备筛选 · ${JSON.stringify(device)}` : '') + (reportSort ? ` · 排序 · ${report.columns[reportSort.column]}${reportSort.direction === 'ascending' ? '升序' : '降序'}` : '');
  $('source').textContent = report ? `日志范围 · ${data.device} · 时间为 UTC` : '生成时提供 --journals 即可查看日志报表。';
  if (!report) return;
  const query = $('report-search').value.trim().toLocaleLowerCase();
  const rows = report.rows.filter(record => (!device || deviceColumn < 0 || record[deviceColumn] === device) && record.some(value => String(value ?? '—').toLocaleLowerCase().includes(query)));
  if (reportSort) rows.sort((left, right) => {
    const a = left[reportSort.column], b = right[reportSort.column];
    if (a === null || b === null) return Number(a === null) - Number(b === null);
    const order = typeof a === 'number' && typeof b === 'number' ? a - b : reportTextOrder.compare(String(a), String(b));
    return reportSort.direction === 'ascending' ? order : -order;
  });
  $('export-report').onclick = () => {
    const csv = '\ufeff' + [report.columns, ...rows].map(row => row.map(csvCell).join(',')).join('\r\n') + '\r\n';
    requestDownload(csv, 'text/csv;charset=utf-8', 'pulse-report-' + key + '-' + new Date().toISOString().replace(/[:.]/g, '-') + '.csv');
    $('notice').textContent = `已请求下载当前报表 CSV（${rows.length} 条）。` + (report.truncated ? '仅含已载入记录，原报表已截断。' : '') + '请在下载目录确认文件。';
  };
  $('report-count').textContent = `显示 ${rows.length} / ${report.rows.length} 条`;
  if (report.truncated) table.append(el('p','仅载入前 500 行，筛选只覆盖这些记录，可按设备重新生成报表。'));
  if (!rows.length) { table.append(el('p',report.rows.length ? '当前报表已载入的记录中没有匹配项' : '所选范围内没有记录')); return; }
  const grid = el('table'); const head = grid.createTHead().insertRow();
  report.columns.forEach((col, index) => {
    const heading = el('th'); heading.scope = 'col';
    const direction = reportSort?.column === index ? reportSort.direction : undefined;
    if (direction) heading.setAttribute('aria-sort', direction);
    const button = el('button', col + (direction === 'ascending' ? ' ↑' : direction === 'descending' ? ' ↓' : ''));
    const action = direction === 'descending' ? '恢复报表原始顺序' : `按${col}${direction === 'ascending' ? '降序' : '升序'}排序`;
    button.setAttribute('aria-label', action); button.title = action;
    button.onclick = () => {
      reportSort = direction === 'descending' ? undefined : {report:key, column:index, direction:direction === 'ascending' ? 'descending' : 'ascending'};
      showReport(); $('table').querySelectorAll('th button')[index]?.focus({preventScroll:true});
    };
    heading.append(button); head.append(heading);
  });
  const body = grid.createTBody(); for (const record of rows) {const row = body.insertRow(); for (const v of record) row.insertCell().textContent = v ?? '—';}
  table.append(grid);
}
for (const [key,report] of Object.entries(data.reports)) $('reports').append(new Option(report.title,key));
const reportDevices = new Set(Object.values(data.reports).flatMap(report => report.rows.map(row => row[report.columns.indexOf('设备')])).filter(value => typeof value === 'string' && value !== ''));
for (const device of [...reportDevices].sort(reportTextOrder.compare)) $('report-device').append(new Option(JSON.stringify(device),device));
$('report-device').disabled = !reportDevices.size;
$('reports').disabled = !$('reports').options.length;
$('reports').onchange = showReport; $('report-device').onchange = showReport; $('report-search').oninput = showReport; $('search').oninput = listRoutes;
$('recorded-only').onchange = listRoutes;
$('handoff-followup-only').onchange = updateHandoffOverview;
function updateSheetFields() {
  for (const key of ['shift','asset']) { $(key).value = sheet[key]; $('print-'+key).textContent = sheet[key]; }
}
for (const key of ['shift','asset']) $(key).oninput = () => { sheet[key] = $(key).value; updateSheetFields(); dirty = true; };
$('review-handoff').onclick = () => { $('handoff-summary').open = true; $('handoff-summary').querySelector('summary').focus({preventScroll:true}); $('handoff-summary').scrollIntoView(); };
function printView(view) {
  document.body.classList.remove('print-handoff', 'print-report');
  if (view) document.body.classList.add(view);
  window.print();
}
$('print').onclick = () => printView();
$('print-handoff').onclick = () => printView('print-handoff');
$('print-report').onclick = () => printView('print-report');
window.addEventListener('afterprint', () => document.body.classList.remove('print-handoff', 'print-report'));
function requestDownload(content, type, filename) {
  const url = URL.createObjectURL(new Blob([content], {type}));
  const a = el('a'); a.href = url; a.download = filename;
  document.body.append(a); a.click(); a.remove(); setTimeout(()=>URL.revokeObjectURL(url),30000);
}
$('export').onclick = () => {
  requestDownload(JSON.stringify(sheet,null,2), 'application/json', 'pulse-inspection-'+new Date().toISOString().replace(/[:.]/g,'-')+'.json');
  $('notice').textContent = '已请求下载交班单，请在下载目录确认文件。';
};
function checkedSheet(obj) {
  if (!obj || typeof obj !== 'object' || Array.isArray(obj)) throw Error('交班单格式错误：顶层需要 JSON 对象');
  if (obj.version !== 1) throw Error('交班单版本不支持：请使用 version 1 的交班单');
  for (const [key, label] of [['shift', '班次 / 人员'], ['asset', '现场 / 设备标识']]) {
    if (typeof obj[key] !== 'string') throw Error(`交班单 ${key}（${label}）需要文本`);
    if (obj[key].length > 160) throw Error(`交班单 ${key}（${label}）超过 160 字符限制`);
  }
  if (!obj.entries || Array.isArray(obj.entries) || typeof obj.entries !== 'object') throw Error('交班单 entries（检查记录）需要 JSON 对象');
  const entries = {};
  for (const [key,entry] of Object.entries(obj.entries)) {
    if (!allIds.has(key)) throw Error(`交班单含未知检查点：${key.slice(0, 80)}${key.length > 80 ? '…' : ''}；请核对工作台版本`);
    if (!entry || typeof entry !== 'object' || Array.isArray(entry)) throw Error(`检查点 ${key}：记录需要 JSON 对象`);
    if (!statuses.includes(entry.status)) throw Error(`检查点 ${key}：检查结果 status 无效`);
    if (typeof entry.note !== 'string') throw Error(`检查点 ${key}：现场记录 note 需要文本`);
    if (entry.note.length > 4000) throw Error(`检查点 ${key}：现场记录 note 超过 4000 字符限制`);
    entries[key] = {status:entry.status,note:entry.note};
  }
  return {version:1,shift:obj.shift,asset:obj.asset,entries};
}
$('import').onchange = async event => {
  const version = ++importVersion;
  const file=event.target.files[0]; if (!file) return;
  try {
    if (file.size>32*1024*1024) throw Error('交班单超过大小限制');
    const bytes = await file.arrayBuffer();
    if (version !== importVersion) return;
    let content;
    try { content = new TextDecoder('utf-8', {fatal:true}).decode(bytes); }
    catch { throw Error('交班单不是有效的 UTF-8 文件'); }
    let parsed;
    try { parsed = JSON.parse(content); }
    catch { throw Error('交班单不是有效的 JSON 文件，请检查文件是否完整'); }
    const restored = checkedSheet(parsed);
    if (dirty && !window.confirm('用载入的交班单替换当前编辑的记录？请先确认交班单已保存。')) return;
    sheet=restored; updateSheetFields(); dirty=false; navigate(true); $('notice').textContent='已载入交班单';
  } catch (err) { if (version === importVersion) $('notice').textContent=err.message; }
  finally { if (version === importVersion) event.target.value=''; }
};
window.addEventListener('beforeunload',e=>{if(dirty){e.preventDefault();e.returnValue='';}});
window.addEventListener('hashchange',()=>navigate()); navigate();
