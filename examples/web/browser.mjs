// The web module in headless Chromium, against the example host. It installs
// nothing: it takes playwright-core and a Chromium from the environment.
//
//   PLAYWRIGHT=/path/to/node_modules/playwright-core \
//   CHROMIUM=/path/to/chrome-headless-shell \
//   node examples/web/browser.mjs        # from the repository's root
//
// It builds the host and runs it on a free port, logs in through the printed
// link, starts a session, sends, sees the state change live in the status
// widget and the table; in the sessions widget stops, renames, moves, hides,
// shows hidden and unhides, picks by click and by keyboard, keeps a name
// typed and not sent through a live update and a Move, moves the focus
// from Stop as it turns off, and follows a rename from another page; then
// restarts the
// host on the same port and checks that the page comes back by itself and
// still follows. Guard's CSP is never broken and nothing is logged as an
// error, but the refused connections while the host is down.

import { spawn, execFileSync } from 'node:child_process';
import { createRequire } from 'node:module';
import { mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const { PLAYWRIGHT, CHROMIUM } = process.env;
if (!PLAYWRIGHT || !CHROMIUM) {
  console.error('set PLAYWRIGHT (a playwright-core folder) and CHROMIUM (a Chromium binary)');
  process.exit(2);
}
const { chromium } = createRequire(import.meta.url)(PLAYWRIGHT);

const began = Date.now();
const failures = [];
const check = (ok, what) => { console.log((ok ? 'ok   ' : 'FAIL ') + what); if (!ok) failures.push(what); };

for (const f of ['web/client.js', 'web/status.js', 'web/sessions.js', 'examples/web/app.js']) {
  check(!/innerHTML|outerHTML|insertAdjacentHTML|document\.write|setAttribute\(['"]style/.test(readFileSync(f, 'utf8')),
    `${f} never writes HTML or a style attribute`);
}

const dir = mkdtempSync(join(tmpdir(), 'bittle-web-'));
const bin = join(dir, 'webex');
execFileSync('go', ['build', '-o', bin, './examples/web'], { stdio: 'inherit' });

let server = null;
function start(addr) {
  const p = spawn(bin, ['-addr', addr, '-dir', join(dir, 'data')], { stdio: ['ignore', 'pipe', 'pipe'] });
  server = p;
  return new Promise((resolve, reject) => {
    let out = '', err = '';
    const look = () => {
      const link = out.match(/http:\/\/\S+\/_bittle\/login\?code=\w+/);
      const at = err.match(/http:\/\/([\d.:]+)\//);
      if (link && at) resolve({ link: link[0], addr: at[1] });
    };
    p.stdout.on('data', (d) => { out += d; look(); });
    p.stderr.on('data', (d) => { err += d; look(); });
    p.on('exit', (code) => reject(new Error(`host exited ${code}: ${err}`)));
  });
}
function stop() {
  const p = server;
  server = null;
  return new Promise((resolve) => { p.on('exit', resolve); p.kill('SIGKILL'); });
}

let browser;
try {
  const first = await start('127.0.0.1:0');
  browser = await chromium.launch({ executablePath: CHROMIUM });
  const page = await browser.newPage();
  const errors = [];
  let down = false; // the host is down: refused connections are expected
  page.on('console', (m) => {
    if (m.type() !== 'error') return;
    if (down && /Failed to load resource|ERR_CONNECTION|ERR_EMPTY_RESPONSE|network/i.test(m.text())) return;
    errors.push(m.text());
  });
  page.on('pageerror', (e) => errors.push(String(e)));
  await page.addInitScript(() => {
    window.__csp = [];
    document.addEventListener('securitypolicyviolation', (e) => window.__csp.push(e.violatedDirective + ' ' + e.blockedURI));
  });

  // Log in through the link: guard's page refreshes to the app.
  await page.goto(first.link);
  await page.waitForURL(`http://${first.addr}/`);
  await page.locator('#connection', { hasText: 'Live' }).waitFor();
  check(true, 'logged in through the link; the event stream is open');

  const what = page.locator('#status .b-what');
  const row = (text) => page.locator('#sessions .b-row', { hasText: text });

  // Start, then send: the state changes live.
  await page.fill('#start input[name=name]', 'first');
  await page.fill('#start input[name=folder]', 'demo');
  await page.click('#start button');
  await row('first').waitFor();
  await page.locator('#status .b-name', { hasText: 'first' }).waitFor();
  check(await what.textContent() === 'idle', 'a started session is in the table and the status, idle');

  let t = Date.now();
  await page.fill('#send textarea', 'hello');
  await page.click('#send button');
  await page.locator('#status .b-what', { hasText: 'running' }).waitFor();
  const toRunning = Date.now() - t;
  await page.locator('#status .b-doing', { hasText: 'program 1: for i in' }).waitFor();
  await page.locator('#sessions .b-row .b-state', { hasText: 'running' }).waitFor();
  check(true, `sent; running shown live after ${toRunning} ms, in the status and the table, with what runs`);
  await page.locator('#status .b-time', { hasText: /for [1-9] s/ }).waitFor();
  check(true, 'the status counts how long');

  const w = (sel, o) => page.locator('#sessions ' + sel, o); // in the sessions widget
  t = Date.now();
  await w('.b-stop').click();
  await page.locator('#status .b-what', { hasText: 'idle' }).waitFor();
  const toIdle = Date.now() - t;
  check(await page.locator('#status .b-doing').textContent() === '', `stopped from the widget: idle after ${toIdle} ms`);
  await w('.b-stop[disabled]').waitFor();
  check(true, 'Stop is off while the session is idle');
  check(await page.evaluate(() => document.activeElement.matches('#sessions legend')),
    'the focus went from Stop, as it turned off, to the legend, not the page');

  // Rename, move, hide, show hidden, unhide: all in the widget.
  await w('.b-rename input').fill('renamed');
  await w('.b-rename button').click();
  await row('renamed').waitFor();
  await w('legend', { hasText: 'renamed' }).waitFor();
  await w('.b-move input').fill('elsewhere');
  await w('.b-move input').press('Enter');
  await row('elsewhere').waitFor();
  await w('.b-hide').click();
  await row('renamed').waitFor({ state: 'detached' });
  check(await w('.b-hide').textContent() === 'Unhide', 'a hidden session can be unhidden');
  check(await page.evaluate(async () => (await (await fetch('/api/sessions/1')).json()).hidden), 'the record says hidden');
  await w('.b-show input').check();
  await row('renamed').waitFor();
  await w('.b-hide').click();
  await w('.b-show input').uncheck();
  await row('renamed').waitFor();
  check(!await page.evaluate(async () => (await (await fetch('/api/sessions/1')).json()).hidden), 'unhidden');
  check(true, 'renamed, moved (Enter in the box), hidden, shown when asked for, and unhidden');

  // Select: by click and by keyboard, as {n}; the page shows that session.
  await page.evaluate(() => {
    window.__picked = [];
    document.addEventListener('select', (e) => { if (e.target.id === 'sessions') window.__picked.push(e.detail?.n); });
  });
  await page.fill('#start input[name=name]', 'second');
  await page.click('#start button');
  await row('second').waitFor();
  await row('renamed').click();
  await page.locator('#status .b-name', { hasText: 'renamed' }).waitFor();
  await w('.b-scroller').focus();
  await page.keyboard.press('End');
  await page.keyboard.press('Enter');
  await page.locator('#status .b-name', { hasText: 'second' }).waitFor();
  await w('.b-rename input').selectText(); // a native select event must not pass for a pick
  let picked = await page.evaluate(() => window.__picked);
  check(JSON.stringify(picked) === '[1,2]', `select fired with the session's number, by click and by Enter: ${JSON.stringify(picked)}`);
  await w('.b-rename input').focus();
  await page.keyboard.press('Tab');
  check(await page.evaluate(() => document.activeElement.textContent) === 'Rename', 'the actions are reached with Tab');

  // A name typed but not sent survives a live update and a Move.
  await w('.b-rename input').fill('typed');
  await w('.b-move input').focus();
  await page.evaluate(() => fetch('/api/sessions/2/move', { method: 'POST', headers: { 'X-Bittle': '1' }, body: '{"folder":"afar"}' }));
  await row('afar').waitFor();
  await page.waitForFunction(() => document.querySelector('#sessions .b-move input').value === 'afar');
  check(await w('.b-rename input').inputValue() === 'typed', 'a live update keeps a name typed and not sent, and shows the new folder');
  await w('.b-move input').fill('moved');
  await w('.b-move input').press('Enter');
  await row('moved').waitFor();
  check(await w('.b-rename input').inputValue() === 'typed' && await w('.b-move input').inputValue() === 'moved',
    'a Move keeps a name typed and not sent');
  await w('.b-rename button').click();
  await row('typed').waitFor();
  check(true, 'and Rename sends it');

  // Another client renames the picked session: the list and the widget follow.
  const elsewhere = await browser.newContext(); // another client, with the same login
  await elsewhere.addCookies(await page.context().cookies());
  const other = await elsewhere.newPage();
  other.on('console', (m) => { if (m.type() === 'error') errors.push('other: ' + m.text()); });
  await other.goto(`http://${first.addr}/`);
  t = Date.now();
  await other.evaluate(() => fetch('/api/sessions/2/rename', { method: 'POST', headers: { 'X-Bittle': '1' }, body: '{"name":"from afar"}' }));
  await row('from afar').waitFor();
  await w('legend', { hasText: 'from afar' }).waitFor();
  check(await w('.b-rename input').inputValue() === 'from afar', `another client's rename shown live, in ${Date.now() - t} ms`);
  await elsewhere.close();
  check(await page.textContent('#error') === '' && await page.textContent('#sessions > .bittle-error') === '', 'no action failed');
  await row('renamed').click();
  await page.locator('#status .b-name', { hasText: 'renamed' }).waitFor();

  // A restart: the page notices, comes back by itself and still follows.
  down = true;
  t = Date.now();
  await stop();
  await page.locator('#connection', { hasText: /Connecting|Offline/ }).waitFor();
  const noticed = Date.now() - t;
  await start(first.addr);
  t = Date.now();
  await page.locator('#connection', { hasText: 'Live' }).waitFor({ timeout: 20000 });
  const back = Date.now() - t;
  down = false;
  check(true, `the drop was noticed in ${noticed} ms; live again ${back} ms after the restart`);
  await page.fill('#send textarea', 'again');
  await page.click('#send button');
  await page.locator('#status .b-what', { hasText: 'running' }).waitFor();
  await w('.b-stop').click();
  await page.locator('#status .b-what', { hasText: 'idle' }).waitFor();
  check(await page.textContent('#error') === '', 'after the restart a send runs and a stop stops, live');

  const csp = await page.evaluate(() => window.__csp);
  check(csp.length === 0, `no CSP violations ${csp.join(', ')}`);
  check(errors.length === 0, `no console errors ${errors.join(' | ')}`);
} catch (err) {
  check(false, String(err.stack || err));
} finally {
  await browser?.close();
  if (server) await stop();
  rmSync(dir, { recursive: true, force: true });
}
console.log(`${failures.length ? 'FAIL' : 'ok'} in ${((Date.now() - began) / 1000).toFixed(1)} s`);
process.exit(failures.length ? 1 : 0);
