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
// it approves the first with the keyboard once Approve is armed, a second
// after the program came; edits the second, first with a syntax error that
// is refused with bash's words and leaves the edit as it was, and sees the
// edited one run; and rejects the third with a reason, which the agent's
// next program, also held, quotes, and which a click right away does not
// approve. A program that moves under the pointer disarms Approve again, as
// does taking the widget out of the page and putting it back. The
// past decisions are listed, folded. Then a fourth waits across a restart of
// the host and is approved after it. Guard's CSP is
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
    if (/status of 422/.test(m.text())) return; // the refused edit, which is checked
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
  const approveButton = page.locator('bittle-approve button:text-is("Approve")');
  // armed waits for Approve to work and says after how many ms it did.
  const armed = async () => {
    const t = Date.now();
    await page.waitForFunction(() => !document.querySelector('bittle-approve .b-actions button').disabled);
    return Date.now() - t;
  };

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
  check(await approveButton.isDisabled(), 'Approve does nothing while the program is new');
  const wait = await armed();
  check(wait >= 600 && wait < 2000, `Approve is armed about a second after the program came (${wait} ms after the checks)`);
  await page.focus('bittle-approve .b-program');
  await page.keyboard.press('Tab');
  check(await page.evaluate(() => document.activeElement.textContent) === 'Approve', 'Tab goes from the program to Approve');
  await page.keyboard.press('Enter');
  await idle();
  check(await page.locator('bittle-approve .b-job').isHidden() && await page.locator('bittle-approve summary').textContent() === 'Past decisions (1)',
    'approved: the job hides, and the past shows one decision');
  check((await output(1)).includes('hello from the agent'), 'the approved program ran');

  // 2. Edit: the edited program runs, not the proposed one.
  await send('second');
  await held(2);
  await page.click('bittle-approve button:text-is("Edit")');
  const box = page.locator('bittle-approve textarea');
  check(await box.inputValue() === 'echo "hello from the agent"\nbittle done "finished"' &&
    await page.evaluate(() => document.activeElement.tagName) === 'TEXTAREA', 'Edit opens the program in a focused textarea');
  const broken = 'echo "edited by the person"\nif true; then\nbittle done "edited"';
  await box.fill(broken);
  await page.keyboard.press('Control+Enter');
  await page.locator('bittle-approve .bittle-error', { hasText: 'syntax error' }).waitFor();
  const said = await page.textContent('bittle-approve .bittle-error');
  check(/not run: .*line \d+: syntax error/.test(said), `a syntax error is refused with bash's words: ${said}`);
  check(await box.inputValue() === broken && await box.isVisible() && (await state.textContent()).includes('approval'),
    'the edit stays as the person wrote it, and the job still waits');
  await box.fill('echo "edited by the person"\nif true; then :; fi\nbittle done "edited"');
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
  // The new program came where the old one was: a click on Approve now is
  // one aimed at the old one, and does nothing.
  check(await approveButton.isDisabled(), 'Approve is disarmed when another program comes');
  await approveButton.click({ force: true, timeout: 1000 }).catch(() => {});
  await page.waitForTimeout(300);
  check((await state.textContent()).includes('approval'), 'a click on Approve right after the program came approves nothing');
  await armed();
  // A program that moves disarms Approve again: Edit and Cancel move it.
  await page.click('bittle-approve button:text-is("Edit")');
  await page.click('bittle-approve button:text-is("Cancel edit")');
  check(await approveButton.isDisabled(), 'Approve is disarmed when the program moves');
  const again = await armed();
  check(again >= 700, `and armed again once it stays put (${again} ms)`);
  // Moved in the page: the widget taken out and put back is watched anew.
  await widget.evaluate((w) => { const at = w.parentNode, next = w.nextSibling; w.remove(); at.insertBefore(w, next); });
  check(await approveButton.isDisabled(), 'Approve is disarmed when the widget is put back in the page');
  const back = await armed();
  check(back >= 700 && back < 2000, `and armed again about a second later (${back} ms)`);
  await widget.evaluate((w) => { const d = document.createElement('div'); d.id = 'shift'; d.textContent = 'a line above'; w.before(d); });
  await page.waitForTimeout(100);
  check(await approveButton.isDisabled(), 'and still watched: a layout shift above it disarms Approve');
  await widget.evaluate(() => document.getElementById('shift').remove());
  await armed();
  await approveButton.click();
  await idle();
  check((await output(3)).length === 0, 'program 3 is the answer, not the rejected one');

  // The past decisions, folded until opened, the latest first.
  const past = page.locator('bittle-approve details');
  await page.locator('bittle-approve summary', { hasText: 'Past decisions (4)' }).waitFor();
  check(!(await past.evaluate((d) => d.open)), 'the past is folded');
  await page.click('bittle-approve summary');
  await page.locator('bittle-approve .b-list li').nth(3).waitFor();
  const rows = await page.locator('bittle-approve .b-list li').allTextContents();
  check(rows.length === 4 && /^Program 3 approved/.test(rows[0]) && /^Program 3 rejected.*not now; it's late/.test(rows[1]) &&
    /^Program 2 edited.*echo "edited by the person"/.test(rows[2]) && /^Program 1 approved/.test(rows[3]), `the past lists the decisions: ${rows.join(' | ')}`);

  // 4. A held program across a restart of the host.
  await send('fourth');
  await held(4);
  down = true;
  await stop();
  await start(first.addr);
  await held(4); // the event stream comes back and the widget reads again
  down = false;
  check(true, 'after a restart the program still waits, and the widget shows it');
  await approveButton.click();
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
