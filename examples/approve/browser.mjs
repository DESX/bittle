// The approve module in headless Chromium, against the example host. It
// installs nothing: it takes playwright-core and a Chromium from the
// environment.
//
//   PLAYWRIGHT=/path/to/node_modules/playwright-core \
//   CHROMIUM=/path/to/chrome-headless-shell \
//   node examples/approve/browser.mjs        # from the repository's root
//
// It builds the host and runs it on a free port, logs in through the printed
// link, and for three messages sees the held program live in the widget:
// it approves the first with the keyboard, edits the second and sees the
// edited one run, and rejects the third with a reason, which the agent's
// next program, also held, quotes. Then a fourth waits
// across a restart of the host and is approved after it. Guard's CSP is
// never broken and nothing is logged as an error, but the refused
// connections while the host is down.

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

for (const f of ['approve/approve.js', 'examples/approve/app.js']) {
  check(!/innerHTML|outerHTML|insertAdjacentHTML|document\.write|setAttribute\(['"]style|\.style\b/.test(readFileSync(f, 'utf8')),
    `${f} never writes HTML or a style`);
}

const dir = mkdtempSync(join(tmpdir(), 'bittle-approve-'));
const bin = join(dir, 'approveex');
execFileSync('go', ['build', '-o', bin, './examples/approve'], { stdio: 'inherit' });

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
  let down = false;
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

  await page.goto(first.link);
  await page.waitForURL(`http://${first.addr}/`);
  check(true, 'logged in through the link');

  const widget = page.locator('bittle-approve');
  const state = page.locator('#status .b-what');
  const output = (n) => page.evaluate(async (n) => (await fetch(`/api/sessions/1/programs/${n}/output`)).text(), n);
  const send = async (text) => {
    await page.fill('#send textarea', text);
    await page.click('#send button');
  };
  const held = async (n) => {
    await page.locator('bittle-approve .b-head', { hasText: `Program ${n} waits` }).waitFor();
    await state.filter({ hasText: 'approval' }).waitFor();
  };
  const idle = () => state.filter({ hasText: 'idle' }).waitFor();

  // 1. Approve, by the keyboard: Tab from the program reaches Approve.
  let t = Date.now();
  await send('first');
  await held(1);
  const shown = Date.now() - t;
  check(await page.textContent('bittle-approve .b-program') === 'echo "hello from the agent"\nbittle done "finished"',
    `the held program is shown live, ${shown} ms after the send`);
  check(await widget.getAttribute('role') === 'region' && !!(await widget.getAttribute('aria-label')), 'the widget is a labelled region');
  check(await page.locator('bittle-approve .b-program').evaluate((e) => getComputedStyle(e).fontFamily.includes('mono') && getComputedStyle(e).overflow === 'auto'),
    'the program is monospace and scrolls');
  await page.focus('bittle-approve .b-program');
  await page.keyboard.press('Tab');
  check(await page.evaluate(() => document.activeElement.textContent) === 'Approve', 'Tab goes from the program to Approve');
  await page.keyboard.press('Enter');
  await idle();
  check(await widget.isHidden(), 'approved: the widget hides');
  check((await output(1)).includes('hello from the agent'), 'the approved program ran');

  // 2. Edit: the edited program runs, not the proposed one.
  await send('second');
  await held(2);
  await page.click('bittle-approve button:text-is("Edit")');
  const box = page.locator('bittle-approve textarea');
  check(await box.inputValue() === 'echo "hello from the agent"\nbittle done "finished"' &&
    await page.evaluate(() => document.activeElement.tagName) === 'TEXTAREA', 'Edit opens the program in a focused textarea');
  await box.fill('echo "edited by the person"\nbittle done "edited"');
  await page.keyboard.press('Control+Enter');
  await idle();
  const ran = await output(2);
  check(ran.includes('edited by the person') && !ran.includes('hello'), 'the edited program ran, as edited');

  // 3. Reject with a reason: nothing runs, and the agent is told why; its
  // answer, a program too, waits in turn.
  await send('third');
  await held(3);
  await page.fill('bittle-approve .b-reason', "not now; it's late");
  await page.keyboard.press('Enter');
  await page.locator('bittle-approve .b-program', { hasText: 'You said: not now it s late' }).waitFor();
  check(await page.locator('bittle-approve .b-reason').inputValue() === '', 'rejected: the agent was told the reason, and its answer waits');
  await page.click('bittle-approve button:text-is("Approve")');
  await idle();
  check((await output(3)).length === 0 && await widget.isHidden(), 'program 3 is the answer, not the rejected one');

  // 4. A held program across a restart of the host.
  await send('fourth');
  await held(4);
  down = true;
  await stop();
  await start(first.addr);
  await held(4); // the event stream comes back and the widget reads again
  down = false;
  check(true, 'after a restart the program still waits, and the widget shows it');
  await page.click('bittle-approve button:text-is("Approve")');
  await idle();
  check((await output(4)).includes('hello from the agent'), 'approved after the restart, it ran');
  check(await page.textContent('#error') === '' && await page.textContent('bittle-approve .bittle-error') === '', 'no action failed');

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
