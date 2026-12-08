'use strict';
const assert = require('node:assert/strict');
const {readFileSync} = require('node:fs');
const path = require('node:path');
const {test} = require('node:test');
const {pathToFileURL} = require('node:url');
const {chromium} = require('playwright');

test('canceled handoff downloads preserve edits and replacement confirmation', async t => {
  const html = path.resolve(process.env.PULSE_WORKBENCH_HTML);
  const browser = await chromium.launch({
    executablePath: process.env.PULSE_CHROME_EXE,
    downloadsPath: path.dirname(html),
    headless: true,
  });
  t.after(() => browser.close());
  const context = await browser.newContext({acceptDownloads: true, offline: true});
  const errors = [];
  context.on('page', page => page.on('pageerror', error => errors.push(error.message)));
  const page = await context.newPage();
  page.setDefaultTimeout(6000);
  const url = pathToFileURL(html).href;
  await page.goto(url);
  const card = page.locator('#points .point').first();
  const id = await card.getAttribute('id');
  await page.locator('#shift').fill('夜班 · 现场人员');
  await page.locator('#asset').fill('motor-01');
  await card.locator('select').selectOption('需跟进');
  await card.locator('textarea').fill('轴承异响，待复核');
  const guarded = target => target.evaluate(() => {
    const event = new Event('beforeunload', {cancelable: true});
    window.dispatchEvent(event);
    return event.defaultPrevented;
  });
  assert.equal(await guarded(page), true);

  const cdp = await context.newCDPSession(page);
  const {targetInfo} = await cdp.send('Target.getTargetInfo');
  assert.ok(targetInfo.browserContextId);
  await cdp.send('Browser.setDownloadBehavior', {behavior: 'deny', browserContextId: targetInfo.browserContextId});
  let downloading = page.waitForEvent('download');
  await page.locator('#export').click();
  assert.equal(await (await downloading).failure(), 'canceled');
  assert.equal(await guarded(page), true, 'canceled download removed the unsaved-record guard');

  let dialogEvent = page.waitForEvent('dialog');
  const navigation = page.reload().then(() => true, () => false);
  let dialog = await dialogEvent;
  assert.equal(dialog.type(), 'beforeunload');
  await dialog.dismiss();
  assert.equal(await navigation, false);
  assert.equal(await card.locator('textarea').inputValue(), '轴承异响，待复核');

  const previous = {
    name: 'previous-shift.json', mimeType: 'application/json',
    buffer: Buffer.from(JSON.stringify({version: 1, shift: '旧交班单', asset: 'motor-old', entries: {}})),
  };
  dialogEvent = page.waitForEvent('dialog');
  await page.locator('#import').setInputFiles(previous);
  dialog = await dialogEvent;
  assert.equal(dialog.type(), 'confirm');
  await dialog.dismiss();
  await page.waitForFunction(() => document.getElementById('import').value === '');
  assert.equal(await page.locator('#shift').inputValue(), '夜班 · 现场人员');
  assert.equal(await card.locator('textarea').inputValue(), '轴承异响，待复核');
  assert.equal(await guarded(page), true);

  await cdp.send('Browser.setDownloadBehavior', {
    behavior: 'allowAndName', browserContextId: targetInfo.browserContextId, downloadPath: path.dirname(html),
  });
  downloading = page.waitForEvent('download');
  await page.locator('#export').click();
  const saved = await downloading;
  assert.equal(await saved.failure(), null);
  const chunks = [];
  for await (const chunk of await saved.createReadStream()) chunks.push(chunk);
  const sheet = JSON.parse(Buffer.concat(chunks).toString('utf8'));
  assert.deepEqual(sheet, {
    version: 1, shift: '夜班 · 现场人员', asset: 'motor-01',
    entries: {[id]: {status: '需跟进', note: '轴承异响，待复核'}},
  });
  assert.equal(await guarded(page), true, 'requesting a download cannot confirm that the file was saved');

  const restored = await context.newPage();
  restored.setDefaultTimeout(6000);
  await restored.goto(url);
  await restored.locator('#import').setInputFiles(await saved.path());
  await restored.getByText('已载入交班单', {exact: true}).waitFor();
  assert.equal(await restored.locator('#shift').inputValue(), sheet.shift);
  assert.equal(await restored.locator('#asset').inputValue(), sheet.asset);
  assert.equal(await restored.locator('#points select').first().inputValue(), sheet.entries[id].status);
  assert.equal(await restored.locator('#points textarea').first().inputValue(), sheet.entries[id].note);
  assert.equal(await guarded(restored), false);

  dialogEvent = page.waitForEvent('dialog');
  await page.locator('#import').setInputFiles(previous);
  dialog = await dialogEvent;
  assert.equal(dialog.type(), 'confirm');
  await dialog.accept();
  await page.getByText('已载入交班单', {exact: true}).waitFor();
  assert.equal(await page.locator('#shift').inputValue(), '旧交班单');
  assert.equal(await card.locator('textarea').inputValue(), '');
  assert.equal(await guarded(page), false);
  assert.deepEqual(errors, []);
});

test('damaged UTF-8 handoffs cannot replace current records', async t => {
  const html = path.resolve(process.env.PULSE_WORKBENCH_HTML);
  const browser = await chromium.launch({executablePath: process.env.PULSE_CHROME_EXE, headless: true});
  t.after(() => browser.close());
  const context = await browser.newContext({offline: true});
  const page = await context.newPage();
  const errors = [], dialogs = [];
  page.on('pageerror', error => errors.push(error.message));
  page.on('dialog', async dialog => { dialogs.push(dialog.type()); await dialog.dismiss(); });
  page.setDefaultTimeout(6000);
  await page.goto(pathToFileURL(html).href);
  const card = page.locator('#points .point').first();
  const id = await card.getAttribute('id');
  await page.locator('#shift').fill('现场班次');
  await page.locator('#asset').fill('motor-01');
  await card.locator('select').selectOption('需跟进');
  await card.locator('textarea').fill('现场记录，等待复核');
  const source = {version: 1, shift: '夜班 · 张工 🛠', asset: 'motor-�', entries: {[id]: {status: '无法核实', note: '保留显式替代字符 � 和中文记录'}}};
  for (const field of ['asset', 'note']) {
    const incoming = JSON.parse(JSON.stringify(source));
    if (field === 'asset') incoming.asset = 'BAD_UTF8';
    else incoming.entries[id].note = 'BAD_UTF8';
    const bytes = Buffer.from(JSON.stringify(incoming));
    const marker = Buffer.from('BAD_UTF8');
    const offset = bytes.indexOf(marker);
    assert.ok(offset >= 0);
    const damaged = Buffer.concat([bytes.subarray(0, offset), Buffer.from(field === 'asset' ? [0xff] : [0xe4, 0xb8]), bytes.subarray(offset + marker.length)]);
    await page.locator('#import').setInputFiles({name: 'damaged-' + field + '.json', mimeType: 'application/json', buffer: damaged});
    await page.waitForFunction(() => document.getElementById('import').value === '');
    assert.deepEqual(dialogs, [], 'damaged bytes reached the record replacement confirmation');
    assert.equal(await page.locator('#notice').textContent(), '交班单不是有效的 UTF-8 文件');
    assert.equal(await page.locator('#shift').inputValue(), '现场班次');
    assert.equal(await page.locator('#asset').inputValue(), 'motor-01');
    assert.equal(await card.locator('select').inputValue(), '需跟进');
    assert.equal(await card.locator('textarea').inputValue(), '现场记录，等待复核');
    assert.equal(await page.locator('#handoff-summary-count').textContent(), '已填写 1 项 · 涉及 1 条路线 · 需跟进或复核 1 项');
    assert.equal(await page.evaluate(() => {
      const event = new Event('beforeunload', {cancelable: true});
      window.dispatchEvent(event); return event.defaultPrevented;
    }), true);
  }
  page.removeAllListeners('dialog');
  const confirming = page.waitForEvent('dialog');
  await page.locator('#import').setInputFiles({
    name: 'valid-utf8-bom.json', mimeType: 'application/json',
    buffer: Buffer.concat([Buffer.from([0xef, 0xbb, 0xbf]), Buffer.from(JSON.stringify(source))]),
  });
  const dialog = await confirming;
  assert.equal(dialog.type(), 'confirm');
  await dialog.accept();
  await page.getByText('已载入交班单', {exact: true}).waitFor();
  assert.equal(await page.locator('#shift').inputValue(), source.shift);
  assert.equal(await page.locator('#asset').inputValue(), source.asset);
  assert.equal(await card.locator('select').inputValue(), source.entries[id].status);
  assert.equal(await card.locator('textarea').inputValue(), source.entries[id].note);
  assert.equal(await page.locator('.summary-note').textContent(), source.entries[id].note);
  assert.deepEqual(errors, []);
});

test('invalid handoffs identify the bad field without replacing any current record', async t => {
  const html = path.resolve(process.env.PULSE_WORKBENCH_HTML);
  const browser = await chromium.launch({executablePath: process.env.PULSE_CHROME_EXE, headless: true});
  t.after(() => browser.close());
  const page = await browser.newPage({offline: true, acceptDownloads: true});
  const errors = [], dialogs = [];
  page.on('pageerror', error => errors.push(error.message));
  page.on('dialog', async dialog => { dialogs.push(dialog.type()); await dialog.dismiss(); });
  page.setDefaultTimeout(6000);
  await page.goto(pathToFileURL(html).href);
  const [first, second] = JSON.parse(await page.locator('#dataset').textContent()).routes[0].points;
  const card = page.locator(`#points [id="${first.id}"]`);
  await page.locator('#shift').fill('现场班次');
  await page.locator('#asset').fill('motor-01');
  await card.locator('select').selectOption('需跟进');
  await card.locator('textarea').fill('现场备注保留');
  const base = {version: 1, shift: '拟载入班次', asset: 'pump-02', entries: {[first.id]: {status: '正常', note: '不得部分覆盖'}}};
  const badEntry = entry => ({...base, entries: {...base.entries, [second.id]: entry}});
  const unknown = '<img src=x onerror=alert(1)>/' + 'x'.repeat(200);
  const cases = [
    ['{"version":1', '交班单不是有效的 JSON 文件，请检查文件是否完整'],
    [JSON.stringify([]), '交班单格式错误：顶层需要 JSON 对象'],
    [JSON.stringify({...base, version: 2}), '交班单版本不支持：请使用 version 1 的交班单'],
    [JSON.stringify({...base, shift: null}), '交班单 shift（班次 / 人员）需要文本'],
    [JSON.stringify({...base, asset: 'a'.repeat(161)}), '交班单 asset（现场 / 设备标识）超过 160 字符限制'],
    [JSON.stringify({...base, entries: []}), '交班单 entries（检查记录）需要 JSON 对象'],
    [JSON.stringify(badEntry(null)), `检查点 ${second.id}：记录需要 JSON 对象`],
    [JSON.stringify(badEntry({status: '已完成', note: ''})), `检查点 ${second.id}：检查结果 status 无效`],
    [JSON.stringify(badEntry({status: '正常', note: 0})), `检查点 ${second.id}：现场记录 note 需要文本`],
    [JSON.stringify(badEntry({status: '正常', note: '证'.repeat(4001)})), `检查点 ${second.id}：现场记录 note 超过 4000 字符限制`],
    [JSON.stringify({...base, entries: {...base.entries, [unknown]: {status: '正常', note: ''}}}), `交班单含未知检查点：${unknown.slice(0, 80)}…；请核对工作台版本`],
  ];
  for (const [content, message] of cases) {
    await page.locator('#import').setInputFiles({name: 'invalid-handoff.json', mimeType: 'application/json', buffer: Buffer.from(content)});
    await page.waitForFunction(() => document.getElementById('import').value === '');
    assert.equal(await page.locator('#notice').textContent(), message);
    assert.equal(await page.locator('#shift').inputValue(), '现场班次');
    assert.equal(await page.locator('#asset').inputValue(), 'motor-01');
    assert.equal(await card.locator('select').inputValue(), '需跟进');
    assert.equal(await card.locator('textarea').inputValue(), '现场备注保留');
    assert.equal(await page.locator('.summary-note').textContent(), '现场备注保留');
  }
  assert.deepEqual(dialogs, [], 'invalid content reached replacement confirmation');
  assert.equal(await page.locator('#notice img, #notice script').count(), 0);
  await page.setViewportSize({width: 390, height: 844});
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true, 'long error expanded the phone layout');
  assert.equal(await page.evaluate(() => {
    const event = new Event('beforeunload', {cancelable: true});
    window.dispatchEvent(event); return event.defaultPrevented;
  }), true);
  const downloading = page.waitForEvent('download');
  await page.locator('#export').click();
  const download = await downloading;
  assert.equal(await download.failure(), null);
  const chunks = [];
  for await (const chunk of await download.createReadStream()) chunks.push(chunk);
  assert.deepEqual(JSON.parse(Buffer.concat(chunks).toString('utf8')), {
    version: 1, shift: '现场班次', asset: 'motor-01', entries: {[first.id]: {status: '需跟进', note: '现场备注保留'}},
  });
  page.removeAllListeners('dialog');
  const valid = {...base, shift: '班'.repeat(160), asset: '设'.repeat(160), entries: {[first.id]: {status: '正常', note: '证'.repeat(4000)}}};
  const confirming = page.waitForEvent('dialog');
  await page.locator('#import').setInputFiles({name: 'valid-handoff.json', mimeType: 'application/json', buffer: Buffer.from(JSON.stringify(valid))});
  const dialog = await confirming;
  assert.equal(dialog.type(), 'confirm');
  await dialog.accept();
  await page.getByText('已载入交班单', {exact: true}).waitFor();
  assert.equal(await page.locator('#shift').inputValue(), valid.shift);
  assert.equal(await page.locator('#asset').inputValue(), valid.asset);
  assert.equal(await card.locator('textarea').inputValue(), valid.entries[first.id].note);
  assert.deepEqual(errors, []);
});

test('printed handoffs preserve complete shift and asset fields', async t => {
  const html = path.resolve(process.env.PULSE_WORKBENCH_HTML);
  const browser = await chromium.launch({executablePath: process.env.PULSE_CHROME_EXE, headless: true});
  t.after(() => browser.close());
  const context = await browser.newContext({offline: true, acceptDownloads: true});
  const errors = [];
  context.on('page', page => page.on('pageerror', error => errors.push(error.message)));
  const page = await context.newPage();
  page.setDefaultTimeout(6000);
  await page.setViewportSize({width: 794, height: 1123});
  await page.goto(pathToFileURL(html).href);
  const values = {
    shift: '日班 · ' + '工段人员'.repeat(25) + ' · 末尾负责人张工',
    asset: 'PUMP-'.repeat(27) + '<末尾设备 P-42>',
  };
  for (const [key, value] of Object.entries(values)) {
    assert.ok(value.length <= 160);
    await page.locator('#' + key).fill(value);
  }
  const checkPrint = async expected => {
    await page.emulateMedia({media: 'print'});
    await page.pdf({format: 'A4'});
    for (const [key, value] of Object.entries(expected)) {
      const input = page.locator('#' + key);
      assert.equal(await input.isVisible(), false, 'print must not clip text inside an editor');
      const label = input.locator('..');
      assert.ok((await label.innerText()).includes(value), 'print lost part of ' + key);
      assert.ok(await label.evaluate(node => {
        const bounds = node.getBoundingClientRect();
        return node.scrollWidth <= node.clientWidth && bounds.right <= document.documentElement.clientWidth;
      }), 'printed ' + key + ' overflowed its column');
    }
    assert.equal(await page.locator('.sheet img, .sheet script').count(), 0);
    await page.emulateMedia({media: 'screen'});
    for (const [key, value] of Object.entries(expected)) {
      assert.equal(await page.locator('#' + key).inputValue(), value);
      assert.equal(await page.locator('#' + key).isVisible(), true);
      assert.equal((await page.locator('#' + key).locator('..').innerText()).includes(value), false,
        'print-only text leaked into the screen layout');
    }
  };
  await checkPrint(values);
  const imported = {version: 1, shift: values.shift.replace('日班', '夜班'), asset: values.asset.replace('P-42', 'P-43'), entries: {}};
  const confirming = page.waitForEvent('dialog');
  await page.locator('#import').setInputFiles({
    name: 'long-fields.json', mimeType: 'application/json', buffer: Buffer.from(JSON.stringify(imported)),
  });
  const dialog = await confirming;
  assert.equal(dialog.type(), 'confirm');
  await dialog.accept();
  await page.getByText('已载入交班单', {exact: true}).waitFor();
  await checkPrint({shift: imported.shift, asset: imported.asset});
  await page.locator('#asset').fill('P-44');
  await checkPrint({shift: imported.shift, asset: 'P-44'});

  const multiline = {version: 1, shift: '日班 · 张工\n夜班 · 刘工', asset: 'motor-01\npump-02', entries: {}};
  const replacing = page.waitForEvent('dialog');
  await page.locator('#import').setInputFiles({name: 'multiline-fields.json', mimeType: 'application/json', buffer: Buffer.from(JSON.stringify(multiline))});
  const replacement = await replacing;
  assert.equal(replacement.type(), 'confirm');
  await replacement.accept();
  await page.waitForFunction(() => document.getElementById('import').value === '');
  await checkPrint({shift: multiline.shift, asset: multiline.asset});
  await page.locator('#asset').focus();
  await page.locator('#asset').press('End');
  await page.locator('#asset').press('Enter');
  await page.keyboard.insertText('fan-03');
  multiline.asset += '\nfan-03';
  assert.equal(await page.locator('#asset').inputValue(), multiline.asset);
  assert.equal(await page.locator('#asset').evaluate(input => input === document.activeElement), true);
  await checkPrint({shift: multiline.shift, asset: multiline.asset});
  const downloading = page.waitForEvent('download');
  await page.locator('#export').click();
  const download = await downloading;
  assert.equal(await download.failure(), null);
  const chunks = [];
  for await (const chunk of await download.createReadStream()) chunks.push(chunk);
  assert.deepEqual(JSON.parse(Buffer.concat(chunks).toString('utf8')), multiline);
  for (const key of ['shift', 'asset']) assert.equal(await page.locator('#' + key).getAttribute('maxlength'), '160');

  const card = page.locator('#points .point').first();
  const note = '工单标识\nPM-' + 'ABC0123456789'.repeat(20) + '-END-004\n末尾责任人：夜班刘工';
  await card.locator('textarea').fill(note);
  await page.emulateMedia({media: 'print'});
  const printedNote = card.locator('.print-note');
  assert.equal(await printedNote.textContent(), note);
  assert.ok(await printedNote.evaluate(node => node.scrollWidth <= node.clientWidth), 'printed note overflowed its column');
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth), 'long note widened the printed page');
  await page.pdf({format: 'A4'});
  await page.emulateMedia({media: 'screen'});
  assert.equal(await card.locator('textarea').inputValue(), note);
  assert.equal(await printedNote.isVisible(), false);
  const noteDownloading = page.waitForEvent('download');
  await page.locator('#export').click();
  const noteDownload = await noteDownloading;
  assert.equal(await noteDownload.failure(), null);
  const noteChunks = [];
  for await (const chunk of await noteDownload.createReadStream()) noteChunks.push(chunk);
  const id = await card.getAttribute('id');
  assert.deepEqual(JSON.parse(Buffer.concat(noteChunks).toString('utf8')), {
    ...multiline, entries: {[id]: {status: '待检查', note}},
  });
  assert.deepEqual(errors, []);
});

test('only the latest selected handoff may update records or import status', async t => {
  const html = path.resolve(process.env.PULSE_WORKBENCH_HTML);
  const browser = await chromium.launch({executablePath: process.env.PULSE_CHROME_EXE, headless: true});
  t.after(() => browser.close());
  const context = await browser.newContext({offline: true});
  const errors = [];
  context.on('page', page => page.on('pageerror', error => errors.push(error.message)));
  for (const order of ['new-first', 'old-first', 'old-error', 'new-error']) {
    await t.test(order, async () => {
      const page = await context.newPage();
      page.setDefaultTimeout(6000);
      await page.addInitScript(() => {
        const read = File.prototype.arrayBuffer;
        window.releaseImport = {};
        File.prototype.arrayBuffer = function () {
          return new Promise((resolve, reject) => {
            window.releaseImport[this.name] = async fail => {
              if (fail) reject(Error('读取失败：' + this.name));
              else resolve(await read.call(this));
            };
          });
        };
      });
      await page.goto(pathToFileURL(html).href);
      await page.evaluate(() => {
        const input = document.getElementById('import');
        const handle = input.onchange;
        window.importCompletions = [];
        input.onchange = event => {
          const name = event.target.files[0].name;
          return handle(event).finally(() => window.importCompletions.push(name));
        };
      });
      const card = page.locator('#points .point').first();
      const id = await card.getAttribute('id');
      const file = (name, shift) => ({
        name, mimeType: 'application/json',
        buffer: Buffer.from(JSON.stringify({
          version: 1, shift, asset: shift,
          entries: {[id]: {status: '需跟进', note: shift}},
        })),
      });
      const dialogs = [];
      page.on('dialog', async dialog => { dialogs.push(dialog.type()); await dialog.dismiss(); });
      if (order === 'new-error') {
        await page.locator('#shift').fill('现场编辑');
        await card.locator('textarea').fill('现场备注');
      }
      await page.locator('#import').setInputFiles(file('old.json', '旧班次'));
      await page.waitForFunction(() => Boolean(window.releaseImport['old.json']));
      await page.locator('#import').setInputFiles(file('new.json', '新班次'));
      await page.waitForFunction(() => Boolean(window.releaseImport['new.json']));
      const release = async (name, fail = false) => {
        await page.evaluate(({name, fail}) => window.releaseImport[name](fail), {name, fail});
        await page.waitForFunction(name => window.importCompletions.includes(name), name);
      };
      if (order === 'old-first') {
        await release('old.json');
        assert.equal(await page.locator('#shift').inputValue(), '');
        assert.equal(await page.locator('#import').evaluate(input => input.files[0]?.name), 'new.json');
        assert.equal(await page.locator('#notice').textContent(), '');
        await release('new.json');
      } else {
        await release('new.json', order === 'new-error');
        await release('old.json', order === 'old-error');
      }
      assert.equal(await page.locator('#shift').inputValue(), order === 'new-error' ? '现场编辑' : '新班次');
      assert.equal(await card.locator('textarea').inputValue(), order === 'new-error' ? '现场备注' : '新班次');
      assert.equal(await page.locator('#notice').textContent(), order === 'new-error' ? '读取失败：new.json' : '已载入交班单');
      assert.equal(await page.locator('#import').inputValue(), '');
      assert.deepEqual(dialogs, [], 'superseded files must not ask to replace current edits');
      await page.close();
    });
  }
  assert.deepEqual(errors, []);
});

test('handoff overview gathers records across routes and prints the selected scope', async t => {
  const html = path.resolve(process.env.PULSE_WORKBENCH_HTML);
  const browser = await chromium.launch({executablePath: process.env.PULSE_CHROME_EXE, headless: true});
  t.after(() => browser.close());
  const context = await browser.newContext({offline: true, acceptDownloads: true});
  const errors = [];
  context.on('page', page => page.on('pageerror', error => errors.push(error.message)));
  const page = await context.newPage();
  page.setDefaultTimeout(6000);
  const url = pathToFileURL(html).href;
  await page.goto(url);
  const [first, second] = JSON.parse(await page.locator('#dataset').textContent()).routes;
  const point = id => page.locator(`#points [id="${id}"]`);
  const summary = page.locator('#handoff-summary');
  await page.locator('#review-handoff').click();
  assert.equal(await summary.getAttribute('open'), '');
  assert.ok((await summary.innerText()).includes('暂无已填写记录'));
  assert.equal(await page.locator('#print-handoff').isDisabled(), true);
  await page.locator('#shift').fill('晚班 · 陈工');
  await page.locator('#asset').fill('东区 · motor-01 / pump-02');
  await point(first.points[0].id).locator('select').selectOption('正常');
  const noteOnly = '第一行\n<script>不会执行</script> & 待补充观察';
  await point(first.points[1].id).locator('textarea').fill(noteOnly);
  await point(first.points[2].id).locator('select').selectOption('需跟进');
  await point(first.points[2].id).locator('textarea').fill('旧记录，待清除');
  await page.locator('#search').fill('没有匹配的设备关键词');
  assert.equal(await summary.locator('.summary-entry').count(), 3, 'route search hid recorded results');
  await page.locator('#search').fill('');
  await page.locator('#routes').getByRole('button', {name: second.title, exact: true}).click();
  await point(second.points[0].id).locator('select').selectOption('无法核实');
  await point(second.points[0].id).locator('textarea').fill('设备运行中\n下班复测');
  assert.equal(await page.locator('#handoff-summary-count').textContent(), '已填写 4 项 · 涉及 2 条路线 · 需跟进或复核 2 项');
  assert.deepEqual(await summary.locator('h3').allTextContents(), [first.title, second.title]);
  assert.deepEqual(await summary.locator('.summary-status').allTextContents(), ['正常', '待检查', '需跟进', '无法核实']);
  assert.deepEqual(await summary.locator('.summary-note').allTextContents(), ['未填写备注', noteOnly, '旧记录，待清除', '设备运行中\n下班复测']);
  assert.equal(await summary.locator('script').count(), 0);
  const stableRow = await summary.locator('.summary-entry').first().elementHandle();
  const stableFollowup = await page.locator('#followup-list a').first().elementHandle();
  const stablePending = await page.locator('#pending-list a').first().elementHandle();
  const liveNote = point(second.points[0].id).locator('textarea');
  for (const value of ['更新备注\n<script>保留原文</script>', '', '设备运行中\n下班复测']) {
    await liveNote.fill(value);
    assert.equal(await summary.locator('.summary-note').last().textContent(), value || '未填写备注');
    assert.equal(await stableRow.evaluate(node => node.isConnected), true, 'editing a note rebuilt unrelated summary rows');
    assert.equal(await stableFollowup.evaluate(node => node.isConnected), true, 'editing a note rebuilt follow-up links');
    assert.equal(await stablePending.evaluate(node => node.isConnected), true, 'editing a note rebuilt pending links');
    assert.equal(await liveNote.evaluate(node => node === document.activeElement), true);
    assert.equal(await summary.locator('script').count(), 0);
    assert.equal(await page.locator('#handoff-summary-count').textContent(), '已填写 4 项 · 涉及 2 条路线 · 需跟进或复核 2 项');
  }
  await summary.locator(`a[href="#${first.points[2].id}"]`).click();
  await page.waitForFunction(id => location.hash === '#' + id && document.getElementById(id), first.points[2].id);
  assert.equal(await page.locator('#route-title').textContent(), first.title);
  assert.equal(await point(first.points[2].id).locator('textarea').inputValue(), '旧记录，待清除');
  await point(first.points[2].id).locator('select').selectOption('待检查');
  await point(first.points[2].id).locator('textarea').fill('');
  assert.equal(await page.locator('#handoff-summary-count').textContent(), '已填写 3 项 · 涉及 2 条路线 · 需跟进或复核 1 项');
  assert.equal(await summary.locator('.summary-entry').count(), 3);
  assert.equal(await page.locator('#followup-list li').count(), 1);
  assert.equal(await page.locator('#print-handoff').isEnabled(), true);

  // Observe the button's scope while leaving PDF generation to the real browser.
  await page.evaluate(() => { window.printCalls = []; window.print = () => window.printCalls.push(document.body.classList.contains('print-handoff')); });
  await page.locator('#print-handoff').click();
  await page.emulateMedia({media: 'print'});
  assert.equal(await summary.isVisible(), true);
  assert.equal(await page.locator('#route-workbench').isVisible(), false);
  assert.equal(await summary.locator('.summary-entry').count(), 3);
  assert.equal(await page.locator('#print-shift').innerText(), '晚班 · 陈工');
  assert.equal(await page.locator('#print-asset').innerText(), '东区 · motor-01 / pump-02');
  await page.pdf({format: 'A4'});
  assert.equal(await page.locator('body').evaluate(body => body.classList.contains('print-handoff')), false);
  await page.emulateMedia({media: 'screen'});
  await page.locator('#print').click();
  await page.emulateMedia({media: 'print'});
  assert.equal(await summary.isVisible(), false);
  assert.equal(await page.locator('#route-workbench').isVisible(), true);
  await page.pdf({format: 'A4'});
  await page.emulateMedia({media: 'screen'});
  assert.deepEqual(await page.evaluate(() => window.printCalls), [true, false]);
  const downloading = page.waitForEvent('download');
  await page.locator('#export').click();
  const download = await downloading;
  assert.equal(await download.failure(), null);
  const chunks = [];
  for await (const chunk of await download.createReadStream()) chunks.push(chunk);
  const saved = JSON.parse(Buffer.concat(chunks).toString('utf8'));
  assert.deepEqual(saved, {
    version: 1, shift: '晚班 · 陈工', asset: '东区 · motor-01 / pump-02', entries: {
      [first.points[0].id]: {status: '正常', note: ''},
      [first.points[1].id]: {status: '待检查', note: noteOnly},
      [second.points[0].id]: {status: '无法核实', note: '设备运行中\n下班复测'},
    },
  });
  assert.equal(await page.evaluate(() => {
    const event = new Event('beforeunload', {cancelable: true});
    window.dispatchEvent(event); return event.defaultPrevented;
  }), true, 'printing removed unsaved edit protection');
  saved.entries[first.points[3].id] = {status: '待检查', note: ''};
  const restored = await context.newPage();
  restored.setDefaultTimeout(6000);
  await restored.goto(url);
  await restored.locator('#import').setInputFiles({name: 'existing-v1.json', mimeType: 'application/json', buffer: Buffer.from(JSON.stringify(saved))});
  await restored.getByText('已载入交班单', {exact: true}).waitFor();
  await restored.locator('#review-handoff').click();
  assert.equal(await restored.locator('#handoff-summary-count').textContent(), '已填写 3 项 · 涉及 2 条路线 · 需跟进或复核 1 项');
  assert.deepEqual(await restored.locator('#handoff-summary-list').locator('.summary-note').allTextContents(), ['未填写备注', noteOnly, '设备运行中\n下班复测']);
  await restored.setViewportSize({width: 390, height: 844});
  assert.equal(await restored.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), true, 'overview overflowed on a phone screen');
  assert.deepEqual(errors, []);
});

test('handoff follow-up filtering prints the selected records and exports the whole sheet', async t => {
  const browser = await chromium.launch({executablePath: process.env.PULSE_CHROME_EXE, headless: true});
  t.after(() => browser.close());
  const context = await browser.newContext({offline: true, acceptDownloads: true});
  const page = await context.newPage();
  page.setDefaultTimeout(6000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  await page.goto(pathToFileURL(path.resolve(process.env.PULSE_WORKBENCH_HTML)).href);
  const [first, second] = JSON.parse(await page.locator('#dataset').textContent()).routes;
  const sheet = {version: 1, shift: '接班 · 张工', asset: 'motor-01 / pump-02', entries: {
    [first.points[0].id]: {status: '正常', note: '正常项保留'},
    [first.points[1].id]: {status: '待检查', note: '仅备注保留'},
    [first.points[2].id]: {status: '需跟进', note: 'PM-004 轴承异响'},
    [second.points[0].id]: {status: '无法核实', note: '停机后复测\n<script>仅为文本</script>'},
  }};
  const upload = () => page.locator('#import').setInputFiles({name: 'handoff.json', mimeType: 'application/json', buffer: Buffer.from(JSON.stringify(sheet))});
  await upload();
  await page.getByText('已载入交班单', {exact: true}).waitFor();
  await page.locator('#review-handoff').click();
  const filter = page.getByRole('checkbox', {name: '只看需跟进或复核', exact: true});
  const summary = page.locator('#handoff-summary-list');
  const count = page.locator('#handoff-summary-count');
  const guarded = () => page.evaluate(() => {
    const event = new Event('beforeunload', {cancelable: true});
    window.dispatchEvent(event); return event.defaultPrevented;
  });
  assert.equal(await filter.isChecked(), false);
  assert.equal(await summary.locator('.summary-entry').count(), 4);
  await filter.focus();
  await page.keyboard.press('Space');
  assert.equal(await filter.isChecked(), true);
  assert.deepEqual(await summary.locator('.summary-status').allTextContents(), ['需跟进', '无法核实']);
  assert.deepEqual(await summary.locator('.summary-note').allTextContents(), [sheet.entries[first.points[2].id].note, sheet.entries[second.points[0].id].note]);
  assert.equal(await count.textContent(), '仅显示需跟进或复核 2 项 · 涉及 2 条路线');
  assert.equal(await page.locator('#followup-list li').count(), 2);
  assert.equal(await summary.locator('script').count(), 0);
  assert.equal(await guarded(), false, 'changing the summary filter marked records as modified');
  await page.locator('#search').fill('没有匹配的设备');
  assert.equal(await summary.locator('.summary-entry').count(), 2);
  const stableSummary = await summary.locator('.summary-entry').first().elementHandle();
  sheet.entries[first.points[0].id].note = '正常项修改仍保留';
  await page.locator(`#points [id="${first.points[0].id}"] textarea`).fill(sheet.entries[first.points[0].id].note);
  assert.equal(await stableSummary.evaluate(node => node.isConnected), true, 'editing a hidden normal note rebuilt the filtered overview');
  const status = page.locator(`#points [id="${first.points[2].id}"] select`);
  await status.selectOption('正常');
  assert.deepEqual(await summary.locator('.summary-status').allTextContents(), ['无法核实']);
  assert.equal(await count.textContent(), '仅显示需跟进或复核 1 项 · 涉及 1 条路线');
  await status.selectOption('需跟进');
  await page.evaluate(() => { window.print = () => {}; });
  await page.locator('#print-handoff').click();
  await page.emulateMedia({media: 'print'});
  assert.equal(await filter.isVisible(), false);
  assert.equal(await count.innerText(), '仅显示需跟进或复核 2 项 · 涉及 2 条路线');
  assert.deepEqual(await summary.locator('.summary-status').allTextContents(), ['需跟进', '无法核实']);
  assert.equal(await summary.getByText('正常项修改仍保留', {exact: true}).count(), 0);
  await page.emulateMedia({media: 'screen'});
  await page.evaluate(() => window.dispatchEvent(new Event('afterprint')));
  const downloading = page.waitForEvent('download');
  await page.locator('#export').click();
  const chunks = [];
  for await (const chunk of await (await downloading).createReadStream()) chunks.push(chunk);
  assert.deepEqual(JSON.parse(Buffer.concat(chunks).toString('utf8')), sheet);
  assert.equal(await guarded(), true, 'filtering or printing removed edit protection');
  sheet.entries[first.points[2].id].status = '正常';
  sheet.entries[second.points[0].id].status = '正常';
  page.once('dialog', dialog => dialog.accept());
  await upload();
  await page.waitForFunction(() => document.getElementById('import').value === '');
  assert.equal(await filter.isChecked(), true, 'import discarded the current summary filter');
  assert.equal(await summary.locator('.summary-entry').count(), 0);
  assert.match(await summary.innerText(), /没有需跟进或复核.*取消筛选/);
  assert.equal(await page.locator('#print-handoff').isDisabled(), true);
  assert.equal(await page.locator('#followup-list li').count(), 0);
  await filter.uncheck();
  assert.equal(await summary.locator('.summary-entry').count(), 4);
  assert.equal(await page.locator('#print-handoff').isEnabled(), true);
  assert.equal(await guarded(), false);
  await page.setViewportSize({width: 390, height: 844});
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
  assert.deepEqual(errors, []);
});

test('record searches follow edited and imported notes across routes', async t => {
  const html = path.resolve(process.env.PULSE_WORKBENCH_HTML);
  const browser = await chromium.launch({executablePath: process.env.PULSE_CHROME_EXE, headless: true});
  t.after(() => browser.close());
  const context = await browser.newContext({offline: true, acceptDownloads: true});
  const page = await context.newPage();
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  page.setDefaultTimeout(6000);
  await page.goto(pathToFileURL(html).href);
  const [first, second] = JSON.parse(await page.locator('#dataset').textContent()).routes;
  const point = id => page.locator(`#points [id="${id}"]`);
  const firstLabel = `${first.title} · ${first.points[0].title}`;
  const secondLabel = `${second.title} · ${second.points[0].title}`;
  await point(first.points[0].id).locator('textarea').fill('工单 PM-20261205-003，夜班复测。');
  await page.locator('#routes').getByRole('button', {name: second.title, exact: true}).click();
  await point(second.points[0].id).locator('select').selectOption('需跟进');
  await point(second.points[0].id).locator('textarea').fill('复核 PM-20261205-003，负责人刘工。');
  await page.locator('#search').fill('  pm-20261205-003  ');
  assert.deepEqual(await page.locator('#routes button').allTextContents(), [firstLabel, secondLabel]);
  assert.equal(await page.locator('.summary-entry').count(), 2, 'search filtered the handoff overview');
  await page.locator('#routes').getByRole('button', {name: firstLabel, exact: true}).click();
  const note = point(first.points[0].id).locator('textarea');
  assert.equal(await note.inputValue(), '工单 PM-20261205-003，夜班复测。');
  await note.fill('工单 PM-20261205-004，已转交设备班。');
  assert.deepEqual(await page.locator('#routes button').allTextContents(), [secondLabel]);
  assert.equal(await note.evaluate(input => input === document.activeElement), true, 'updating results lost the editor focus');
  await note.fill('工单 pm-20261205-003 <复测> & 刘工。');
  assert.deepEqual(await page.locator('#routes button').allTextContents(), [firstLabel, secondLabel]);
  await page.locator('#search').fill('<复测> & 刘工');
  assert.deepEqual(await page.locator('#routes button').allTextContents(), [firstLabel]);
  await page.locator('#search').fill('PM-20261205-003');
  await note.fill('');
  assert.deepEqual(await page.locator('#routes button').allTextContents(), [secondLabel]);

  const imported = {
    version: 1, shift: '夜班', asset: 'motor-01 / pump-02', entries: {
      [first.points[0].id]: {status: '待检查', note: '工单 PM-20261205-003，导入后继续检查。'},
      [second.points[0].id]: {status: '正常', note: '已完成复测。'},
    },
  };
  const confirming = page.waitForEvent('dialog');
  await page.locator('#import').setInputFiles({name: 'record-search.json', mimeType: 'application/json', buffer: Buffer.from(JSON.stringify(imported))});
  const dialog = await confirming;
  assert.equal(dialog.type(), 'confirm');
  await dialog.accept();
  await page.getByText('已载入交班单', {exact: true}).waitFor();
  assert.equal(await page.locator('#search').inputValue(), 'PM-20261205-003');
  assert.deepEqual(await page.locator('#routes button').allTextContents(), [firstLabel]);
  assert.equal(await note.inputValue(), imported.entries[first.points[0].id].note);
  assert.equal(await page.locator('.summary-entry').count(), 2);
  const downloading = page.waitForEvent('download');
  await page.locator('#export').click();
  const download = await downloading;
  assert.equal(await download.failure(), null);
  const chunks = [];
  for await (const chunk of await download.createReadStream()) chunks.push(chunk);
  assert.deepEqual(JSON.parse(Buffer.concat(chunks).toString('utf8')), imported, 'search excluded records from export');
  await page.locator('#search').fill('没有对应的工单');
  assert.equal(await page.locator('#routes button').count(), 0);
  await page.locator('#search').fill('');
  assert.equal(await page.locator('#routes button').count(), JSON.parse(await page.locator('#dataset').textContent()).routes.length);
  assert.equal(await page.evaluate(() => {
    const event = new Event('beforeunload', {cancelable: true});
    window.dispatchEvent(event); return event.defaultPrevented;
  }), false, 'searching marked imported records as modified');
  assert.deepEqual(errors, []);
});

test('route navigation brings the selected workbench into view below a long overview', async t => {
  const html = path.resolve(process.env.PULSE_WORKBENCH_HTML);
  const browser = await chromium.launch({executablePath: process.env.PULSE_CHROME_EXE, headless: true});
  t.after(() => browser.close());
  const context = await browser.newContext({offline: true});
  const page = await context.newPage();
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  page.setDefaultTimeout(6000);
  await page.setViewportSize({width: 1366, height: 900});
  await page.goto(pathToFileURL(html).href);
  assert.equal(await page.evaluate(() => scrollY), 0, 'opening a blank workbench skipped the shift fields');
  const [first, second] = JSON.parse(await page.locator('#dataset').textContent()).routes;
  const entries = Object.fromEntries([first, second].flatMap(route => route.points.map(point => [point.id, {
    status: '需跟进', note: '工单 PM-20261205-004\n设备运行中，接班后复测。\n复测结果填写后交班。',
  }])));
  await page.locator('#import').setInputFiles({
    name: 'recorded-routes.json', mimeType: 'application/json',
    buffer: Buffer.from(JSON.stringify({version: 1, shift: '夜班', asset: '东区动力站', entries})),
  });
  await page.getByText('已载入交班单', {exact: true}).waitFor();
  await page.locator('#review-handoff').click();
  const inView = async selector => {
    const bounds = await page.locator(selector).evaluate(node => ({top: node.getBoundingClientRect().top, height: innerHeight}));
    assert.ok(bounds.top >= 0 && bounds.top < bounds.height / 2, `${selector} remained outside the usable viewport: ${JSON.stringify(bounds)}`);
  };
  const choose = async route => {
    await page.locator('#routes').getByRole('button', {name: route.title, exact: true}).click();
    await page.waitForFunction(({id, title}) => location.hash === '#' + id && document.getElementById('route-title').textContent === title, {id: route.id, title: route.title});
    await inView('#route-workbench');
  };
  await choose(second);
  assert.equal(await page.locator('#handoff-summary').getAttribute('open'), '');
  const historyLength = await page.evaluate(() => history.length);
  await page.locator('#review-handoff').click();
  await choose(second);
  assert.equal(await page.evaluate(() => history.length), historyLength, 'reselecting a route added a duplicate history entry');
  await choose(first);
  await page.goBack();
  await page.waitForFunction(({id, title}) => location.hash === '#' + id && document.getElementById('route-title').textContent === title, {id: second.id, title: second.title});
  await inView('#route-workbench');
  await page.goForward();
  await page.waitForFunction(title => document.getElementById('route-title').textContent === title, first.title);
  await inView('#route-workbench');

  await page.locator('#review-handoff').click();
  const pointId = second.points[2].id;
  await page.locator(`#handoff-summary a[href="#${pointId}"]`).click();
  await page.waitForFunction(id => location.hash === '#' + id && document.getElementById(id), pointId);
  await inView(`#points [id="${pointId}"]`);
  assert.equal(await page.locator(`#points [id="${pointId}"] textarea`).inputValue(), entries[pointId].note);
  await page.setViewportSize({width: 390, height: 844});
  await choose(first);
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
  assert.equal(await page.evaluate(() => {
    const event = new Event('beforeunload', {cancelable: true});
    window.dispatchEvent(event); return event.defaultPrevented;
  }), false, 'navigation marked imported records as modified');
  assert.deepEqual(errors, []);
});

test('report filtering searches loaded columns and preserves truncation warnings', async t => {
  const source = readFileSync(path.resolve(process.env.PULSE_WORKBENCH_HTML), 'utf8');
  const embedded = source.match(/<script type="application\/json" id="dataset">([\s\S]*?)<\/script>/)[1];
  const catalog = JSON.parse(embedded);
  catalog.device = '全部设备';
  catalog.routes[0].report = 'observations';
  catalog.routes[1].report = 'truncated';
  const browser = await chromium.launch({executablePath: process.env.PULSE_CHROME_EXE, headless: true});
  t.after(() => browser.close());
  const context = await browser.newContext({offline: true});
  const errors = [];
  context.on('page', page => page.on('pageerror', error => errors.push(error.message)));
  const open = async (reports, device = catalog.device) => {
    const page = await context.newPage();
    page.setDefaultTimeout(6000);
    const data = JSON.stringify({...catalog, reports, device}).replaceAll('<', '\\u003c');
    await page.setContent(source.replace(embedded, () => data));
    return page;
  };
  const empty = await open({});
  assert.equal(await empty.locator('#report-search').isDisabled(), true);
  assert.equal(await empty.locator('#reports').isDisabled(), true);
  assert.equal(await empty.locator('#print-report').isDisabled(), true);
  assert.equal(await empty.locator('#report-count').textContent(), '');
  const longDevice = 'MOTOR-' + '1234567890'.repeat(5) + '12345678';
  assert.equal(Buffer.byteLength(longDevice, 'utf8'), 64);
  const scoped = await open({observations: {
    title: '设备观察', columns: ['设备', '事件'], rows: [[longDevice, 'event-1']], truncated: false,
  }}, longDevice);
  await scoped.setViewportSize({width: 390, height: 844});
  const scopeLabel = `日志范围 · ${longDevice} · 时间为 UTC`;
  assert.equal(await scoped.locator('#source').textContent(), scopeLabel);
  assert.equal(await scoped.locator('#source').evaluate(node => node.scrollWidth <= node.clientWidth), true, 'device scope escaped its text area');
  assert.equal(await scoped.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true, 'device scope widened the phone layout');
  assert.deepEqual(await scoped.locator('#table tbody td').allTextContents(), [longDevice, 'event-1']);
  assert.equal(await scoped.locator('#table').evaluate(node => node.scrollWidth > node.clientWidth && getComputedStyle(node).overflowX === 'auto'), true);
  await scoped.evaluate(() => { window.print = () => {}; });
  await scoped.locator('#print-report').click();
  await scoped.setViewportSize({width: 794, height: 1123});
  await scoped.emulateMedia({media: 'print'});
  assert.equal(await scoped.locator('#source').innerText(), scopeLabel);
  assert.equal(await scoped.locator('#source').evaluate(node => node.scrollWidth <= node.clientWidth), true);
  assert.equal(await scoped.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
  const columns = ['设备', '指标', '读数', '备注', '采样时间'];
  const timestamp = '2026-12-05T04:00:00.000000000Z';
  const page = await open({
    observations: {title: '设备观察', columns, rows: [
      ['motor-01', 'vibration', 0, 'PM-004', timestamp],
      ['PUMP-02', 'pressure', 4.8, '<script>复测</script> & 刘工', timestamp],
      ['电机三号', 'temperature', null, '待复核', timestamp],
    ], truncated: false},
    truncated: {title: '截断明细', columns, rows: Array.from({length: 500}, (_, i) => ['pump-02', 'vibration', i, 'PM-' + i, timestamp]), truncated: true},
    empty: {title: '空报表', columns, rows: [], truncated: false},
  });
  const filter = page.getByRole('searchbox', {name: '筛选当前报表'});
  const count = page.locator('#report-count');
  assert.equal(await filter.isEnabled(), true);
  assert.equal(await count.textContent(), '显示 3 / 3 条');
  await filter.fill('  MoToR-01  ');
  assert.equal(await count.textContent(), '显示 1 / 3 条');
  assert.deepEqual(await page.locator('#table tbody td').allTextContents(), ['motor-01', 'vibration', '0', 'PM-004', timestamp]);
  await filter.fill('4.8');
  assert.deepEqual(await page.locator('#table tbody td').allTextContents(), ['PUMP-02', 'pressure', '4.8', '<script>复测</script> & 刘工', timestamp]);
  await filter.fill('<script>复测</script> & 刘工');
  assert.equal(await count.textContent(), '显示 1 / 3 条');
  assert.equal(await page.locator('#table script').count(), 0);
  await filter.fill('—');
  assert.deepEqual(await page.locator('#table tbody td').allTextContents(), ['电机三号', 'temperature', '—', '待复核', timestamp]);
  await filter.fill('未载入的事件');
  assert.equal(await count.textContent(), '显示 0 / 3 条');
  assert.equal(await page.locator('#table').innerText(), '当前报表已载入的记录中没有匹配项');
  await page.locator('#reports').selectOption('empty');
  assert.equal(await count.textContent(), '显示 0 / 0 条');
  assert.equal(await page.locator('#table').innerText(), '所选范围内没有记录');
  await page.locator('#reports').selectOption('truncated');
  const warning = page.getByText('仅载入前 500 行，筛选只覆盖这些记录，可按设备重新生成报表。', {exact: true});
  assert.equal(await warning.isVisible(), true);
  assert.equal(await count.textContent(), '显示 0 / 500 条');
  await filter.fill('PM-499');
  assert.equal(await count.textContent(), '显示 1 / 500 条');
  assert.deepEqual(await page.locator('#table tbody td').allTextContents(), ['pump-02', 'vibration', '499', 'PM-499', timestamp]);
  assert.equal(await warning.isVisible(), true);
  await page.setViewportSize({width: 390, height: 844});
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true, 'report columns widened the phone layout');
  await filter.fill('');
  assert.equal(await page.locator('#table tbody tr').count(), 500);
  await filter.fill('motor-01');
  for (const route of [catalog.routes[1], catalog.routes[0]]) {
    await page.locator('#routes').getByRole('button', {name: route.title, exact: true}).click();
    await page.waitForFunction(({id, title}) => location.hash === '#' + id && document.getElementById('route-title').textContent === title, {id: route.id, title: route.title});
  }
  assert.equal(await filter.inputValue(), 'motor-01');
  assert.equal(await count.textContent(), '显示 1 / 3 条');
  assert.equal(await warning.count(), 0);
  await filter.fill('');
  assert.equal(await page.locator('#table tbody tr').count(), 3);
  assert.equal(await page.evaluate(() => {
    const event = new Event('beforeunload', {cancelable: true});
    window.dispatchEvent(event); return event.defaultPrevented;
  }), false, 'filtering marked inspection records as modified');

  await page.locator('#shift').fill('晚班 · 张工');
  await page.locator('#asset').fill('motor-01\npump-02');
  await page.locator('#points textarea').first().fill('手填交接记录');
  await page.locator('#reports').selectOption('truncated');
  await filter.fill('PM-499');
  await page.setViewportSize({width: 794, height: 1123});
  await page.evaluate(() => { window.printCalls = []; window.print = () => window.printCalls.push(document.body.className); });
  await page.locator('#print-report').click();
  await page.emulateMedia({media: 'print'});
  assert.equal(await page.locator('.report').isVisible(), true);
  assert.equal(await page.locator('#route-workbench').isVisible(), false);
  assert.equal(await page.locator('#handoff-summary').isVisible(), false);
  assert.equal(await page.locator('#reports').isVisible(), false);
  assert.equal(await filter.isVisible(), false);
  assert.equal(await page.locator('#print-report').isVisible(), false);
  assert.equal(await page.locator('#print-report-title').innerText(), '截断明细');
  assert.equal(await page.locator('#print-report-filter').innerText(), '筛选关键词 · PM-499');
  assert.equal(await page.locator('#source').innerText(), '日志范围 · 全部设备 · 时间为 UTC');
  assert.equal(await page.locator('#print-shift').innerText(), '晚班 · 张工');
  assert.equal(await page.locator('#print-asset').innerText(), 'motor-01\npump-02');
  assert.equal(await count.innerText(), '显示 1 / 500 条');
  assert.equal(await warning.isVisible(), true);
  assert.equal(await page.locator('#table tbody tr').count(), 1);
  assert.ok(await page.locator('#table table').evaluate(table => {
    const right = document.documentElement.clientWidth;
    return table.getBoundingClientRect().right <= right && [...table.querySelectorAll('th,td')].every(cell => cell.scrollWidth <= cell.clientWidth);
  }), 'printed report clipped its columns');
  await page.pdf({format: 'A4'});
  assert.equal(await page.locator('body').evaluate(body => body.classList.contains('print-report')), false);
  await page.emulateMedia({media: 'screen'});
  assert.equal(await page.locator('#print-report-title').isVisible(), false);
  assert.equal(await page.locator('#print-report-filter').isVisible(), false);
  await page.locator('#reports').selectOption('empty');
  assert.equal(await page.locator('#print-report').isEnabled(), true, 'an empty report can still document its scope');
  await page.locator('#print-report').click();
  await page.emulateMedia({media: 'print'});
  assert.equal(await page.locator('#print-report-title').innerText(), '空报表');
  assert.equal(await count.innerText(), '显示 0 / 0 条');
  assert.equal(await page.locator('#table').innerText(), '所选范围内没有记录');
  await page.emulateMedia({media: 'screen'});
  await page.locator('#review-handoff').click();
  await page.locator('#print-handoff').click();
  await page.emulateMedia({media: 'print'});
  assert.equal(await page.locator('.report').isVisible(), false);
  assert.equal(await page.locator('#handoff-summary').isVisible(), true);
  await page.emulateMedia({media: 'screen'});
  await page.locator('#print').click();
  await page.emulateMedia({media: 'print'});
  assert.equal(await page.locator('.report').isVisible(), false);
  assert.equal(await page.locator('#handoff-summary').isVisible(), false);
  assert.equal(await page.locator('#route-workbench').isVisible(), true);
  await page.emulateMedia({media: 'screen'});
  assert.deepEqual(await page.evaluate(() => window.printCalls), ['print-report', 'print-report', 'print-handoff', '']);
  assert.equal(await page.evaluate(() => {
    const event = new Event('beforeunload', {cancelable: true});
    window.dispatchEvent(event); return event.defaultPrevented;
  }), true, 'printing reports removed the unsaved edit guard');
  assert.deepEqual(errors, []);
});

test('report device filtering matches exact identities across reports and printed scope', async t => {
  const source = readFileSync(path.resolve(process.env.PULSE_WORKBENCH_HTML), 'utf8');
  const embedded = source.match(/<script type="application\/json" id="dataset">([\s\S]*?)<\/script>/)[1];
  const catalog = JSON.parse(embedded);
  catalog.routes[0].report = 'readings';
  catalog.routes[1].report = 'other';
  const rows = [
    ['motor-1', 10, 'PM-004'], ['motor-10', 8, 'PM-004'],
    ['motor-1', 2, 'PM-005'], ['MOTOR-1', 5, 'PM-004'],
    [' motor-1 ', 4, 'PM-004'], ['电机😀', 3, 'motor-1'],
  ];
  catalog.reports = {
    readings: {title: '样本读数', columns: ['设备', '读数', '事件'], rows, truncated: true},
    other: {title: '其他报表', columns: ['指标', '设备'], rows: [['温度', '电机😀']], truncated: false},
    summary: {title: '无设备列报表', columns: ['指标', '数值'], rows: [['温度', 4.8]], truncated: false},
    empty: {title: '空报表', columns: ['设备'], rows: [], truncated: false},
  };
  const browser = await chromium.launch({executablePath: process.env.PULSE_CHROME_EXE, headless: true});
  t.after(() => browser.close());
  const context = await browser.newContext({offline: true, acceptDownloads: true});
  const errors = [];
  context.on('page', page => page.on('pageerror', error => errors.push(error.message)));
  const page = await context.newPage();
  page.setDefaultTimeout(6000);
  await page.setContent(source.replace(embedded, () => JSON.stringify(catalog).replaceAll('<', '\\u003c')));
  const devices = page.getByRole('combobox', {name: '筛选报表设备', exact: true});
  const keyword = page.locator('#report-search');
  const identities = () => page.locator('#table tbody tr td:first-child').allTextContents();
  assert.equal(await devices.inputValue(), '');
  assert.equal(await devices.isEnabled(), true);
  assert.deepEqual(new Set(await devices.locator('option').evaluateAll(options => options.map(option => option.value))),
    new Set(['', 'motor-1', 'motor-10', 'MOTOR-1', ' motor-1 ', '电机😀']));
  assert.equal(await devices.locator('option').evaluateAll(options => options.find(option => option.value === ' motor-1 ').label), '" motor-1 "');
  await devices.selectOption({value: 'motor-1'});
  assert.deepEqual(await identities(), ['motor-1', 'motor-1']);
  assert.equal(await page.locator('#report-count').textContent(), '显示 2 / 6 条');
  await page.getByRole('button', {name: '按读数升序排序', exact: true}).click();
  assert.deepEqual(await page.locator('#table tbody tr td:nth-child(2)').allTextContents(), ['2', '10']);
  await keyword.fill('PM-004');
  assert.deepEqual(await identities(), ['motor-1']);
  await devices.selectOption({value: 'motor-10'});
  assert.deepEqual(await identities(), ['motor-10']);
  assert.equal(await page.locator('#table th').nth(1).getAttribute('aria-sort'), 'ascending');
  for (const device of ['MOTOR-1', ' motor-1 ']) {
    await devices.selectOption({value: device});
    assert.deepEqual(await identities(), [device]);
  }
  await devices.selectOption({value: '电机😀'});
  assert.equal(await page.locator('#table tbody tr').count(), 0);
  await keyword.fill('');
  assert.deepEqual(await identities(), ['电机😀']);
  await devices.selectOption({value: 'motor-1'});
  await page.locator('#routes').getByRole('button', {name: catalog.routes[1].title, exact: true}).click();
  await page.waitForFunction(() => document.getElementById('reports').value === 'other');
  assert.equal(await devices.inputValue(), 'motor-1');
  assert.equal(await page.locator('#report-count').textContent(), '显示 0 / 1 条');
  await devices.selectOption({value: '电机😀'});
  assert.deepEqual(await page.locator('#table tbody td').allTextContents(), ['温度', '电机😀']);
  await page.locator('#reports').selectOption('summary');
  assert.equal(await devices.inputValue(), '电机😀');
  assert.equal(await devices.isDisabled(), true);
  assert.equal(await page.locator('#report-count').textContent(), '显示 1 / 1 条');
  assert.deepEqual(await page.locator('#table tbody td').allTextContents(), ['温度', '4.8']);
  assert.doesNotMatch(await page.locator('#print-report-filter').innerText(), /设备筛选/);
  await page.locator('#reports').selectOption('empty');
  assert.equal(await devices.inputValue(), '电机😀');
  assert.equal(await page.locator('#report-count').textContent(), '显示 0 / 0 条');
  await page.locator('#reports').selectOption('readings');
  await devices.selectOption({value: 'motor-1'});
  await keyword.fill('PM-004');
  assert.equal(await page.getByText('仅载入前 500 行，筛选只覆盖这些记录，可按设备重新生成报表。', {exact: true}).isVisible(), true);
  assert.equal(await page.evaluate(() => {
    const event = new Event('beforeunload', {cancelable: true});
    window.dispatchEvent(event); return event.defaultPrevented;
  }), false, 'device filtering marked handoff records as modified');
  await page.locator('#shift').fill('夜班');
  await page.evaluate(() => { window.print = () => {}; });
  await page.locator('#print-report').click();
  await page.emulateMedia({media: 'print'});
  assert.equal(await devices.isVisible(), false);
  assert.match(await page.locator('#print-report-filter').innerText(), /设备筛选 · "motor-1"/);
  assert.match(await page.locator('#print-report-filter').innerText(), /筛选关键词 · PM-004/);
  assert.deepEqual(await identities(), ['motor-1']);
  await page.emulateMedia({media: 'screen'});
  await page.evaluate(() => window.dispatchEvent(new Event('afterprint')));
  await devices.selectOption({value: ''});
  assert.equal(await page.locator('#table tbody tr').count(), 4);
  await keyword.fill('');
  assert.deepEqual(await identities(), rows.map(row => row[0]));
  assert.deepEqual(await page.evaluate(() => data.reports.readings.rows), rows);
  const downloading = page.waitForEvent('download');
  await page.locator('#export').click();
  const chunks = [];
  for await (const chunk of await (await downloading).createReadStream()) chunks.push(chunk);
  assert.deepEqual(JSON.parse(Buffer.concat(chunks).toString('utf8')), {version: 1, shift: '夜班', asset: '', entries: {}});
  const blank = await context.newPage();
  await blank.setContent(source.replace(embedded, () => JSON.stringify({...catalog, reports: {}})));
  assert.equal(await blank.getByRole('combobox', {name: '筛选报表设备', exact: true}).isDisabled(), true);
  await page.setViewportSize({width: 390, height: 844});
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
  assert.deepEqual(errors, []);
});

test('report CSV downloads follow visible rows without changing handoff records', async t => {
  const source = readFileSync(path.resolve(process.env.PULSE_WORKBENCH_HTML), 'utf8');
  const embedded = source.match(/<script type="application\/json" id="dataset">([\s\S]*?)<\/script>/)[1];
  const catalog = JSON.parse(embedded);
  catalog.routes[0].report = 'readings';
  const timestamp = '2026-12-08T00:00:00.123456789Z';
  const rows = [
    ['motor-1', 10, 'PM-1, "复核"\r\n第二行😀', timestamp],
    ['motor-10', 9, 'PM-1', timestamp],
    ['motor-1', -3, '=1+1', null],
    ['motor-1', null, ' \t@SUM(1,2)', timestamp],
    ['电机😀', 0, '正常', timestamp],
  ];
  const columns = ['设备', '读数', '备注,复核', '采样时间'];
  catalog.reports = {
    readings: {title: '设备读数', columns, rows, truncated: true},
    summary: {title: '无设备列', columns: ['=指标', '数量'], rows: [['+SUM(1,2)', -2], ['-文本', 0]], truncated: false},
    empty: {title: '空报表', columns, rows: [], truncated: false},
  };
  const browser = await chromium.launch({executablePath: process.env.PULSE_CHROME_EXE, headless: true});
  t.after(() => browser.close());
  const context = await browser.newContext({offline: true, acceptDownloads: true});
  const errors = [];
  context.on('page', page => page.on('pageerror', error => errors.push(error.message)));
  const page = await context.newPage();
  page.setDefaultTimeout(6000);
  await page.setContent(source.replace(embedded, () => JSON.stringify(catalog).replaceAll('<', '\\u003c')));
  const button = page.getByRole('button', {name: '导出当前报表 CSV', exact: true});
  assert.equal(await button.count(), 1);
  const download = async key => {
    const downloading = page.waitForEvent('download');
    await button.click();
    const file = await downloading;
    assert.match(file.suggestedFilename(), new RegExp('^pulse-report-' + key + '-[0-9TZ.-]+\\.csv$'));
    assert.equal(await file.failure(), null);
    const chunks = [];
    for await (const chunk of await file.createReadStream()) chunks.push(chunk);
    const bytes = Buffer.concat(chunks);
    assert.deepEqual([...bytes.subarray(0, 3)], [0xef, 0xbb, 0xbf]);
    return bytes.toString('utf8');
  };
  const guarded = () => page.evaluate(() => {
    const event = new Event('beforeunload', {cancelable: true});
    window.dispatchEvent(event); return event.defaultPrevented;
  });
  const header = '\ufeff"设备","读数","备注,复核","采样时间"\r\n';
  await page.locator('#report-device').selectOption({value: 'motor-1'});
  await page.getByRole('button', {name: '按读数升序排序', exact: true}).click();
  assert.equal(await download('readings'), header +
    '"motor-1","-3","\'=1+1",""\r\n' +
    '"motor-1","10","PM-1, ""复核""\r\n第二行😀","' + timestamp + '"\r\n' +
    '"motor-1","","\' \t@SUM(1,2)","' + timestamp + '"\r\n');
  assert.match(await page.locator('#notice').textContent(), /3 条.*仅含已载入/);
  assert.equal(await guarded(), false, 'CSV export marked handoff records as modified');
  await page.locator('#report-search').fill('PM-1');
  assert.equal(await download('readings'), header + '"motor-1","10","PM-1, ""复核""\r\n第二行😀","' + timestamp + '"\r\n');
  await page.locator('#report-search').fill('没有匹配项');
  assert.equal(await button.isEnabled(), true);
  assert.equal(await download('readings'), header);
  await page.locator('#report-search').fill('');
  await page.locator('#reports').selectOption('empty');
  assert.equal(await download('empty'), header);
  await page.locator('#reports').selectOption('summary');
  assert.equal(await download('summary'), '\ufeff"\'=指标","数量"\r\n"\'+SUM(1,2)","-2"\r\n"\'-文本","0"\r\n');
  const pointId = await page.locator('#points .point').first().getAttribute('id');
  await page.locator('#points textarea').first().fill('继续保留的现场记录');
  await download('summary');
  assert.equal(await guarded(), true);
  const cdp = await context.newCDPSession(page);
  const {targetInfo} = await cdp.send('Target.getTargetInfo');
  await cdp.send('Browser.setDownloadBehavior', {behavior: 'deny', browserContextId: targetInfo.browserContextId});
  const canceled = page.waitForEvent('download');
  await button.click();
  assert.equal(await (await canceled).failure(), 'canceled');
  assert.equal(await guarded(), true);
  assert.match(await page.locator('#notice').textContent(), /已请求下载.*请在下载目录确认文件/);
  assert.deepEqual(await page.evaluate(() => sheet.entries), {[pointId]: {status: '待检查', note: '继续保留的现场记录'}});
  assert.deepEqual(await page.evaluate(() => data.reports.readings.rows), rows);
  const blank = await context.newPage();
  await blank.setContent(source.replace(embedded, () => JSON.stringify({...catalog, reports: {}})));
  assert.equal(await blank.getByRole('button', {name: '导出当前报表 CSV', exact: true}).isDisabled(), true);
  assert.deepEqual(errors, []);
});

test('report columns sort loaded rows without changing source order or inspection records', async t => {
  const source = readFileSync(path.resolve(process.env.PULSE_WORKBENCH_HTML), 'utf8');
  const embedded = source.match(/<script type="application\/json" id="dataset">([\s\S]*?)<\/script>/)[1];
  const catalog = JSON.parse(embedded);
  catalog.routes[0].report = 'observations';
  const rows = [
    ['motor-10', 10, '10000-01-01T00:00:00.000000000Z'],
    ['motor-2', -2, '-0001-12-31T23:00:00.000000000Z'],
    ['motor-1', 0, '0000-01-01T00:00:00.000000000Z'],
    ['motor-3', 2, '2026-12-06T00:00:00.123456900Z'],
    ['motor-4', 2, '2026-12-06T00:00:00.123456100Z'],
    ['motor-5', null, '9999-12-31T23:00:00.000000000Z'],
  ];
  catalog.reports = {
    observations: {title: '设备读数', columns: ['设备', '读数', '时间'], rows, truncated: true},
    other: {title: '其他报表', columns: ['设备'], rows: [['motor-9']], truncated: false},
  };
  const browser = await chromium.launch({executablePath: process.env.PULSE_CHROME_EXE, headless: true});
  t.after(() => browser.close());
  const context = await browser.newContext({offline: true, acceptDownloads: true});
  const errors = [];
  context.on('page', page => page.on('pageerror', error => errors.push(error.message)));
  const page = await context.newPage();
  page.setDefaultTimeout(6000);
  await page.setContent(source.replace(embedded, () => JSON.stringify(catalog).replaceAll('<', '\\u003c')));
  const identities = () => page.locator('#table tbody tr td:first-child').allTextContents();
  const heading = index => page.locator('#table th').nth(index);
  const filter = page.locator('#report-search');
  const original = rows.map(row => row[0]);
  assert.deepEqual(await identities(), original);
  await heading(1).getByRole('button', {name: '按读数升序排序', exact: true}).click();
  assert.deepEqual(await identities(), ['motor-2', 'motor-1', 'motor-3', 'motor-4', 'motor-10', 'motor-5']);
  assert.equal(await heading(1).getAttribute('aria-sort'), 'ascending');
  assert.equal(await heading(1).locator('button').evaluate(button => button === document.activeElement), true);
  await page.keyboard.press('Enter');
  assert.deepEqual(await identities(), ['motor-10', 'motor-3', 'motor-4', 'motor-1', 'motor-2', 'motor-5']);
  assert.equal(await heading(1).getAttribute('aria-sort'), 'descending');
  await page.keyboard.press('Enter');
  assert.deepEqual(await identities(), original);
  assert.equal(await page.locator('#table th[aria-sort]').count(), 0);
  await heading(0).locator('button').click();
  assert.deepEqual(await identities(), ['motor-1', 'motor-2', 'motor-3', 'motor-4', 'motor-5', 'motor-10']);
  await heading(2).locator('button').click();
  assert.deepEqual(await identities(), ['motor-2', 'motor-1', 'motor-4', 'motor-3', 'motor-5', 'motor-10']);
  assert.equal(await page.locator('#table th[aria-sort]').count(), 1);
  await heading(1).locator('button').click();
  await filter.fill('not-in-loaded-data');
  assert.equal(await page.locator('#report-count').textContent(), '显示 0 / 6 条');
  await filter.fill('motor-');
  assert.equal(await heading(1).getAttribute('aria-sort'), 'ascending');
  assert.deepEqual(await identities(), ['motor-2', 'motor-1', 'motor-3', 'motor-4', 'motor-10', 'motor-5']);
  assert.equal(await page.getByText('仅载入前 500 行，筛选只覆盖这些记录，可按设备重新生成报表。', {exact: true}).isVisible(), true);
  assert.equal(await page.evaluate(() => {
    const event = new Event('beforeunload', {cancelable: true});
    window.dispatchEvent(event); return event.defaultPrevented;
  }), false, 'sorting marked inspection records as modified');
  const id = await page.locator('#points .point').first().getAttribute('id');
  await page.locator('#points textarea').first().fill('原巡检记录');
  await page.evaluate(() => { window.print = () => {}; });
  await page.locator('#print-report').click();
  await page.emulateMedia({media: 'print'});
  assert.match(await page.locator('#print-report-filter').innerText(), /排序 · 读数升序/);
  assert.deepEqual(await identities(), ['motor-2', 'motor-1', 'motor-3', 'motor-4', 'motor-10', 'motor-5']);
  await page.emulateMedia({media: 'screen'});
  await page.evaluate(() => window.dispatchEvent(new Event('afterprint')));
  await page.locator('#reports').selectOption('other');
  await page.locator('#reports').selectOption('observations');
  assert.deepEqual(await identities(), original, 'switching reports retained another report sort');
  assert.equal(await page.locator('#table th[aria-sort]').count(), 0);
  assert.equal(await filter.inputValue(), 'motor-');
  assert.deepEqual(await page.evaluate(() => data.reports.observations.rows), rows);
  const downloading = page.waitForEvent('download');
  await page.locator('#export').click();
  const stream = await (await downloading).createReadStream(); const chunks = [];
  for await (const chunk of stream) chunks.push(chunk);
  assert.deepEqual(JSON.parse(Buffer.concat(chunks).toString('utf8')), {
    version: 1, shift: '', asset: '', entries: {[id]: {status: '待检查', note: '原巡检记录'}},
  });
  await page.setViewportSize({width: 390, height: 844});
  await heading(1).locator('button').click();
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
  assert.deepEqual(errors, []);
});

test('pending checkpoints track route results without treating notes as completion', async t => {
  const html = path.resolve(process.env.PULSE_WORKBENCH_HTML);
  const browser = await chromium.launch({executablePath: process.env.PULSE_CHROME_EXE, headless: true});
  t.after(() => browser.close());
  const context = await browser.newContext({offline: true, acceptDownloads: true});
  const page = await context.newPage();
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  page.setDefaultTimeout(6000);
  await page.goto(pathToFileURL(html).href);
  const [first, second] = JSON.parse(await page.locator('#dataset').textContent()).routes;
  const pending = page.locator('#pending-list');
  const point = id => page.locator(`#points [id="${id}"]`);
  const count = () => page.locator('#pending-count').textContent();
  await page.locator('#pending-count').click();
  assert.equal(await count(), `本路线待检查（${first.points.length}）`);
  assert.deepEqual(await pending.locator('a').allTextContents(), first.points.map(p => p.title));
  await point(first.points[0].id).locator('textarea').fill('已写工单，等待现场确认');
  assert.equal(await count(), `本路线待检查（${first.points.length}）`);
  for (const [index, status] of ['正常', '需跟进', '无法核实'].entries()) {
    await point(first.points[index].id).locator('select').selectOption(status);
  }
  assert.equal(await count(), `本路线待检查（${first.points.length - 3}）`);
  assert.deepEqual(await pending.locator('a').allTextContents(), first.points.slice(3).map(p => p.title));
  assert.equal(await page.locator('#followup-list li').count(), 2);
  await point(first.points[0].id).locator('select').selectOption('待检查');
  assert.deepEqual(await pending.locator('a').allTextContents(), [first.points[0].title, ...first.points.slice(3).map(p => p.title)]);
  await page.locator('#search').fill('不匹配任何路线');
  assert.equal(await pending.locator('a').count(), first.points.length - 2, 'route search hid pending checkpoints');
  await pending.locator(`a[href="#${first.points[3].id}"]`).click();
  await page.waitForFunction(id => location.hash === '#' + id, first.points[3].id);
  const bounds = await point(first.points[3].id).evaluate(el => ({top: el.getBoundingClientRect().top, height: innerHeight}));
  assert.ok(bounds.top >= 0 && bounds.top < bounds.height / 2, 'pending link missed its checkpoint');
  await page.locator('#search').fill('');
  await page.locator('#routes').getByRole('button', {name: second.title, exact: true}).click();
  await page.waitForFunction(title => document.getElementById('route-title').textContent === title, second.title);
  assert.deepEqual(await pending.locator('a').allTextContents(), second.points.map(p => p.title));

  const imported = {version: 1, shift: '夜班', asset: 'motor-01', entries: Object.fromEntries(second.points.map((p, index) => [p.id, {status: index ? '正常' : '需跟进', note: ''}]))};
  const confirming = page.waitForEvent('dialog');
  await page.locator('#import').setInputFiles({name: 'checked-route.json', mimeType: 'application/json', buffer: Buffer.from(JSON.stringify(imported))});
  const dialog = await confirming;
  assert.equal(dialog.type(), 'confirm');
  await dialog.accept();
  await page.getByText('已载入交班单', {exact: true}).waitFor();
  assert.equal(await count(), '本路线待检查（0）');
  assert.equal(await pending.locator('a').count(), 0);
  assert.ok((await pending.innerText()).includes('需跟进或复核事项仍见跨路线待办'));
  assert.equal(await page.locator('#followup-list li').count(), 1);
  const downloading = page.waitForEvent('download');
  await page.locator('#export').click();
  const download = await downloading;
  assert.equal(await download.failure(), null);
  const chunks = [];
  for await (const chunk of await download.createReadStream()) chunks.push(chunk);
  assert.deepEqual(JSON.parse(Buffer.concat(chunks).toString('utf8')), imported);
  await page.emulateMedia({media: 'print'});
  assert.equal(await page.locator('#pending').isVisible(), false);
  assert.equal(await point(second.points[0].id).isVisible(), true);
  await page.emulateMedia({media: 'screen'});
  await page.setViewportSize({width: 390, height: 844});
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
  assert.equal(await page.evaluate(() => {
    const event = new Event('beforeunload', {cancelable: true});
    window.dispatchEvent(event); return event.defaultPrevented;
  }), false, 'reviewing pending checkpoints marked imported records as modified');
  assert.deepEqual(errors, []);
});

test('keyboard navigation focuses the named route or checkpoint before editing', async t => {
  const html = path.resolve(process.env.PULSE_WORKBENCH_HTML);
  const browser = await chromium.launch({executablePath: process.env.PULSE_CHROME_EXE, headless: true});
  t.after(() => browser.close());
  const context = await browser.newContext({offline: true});
  const page = await context.newPage();
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  page.setDefaultTimeout(6000);
  await page.goto(pathToFileURL(html).href);
  assert.equal(await page.evaluate(() => document.activeElement.tagName), 'BODY');
  const overviewTitle = page.locator('#handoff-summary > summary');
  await page.locator('#review-handoff').press('Enter');
  assert.equal(await overviewTitle.evaluate(node => node === document.activeElement), true, 'opening the overview left focus in the header');
  assert.equal(await page.locator('#handoff-summary').getAttribute('open'), '');
  await overviewTitle.press('Enter');
  assert.equal(await page.locator('#handoff-summary').getAttribute('open'), null);
  await page.locator('#review-handoff').press('Space');
  assert.equal(await overviewTitle.evaluate(node => node === document.activeElement), true);
  assert.equal(await page.locator('#handoff-summary').getAttribute('open'), '');
  const [first, second] = JSON.parse(await page.locator('#dataset').textContent()).routes;
  const target = second.points[2];
  await page.locator('#import').setInputFiles({
    name: 'keyboard-handoff.json', mimeType: 'application/json',
    buffer: Buffer.from(JSON.stringify({version: 1, shift: '夜班', asset: 'motor-01', entries: {[target.id]: {status: '需跟进', note: '等待复测'}}})),
  });
  await page.getByText('已载入交班单', {exact: true}).waitFor();
  await page.locator('#followup-count').press('Enter');
  const followup = page.locator(`#followup-list a[href="#${target.id}"]`);
  await followup.focus();
  await followup.press('Enter');
  await page.waitForFunction(id => location.hash === '#' + id && document.getElementById(id), target.id);
  const checkpoint = page.locator(`#points [id="${target.id}"]`);
  const focused = locator => locator.evaluate(node => node === document.activeElement);
  assert.equal(await focused(checkpoint), true, 'checkpoint navigation lost keyboard focus');
  assert.equal(await checkpoint.getAttribute('tabindex'), '-1');
  assert.equal(await page.getByRole('region', {name: target.title, exact: true}).count(), 1);
  assert.equal(await checkpoint.evaluate(node => getComputedStyle(node).outlineStyle), 'solid');
  await page.emulateMedia({media: 'print'});
  assert.equal(await checkpoint.isVisible(), true);
  assert.equal(await checkpoint.evaluate(node => getComputedStyle(node).outlineStyle), 'none');
  await page.pdf({format: 'A4'});
  await page.emulateMedia({media: 'screen'});
  assert.equal(await focused(checkpoint), true, 'printing disturbed the checkpoint focus');
  await page.keyboard.press('Tab');
  assert.equal(await focused(checkpoint.locator('h3 a')), true);
  await page.keyboard.press('Tab');
  assert.equal(await focused(checkpoint.locator('select')), true);
  await page.keyboard.press('Tab');
  assert.equal(await focused(checkpoint.locator('textarea')), true);
  assert.equal(await checkpoint.locator('textarea').inputValue(), '等待复测');

  await page.locator('#review-handoff').press('Enter');
  assert.equal(await focused(overviewTitle), true);
  assert.equal(await overviewTitle.evaluate(node => getComputedStyle(node).outlineStyle), 'solid');
  await page.keyboard.press('Tab');
  assert.equal(await focused(page.locator('#print-handoff')), true);
  await page.keyboard.press('Tab');
  assert.equal(await focused(page.locator('#handoff-followup-only')), true);
  await page.keyboard.press('Tab');
  const historyLength = await page.evaluate(() => history.length);
  const summaryLink = page.locator(`#handoff-summary a[href="#${target.id}"]`);
  assert.equal(await focused(summaryLink), true);
  await page.evaluate(() => { window.print = () => {}; });
  await page.locator('#print-handoff').click();
  await overviewTitle.focus();
  await page.emulateMedia({media: 'print'});
  assert.equal(await overviewTitle.isVisible(), true);
  assert.equal(await overviewTitle.evaluate(node => getComputedStyle(node).outlineStyle), 'none');
  await page.emulateMedia({media: 'screen'});
  await page.evaluate(() => window.dispatchEvent(new Event('afterprint')));
  await page.keyboard.press('Tab');
  assert.equal(await focused(page.locator('#print-handoff')), true);
  await page.keyboard.press('Tab');
  assert.equal(await focused(page.locator('#handoff-followup-only')), true);
  await page.keyboard.press('Tab');
  assert.equal(await focused(summaryLink), true);
  await summaryLink.press('Enter');
  assert.equal(await focused(checkpoint), true, 'repeating a checkpoint link did not restore focus');
  assert.equal(await page.evaluate(() => history.length), historyLength);
  await page.locator('#pending-count').press('Enter');
  const pending = page.locator(`#pending-list a[href="#${second.points[0].id}"]`);
  await pending.focus();
  await pending.press('Enter');
  await page.waitForFunction(id => location.hash === '#' + id && document.activeElement.id === id, second.points[0].id);
  await page.goBack();
  await page.waitForFunction(id => location.hash === '#' + id && document.activeElement.id === id, target.id);
  assert.equal(await focused(checkpoint), true);
  await page.goForward();
  await page.waitForFunction(id => location.hash === '#' + id && document.activeElement.id === id, second.points[0].id);

  const route = page.locator('#routes').getByRole('button', {name: first.title, exact: true});
  await route.focus();
  await route.press('Enter');
  await page.waitForFunction(title => document.getElementById('route-title').textContent === title, first.title);
  assert.equal(await focused(page.locator('#route-workbench')), true);
  assert.equal(await page.getByRole('article', {name: first.title, exact: true}).count(), 1);
  await page.emulateMedia({media: 'print'});
  assert.equal(await page.locator('#route-workbench').evaluate(node => getComputedStyle(node).outlineStyle), 'none');
  await page.emulateMedia({media: 'screen'});
  await page.keyboard.press('Tab');
  assert.equal(await focused(page.locator('#pending-count')), true);
  assert.equal(await page.evaluate(() => {
    const event = new Event('beforeunload', {cancelable: true});
    window.dispatchEvent(event); return event.defaultPrevented;
  }), false, 'keyboard navigation marked the handoff as modified');
  assert.deepEqual(errors, []);
});

test('same-route navigation preserves note undo while importing refreshes the editors', async t => {
  const html = path.resolve(process.env.PULSE_WORKBENCH_HTML);
  const browser = await chromium.launch({executablePath: process.env.PULSE_CHROME_EXE, headless: true});
  t.after(() => browser.close());
  const page = await browser.newPage({offline: true});
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  page.setDefaultTimeout(6000);
  await page.goto(pathToFileURL(html).href);
  const route = JSON.parse(await page.locator('#dataset').textContent()).routes[0];
  const first = route.points[0].id, second = route.points[1].id;
  const note = page.locator(`#points [id="${first}"] textarea`);
  await note.focus();
  await page.keyboard.insertText('工单 PM-004');
  const editor = await note.elementHandle();
  await page.locator(`#points [id="${second}"] h3 a`).click();
  await page.waitForFunction(id => location.hash === '#' + id && document.activeElement.id === id, second);
  await note.focus();
  await note.press('Control+z');
  assert.equal(await note.inputValue(), '', 'jumping to another checkpoint lost the note undo history');
  assert.equal(await page.locator('.summary-entry').count(), 0, 'undo did not update the handoff overview');
  await note.press('Control+y');
  assert.equal(await note.inputValue(), '工单 PM-004');
  assert.equal(await page.locator('.summary-note').textContent(), '工单 PM-004');
  assert.equal(await editor.evaluate(node => node.isConnected), true);
  await page.goBack();
  await page.waitForFunction(() => location.hash === '');
  await page.goForward();
  await page.waitForFunction(id => location.hash === '#' + id && document.activeElement.id === id, second);
  assert.equal(await editor.evaluate(node => node.isConnected), true, 'same-route history replaced editors');
  await page.locator('#routes').getByRole('button', {name: route.title, exact: true}).click();
  await page.waitForFunction(() => document.activeElement.id === 'route-workbench');
  await page.locator('#routes').getByRole('button', {name: route.title, exact: true}).click();
  assert.equal(await editor.evaluate(node => node.isConnected), true, 'reselecting the route replaced editors');
  await note.focus();
  await note.press('Control+z');
  assert.equal(await note.inputValue(), '', 'route selection lost the note undo history');
  await page.locator('#search').fill('PM-004');
  await note.focus();
  await page.keyboard.insertText('工单 PM-004');
  await page.locator('#routes').getByRole('button', {name: `${route.title} · ${route.points[0].title}`, exact: true}).click();
  await page.waitForFunction(id => document.activeElement.id === id, first);
  await note.focus();
  await note.press('Control+z');
  assert.equal(await note.inputValue(), '', 'search navigation lost the note undo history');
  assert.equal(await page.locator('#routes button').count(), 0, 'undo left stale note search results');
  await note.press('Control+y');
  assert.equal(await note.inputValue(), '工单 PM-004');

  const incoming = {version: 1, shift: '接班人员', asset: 'pump-02', entries: {[second]: {status: '需跟进', note: '新交班备注'}}};
  const confirming = page.waitForEvent('dialog');
  await page.locator('#import').setInputFiles({name: 'replacement.json', mimeType: 'application/json', buffer: Buffer.from(JSON.stringify(incoming))});
  const dialog = await confirming;
  assert.equal(dialog.type(), 'confirm');
  await dialog.accept();
  await page.getByText('已载入交班单', {exact: true}).waitFor();
  assert.equal(await editor.evaluate(node => node.isConnected), false, 'import retained stale editors');
  assert.equal(await note.inputValue(), '');
  assert.equal(await page.locator(`#points [id="${second}"] textarea`).inputValue(), '新交班备注');
  assert.equal(await page.locator(`#points [id="${second}"] select`).inputValue(), '需跟进');
  assert.equal(await page.locator('.summary-note').textContent(), '新交班备注');
  assert.equal(await page.evaluate(() => {
    const event = new Event('beforeunload', {cancelable: true});
    window.dispatchEvent(event); return event.defaultPrevented;
  }), false, 'imported handoff remained dirty');
  assert.deepEqual(errors, []);
});

test('route list progress distinguishes notes, pending checks, and follow-up results', async t => {
  const html = path.resolve(process.env.PULSE_WORKBENCH_HTML);
  const browser = await chromium.launch({executablePath: process.env.PULSE_CHROME_EXE, headless: true});
  t.after(() => browser.close());
  const page = await browser.newPage({offline: true});
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  page.setDefaultTimeout(6000);
  await page.goto(pathToFileURL(html).href);
  const [first, second, third] = JSON.parse(await page.locator('#dataset').textContent()).routes;
  const detail = route => page.locator(`[id="route-progress-${route.id}"]`);
  const point = id => page.locator(`#points [id="${id}"]`);
  const expected = (route, done, follow) => `已选结果 ${done}/${route.points.length} · 待检查 ${route.points.length - done} · 跟进/复核 ${follow}`;
  const firstButton = page.locator('#routes').getByRole('button', {name: first.title, exact: true});
  assert.equal(await detail(first).isVisible(), false);
  const stableButton = await firstButton.elementHandle();
  const note = point(first.points[0].id).locator('textarea');
  await note.fill('已登记工单，现场还未核实');
  assert.equal(await detail(first).isVisible(), true);
  assert.equal(await detail(first).textContent(), expected(first, 0, 0));
  assert.equal(await firstButton.getAttribute('aria-describedby'), await detail(first).getAttribute('id'));
  for (const [index, status] of ['正常', '需跟进', '无法核实'].entries()) {
    await point(first.points[index].id).locator('select').selectOption(status);
    assert.equal(await detail(first).textContent(), expected(first, index + 1, index));
  }
  await note.fill('补充复测信息');
  assert.equal(await detail(first).textContent(), expected(first, 3, 2));
  assert.equal(await stableButton.evaluate(node => node.isConnected), true, 'updating route progress rebuilt navigation');
  await page.locator('#routes').getByRole('button', {name: second.title, exact: true}).click();
  await page.waitForFunction(title => document.getElementById('route-title').textContent === title, second.title);
  assert.equal(await detail(first).textContent(), expected(first, 3, 2));
  const secondNote = point(second.points[0].id).locator('textarea');
  await secondNote.fill('仅备注');
  assert.equal(await detail(second).textContent(), expected(second, 0, 0));
  await secondNote.fill('');
  assert.equal(await detail(second).isVisible(), false);
  assert.equal(await detail(third).isVisible(), false);

  const incoming = {version: 1, shift: '接班', asset: 'motor-01', entries: {
    ...Object.fromEntries(first.points.map((p, index) => [p.id, {status: index ? '正常' : '需跟进', note: ''}])),
    [second.points[0].id]: {status: '待检查', note: '导入的工单备注'},
    [third.points[0].id]: {status: '待检查', note: ''},
  }};
  const confirming = page.waitForEvent('dialog');
  await page.locator('#import').setInputFiles({name: 'route-progress.json', mimeType: 'application/json', buffer: Buffer.from(JSON.stringify(incoming))});
  const dialog = await confirming;
  assert.equal(dialog.type(), 'confirm');
  await dialog.accept();
  await page.getByText('已载入交班单', {exact: true}).waitFor();
  assert.equal(await detail(first).textContent(), expected(first, first.points.length, 1));
  assert.equal(await detail(second).textContent(), expected(second, 0, 0));
  assert.equal(await detail(third).isVisible(), false, 'an imported default record marked a route as started');
  await page.locator('#search').fill(first.title);
  assert.equal(await detail(first).textContent(), expected(first, first.points.length, 1));
  await page.locator('#search').fill('导入的工单备注');
  assert.deepEqual(await page.locator('#routes button').allTextContents(), [`${second.title} · ${second.points[0].title}`]);
  await page.locator('#search').fill('');
  await page.setViewportSize({width: 390, height: 844});
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
  assert.equal(await page.evaluate(() => {
    const event = new Event('beforeunload', {cancelable: true});
    window.dispatchEvent(event); return event.defaultPrevented;
  }), false, 'reviewing route progress marked the handoff as modified');
  await firstButton.click();
  await page.waitForFunction(title => document.getElementById('route-title').textContent === title, first.title);
  await point(first.points[0].id).locator('select').selectOption('待检查');
  assert.equal(await detail(first).textContent(), expected(first, first.points.length - 1, 0));
  assert.deepEqual(errors, []);
});

test('recorded-route filtering follows edits and imports without changing handoff scope', async t => {
  const html = path.resolve(process.env.PULSE_WORKBENCH_HTML);
  const browser = await chromium.launch({executablePath: process.env.PULSE_CHROME_EXE, headless: true});
  t.after(() => browser.close());
  const page = await browser.newPage({offline: true, acceptDownloads: true});
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  page.setDefaultTimeout(6000);
  await page.goto(pathToFileURL(html).href);
  const routes = JSON.parse(await page.locator('#dataset').textContent()).routes;
  const [first, second, third] = routes;
  const filter = page.getByRole('checkbox', {name: '只看已填写路线'});
  const note = page.locator('#points textarea').first();
  const editor = await note.elementHandle();
  assert.equal(await filter.isChecked(), false);
  assert.equal(await page.locator('#routes button').count(), routes.length);
  await filter.check();
  assert.equal(await page.locator('#routes button').count(), 0);
  assert.equal(await page.locator('#routes').innerText(), '没有匹配的已填写路线或检查点，可取消筛选查看全部路线');
  await note.fill('工单 PM-004，待现场核查');
  assert.deepEqual(await page.locator('#routes button').allTextContents(), [first.title]);
  assert.equal(await page.locator('#points select').first().inputValue(), '待检查');
  const routeButton = await page.locator('#routes button').elementHandle();
  await note.fill('工单 PM-004，补充负责人刘工');
  assert.equal(await routeButton.evaluate(node => node.isConnected), true, 'ordinary note edits rebuilt the filtered route list');
  await note.fill('');
  assert.equal(await page.locator('#routes button').count(), 0);
  assert.equal(await editor.evaluate(node => node.isConnected), true, 'hiding an empty route replaced its editor');
  assert.equal(await note.evaluate(node => node === document.activeElement), true);
  await page.locator('#points select').first().selectOption('正常');
  assert.deepEqual(await page.locator('#routes button').allTextContents(), [first.title]);
  await page.locator('#points select').first().selectOption('待检查');
  assert.equal(await page.locator('#routes button').count(), 0);

  const imported = {version: 1, shift: '接班', asset: 'motor-01', entries: {
    [first.points[0].id]: {status: '正常', note: ''},
    [second.points[0].id]: {status: '待检查', note: '工单 PM-004，待现场核查'},
    [second.points[1].id]: {status: '需跟进', note: '接班复测'},
    [third.points[0].id]: {status: '待检查', note: ''},
  }};
  const confirming = page.waitForEvent('dialog');
  await page.locator('#import').setInputFiles({name: 'recorded-routes.json', mimeType: 'application/json', buffer: Buffer.from(JSON.stringify(imported))});
  const dialog = await confirming;
  assert.equal(dialog.type(), 'confirm');
  await dialog.accept();
  await page.getByText('已载入交班单', {exact: true}).waitFor();
  assert.equal(await filter.isChecked(), true);
  assert.deepEqual(await page.locator('#routes button').allTextContents(), [first.title, second.title]);
  await page.locator('#search').fill(third.title);
  assert.equal(await page.locator('#routes button').count(), 0, 'search bypassed the recorded-route filter');
  await page.locator('#search').fill('PM-004');
  assert.deepEqual(await page.locator('#routes button').allTextContents(), [`${second.title} · ${second.points[0].title}`]);
  assert.equal(await page.locator('.summary-entry').count(), 3, 'navigation filters removed handoff records');
  assert.equal(await page.locator('#followup-list li').count(), 1);
  const downloading = page.waitForEvent('download');
  await page.locator('#export').click();
  const download = await downloading;
  assert.equal(await download.failure(), null);
  const chunks = [];
  for await (const chunk of await download.createReadStream()) chunks.push(chunk);
  assert.deepEqual(JSON.parse(Buffer.concat(chunks).toString('utf8')), imported);
  await page.locator('#search').fill('');
  await filter.focus();
  await filter.press('Space');
  assert.equal(await filter.isChecked(), false);
  assert.equal(await page.locator('#routes button').count(), routes.length);
  await page.setViewportSize({width: 390, height: 844});
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
  assert.equal(await page.evaluate(() => {
    const event = new Event('beforeunload', {cancelable: true});
    window.dispatchEvent(event); return event.defaultPrevented;
  }), false, 'navigation filtering marked imported records as modified');
  assert.deepEqual(errors, []);
});
