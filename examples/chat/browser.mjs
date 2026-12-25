// The chat and compose widgets in headless Chromium, against the example host
// with a generated session of 10,000 turns, or TURNS of them (200,000 puts
// the spacer past the 8,000,000 px squeeze). It installs nothing: it takes
// playwright-core and a Chromium from the environment.
//
//   PLAYWRIGHT=/path/to/node_modules/playwright-core \
//   CHROMIUM=/path/to/chrome-headless-shell \
//   [TURNS=200000] node examples/chat/browser.mjs   # from the repository's root
//
// It logs in through guard's link and measures, in the page: opening the
// session at its end; frames while scrolling back with the wheel (the gaps
// between animation frames, read without forcing a layout), and that a
// notch moves the rows by its own pixels; jumps by the scrollbar to 1%, 50%,
// 99.9% and the end, and a real drag of its thumb, each on the rows history
// has there; find(turn) for the first, the last and random turns; jumps by
// the turn box and by a search result, from the input to the rows on
// screen. The row elements stay bounded. Then live: a message sent with
// Enter, the agent's messages arriving at the bottom, the "new messages"
// button when scrolled up, a stream cut by a proxy that resumes from its
// last event, the idle notification, and a restart of the host, each without
// a row lost or repeated. And the compose box: Shift+Enter, disabled
// offline, a failed send keeps the draft, Stop. Guard's CSP is never broken
// and nothing is logged as an error, but the refused connections while the
// host is down.

import { spawn, execFileSync } from 'node:child_process';
import http from 'node:http';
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

const TURNS = Number(process.env.TURNS) || 10000; // TURNS=200000 for the squeezed spacer
const began = Date.now();
setTimeout(() => { console.log('FAIL the whole test took over 10 minutes'); process.exit(1); }, 600000).unref();
const failures = [];
const check = (ok, what) => { console.log((ok ? 'ok   ' : 'FAIL ') + what); if (!ok) failures.push(what); };
// timed reports a time against its target; it fails the test only with
// TIMING=1, since a loaded machine is slow without the chat being wrong.
const TIMING = process.env.TIMING === '1';
const timed = (ok, what) => { if (TIMING) check(ok, 'time: ' + what); else console.log((ok ? 'ok   ' : 'slow ') + 'time: ' + what); };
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

// proxy forwards a port to the host, as the host's own origin, and cut()
// drops the event streams going through it: a connection that breaks.
function proxy(target) {
  const [host, port] = target.split(':');
  const streams = new Set();
  const server = http.createServer((req, res) => {
    const headers = { ...req.headers, host: target };
    if (headers.origin) headers.origin = `http://${target}`;
    const up = http.request({ host, port, path: req.url, method: req.method, headers }, (r) => { res.writeHead(r.statusCode, r.headers); r.pipe(res); });
    up.on('error', () => res.destroy());
    req.pipe(up);
    if (req.url.startsWith('/api/events')) { streams.add(res); res.on('close', () => { streams.delete(res); up.destroy(); }); }
  });
  return new Promise((resolve) => server.listen(0, '127.0.0.1', () =>
    resolve({ server, port: server.address().port, cut: () => { for (const r of streams) r.socket.destroy(); } })));
}

// In the page: shown() waits until the rows on the chat's screen are all
// there and gives the time; frames() records animation frames.
function helpers() {
  // Notifications and a hidden page, as the test says.
  window.__notes = [];
  window.__asked = 0;
  window.Notification = class {
    static permission = 'default';
    static requestPermission() { window.__asked++; window.Notification.permission = 'granted'; return Promise.resolve('granted'); }
    constructor(title, options) { window.__notes.push({ title, body: options?.body }); }
  };
  Object.defineProperty(document, 'hidden', { get: () => !!window.__hidden, configurable: true });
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
  // where each row element is: posinset -> its top, in px
  window.__at = () => Object.fromEntries([...document.querySelectorAll('#chat .b-win > article')].map((r) => [r.getAttribute('aria-posinset'), r.getBoundingClientRect().top]));
  window.__top = () => onScreen().find((r) => !r.classList.contains('b-wait'));
  window.__shown = (also = () => true) => new Promise((resolve, reject) => {
    const end = performance.now() + 15000;
    const look = () => {
      const rows = onScreen();
      if (rows.length && !rows.some((r) => r.classList.contains('b-wait')) && also(rows)) resolve(performance.now());
      else if (performance.now() > end) reject(new Error('not shown in 15 s: ' + rows.map((r) => r.textContent.slice(0, 60)).join(' | ')));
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
  browser = await chromium.launch({ executablePath: CHROMIUM, ignoreDefaultArgs: ['--hide-scrollbars'] }); // a real scrollbar, to drag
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
  const opened = await page.evaluate((TURNS) => window.__shown((rows) => rows.some((r) => r.textContent.includes(`All ${TURNS} steps are done.`))), TURNS);
  timed(opened < 1000, `opened at the latest message in ${ms(opened)} (target 1 s)`);
  const count = () => page.$$eval('#chat .b-win > article', (r) => r.length);
  const where = () => page.$eval('#chat .b-where', (e) => e.textContent);
  check(/of [\d,]+$/.test(await where()), `the bar says where: ${await where()}`);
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
  timed(med < 20 && p99 < 50, `scrolling back: ${gaps.length} frames, median ${ms(med)}, p99 ${ms(p99)}, worst ${ms(Math.max(...gaps))} (targets 20 / 50)`);
  await page.evaluate(() => window.__shown());
  check(true, `after the scroll back: ${await where()}`);
  most = Math.max(most, await count());
  check(most <= 160, `row elements stay bounded: at most ${most}`);

  // A wheel notch moves the rows by its own pixels, squeezed or not.
  const notch = await page.evaluate(async () => {
    const s = document.querySelector('#chat .b-scroller');
    const row = window.__top();
    return { before: row.getBoundingClientRect().top, was: s.scrollTop, id: row.getAttribute('aria-posinset') };
  });
  await page.mouse.move(box.x, box.y);
  await page.mouse.wheel(0, -120);
  await page.waitForFunction((was) => document.querySelector('#chat .b-scroller').scrollTop !== was, notch.was);
  const after = await page.evaluate((id) => {
    const s = document.querySelector('#chat .b-scroller');
    const row = document.querySelector(`#chat article[aria-posinset="${id}"]`);
    return { top: row?.getBoundingClientRect().top, height: s.scrollHeight };
  }, notch.id);
  const by = after.top - notch.before;
  check(Math.abs(by - 120) <= 2, `a wheel notch of 120 px moves the rows ${by.toFixed(1)} px (spacer ${after.height} px)`);

  // Jumps by the scrollbar: 1%, 50%, 99.9% and the very end. Each shows the
  // rows history has at that place.
  const right = () => page.evaluate(async () => {
    const row = window.__top();
    const i = Number(row.getAttribute('aria-posinset')) - 1;
    const p = await (await fetch(`/api/history?session=1&lists=inbox,agent,programs,replies&offset=${i}&limit=1`)).json();
    const set = Number(row.getAttribute('aria-setsize'));
    const turn = row.querySelector('.b-turn')?.textContent;
    return { i, at: i / set, turn, want: `turn ${p.rows[0].cells.turn.toLocaleString('en-US')}`, last: window.__onScreen().at(-1) };
  });
  const jumps = [];
  for (const f of [0.01, 0.5, 0.999, 1]) {
    const t = await page.evaluate(async (f) => {
      const s = document.querySelector('#chat .b-scroller');
      const t0 = performance.now();
      s.scrollTop = f === 1 ? s.scrollHeight : f * (s.scrollHeight - s.clientHeight);
      return (await window.__shown()) - t0;
    }, f);
    const r = await right();
    const ok = f === 1 ? r.last.includes(`All ${TURNS} steps are done.`) : r.turn === r.want && Math.abs(r.at - f) < 0.02;
    check(ok, `a jump by the scrollbar to ${f * 100}%: row ${r.i} (${(r.at * 100).toFixed(2)}%), ${r.turn} as history has it`);
    timed(t < 100, `the jump to ${f * 100}% shown in ${ms(t)} (target 100 ms)`);
    jumps.push(t);
  }

  // A real drag of the scrollbar's thumb, from the bottom up to about 40%.
  {
    const g = await page.$eval('#chat .b-scroller', (s) => {
      const b = s.getBoundingClientRect();
      return { right: b.right, top: b.top, h: b.height, bar: s.offsetWidth - s.clientWidth, st: s.scrollTop, sh: s.scrollHeight, ch: s.clientHeight };
    });
    const track = g.h - 2 * g.bar, len = Math.max(g.bar, track * g.ch / g.sh);
    const from = g.st / (g.sh - g.ch);
    const x = g.right - g.bar / 2, y = g.top + g.bar + (track - len) * from + len / 2;
    await page.evaluate(() => { window.__up = 0; document.addEventListener('mouseup', () => { window.__up = performance.now(); }, { once: true, capture: true }); });
    await page.mouse.move(x, y);
    await page.mouse.down();
    const path = [];
    const where = () => page.$eval('#chat .b-scroller', (s) => (s.scrollTop / (s.scrollHeight - s.clientHeight) * 100).toFixed(0));
    for (let k = 1; k <= 20; k++) {
      await page.mouse.move(x, y + (0.4 - from) * (track - len) * k / 20);
      await sleep(16);
      if (k % 5 === 0) path.push(await where());
    }
    await page.mouse.up();
    const up = await page.evaluate(() => window.__up || performance.now());
    const t = (await page.evaluate(() => window.__shown())) - up;
    const at = await page.$eval('#chat .b-scroller', (s) => s.scrollTop / (s.scrollHeight - s.clientHeight));
    const r = await right();
    timed(t < 100, `the drag's rows shown ${ms(t)} after the mouse let go (target 100 ms)`);
    check(g.bar > 0 && at < 0.8 && r.turn === r.want, // the thumb's least length is the browser's: where it ends is about
      `a drag of the thumb (${g.bar} px wide) to ${(at * 100).toFixed(1)}%: row ${r.i}, ${r.turn} as history has it, shown ${ms(t)} after the mouse let go (target 100 ms); on the way ${path.join(', ')}%`);
  }

  // Every turn is reachable: the first, the last and some at random land on
  // the first row history shows of that turn (a watchdog's turn shows none
  // of its own: the next one).
  {
    const turns = await page.evaluate(async () => (await (await fetch('/api/history?session=1&offset=-1&limit=1')).json()).turns);
    let seed = 7;
    const random = () => (seed = (seed * 48271) % 2147483647) % turns + 1;
    const picks = [1, turns, ...Array.from({ length: 8 }, random)];
    const times = [], wrong = [];
    for (const turn of picks) {
      const want = await page.evaluate(async (turn) => {
        const p = await (await fetch(`/api/history?session=1&lists=inbox,agent,programs,replies&turn=${turn}&limit=20`)).json();
        const r = p.rows.find((r) => ['user', 'post', 'agent', 'compaction'].includes(r.cells.kind) || (r.cells.kind === 'reply' && !['run', 'failed'].includes(r.cells.use)));
        return { turn: `turn ${r.cells.turn.toLocaleString('en-US')}`, text: r.cells.text.slice(0, 30) };
      }, turn);
      const t = await page.evaluate(async ({ turn, want }) => {
        const t0 = performance.now();
        const done = document.getElementById('chat').find(turn);
        const t1 = await window.__shown((rows) => rows.some((r) => r.classList.contains('b-hit') && r.textContent.includes(want.turn) && r.textContent.includes(want.text)))
          .catch(async (err) => {
            const p = await (await fetch(`/api/history?session=1&lists=inbox,agent,programs,replies&turn=${turn}&limit=6`)).json();
            const hit = document.querySelector('#chat .b-hit')?.getAttribute('aria-posinset');
            return `${err.message}; the hit is row ${hit}, the top row ${window.__top()?.getAttribute('aria-posinset')}; history from ${p.offset}: ` +
              p.rows.map((r) => `${r.cells.kind}/${r.cells.use || ''}/${r.cells.turn}`).join(' ');
          });
        await done;
        return typeof t1 === 'string' ? t1 : t1 - t0;
      }, { turn, want });
      if (typeof t === 'string') wrong.push(`${turn} (${want.turn}, ${want.text}): ${t}`); else times.push(t);
    }
    timed(Math.max(...times) < 100, `the slowest find(turn): ${ms(Math.max(...times))} (target 100 ms)`);
    check(!wrong.length, `find(turn) for turns ${picks.map((t) => t.toLocaleString('en-US')).join(', ')} of ${turns.toLocaleString('en-US')}: ` +
      `each lands on its row, at most ${ms(Math.max(...times))} (target 100 ms)${wrong.length ? '; wrong: ' + wrong.join(', ') : ''}`);
  }

  // Bursts of small scrolls near both ends: each notch moves the rows by
  // at most its own pixels, never a snap to the end, and when scrolling
  // rests the scrollbar is put back without moving the rows.
  {
    const turns = await page.evaluate(async () => (await (await fetch('/api/history?session=1&offset=-1&limit=1')).json()).turns);
    const moved = (a, b) => { const k = Object.keys(a).filter((k) => k in b); return k.length ? b[k[0]] - a[k[0]] : NaN; };
    for (const [name, turn, dy] of [['the start', 15, -120], ['the end', turns - 12, 120]]) {
      await page.evaluate((turn) => document.getElementById('chat').find(turn), turn);
      await sleep(300);
      await page.mouse.move(box.x, box.y);
      // a real burst: the page records, frame by frame, how far the rows went
      await page.evaluate(() => {
        const w = window.__burst = { worst: 0, sum: 0, on: true };
        let a = window.__at();
        const tick = () => {
          const b = window.__at(), k = Object.keys(a).find((k) => k in b);
          if (k) { w.worst = Math.max(w.worst, Math.abs(b[k] - a[k])); w.sum += Math.abs(b[k] - a[k]); }
          a = b;
          if (w.on) requestAnimationFrame(tick);
        };
        requestAnimationFrame(tick);
      });
      for (let k = 0; k < 20; k++) { await page.mouse.wheel(0, dy); await sleep(8); }
      await sleep(30);
      const burst = await page.evaluate(() => { window.__burst.on = false; return window.__burst; });
      const before = await page.evaluate(() => ({ at: window.__at(), top: document.querySelector('#chat .b-scroller').scrollTop }));
      await sleep(150);
      const after = await page.evaluate(() => ({ at: window.__at(), top: document.querySelector('#chat .b-scroller').scrollTop }));
      const rest = Math.abs(moved(before.at, after.at));
      // a frame may take a few notches, never a snap; all of them no more than 20 notches
      check(burst.worst <= 361 && burst.sum <= 20 * 120 + 2 && rest <= 1, `a burst of 20 notches near ${name}: at most ${burst.worst.toFixed(1)} px a frame, ` +
        `${burst.sum.toFixed(0)} px in all; at rest the scrollbar goes ${(after.top - before.top).toFixed(0)} px and the rows ${rest.toFixed(1)} px`);
    }
  }

  // Two finds at once: the later one wins, even when the first answers last.
  // A find that the person scrolls away from while it is on its way is dropped.
  {
    const turns = await page.evaluate(async () => (await (await fetch('/api/history?session=1&offset=-1&limit=1')).json()).turns);
    const late = Math.floor(turns * 0.75);
    const slow = (u) => u.pathname === '/api/history' && u.searchParams.get('turn') === '1000';
    const hold = async (route) => { await sleep(500); route.continue().catch(() => {}); };
    await page.route(slow, hold);
    const num = (t) => Number(String(t).match(/[\d,]+/)?.[0].replace(/,/g, ''));
    await page.evaluate(([late]) => { const c = document.getElementById('chat'); c.find(1000); return c.find(late); }, [late]);
    await sleep(900);
    const two = await page.evaluate(() => [document.querySelector('#chat .b-hit .b-turn')?.textContent, document.querySelector('#chat .b-where').textContent]);
    check(Math.abs(num(two[0]) - late) <= 2, `find(1,000), slow, then find(${late.toLocaleString('en-US')}): the second stays (${two.join(', ')})`);
    await page.evaluate(() => { document.getElementById('chat').find(1000); });
    await sleep(50);
    for (let k = 0; k < 3; k++) await page.mouse.wheel(0, -120);
    await sleep(900);
    const moved = await page.evaluate(() => document.querySelector('#chat .b-where').textContent);
    check(Math.abs(num(moved) - 1000) > 50, `a find the person scrolled away from is dropped: ${moved}`);
    await page.unroute(slow, hold);
  }

  // Focus after a find stays in the chat through the keys, though the found
  // row leaves the page.
  {
    await page.evaluate(() => document.getElementById('chat').find(5000));
    await sleep(200);
    const was = await page.evaluate(() => document.activeElement.tagName);
    for (let k = 0; k < 40; k++) await page.keyboard.press('PageDown');
    await sleep(300);
    const after = await page.evaluate(() => ({ inside: document.getElementById('chat').contains(document.activeElement), tag: document.activeElement.tagName,
      where: document.querySelector('#chat .b-where').textContent }));
    const turn = Number(after.where.match(/Turn ([\d,]+)/)?.[1].replace(/,/g, ''));
    check(was === 'ARTICLE' && after.inside && turn > 5000, `after a find, focus is on the row (${was}); 40 Page Downs keep it in the chat (${after.tag}) and move on: ${after.where}`);
  }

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
  timed(Math.max(...finds) < 100, `jumps to turns 1,234, 8,765, 42, 5,000: ${finds.map(ms).join(', ')} (target 100 ms)`);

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
  check(searched.count.includes('match'), `search finds: ${searched.count}`);
  timed(searched.jump < 100, `search: ${searched.count} in ${ms(searched.list)}; a result shown ${ms(searched.jump)} after the click (target 100 ms)`);
  check(await count() <= 160, `still bounded: ${await count()} row elements`);

  // Live: at the bottom, Enter sends; the messages come at the bottom.
  await page.click('#chat .b-latest');
  await page.evaluate(() => window.__shown((rows) => rows.at(-1).textContent.includes('steps are done')));
  await page.fill('#compose textarea', 'hello there');
  await page.press('#compose textarea', 'Enter');
  await page.evaluate(() => window.__shown((rows) => rows.at(-1).textContent.includes('Finished: 3 steps')));
  const live = (await page.evaluate(() => window.__onScreen())).map((t) => t.replace(/turn.*?(AM|PM|\d\d:\d\d)/, ''));
  check(live.some((t) => t.includes('hello there')) && live.some((t) => t.includes('Half way there')) && await page.inputValue('#compose textarea') === '',
    `sent with Enter: the message and the agent's three arrive live at the bottom ${JSON.stringify(live)}`);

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

  // A dropped stream resumes from its last event, without a restart. A
  // second page goes through a proxy here, which cuts its stream; its next
  // try is held while two messages are sent from elsewhere and then refused
  // once, and the one after goes on with Last-Event-ID. Every event comes
  // once, no reset, no row lost or twice.
  const token = readFileSync(join(dir, 'data', 'token'), 'utf8').trim().split('\n').at(-1);
  const post = (text) => fetch(`http://${first.addr}/api/sessions/1/send`, { method: 'POST',
    headers: { Authorization: 'Bearer ' + token, 'X-Bittle': '1', 'Content-Type': 'application/json' }, body: JSON.stringify({ text }) });
  // answered: history has text, and the agent's last message after it
  const answered = async (text) => {
    const p = await (await fetch(`http://${first.addr}/api/history?session=1&offset=-8&limit=8`, { headers: { Authorization: 'Bearer ' + token } })).json();
    const at = p.rows.findIndex((r) => r.cells.text === text);
    return at >= 0 && p.rows.slice(at).some((r) => r.cells.text.startsWith('Finished'));
  };
  {
    const px = await proxy(first.addr);
    const other = await context.newPage();
    await other.goto(`http://127.0.0.1:${px.port}/?session=1`);
    await other.evaluate(() => window.__shown((rows) => rows.at(-1).textContent.includes('Finished')));
    await other.evaluate(async () => {
      const { subscribe } = await import('/widgets/client.js');
      window.__events = [];
      subscribe((e) => window.__events.push(e));
    });
    await other.locator('#connection', { hasText: 'Live' }).waitFor();
    // An event first: a stream that has had none has no id to resume from
    // (web's hello carries none), and opens again with a reset.
    await post('before the drop');
    for (let k = 0; k < 150 && !await answered('before the drop'); k++) await sleep(100);
    await other.waitForFunction(() => window.__events.some((e) => e.kind === 'inbox'));
    await other.evaluate(() => { window.__events = []; });
    let release, held = 0, resumedWith = null;
    const go = new Promise((r) => { release = r; });
    await other.route('**/api/events', async (route) => {
      if (!held++) { await go; return route.abort('connectionreset'); }
      resumedWith = (await route.request().allHeaders())['last-event-id'] ?? '';
      return route.continue();
    });
    px.cut();
    await other.waitForFunction(() => document.getElementById('connection').textContent !== 'Live', null, { timeout: 10000 });
    for (let k = 0; k < 400 && !held; k++) await sleep(50);
    for (const text of ['while dropped one', 'while dropped two']) check((await post(text)).ok, `sent "${text}" while the stream was down`);
    for (let k = 0; k < 150 && !await answered('while dropped two'); k++) await sleep(100);
    release();
    await other.locator('#connection', { hasText: 'Live' }).waitFor({ timeout: 20000 });
    await other.evaluate(() => window.__shown((rows) => rows.some((r) => r.textContent.includes('while dropped two')) && rows.at(-1).textContent.includes('Finished')));
    const ev = await other.evaluate(() => window.__events);
    const keys = ev.filter((e) => e.version).map((e) => JSON.stringify(e));
    const inbox = ev.filter((e) => e.kind === 'inbox').length;
    const resets = ev.filter((e) => e.kind === 'reset').length, twice = keys.length - new Set(keys).size;
    check(held >= 2 && resumedWith && !resets && !twice && inbox === 2,
      `the stream came back with Last-Event-ID "${resumedWith}" after ${held - 1} refused try: ${ev.length} events, ${inbox} of the inbox (2 sent), ${twice} twice, ${resets} resets${twice ? ': ' + keys.filter((k, i) => keys.indexOf(k) !== i).join(' ') : ''}`);
    await sleep(300);
    const r = await other.evaluate(async () => {
      const p = await (await fetch('/api/history?session=1&lists=inbox,agent,programs,replies&offset=-1&limit=1')).json();
      return { total: p.total, set: Number(document.querySelector('#chat article').getAttribute('aria-setsize')), texts: window.__onScreen().join('\n') };
    });
    check(r.total === r.set && r.texts.split('while dropped one').length === 2 && r.texts.split('while dropped two').length === 2,
      `after the dropped stream the chat counts ${r.set} rows, history ${r.total}; each message sent meanwhile shows once`);
    await other.close();
    px.server.close();
    await exact('the first page, meanwhile');
  }
  {
    // The idle notification: asked for on a click, shown only while hidden.
    await page.click('#chat .b-where');
    const asked = await page.evaluate(() => window.__asked);
    await page.click('#chat .b-notify');
    check(asked === 0 && await page.evaluate(() => window.__asked) === 1 && await page.locator('#chat .b-notify').isHidden(),
      '"Notify me" asks for leave to notify, and then goes; a click elsewhere asks nothing');
    for (const hidden of [false, true]) {
      await page.evaluate((h) => { window.__hidden = h; window.__notes = []; }, hidden);
      const text = hidden ? 'notify me' : 'do not notify';
      await post(text);
      for (let k = 0; k < 150 && !await answered(text); k++) await sleep(100);
      await page.locator('#status .b-what', { hasText: 'idle' }).waitFor({ timeout: 10000 });
      await sleep(300);
    }
    const notes = await page.evaluate(() => { window.__hidden = false; return window.__notes; });
    check(notes.length === 1 && notes[0].title === 'Session 1 is idle',
      `idle while hidden is one notification, idle while seen none: ${JSON.stringify(notes)}`);
  }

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
  const fresh = readFileSync(join(dir, 'data', 'token'), 'utf8').trim().split('\n').at(-1); // guard's file: the address, then the token
  const r = await send('sent while away', fresh);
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
