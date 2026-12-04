'use strict';
const assert = require('node:assert/strict');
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
