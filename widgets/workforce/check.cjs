// Browser contract test. Serve only the built assets in a synthetic amoCRM host with an SDK stub.
const { chromium } = require('playwright');
const fs = require('node:fs');
const { execFileSync } = require('node:child_process');
const path = require('node:path');
const assert = require('node:assert/strict');
const os = require('node:os');
const root = fs.mkdtempSync(path.join(os.tmpdir(), 'workforce-check-'));
const origin = 'https://core.example.test';
const scripts = {
  require: fs.readFileSync(process.env.REQUIREJS || require.resolve('requirejs/require.js'), 'utf8'),
};
const click = (p, label) => p.getByRole('button', { name: label, exact: true }).click();
const toggle = (p, label) => p.getByRole('switch', { name: label, exact: true }).click();
const config = (p) => p.evaluate(() => window.data.config);
const ready = (p) => p.locator('.viewport:not([inert])').waitFor();
const errors = [];
async function start(ctx, kind, permission = 'admin', activation = '') {
  const page = await ctx.newPage();
  page.setDefaultTimeout(4000);
  page.on('pageerror', (e) => {
    console.error(e);
    errors.push(e.message);
  });
  await page.goto('https://crm.example.test/settings');
  await page.addScriptTag({ url: 'https://crm.example.test/require.js' });
  await page.evaluate(
    async ({ kind, permission, origin, activation }) => {
      const Current = await new Promise((resolve, reject) =>
        window.require(['/' + kind + '.js'], resolve, reject),
      );
      const w = (window.widget = new Current());
      window.errors = [];
      window.calls = [];
      window.activation = activation;
      window.episode = kind + '.1.1';
      window.contacts = [];
      const seen = new Set();
      const schedule = kind === 'schedule';
      const users = [
        { id: 12111112, name: 'Ольга Ким', role: 'employee', groupId: 7 },
        { id: 909, name: 'Павел <b>Р</b>', role: 'employee', groupId: 7 },
      ];
      const pipelines = [{ id: 827, name: 'Бизнес', stages: [{ id: 945, name: 'Новая' }] }];
      const data = (window.data = {
        date: '2026-12-24',
        time: '15:20',
        timezone: 'Europe/Moscow',
        is_admin: permission === 'admin',
        can_manage: permission !== 'none',
        config: schedule
          ? {
              people: [],
              templates: [],
              installed: false,
              preferences: { view: 'month', compact: false },
            }
          : { groups: [], preferences: { order: 'old', linked: false } },
        version: 0,
        mode: 'shadow',
        dashboard: {},
        schedule_available: false,
        availability: {},
      });
      w.get_settings = () => ({ widget_code: 'test' });
      w.$authorizedAjax = (options) => {
        const { url, method, headers } = options;
        const action = url.split('/').pop();
        const expected =
          action === 'activation'
            ? '/api/v1/widget/activation'
            : '/api/v1/widget/workforce/' + kind + '/' + action;
        if (url !== origin + expected) window.errors.push('wrong endpoint ' + url);
        window.calls.push([method, action]);
        let success,
          failure,
          aborted = false;
        const xhr = {
          done(fn) {
            success = fn;
            return this;
          },
          fail(fn) {
            failure = fn;
            return this;
          },
          abort() {
            aborted = true;
          },
        };
        setTimeout(() => {
          if (aborted) return;
          if (window.failNext) {
            const status = window.failNext;
            delete window.failNext;
            return failure({ status });
          }
          if (method === 'GET' && action === 'bootstrap') {
            if (window.activation)
              return failure({
                status: 403,
                responseJSON: {
                  error: {
                    code: window.activation === 'denied' ? 'permission_denied' : 'activation_required',
                  },
                },
              });
            return success(structuredClone(data));
          }
          if (action === 'activation') {
            if (method === 'GET') {
              if (window.activation === 'done') {
                window.activation = '';
                return success({ activated: true, episode });
              }
              return success({
                activated: false,
                episode,
                profile: { name: '<img> Тест', role: 'Администратор', email: 'test@example.invalid' },
              });
            }
            window.contacts.push(JSON.parse(options.data));
            if (window.activation === 'changed') {
              window.episode = kind + '.2.2';
              window.activation = 'needed';
              return failure({ status: 409, responseJSON: { error: { code: 'activation_changed' } } });
            }
            window.activation = '';
            return success({ activated: true, episode });
          }
          if (method === 'GET' && action === 'users') return success({ users });
          if (method === 'GET' && action === 'references') return success({ users, pipelines });
          if (method !== 'POST' || !['config', 'draft', 'publish'].includes(action))
            window.errors.push('unexpected operation');
          const key = headers?.['Idempotency-Key'];
          if (!/^[\da-f-]{14}4[\da-f-]{21}$/.test(key) || seen.has(key))
            window.errors.push('invalid idempotency key');
          seen.add(key);
          const body = JSON.parse(options.data);
          if (body.version !== data.version) return failure({ status: 409 });
          if (action === 'draft') data.draft = body.config;
          else {
            delete data.draft;
            data.config = body.config;
          }
          data.version++;
          if (window.dropReply) {
            delete window.dropReply;
            return failure({ status: 0 });
          }
          return success({ version: data.version });
        }, 15);
        return xhr;
      };
      const c = w.callbacks;
      const settings = document.createElement('div');
      settings.innerHTML = '<div id="test_custom_content"></div><input type="hidden" id="test_custom">';
      document.body.append(settings);
      for (const key of ['render', 'init', 'bind_actions']) if (c[key]() !== true) throw Error(key);
      if (
        !c.settings([settings]) ||
        !settings.textContent.includes('Рабочая область') ||
        !settings.querySelector('input').value ||
        !c.onSave()
      )
        throw Error('settings');
      c.onClose();
      settings.remove();
      c.advancedSettings();
    },
    { kind, permission, origin, activation },
  );
  if (activation === 'needed' || activation === 'changed') await page.locator('.activation').waitFor();
  else if (permission === 'none' || activation === 'denied') await page.getByRole('alert').waitFor();
  else await ready(page);
  return page;
}

async function finish(page) {
  assert.deepEqual(
    await page.evaluate(() => {
      widget.callbacks.destroy();
      return [
        window.errors,
        localStorage.length,
        document.querySelector('#list_page_holder').children.length,
      ];
    }),
    [[], 0, 0],
  );
  await page.close();
}

async function verifyActivation(ctx) {
  const denied = await start(ctx, 'schedule', 'admin', 'denied');
  assert.deepEqual(await denied.evaluate(() => calls), [['GET', 'bootstrap']]);
  await finish(denied);
  const done = await start(ctx, 'distribution', 'admin', 'done');
  assert.deepEqual(await done.evaluate(() => calls), [
    ['GET', 'bootstrap'],
    ['GET', 'activation'],
    ['GET', 'bootstrap'],
  ]);
  await finish(done);
  for (const kind of ['schedule', 'distribution']) {
    const page = await start(ctx, kind, 'admin', kind === 'schedule' ? 'changed' : 'needed');
    const phone = page.getByLabel('Телефон для связи');
    const consent = page.getByRole('checkbox');
    const submit = page.getByRole('button', { name: 'Активировать', exact: true });
    assert.equal(await page.locator('img').count(), 0);
    assert.equal(await consent.isChecked(), false);
    await phone.fill('+01234567');
    await consent.check();
    assert.ok(await submit.isDisabled());
    await consent.uncheck();
    await phone.fill('8 (999) 111-22-33');
    assert.ok(await submit.isDisabled());
    await consent.check();
    assert.deepEqual(await page.evaluate(() => calls), [
      ['GET', 'bootstrap'],
      ['GET', 'activation'],
    ]);
    await submit.click();
    if (kind === 'schedule') {
      await page.getByRole('alert').waitFor();
      await click(page, 'Повторить');
      await phone.waitFor();
      assert.equal(await phone.inputValue(), '');
      assert.equal(await consent.isChecked(), false);
      await phone.fill('+7 999 111-22-33');
      await consent.check();
      await submit.click();
    }
    await ready(page);
    const expected = [{ phone: '+79991112233', episode: kind + '.1.1', consent_version: 'contact-v1' }];
    if (kind === 'schedule') expected.push({ ...expected[0], episode: kind + '.2.2' });
    assert.deepEqual(await page.evaluate(() => contacts), expected);
    assert.equal(await page.locator('.activation').count(), 0);
    assert.equal(await page.evaluate(() => calls.at(-1)[1]), 'bootstrap');
    await page.evaluate(() => (window.activation = 'needed'));
    await click(page, 'Обновить данные');
    await phone.waitFor();
    assert.equal(await consent.isChecked(), false);
    await finish(page);
  }
}

async function verify(ctx) {
  await verifyActivation(ctx);
  const denied = await start(ctx, 'distribution', 'none');
  assert.deepEqual(await denied.evaluate(() => calls), [['GET', 'bootstrap']]);
  await finish(denied);
  const s = await start(ctx, 'schedule');
  await click(s, 'Добавить сотрудника');
  await click(s, 'Выбрать · Ольга Ким · 12111112');
  await click(s, 'Добавить в график');
  await ready(s);
  const person = (await config(s)).people[0];
  assert.equal(person.amoUserId, 12111112);
  assert.equal(person.personal.a, '09:00');
  assert.equal('email' in person, false);
  await click(s, 'Правка');
  await click(s, 'Выходной');
  await s.locator('[data-k="12111112|2026-12-24"]').click();
  await click(s, 'Сохранить черновик');
  await ready(s);
  assert.deepEqual((await config(s)).people[0].exceptions, {});
  await s.evaluate(() => widget.callbacks.advancedSettings());
  await click(s, 'Опубликовать · 1');
  await ready(s);
  assert.equal((await config(s)).people[0].exceptions['2026-12-24'].type, 'off');
  await click(s, 'Настройки');
  assert.equal((await config(s)).installed, false);
  await toggle(s, 'Открыть доступ к сменам');
  await ready(s);
  assert.equal((await config(s)).installed, true);
  await s.evaluate(() => (window.dropReply = true));
  const priorWrites = await s.evaluate(() => calls.filter(([method]) => method === 'POST').length);
  await toggle(s, 'Открыть доступ к сменам');
  await s.getByRole('alert').waitFor();
  await click(s, 'Обновить');
  await ready(s);
  assert.equal((await config(s)).installed, false);
  assert.equal(
    await s.evaluate(() => calls.filter(([method]) => method === 'POST').length),
    priorWrites + 1,
  );
  await finish(s);

  const d = await start(ctx, 'distribution');
  await click(d, 'Создать группу');
  await d.locator('[name=groupName]').fill('Группа');
  await d.locator('[name=pipeline]').selectOption('827');
  await d.locator('[name=stageName]').selectOption('945');
  await click(d, 'Добавить · Ольга Ким · 12111112');
  await d.locator('[data-change=manager]').selectOption('909');
  await click(d.locator('dialog'), 'Создать группу');
  await ready(d);
  const g = (await config(d)).groups[0];
  assert.deepEqual(g.group, [12111112]);
  assert.deepEqual(g.managerIds, [909]);
  assert.equal(g.active || g.keepCurrent || g.linked, false);
  assert.equal(g.pipelineId, 827);
  assert.equal(g.stageId, 945);
  await click(d, 'Симуляция');
  await click(d, 'Рассчитать');
  assert.match(await d.locator('#result').innerText(), /Без получателя · 3/);
  await click(d, 'Отмена');
  assert.equal((await config(d)).groups[0].active, false);
  await d.evaluate(() => (data.mode = 'active'));
  await click(d, 'Обновить данные');
  await ready(d);
  d.once('dialog', (dialog) => dialog.dismiss());
  await click(d, 'Запустить');
  assert.equal((await config(d)).groups[0].active, false);
  d.once('dialog', (dialog) => dialog.accept());
  await click(d, 'Запустить');
  await ready(d);
  await d.evaluate(() => {
    data.dashboard[1] = {
      cursor: 0,
      waiting: 701,
      stats: { 12111112: { day: 4, week: 5, month: 8, stage: 1 } },
      queue: [{ lead: 12, id: 0, date: data.date, time: '12:01', kind: 'waiting' }],
      history: [{ lead: 11, id: 12111112, date: data.date, time: '12:00', kind: 'kept' }],
    };
  });
  await click(d, 'Обновить данные');
  await ready(d);
  assert.equal(
    await d
      .locator('.kpi b')
      .allTextContents()
      .then((x) => x.slice(0, 2).join(',')),
    '701,4',
  );
  const before = await d.evaluate(() => JSON.stringify([calls, data]));
  await click(d, 'Симуляция');
  await click(d, 'Рассчитать');
  assert.match(await d.locator('#result').innerText(), /Без получателя · 4/);
  await click(d, 'Отмена');
  assert.equal(await d.evaluate(() => JSON.stringify([calls, data])), before);
  await click(d, 'Очередь');
  await d.getByText('№12').waitFor();
  await click(d, 'История');
  await d.getByText('Ответственный сохранён').waitFor();
  await click(d, 'Планирование');
  await click(d, 'Сохранить план');
  await ready(d);
  const saved = (await config(d)).groups[0];
  assert.equal(saved.plans['2026-12-25'][12111112], 8);
  for (const field of ['history', 'queue', 'waiting', 'stats', 'cursor'])
    assert.equal(field in saved, false);
  assert.equal('stage' in saved.members[12111112], false);
  await d.evaluate(() => {
    data.schedule_available = true;
    data.availability[12111112] = true;
  });
  await click(d, 'Обновить данные');
  await ready(d);
  await click(d, 'Настройки');
  await toggle(d, 'Учитывать смены · Группа');
  await ready(d);
  assert.ok((await config(d)).groups[0].linked);
  await d.evaluate(() => {
    data.is_admin = false;
    data.schedule_available = false;
    widget.callbacks.advancedSettings();
  });
  await ready(d);
  assert.equal(await d.getByText('Создать группу').count(), 0);
  await click(d, 'Открыть группу Группа');
  await d.getByRole('cell', { name: 'Нет подключения', exact: true }).waitFor();
  await click(d, 'Правило группы');
  assert.equal(await d.getByText('Изменить настройки').count(), 0);
  await toggle(d, 'Учитывать график работы');
  await ready(d);
  assert.equal((await config(d)).groups[0].linked, false);
  await d.evaluate(() => (window.failNext = 409));
  await click(d, 'Пауза');
  await d.getByRole('alert').waitFor();
  assert.ok((await config(d)).groups[0].active);
  await click(d, 'Обновить');
  await ready(d);
  await click(d, 'Пауза');
  await ready(d);
  assert.equal((await config(d)).groups[0].active, false);
  assert.deepEqual((await config(d)).groups[0].managerIds, [909]);
  await click(d, 'Сегодня');
  await click(d, 'Добавить сотрудника');
  await click(d, 'Выбрать · Павел <b>Р</b> · 909');
  await ready(d);
  assert.deepEqual((await config(d)).groups[0].group, [12111112, 909]);
  assert.equal(await d.locator('b b').count(), 0);
  await click(d, 'Поднять Павел <b>Р</b>');
  await ready(d);
  assert.deepEqual((await config(d)).groups[0].group, [909, 12111112]);
  await click(d, 'Лимиты · Павел <b>Р</b>');
  await d.locator('dialog [name=limit]').fill('23');
  await click(d, 'Сохранить');
  await ready(d);
  assert.equal((await config(d)).groups[0].members[909].limit, 23);
  await finish(d);
}

async function main() {
  let browser;
  try {
    execFileSync('python3', [
      path.join(__dirname, 'build.py'),
      '--core-origin',
      origin,
      '--output',
      root,
    ]);
    for (const [kind, code] of Object.entries({
      schedule: 'rkrs_work_schedule',
      distribution: 'rkrs_lead_distribution',
    })) {
      const zip = path.join(root, code, 'widget.zip');
      scripts[kind] = execFileSync('unzip', ['-p', zip, 'script.js'], { encoding: 'utf8' });
      assert.doesNotMatch(scripts[kind], /localStorage|sessionStorage|\/api\/v4|\bfetch\(|\beval\(/);
      const manifest = JSON.parse(execFileSync('unzip', ['-p', zip, 'manifest.json']));
      assert.deepEqual(manifest.locations, ['settings', 'advanced_settings']);
    }
    browser = await chromium.launch({
      headless: true,
      channel: process.env.CHROME_CHANNEL || undefined,
    });
    const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
    await ctx.route('**/*', (route) => {
      const { hostname, pathname } = new URL(route.request().url());
      if (hostname === 'crm.example.test') {
        if (pathname === '/settings')
          return route.fulfill({
            contentType: 'text/html',
            body: '<!doctype html><div id="list_page_holder"></div>',
          });
        const key = pathname.slice(1, -3);
        if (scripts[key])
          return route.fulfill({ contentType: 'application/javascript', body: scripts[key] });
      }
      errors.push('Unexpected network access ' + hostname + pathname);
      return route.abort();
    });
    await verify(ctx);
    assert.deepEqual(errors, []);
    console.log('Both Workforce widgets passed the local AMD/SDK browser tests.');
  } finally {
    await browser?.close();
    fs.rmSync(root, { recursive: true, force: true });
  }
}
main().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
