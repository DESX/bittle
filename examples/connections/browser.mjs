// The connections widget in headless Chromium, against the example host
// with its fake endpoint. It installs nothing: it takes playwright-core and
// a Chromium from the environment.
//
//   PLAYWRIGHT=/path/to/node_modules/playwright-core \
//   CHROMIUM=/path/to/chrome-headless-shell \
//   node examples/connections/browser.mjs        # from the repository's root
//
// It logs in through the printed link, adds a connection with the keyboard,
// logs in to it (a password box, cleared after the send), sees it ready and
// checked, sees a refused key turn it to needs login with the reason, logs
// out, and edits it; it sees a connection that another tab adds within 1 s,
// without polling. Guard's CSP is never broken, nothing is logged as an
// error, and no answer the page got holds the key.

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

for (const f of ['connections/connections.js', 'examples/connections/index.html']) {
  check(!/innerHTML|outerHTML|insertAdjacentHTML|document\.write|setAttribute\(['"]style|<style|\sstyle=/.test(readFileSync(f, 'utf8')),
    `${f} never writes HTML or a style`);
}

const dir = mkdtempSync(join(tmpdir(), 'bittle-connections-'));
const bin = join(dir, 'connex');
execFileSync('go', ['build', '-o', bin, './examples/connections'], { stdio: 'inherit' });

const server = spawn(bin, ['-addr', '127.0.0.1:0', '-dir', join(dir, 'data'), '-fake'], { stdio: ['ignore', 'pipe', 'pipe'] });
const started = new Promise((resolve, reject) => {
  let out = '', err = '';
  const look = () => {
    const link = out.match(/http:\/\/\S+\/_bittle\/login\?code=\w+/);
    const at = err.match(/ http:\/\/([\d.:]+)\/\n/);
    const fake = err.match(/fake endpoint (\S+)/);
    if (link && at && fake) resolve({ link: link[0], addr: at[1], fake: fake[1] });
  };
  server.stdout.on('data', (d) => { out += d; look(); });
  server.stderr.on('data', (d) => { err += d; look(); });
  server.on('exit', (code) => reject(new Error(`host exited ${code}: ${err}`)));
});

const KEY = 'sk-' + Math.random().toString(36).slice(2) + Math.random().toString(36).slice(2);
let browser;
try {
  const { link, addr, fake } = await started;
  browser = await chromium.launch({ executablePath: CHROMIUM });
  const page = await browser.newPage();
  const errors = [];
  const answers = [];
  let refusing = false; // the refused login below is a 400 the browser logs
  page.on('console', (m) => { if (m.type() === 'error' && !(refusing && /status of 400/.test(m.text()))) errors.push(m.text()); });
  page.on('pageerror', (e) => errors.push(String(e)));
  page.on('response', async (r) => { try { answers.push(r.url() + ' ' + await r.text()); } catch { /* a redirect or a stream */ } });
  await page.addInitScript(() => {
    window.__csp = [];
    document.addEventListener('securitypolicyviolation', (e) => window.__csp.push(e.violatedDirective + ' ' + e.blockedURI));
  });

  await page.goto(link);
  await page.waitForURL(`http://${addr}/`);
  await page.locator('bittle-connections caption', { hasText: 'Model connections' }).waitFor();
  await page.locator('bittle-connections td', { hasText: 'No connections yet.' }).waitFor();
  check(true, 'logged in; the widget shows an empty list');

  // Add one with the keyboard only.
  await page.locator('button', { hasText: 'Add a connection' }).focus();
  await page.keyboard.press('Enter');
  const name = page.getByLabel('Name', { exact: true });
  check(await name.evaluate((e) => e === document.activeElement), 'the add form opens with the focus in its first box');
  await page.keyboard.type('fake');
  await page.keyboard.press('Tab');
  await page.keyboard.type(fake);
  await page.keyboard.press('Tab');
  await page.keyboard.type('m');
  await page.keyboard.press('Enter');
  const row = page.locator('bittle-connections tr.b-row', { hasText: 'fake' });
  await row.locator('.b-what', { hasText: 'needs login' }).waitFor();
  check(await page.locator('bittle-connections .b-panel').isHidden(), 'added with the keyboard: needs login, and the form is gone');

  // Log in: a password box, not remembered, cleared once sent.
  await page.getByRole('button', { name: 'Log in to fake' }).click();
  const box = page.getByLabel('Key');
  check(await box.getAttribute('type') === 'password' && await box.getAttribute('autocomplete') === 'new-password',
    'the key goes in a password box with autocomplete new-password');
  check(await page.locator('bittle-connections .b-panel .b-where').textContent() === `To ${fake}`, 'the login form shows the URL');
  await box.fill(KEY);
  const handle = await box.elementHandle();
  await box.press('Enter');
  await row.locator('.b-what', { hasText: /^ready$/ }).waitFor();
  check(await handle.evaluate((e) => e.value === '' && !e.isConnected), 'logged in: ready, and the box is cleared and gone');

  await page.getByRole('button', { name: 'Check fake' }).click();
  await page.waitForTimeout(300);
  check(await row.locator('.b-what').textContent() === 'ready', 'a check of the fake endpoint keeps it ready');

  // A key the endpoint refuses: needs login, and why.
  await page.getByRole('button', { name: 'Log in to fake' }).click();
  await page.getByLabel('Key').fill('bad-' + KEY);
  await page.getByLabel('Key').press('Enter');
  await row.locator('.b-what', { hasText: /^ready$/ }).waitFor();
  await page.getByRole('button', { name: 'Check fake' }).click();
  await row.locator('.b-what', { hasText: 'needs login' }).waitFor();
  check(/401/.test(await row.locator('.b-why').textContent()), 'a refused key turns it to needs login, with the 401');

  await page.getByRole('button', { name: 'Log in to fake' }).click();
  await page.getByLabel('Key').fill(KEY);
  await page.getByLabel('Key').press('Enter');
  await row.locator('.b-what', { hasText: /^ready$/ }).waitFor();
  await page.getByRole('button', { name: 'Log out of fake' }).click();
  await row.locator('.b-what', { hasText: 'needs login' }).waitFor();
  check(true, 'logged in again, then out: needs login');

  // Another tab changes the URL while the login form is open: refused.
  await page.getByRole('button', { name: 'Log in to fake' }).click();
  await page.getByLabel('Key').fill(KEY);
  const moved = fake + '/';
  check(await page.evaluate(async (url) => (await fetch('/api/connections/fake', { method: 'POST', headers: { 'X-Bittle': '1' },
    body: JSON.stringify({ name: 'fake', url, model: 'm', method: 'bearer' }) })).ok, moved), 'another tab edits the URL');
  refusing = true;
  await page.getByLabel('Key').press('Enter');
  await page.locator('bittle-connections .bittle-error', { hasText: 'changed since this form was opened' }).waitFor();
  refusing = false;
  check(await row.locator('.b-what').textContent() === 'needs login', 'a login for the URL the form showed is refused after an edit');
  await page.getByRole('button', { name: 'Log in to fake' }).click();
  await page.getByLabel('Key').fill(KEY);
  await page.getByLabel('Key').press('Enter');
  await row.locator('.b-what', { hasText: /^ready$/ }).waitFor();
  check(true, 'a new form, for the new URL, logs in');

  // Edit: a new model; Escape closes a form.
  await page.getByRole('button', { name: 'Edit fake' }).click();
  await page.getByLabel('Model').fill('m2');
  await page.getByLabel('Model').press('Enter');
  await row.locator('td', { hasText: 'm2' }).waitFor();
  await page.getByRole('button', { name: 'Edit fake' }).click();
  await page.keyboard.press('Escape');
  check(await page.locator('bittle-connections .b-panel').isHidden(), 'edited; Escape closes the form');
  check(await page.textContent('bittle-connections .bittle-error') === '', 'no action failed');

  // Another client adds a connection: this page shows it within 1 s, from
  // the event stream, and reads nothing while nothing changes.
  await page.waitForTimeout(500); // the events of this page's own changes
  let reads = 0;
  page.on('request', (r) => { if (/\/api\/connections(\?|$)/.test(r.url())) reads++; });
  await page.waitForTimeout(3500);
  check(reads === 0, `no polling: ${reads} reads in 3.5 s of quiet`);
  const second = await browser.newContext(); // another client, with the same login
  await second.addCookies(await page.context().cookies());
  const other = await second.newPage();
  await other.goto(`http://${addr}/`);
  await other.locator('bittle-connections tr.b-row', { hasText: 'fake' }).waitFor();
  const sent = Date.now();
  check(await other.evaluate(async (url) => (await fetch('/api/connections', { method: 'POST', headers: { 'X-Bittle': '1' },
    body: JSON.stringify({ name: 'second', url, method: 'none' }) })).ok, fake), 'another client adds a connection');
  await page.locator('bittle-connections tr.b-row', { hasText: 'second' }).waitFor({ timeout: 1000 });
  check(Date.now() - sent <= 1000, `another client's change shows within 1 s (${Date.now() - sent} ms)`);
  await second.close();

  const csp = await page.evaluate(() => window.__csp);
  check(csp.length === 0, `no CSP violations ${csp.join(', ')}`);
  check(errors.length === 0, `no console errors ${errors.join(' | ')}`);
  check(answers.length > 5 && !answers.some((a) => a.includes(KEY.slice(3)) || a.includes(KEY.slice(-6))),
    `no answer of ${answers.length} holds the key or its end`);
} catch (err) {
  check(false, String(err.stack || err));
} finally {
  await browser?.close();
  server.kill('SIGKILL');
  rmSync(dir, { recursive: true, force: true });
}
const took = (Date.now() - began) / 1000;
check(took < 30, `under 30 s`);
console.log(`${failures.length ? 'FAIL' : 'ok'} in ${took.toFixed(1)} s`);
process.exit(failures.length ? 1 : 0);
