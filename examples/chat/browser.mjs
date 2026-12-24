// The chat and compose widgets in headless Chromium, against the example host
// with a generated session of 10,000 turns. It installs nothing: it takes
// playwright-core and a Chromium from the environment.
//
//   PLAYWRIGHT=/path/to/node_modules/playwright-core \
//   CHROMIUM=/path/to/chrome-headless-shell \
//   node examples/chat/browser.mjs        # from the repository's root
//
// It logs in through guard's link and measures, in the page: opening the
// session at its end; frames while scrolling back with the wheel (the gaps
// between animation frames, read without forcing a layout); a jump by the
// scrollbar, by the turn box and by a search result, from the input to the
// rows on screen. The row elements stay bounded. Then live: a message sent
// with Enter, the agent's messages arriving at the bottom, the "new messages"
// button when scrolled up, a reconnect after the page was offline and one
// after a restart of the host, each without a row lost or repeated. And the
// compose box: Shift+Enter, disabled offline, a failed send keeps the
// draft, Stop. Guard's CSP is never broken and nothing is logged as an
// error, but the refused connections while the host is down.

import { spawn, execFileSync } from 'node:child_process';
import { createRequire } from 'node:module';
import { mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir, loadavg, cpus } from 'node:os';
import { join } from 'node:path';

const { PLAYWRIGHT, CHROMIUM } = process.env;
if (!PLAYWRIGHT || !CHROMIUM) {
  console.error('set PLAYWRIGHT (a playwright-core folder) and CHROMIUM (a Chromium binary)');
  process.exit(2);
}
const { chromium } = createRequire(import.meta.url)(PLAYWRIGHT);

const TURNS = 10000;
const began = Date.now();
const failures = [];
const check = (ok, what) => { console.log((ok ? 'ok   ' : 'FAIL ') + what); if (!ok) failures.push(what); };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const ms = (x) => `${x.toFixed(1)} ms`;
console.log(`load ${loadavg().map((x) => x.toFixed(1)).join(' ')} on ${cpus().length} cpus`);

for (const f of ['widgets/chat.js', 'widgets/compose.js', 'examples/chat/app.js']) {
  const src = readFileSync(f, 'utf8');
  check(!/innerHTML|outerHTML|insertAdjacentHTML|document\.write|setAttribute\(['"]style|window\.log/.test(src),
    `${f} never writes HTML or a style attribute`);
}

const dir = mkdtempSync(join(tmpdir(), 'bittle-chat-'));
const bin = join(dir, 'chatex');
execFileSync('go', ['build', '-o', bin, './examples/chat'], { stdio: 'inherit' });

let server = null;
function start(addr) {
  const p = spawn(bin, ['-addr', addr, '-dir', join(dir, 'data'), '-turns', String(TURNS)], { stdio: ['ignore', 'pipe', 'pipe'] });
  server = p;
  return new Promise((resolve, reject) => {
    let out = '', err = '';
    const look = () => {
      const link = out.match(/http:\/\/\S+\/_bittle\/login\?code=\w+/);
      const at = err.match(/http:\/\/([\d.:]+)\//);
      if (link && at) resolve({ link: link[0], addr: at[1], wrote: err.match(/wrote a session .*/)?.[0] });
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

// In the page: shown() waits until the rows on the chat's screen are all
// there and gives the time; frames() records animation frames.
function helpers() {
  window.__csp = [];
  document.addEventListener('securitypolicyviolation', (e) => window.__csp.push(e.violatedDirective + ' ' + e.blockedURI));
  const onScreen = () => {
    const chat = document.getElementById('chat');
    const box = chat.querySelector('.b-scroller').getBoundingClientRect();
    return [...chat.querySelectorAll('.b-win > article')].filter((r) => {
      const b = r.getBoundingClientRect();
      return b.bottom > box.top + 2 && b.top < box.bottom - 2;
    });
  };
  window.__onScreen = () => onScreen().map((r) => r.textContent);
  window.__shown = (also = () => true) => new Promise((resolve) => {
    const look = () => {
      const rows = onScreen();
      if (rows.length && !rows.some((r) => r.classList.contains('b-wait')) && also(rows)) resolve(performance.now());
      else requestAnimationFrame(look);
    };
    look();
  });
  window.__frames = { on: false, times: [] };
  const tick = (t) => {
    if (window.__frames.on) window.__frames.times.push(t);
    requestAnimationFrame(tick);
  };
  requestAnimationFrame(tick);
}

const quantile = (xs, q) => { const s = [...xs].sort((a, b) => a - b); return s[Math.min(s.length - 1, Math.floor(q * s.length))]; };

let browser;
try {
  const first = await start('127.0.0.1:0');
  console.log(`host: ${first.wrote}`);
  browser = await chromium.launch({ executablePath: CHROMIUM });
  const context = await browser.newContext({ viewport: { width: 1200, height: 800 } });
  await context.addInitScript(helpers);
  const page = await context.newPage();
  const errors = [];
  let down = false; // restarting: refused connections are expected
  let failing = false;
  page.on('console', (m) => {
    if (m.type() !== 'error') return;
    if (down && /Failed to load resource|ERR_|network/i.test(m.text())) return;
    if (failing && /status of 500/.test(m.text())) return; // the send that the test makes fail
    errors.push(m.text());
  });
  page.on('pageerror', (e) => errors.push(String(e)));

  await page.goto(first.link);
  await page.waitForURL(`http://${first.addr}/`);
  check(true, 'logged in through the link');

  // Open: the latest rows, from the navigation's start.
  await page.goto(`http://${first.addr}/?session=1`);
  const opened = await page.evaluate(() => window.__shown((rows) => rows.some((r) => r.textContent.includes(`All 10000 steps are done.`))));
  check(opened < 1000, `opened at the latest message in ${ms(opened)} (target 1 s)`);
  const count = () => page.$$eval('#chat .b-win > article', (r) => r.length);
  const where = () => page.$eval('#chat .b-where', (e) => e.textContent);
  check(/of 1[01],\d{3}$/.test(await where()), `the bar says where: ${await where()}`);
  const aria = await page.$eval('#chat .b-scroller', (s) => ({ role: s.getAttribute('role'), label: s.getAttribute('aria-label'),
    set: s.querySelector('article')?.getAttribute('aria-setsize') }));
  check(aria.role === 'feed' && aria.label && Number(aria.set) > 30000, `a feed of articles with their place: ${JSON.stringify(aria)}`);

  // Scroll back with the wheel: frame gaps.
  const box = await page.$eval('#chat .b-scroller', (s) => { const b = s.getBoundingClientRect(); return { x: b.x + b.width / 2, y: b.y + b.height / 2 }; });
  await page.mouse.move(box.x, box.y);
  await page.evaluate(() => { window.__frames.times = []; window.__frames.on = true; });
  let most = 0;
  for (let k = 0; k < 240; k++) {
    await page.mouse.wheel(0, -120);
    await sleep(12);
    if (k % 40 === 0) most = Math.max(most, await count());
  }
  await sleep(200);
  const times = await page.evaluate(() => { window.__frames.on = false; return window.__frames.times; });
  const gaps = times.slice(1).map((t, i) => t - times[i]);
  const med = quantile(gaps, 0.5), p99 = quantile(gaps, 0.99);
  check(med < 20 && p99 < 50, `scrolling back: ${gaps.length} frames, median ${ms(med)}, p99 ${ms(p99)}, worst ${ms(Math.max(...gaps))} (targets 20 / 50)`);
  await page.evaluate(() => window.__shown());
  check(true, `after the scroll back: ${await where()}`);
  most = Math.max(most, await count());
  check(most <= 160, `row elements stay bounded: at most ${most}`);

  // Jump by the scrollbar, as a drag to a third of its length does.
  const scrollbar = await page.evaluate(async () => {
    const s = document.querySelector('#chat .b-scroller');
    const t = performance.now();
    s.scrollTop = s.scrollHeight * 0.3;
    return (await window.__shown()) - t;
  });
  check(scrollbar < 100, `a jump by the scrollbar to 30%: rows shown in ${ms(scrollbar)} (target 100 ms); ${await where()}`);

  // Jump by the turn box.
  const jump = async (turn) => {
    await page.fill('#chat .b-find input', String(turn));
    return page.evaluate((turn) => {
      let t0 = 0;
      document.querySelector('#chat .b-find').addEventListener('submit', () => { t0 = performance.now(); }, { once: true, capture: true });
      document.querySelector('#chat .b-find button').click();
      return window.__shown((rows) => rows.some((r) => r.classList.contains('b-hit') && r.textContent.includes(`turn ${turn.toLocaleString('en-US')}`)))
        .then((t) => t - t0);
    }, turn);
  };
  const finds = [];
  for (const turn of [1234, 8765, 42, 5000]) finds.push(await jump(turn));
  check(Math.max(...finds) < 100, `jumps to turns 1,234, 8,765, 42, 5,000: ${finds.map(ms).join(', ')} (target 100 ms)`);

  // A fold: the script, its output, its watchdog look, the full output.
  await jump(15); // step 14, which a watchdog looked at: turns count watchdog turns too
  const fold = page.locator('#chat article.b-hit .b-fold-head').first();
  await fold.click();
  await page.locator('#chat article.b-hit .b-look').first().waitFor();
  check((await page.locator('#chat article.b-hit .b-out').first().textContent()).includes('step 14 1\nstep 14 2\nstep 14 3\n'),
    'a fold opens: the script, its output and the watchdog look at it');
  await page.locator('#chat article.b-hit .b-more', { hasText: 'Full output' }).click();
  await page.waitForFunction(() => document.querySelector('#chat article.b-hit .b-out').textContent.length === 400 * 23);
  check(true, 'the full output is read from web');

  // Search, and a jump to a result.
  await page.fill('#chat .b-search input', 'step 4321');
  const searched = await page.evaluate(async () => {
    const t0 = performance.now();
    document.querySelector('#chat .b-search input').form.requestSubmit();
    while (!document.querySelector('#chat .b-result')) await new Promise(requestAnimationFrame);
    const t1 = performance.now();
    const hit = [...document.querySelectorAll('#chat .b-result')].find((b) => b.textContent.includes('agent · Doing step 4321'));
    const t2 = performance.now();
    hit.click();
    const t3 = await window.__shown((rows) => rows.some((r) => r.classList.contains('b-hit') && r.textContent.includes('Doing step 4321')));
    return { list: t1 - t0, jump: t3 - t2, count: document.querySelector('#chat .b-count').textContent };
  });
  check(searched.jump < 100, `search: ${searched.count} in ${ms(searched.list)}; a result shown ${ms(searched.jump)} after the click (target 100 ms)`);
  check(await count() <= 160, `still bounded: ${await count()} row elements`);

  // Live: at the bottom, Enter sends; the messages come at the bottom.
  await page.click('#chat .b-latest');
  await page.evaluate(() => window.__shown((rows) => rows.at(-1).textContent.includes('All 10000 steps')));
  await page.fill('#compose textarea', 'hello there');
  await page.press('#compose textarea', 'Enter');
  await page.evaluate(() => window.__shown((rows) => rows.at(-1).textContent.includes('Finished: 3 steps')));
  const live = (await page.evaluate(() => window.__onScreen())).slice(-4).map((t) => t.replace(/turn.*?(AM|PM|\d\d:\d\d)/, ''));
  check(live.some((t) => t.includes('hello there')) && live.some((t) => t.includes('Half way there')) && await page.inputValue('#compose textarea') === '',
    'sent with Enter: the message and the agent\'s three arrive live at the bottom');

  // Scrolled up: a button counts what came.
  await page.mouse.move(box.x, box.y);
  for (let k = 0; k < 10; k++) await page.mouse.wheel(0, -300);
  await sleep(100);
  await page.fill('#compose textarea', 'one more');
  await page.click('#compose .b-send');
  await page.locator('#chat .b-pill', { hasText: '4 new messages' }).waitFor();
  check(true, 'scrolled up, a button says "4 new messages"');
  await page.click('#chat .b-pill');
  await page.evaluate(() => window.__shown((rows) => rows.at(-1).textContent.includes('Finished: 3 steps')));
  check(await page.locator('#chat .b-pill').isHidden(), 'a click on it goes to the bottom, and it goes');

  // Each row once: what the chat holds is what history has.
  const exact = async (what) => {
    await sleep(300);
    const r = await page.evaluate(async () => {
      const p = await (await fetch('/api/history?session=1&lists=inbox,agent,programs,replies&offset=-1&limit=1')).json();
      const set = Number(document.querySelector('#chat article').getAttribute('aria-setsize'));
      const texts = window.__onScreen();
      return { total: p.total, set, texts };
    });
    const seen = r.texts.filter((t) => /while away|after the restart/.test(t));
    check(r.total === r.set && new Set(seen).size === seen.length, `${what}: the chat counts ${r.set} rows, history ${r.total}, none twice`);
    return r;
  };

  // A restart: sending waits meanwhile and the draft stays. The stream opens
  // again without its past, and a message sent from elsewhere before the
  // page is back comes once, as does the next.
  const send = (text, token) => fetch(`http://${first.addr}/api/sessions/1/send`, { method: 'POST',
    headers: { Authorization: 'Bearer ' + token, 'X-Bittle': '1', 'Content-Type': 'application/json' }, body: JSON.stringify({ text }) });
  down = true;
  await stop();
  await page.locator('#compose .b-why', { hasText: 'Not connected' }).waitFor();
  await page.fill('#compose textarea', 'a draft');
  await page.press('#compose textarea', 'Enter');
  check(await page.isDisabled('#compose .b-send') && await page.inputValue('#compose textarea') === 'a draft',
    'not connected: Send is disabled, says why, and Enter keeps the draft');
  await start(first.addr);
  const token = readFileSync(join(dir, 'data', 'token'), 'utf8').trim().split('\n').at(-1); // guard's file: the address, then the token
  const r = await send('sent while away', token);
  check(r.ok, `a message sent from elsewhere while the page was away: ${r.status}`);
  await page.locator('#connection', { hasText: 'Live' }).waitFor({ timeout: 20000 });
  down = false;
  await page.evaluate(() => window.__shown((rows) => rows.some((r) => r.textContent.includes('sent while away')) && rows.at(-1).textContent.includes('Finished')));
  await exact('back after a restart of the host');
  await page.fill('#compose textarea', 'after the restart');
  await page.press('#compose textarea', 'Enter');
  await page.evaluate(() => window.__shown((rows) => rows.some((r) => r.textContent.includes('after the restart')) && rows.at(-1).textContent.includes('Finished')));
  await exact('and after the next message');

  // Compose: Shift+Enter, a failed send, Stop.
  await page.fill('#compose textarea', 'line one');
  await page.press('#compose textarea', 'Shift+Enter');
  await page.type('#compose textarea', 'line two');
  check(await page.inputValue('#compose textarea') === 'line one\nline two', 'Shift+Enter starts a new line');
  failing = true;
  await page.route('**/api/sessions/1/send', (route) => route.fulfill({ status: 500, contentType: 'application/json', body: '{"error":"the disk is full"}' }));
  await page.press('#compose textarea', 'Enter');
  await page.locator('#compose .bittle-error', { hasText: 'the disk is full' }).waitFor();
  check(await page.inputValue('#compose textarea') === 'line one\nline two', 'a failed send says why and keeps the draft');
  await page.unroute('**/api/sessions/1/send');
  failing = false;
  await page.fill('#compose textarea', 'something slow');
  await page.press('#compose textarea', 'Enter');
  await page.locator('#compose .b-stop').waitFor({ state: 'visible' });
  await page.click('#compose .b-stop');
  await page.locator('#compose .b-stop').waitFor({ state: 'hidden' });
  await page.locator('#status .b-what', { hasText: 'idle' }).waitFor();
  check(true, 'Stop shows while the session works, and stops it');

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
console.log(`load ${loadavg().map((x) => x.toFixed(1)).join(' ')}`);
console.log(`${failures.length ? 'FAIL' : 'ok'} in ${((Date.now() - began) / 1000).toFixed(1)} s`);
process.exit(failures.length ? 1 : 0);
