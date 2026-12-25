// The settings widgets in headless Chromium, against the example host. It
// installs nothing: it takes playwright-core and a Chromium from the
// environment.
//
//   PLAYWRIGHT=/path/to/node_modules/playwright-core \
//   CHROMIUM=/path/to/chrome-headless-shell \
//   node examples/settings/browser.mjs        # from the repository's root
//
// It builds the host and runs it on a free port, logs in through the printed
// link, changes a default, has an invalid value refused, starts a session
// from the form (a bad hop refused first), sees the default reach it, changes
// the session's own reply cap and sees the next program asked with it, and
// sees a change made in another tab within 1 s, without polling. Every
// control has a name, guard's CSP is never broken and nothing is logged as
// an error.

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

for (const f of ['settings/settings.js', 'settings/new-session.js', 'examples/settings/app.js']) {
  check(!/innerHTML|outerHTML|insertAdjacentHTML|document\.write|\.style\b|setAttribute\(['"]style/.test(readFileSync(f, 'utf8')),
    `${f} never writes HTML or a style`);
}

const dir = mkdtempSync(join(tmpdir(), 'bittle-settings-'));
const bin = join(dir, 'settingsex');
execFileSync('go', ['build', '-o', bin, './examples/settings'], { stdio: 'inherit' });

let server = null;
function start() {
  const p = spawn(bin, ['-addr', '127.0.0.1:0', '-dir', join(dir, 'data')], { stdio: ['ignore', 'pipe', 'pipe'] });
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

let browser;
try {
  const first = await start();
  browser = await chromium.launch({ executablePath: CHROMIUM });
  const page = await browser.newPage();
  page.setDefaultTimeout(10000);
  const errors = [];
  let refused = 0; // the browser logs each 400, the answer to a refused value
  page.on('console', (m) => {
    if (m.type() !== 'error') return;
    if (/status of 400/.test(m.text())) refused++; else errors.push(m.text());
  });
  page.on('pageerror', (e) => errors.push(String(e)));
  await page.addInitScript(() => {
    window.__csp = [];
    document.addEventListener('securitypolicyviolation', (e) => window.__csp.push(e.violatedDirective + ' ' + e.blockedURI));
  });

  await page.goto(first.link);
  await page.waitForURL(`http://${first.addr}/`);
  await page.locator('#connection', { hasText: 'Live' }).waitFor();
  check(true, 'logged in through the link');

  const line = (editor, name) => page.locator(`#${editor} .b-setting[data-name=${name}]`);
  // set types a value into a setting's input and leaves it, which sends it.
  const set = async (editor, name, value) => {
    const input = line(editor, name).locator('input').first();
    await input.fill(value);
    await input.press('Tab');
  };

  // A default changes, and an invalid one is refused with the server's words.
  await set('defaults', 'max_tokens', '300');
  await page.locator('#defaults .b-setting.b-own[data-name=max_tokens]').waitFor();
  check(true, 'a default changed: max_tokens 300, marked as set');
  await set('defaults', 'shown', '50');
  await line('defaults', 'shown').locator('.bittle-error', { hasText: 'below the least, 100' }).waitFor();
  check(await line('defaults', 'shown').locator('input').getAttribute('aria-invalid') === 'true', 'an invalid default is refused, shown and marked invalid');
  await set('defaults', 'shown', '9000');
  await line('defaults', 'shown').locator('.bittle-error').waitFor({ state: 'hidden' });
  check(true, 'fixed, the error goes');

  // The form has the defaults filled in; a bad hop is refused, then it starts.
  const form = page.locator('#new');
  await page.waitForFunction(() => document.querySelector('#new .b-fields input')?.value === 'fake');
  await form.getByLabel('Name').fill('first');
  await form.getByLabel('Folder').fill('demo');
  await form.getByRole('button', { name: 'Add hop' }).click();
  await form.getByLabel('Hop 1: user@host').fill('-oProxyCommand=x');
  await form.getByRole('button', { name: 'Start' }).click();
  await form.locator('.bittle-error', { hasText: 'needs a name' }).waitFor();
  check(true, 'a hop that could pass for an option is refused');
  await form.getByLabel('Hop 1: kind').selectOption('docker');
  check(await form.getByLabel('Hop 1: port').isHidden(), 'a container hop has no port');
  await form.getByRole('button', { name: 'Remove hop 1' }).click();
  await form.getByRole('button', { name: 'Start' }).click();
  await page.locator('#session-title', { hasText: 'Session 1: first' }).waitFor();
  const s = await page.evaluate(async () => (await fetch('/api/sessions/1')).json());
  check(s.name === 'first' && s.folder === 'demo', `started from the form, named and in its folder (${s.name}, ${s.folder})`);

  // The default reaches it.
  await line('own', 'max_tokens').locator('.b-help', { hasText: 'inherited: 300' }).waitFor();
  const send = async (text) => {
    await page.locator('#status .b-what', { hasText: 'idle' }).waitFor();
    await page.fill('#send textarea', text);
    await page.click('#send button');
  };
  await send('hello');
  await page.locator('#status .b-doing', { hasText: 'max_tokens=300' }).waitFor();
  check(true, 'its first program was asked with the default cap, 300');

  // Its own value, and Reconfigure: the next program is asked with it.
  await set('own', 'max_tokens', '700');
  await page.locator('#own .b-setting.b-own[data-name=max_tokens]').waitFor();
  await send('again');
  await page.locator('#status .b-doing', { hasText: 'max_tokens=700' }).waitFor();
  check(true, 'its own cap, 700, took effect at the next prompt');
  await set('own', 'max_tokens', 'lots');
  await line('own', 'max_tokens').locator('.bittle-error', { hasText: 'not a number' }).waitFor();
  check(await page.evaluate(async () => (await (await fetch('/api/settings/values?scope=session&session=1')).json())
    .settings.find((x) => x.name === 'max_tokens').value) === '700', 'an invalid own value is refused and nothing changed');
  await line('own', 'max_tokens').getByRole('button', { name: 'Reset Reply cap' }).click();
  await page.waitForFunction(() => !document.querySelector('#own .b-setting[data-name=max_tokens]').classList.contains('b-own'));
  check(await line('own', 'max_tokens').locator('input').inputValue() === '300', 'reset: it inherits the default again');

  // Its own look: a row is a grid without any page CSS for it.
  check(await line('defaults', 'shown').evaluate((e) => getComputedStyle(e).display) === 'grid', 'settings.css lays a row out');

  // Another client changes a default: this page shows it within 1 s, from
  // the event stream, and reads nothing while nothing changes.
  await page.waitForTimeout(500); // the events of this page's own changes
  let reads = 0;
  page.on('request', (r) => { if (r.url().includes('/api/settings/values')) reads++; });
  await page.waitForTimeout(3500);
  check(reads === 0, `no polling: ${reads} reads in 3.5 s of quiet`);
  const second = await browser.newContext(); // another client, with the same login
  await second.addCookies(await page.context().cookies());
  const other = await second.newPage();
  await other.goto(`http://${first.addr}/`);
  await other.locator('#connection', { hasText: 'Live' }).waitFor();
  const otherInput = other.locator('#defaults .b-setting[data-name=max_tokens] input');
  await otherInput.fill('450');
  const sent = Date.now();
  await otherInput.press('Tab');
  await page.waitForFunction(() => document.querySelector('#defaults .b-setting[data-name=max_tokens] input').value === '450', null, { timeout: 1000 });
  check(Date.now() - sent <= 1000, `another client's change shows within 1 s (${Date.now() - sent} ms)`);
  await line('own', 'max_tokens').locator('.b-help', { hasText: 'inherited: 450' }).waitFor({ timeout: 1000 });
  check(true, "and reaches the session's editor");
  await second.close();

  // Every control has a name, and can take the focus.
  const unnamed = await page.evaluate(() => [...document.querySelectorAll('bittle-settings, bittle-new-session')]
    .flatMap((w) => [...w.querySelectorAll('input, select, button')])
    .filter((e) => !e.hidden && !(e.labels?.length || e.getAttribute('aria-label') || e.textContent.trim()) || e.tabIndex < 0)
    .map((e) => e.outerHTML.slice(0, 80)));
  check(unnamed.length === 0, `every control has a name and takes the focus ${unnamed.join(' ')}`);

  const csp = await page.evaluate(() => window.__csp);
  check(csp.length === 0, `no CSP violations ${csp.join(', ')}`);
  check(errors.length === 0 && refused === 3, `no console errors but the ${refused} refusals ${errors.join(' | ')}`);
} catch (err) {
  check(false, String(err.stack || err));
} finally {
  await browser?.close();
  if (server) { server.removeAllListeners('exit'); server.kill('SIGKILL'); }
  rmSync(dir, { recursive: true, force: true });
}
console.log(`${failures.length ? 'FAIL' : 'ok'} in ${((Date.now() - began) / 1000).toFixed(1)} s`);
process.exit(failures.length ? 1 : 0);
