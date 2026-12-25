// The table widget in headless Chromium, against the example host. It installs
// nothing: it takes playwright-core and a Chromium from the environment.
//
//   PLAYWRIGHT=/path/to/node_modules/playwright-core \
//   CHROMIUM=/path/to/chrome-headless-shell \
//   node examples/table/browser.mjs        # from the repository's root
//
// It builds the host, runs it with 10,000 and with 1,000,000 rows on free
// ports, and checks: both open with a bounded number of rows in the page; a
// drag down the scrollbar ends on the right rows soon after the last page
// comes, with few requests in flight; a hung endpoint does not stop follow
// mode; a failed page is tried again; aria-activedescendant follows the arrow
// keys; cells are text, never HTML; a src of another origin is refused; and
// the strict CSP is never broken.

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

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const failures = [];
const check = (ok, what) => { console.log((ok ? 'ok   ' : 'FAIL ') + what); if (!ok) failures.push(what); };
// timed reports a time; it fails the test only with TIMING=1.
const TIMING = process.env.TIMING === '1';
const timed = (ok, what) => { if (TIMING) check(ok, 'time: ' + what); else console.log((ok ? 'ok   ' : 'slow ') + 'time: ' + what); };

const source = readFileSync('widgets/table.js', 'utf8');
check(!/innerHTML|outerHTML|insertAdjacentHTML|document\.write/.test(source), 'table.js never writes HTML');

const dir = mkdtempSync(join(tmpdir(), 'bittle-table-'));
const bin = join(dir, 'table');
execFileSync('go', ['build', '-o', bin, './examples/table'], { stdio: 'inherit' });
const hosts = [];
function host(rows) {
  const p = spawn(bin, ['-rows', String(rows), '-addr', '127.0.0.1:0'], { stdio: ['ignore', 'ignore', 'pipe'] });
  hosts.push(p);
  return new Promise((resolve, reject) => {
    let err = '';
    p.stderr.on('data', (d) => {
      err += d;
      const m = err.match(/http:\/\/[\d.:]+\//);
      if (m) resolve(m[0]);
    });
    p.on('exit', (code) => reject(new Error(`host exited ${code}: ${err}`)));
  });
}

// Every page counts its requests: in flight now, the most at once, and when
// the last one answered.
function watch() {
  const real = window.fetch;
  const w = window.__watch = { asked: 0, flying: 0, most: 0, last: 0, done: 0, csp: [] };
  window.fetch = async (...args) => {
    w.flying++;
    w.asked++;
    w.most = Math.max(w.most, w.flying);
    try {
      const res = await real(...args);
      w.last = performance.now();
      w.done++;
      return res;
    } finally { w.flying--; }
  };
  document.addEventListener('securitypolicyviolation', (e) => w.csp.push(e.violatedDirective));
}

// shown waits until the rows on screen are all there, and gives the time.
const shown = (page) => page.evaluate(() => new Promise((resolve) => {
  const t = document.getElementById('table');
  const s = t.scroller;
  const look = () => {
    const box = s.getBoundingClientRect();
    const rows = [...t.querySelectorAll('.b-rows > .b-row')].filter((r) => {
      const b = r.getBoundingClientRect();
      return b.bottom > box.top + 30 && b.top < box.bottom;
    });
    if (rows.length && !rows.some((r) => r.classList.contains('b-loading'))) resolve(performance.now());
    else requestAnimationFrame(look);
  };
  look();
}));

const rowsInPage = (page) => page.$$eval('#table .b-rows > .b-row', (r) => r.length);
const where = (page) => page.$eval('#table .b-where', (e) => e.textContent);
const problem = (page) => page.$eval('#table .bittle-error', (e) => e.textContent);
async function until(what, fn, ms = 5000) {
  const end = Date.now() + ms;
  while (Date.now() < end) { if (await fn()) return true; await sleep(25); }
  check(false, what + ' (timed out)');
  return false;
}

const csp = [];
async function close(page) {
  csp.push(...await page.evaluate(() => window.__watch.csp));
  await page.close();
}

const started = Date.now();
const [small, big] = await Promise.all([host(10000), host(1000000)]);
const browser = await chromium.launch({ executablePath: CHROMIUM, ignoreDefaultArgs: ['--hide-scrollbars'] }) // a real scrollbar, to drag;
const context = await browser.newContext({ viewport: { width: 1000, height: 700 } });
await context.addInitScript(watch);

try {
  // 10,000 rows: open, bounded, the keys and aria.
  {
    const page = await context.newPage();
    await page.goto(small);
    await until('10,000 rows open', async () => (await where(page)).endsWith('of 10,000'));
    await shown(page);
    const n = await rowsInPage(page);
    check(n > 10 && n < 60, `10,000 rows: ${n} rows in the page`);
    const aria = await page.$eval('#table .b-scroller', (s) => ({
      label: s.getAttribute('aria-label'), rows: s.getAttribute('aria-rowcount'), cols: s.getAttribute('aria-colcount'),
      live: s.parentElement.querySelector('.b-where').getAttribute('aria-live'),
    }));
    check(aria.label && aria.rows === '10001' && aria.cols === '5' && aria.live === 'polite', 'grid name, row and column counts, live position: ' + JSON.stringify(aria));
    await page.focus('#table .b-scroller');
    const cursor = () => page.$eval('#table .b-scroller', (s) => {
      const id = s.getAttribute('aria-activedescendant');
      const row = id && document.getElementById(id);
      return row ? { i: row.dataset.i, cursor: row.classList.contains('b-cursor'), index: row.getAttribute('aria-rowindex') } : null;
    });
    for (let k = 0; k < 3; k++) await page.keyboard.press('ArrowDown');
    let c = await cursor();
    check(c && c.i === '2' && c.cursor && c.index === '4', 'three downs: aria-activedescendant on row 3, ' + JSON.stringify(c));
    await page.keyboard.press('ArrowUp');
    c = await cursor();
    check(c && c.i === '1' && c.cursor, 'an up: on row 2');
    await page.keyboard.press('End');
    await shown(page);
    c = await cursor();
    check(c && c.i === '9999' && c.cursor, 'End: on the last row, ' + JSON.stringify(c));
    const narrow = await page.evaluate(async () => {
      const t = document.getElementById('table');
      t.style.width = '320px';
      await new Promise((r) => setTimeout(r, 200));
      const cells = [...t.querySelectorAll('.b-head [role=columnheader]')].map((h) => h.getAttribute('aria-colindex'));
      t.style.width = '';
      return cells;
    });
    check(narrow.length < 5 && narrow[0] === '1', 'a narrow table drops columns and keeps their aria-colindex: ' + narrow.join(','));
    await close(page);
  }

  // 1,000,000 rows: open, bounded, and a drag down the scrollbar while every
  // answer takes 150 ms.
  {
    const page = await context.newPage();
    await page.goto(big);
    await until('1,000,000 rows open', async () => (await where(page)).endsWith('of 1,000,000'), 15000);
    await shown(page);
    const n = await rowsInPage(page);
    check(n > 10 && n < 60, `1,000,000 rows: ${n} rows in the page`);
    await page.route('**/rows?*', async (route) => { await sleep(150); route.continue().catch(() => {}); });
    await page.evaluate(() => { window.__watch.most = window.__watch.flying; window.__watch.asked = 0; });
    const box = await page.$eval('#table .b-scroller', (s) => {
      const b = s.getBoundingClientRect();
      return { x: b.right, y: b.top, h: b.height, bar: s.offsetWidth - s.clientWidth };
    });
    // The thumb is at the top, just under the scrollbar's arrow button.
    const x = box.x - box.bar / 2, y = box.y + box.bar + 9;
    await page.mouse.move(x, y);
    await page.mouse.down();
    for (let k = 1; k <= 40; k++) { await page.mouse.move(x, y + k * (box.h * 0.6 / 40)); await sleep(16); }
    await page.mouse.up();
    const released = await page.evaluate(() => performance.now());
    let moved = await page.$eval('#table .b-scroller', (s) => s.scrollTop);
    if (moved < 1000) { // no scrollbar to drag in this Chromium: scroll the same way by hand
      console.log('  (no draggable scrollbar; scrolling in 40 steps instead)');
      await page.evaluate(async () => {
        const s = document.getElementById('table').scroller;
        for (let k = 1; k <= 40; k++) { s.scrollTop = k * s.scrollHeight * 0.6 / 40; await new Promise((r) => setTimeout(r, 16)); }
      });
      moved = await page.$eval('#table .b-scroller', (s) => s.scrollTop);
    }
    const t = await shown(page);
    const w = await page.evaluate(() => window.__watch);
    const late = t - w.last;
    timed(late < 100, `after the drag the rows show ${late.toFixed(0)} ms after the last page came, ${(t - released).toFixed(0)} ms after the mouse let go (answers take 150 ms)`);
    check(w.most <= 4, `at most ${w.most} requests in flight during the drag to row ${(await where(page)).split('–')[0]}, ${w.asked} asked in all`);
    await page.unroute('**/rows?*');
    const right = await page.evaluate(async () => {
      const t = document.getElementById('table');
      const s = t.scroller;
      const rh = t.querySelector('.b-probe').getBoundingClientRect().height;
      const room = s.scrollHeight - s.clientHeight; // the scrollbar's own way, not the table's 8e6
      const area = s.clientHeight - t.head.offsetHeight;
      const first = Math.floor(s.scrollTop * (t.total * rh - area) / room / rh);
      const row = [...t.querySelectorAll('.b-rows > .b-row')].find((r) => r.getBoundingClientRect().bottom > s.getBoundingClientRect().top + t.head.offsetHeight + 1);
      const res = await fetch(`/rows?offset=${row.dataset.i}&limit=1&sort=name`).then((r) => r.json());
      return { first, i: Number(row.dataset.i), name: row.firstChild.textContent, want: res.rows[0].cells.name, where: t.querySelector('.b-where').textContent };
    });
    check(Math.abs(right.first - right.i) <= 1 && right.name === right.want,
      `the right rows: row ${right.i} (expected ${right.first}) is "${right.name}", ${right.where}`);
    // The squeezed list still steps one row at a time.
    await page.focus('#table .b-scroller');
    await page.keyboard.press('ArrowDown');
    const a = await page.$eval('#table .b-cursor', (r) => Number(r.dataset.i));
    for (let k = 0; k < 30; k++) await page.keyboard.press('ArrowDown');
    const b = await page.$eval('#table .b-cursor', (r) => ({ i: Number(r.dataset.i), top: r.getBoundingClientRect().top, bottom: r.getBoundingClientRect().bottom }));
    const view = await page.$eval('#table .b-scroller', (s) => s.getBoundingClientRect());
    check(b.i === a + 30 && b.bottom <= view.bottom + 1 && b.top >= view.top, `past the squeeze 30 downs move 30 rows and keep the cursor on screen (${a} to ${b.i})`);
    // Jumps by the scrollbar past the squeeze: 1%, 50%, 99.9% and the very
    // end, each to the rows the scrollbar maps to, as the endpoint has them.
    for (const f of [0.01, 0.5, 0.999, 1]) {
      const t0 = await page.evaluate((f) => {
        const s = document.getElementById('table').scroller;
        s.scrollTop = f === 1 ? s.scrollHeight : f * (s.scrollHeight - s.clientHeight);
        return performance.now();
      }, f);
      const t = (await shown(page)) - t0;
      const r = await page.evaluate(async () => {
        const t = document.getElementById('table');
        const s = t.scroller;
        const rh = t.querySelector('.b-probe').getBoundingClientRect().height;
        const area = s.clientHeight - t.head.offsetHeight;
        // From the scrollbar alone: its fraction of the way, times the rows' full height.
        const first = Math.floor(s.scrollTop / (s.scrollHeight - s.clientHeight) * (t.total * rh - area) / rh);
        const rows = [...t.querySelectorAll('.b-rows > .b-row')].filter((r) => r.getBoundingClientRect().bottom > s.getBoundingClientRect().top + t.head.offsetHeight + 1);
        const res = await fetch(`/rows?offset=${rows[0].dataset.i}&limit=1&sort=name`).then((r) => r.json());
        const end = rows.filter((r) => r.getBoundingClientRect().bottom <= s.getBoundingClientRect().bottom + 1).at(-1);
        return { first, i: Number(rows[0].dataset.i), name: rows[0].firstChild.textContent, want: res.rows[0].cells.name, end: Number(end.dataset.i), total: t.total };
      });
      const ok = Math.abs(r.first - r.i) <= 1 && r.name === r.want && (f < 1 || r.end === r.total - 1);
      check(ok, `a jump to ${f * 100}% of 1,000,000 rows: row ${r.i} (expected ${r.first}) is "${r.name}"${f === 1 ? `, the last row ${r.end} on screen` : ''}`);
      timed(t < 100, `the jump to ${f * 100}% shown in ${t.toFixed(0)} ms (target 100 ms)`);
    }
    await close(page);
  }

  // Follow mode over an endpoint that hangs, then answers; and cells that
  // look like HTML.
  {
    const page = await context.newPage();
    let total = 1000, hang = false;
    const hung = [];
    await page.route('**/rows?*', (route) => {
      if (hang) { hung.push(route); return; }
      const q = new URL(route.request().url()).searchParams;
      const offset = Number(q.get('offset')), limit = Number(q.get('limit'));
      const rows = [];
      for (let i = offset; i < Math.min(total, offset + limit); i++) rows.push({ id: 'f' + i, cells: { name: `<img src=x class=pwned> ${i}`, turns: i } });
      route.fulfill({ contentType: 'application/json', body: JSON.stringify({ total, rows }) });
    });
    await page.goto(small);
    await page.evaluate(() => {
      const t = document.getElementById('table');
      t.columns = [{ name: 'name', label: 'Name' }, { name: 'turns', label: 'Turns', kind: 'num' }];
      t.timeout = 1000;
      t.setAttribute('follow', '');
    });
    await until('rows without columns in the answer open', async () => (await where(page)).endsWith('of 1,000'));
    await shown(page);
    const html = await page.evaluate(() => ({
      img: document.querySelectorAll('#table img, .pwned').length,
      text: document.querySelector('#table .b-rows .b-cell').textContent,
    }));
    check(html.img === 0 && html.text.startsWith('<img'), 'a cell that looks like HTML is shown as text');
    await page.focus('#table .b-scroller');
    await page.keyboard.press('End');
    await shown(page);
    hang = true;
    total = 1050;
    await page.evaluate(() => document.getElementById('table').changed());
    await until('a hung request times out, and says so', async () => (await problem(page)).startsWith('No answer'), 3000);
    hang = false;
    total = 1100;
    const t0 = Date.now();
    await page.evaluate(() => document.getElementById('table').changed());
    const ok = await until('follow mode goes on after a hung request', async () => (await where(page)).endsWith('of 1,100') &&
      await page.$eval('#table .b-scroller', (s) => s.scrollTop + s.clientHeight >= s.scrollHeight - 2) &&
      (await problem(page)) === '', 3000);
    if (ok) check(true, `follow mode goes on after a hung request: at the end of 1,100 rows in ${Date.now() - t0} ms`);
    for (const r of hung) r.abort().catch(() => {});
    await close(page);
  }

  // A failed page is tried again; its error stays until it comes.
  {
    const page = await context.newPage();
    let failed = 0;
    await page.route('**/rows?*', (route) => {
      if (route.request().url().includes('offset=5000&') && failed < 2) { failed++; route.fulfill({ status: 500, body: 'boom' }); }
      else route.continue();
    });
    await page.goto(small);
    await until('10,000 rows open', async () => (await where(page)).endsWith('of 10,000'));
    await page.evaluate(() => { const t = document.getElementById('table'); t.scroller.scrollTop = 5010 * 28; });
    await until('a failed page says so', async () => (await problem(page)).includes('boom'));
    await sleep(500); // another page coming does not hide it
    check((await problem(page)).includes('boom'), 'the error stays while the page is missing');
    const t0 = Date.now();
    await shown(page);
    check(failed === 2 && (await problem(page)) === '', `a page that failed twice came on its third try after ${Date.now() - t0} ms more, and the error went`);

    // A src of another origin is refused, and nothing is sent there.
    let sent = 0;
    await page.route('http://127.0.0.2:9/**', (route) => { sent++; route.abort(); });
    await page.evaluate(() => document.getElementById('table').setAttribute('src', 'http://127.0.0.2:9/rows'));
    await until('another origin is refused', async () => (await problem(page)).includes("page's origin"));
    check(sent === 0, 'nothing was sent to another origin');

    // Taken out of the page, it lets go of what is under way.
    const before = await page.evaluate(async () => {
      const t = document.getElementById('table');
      t.setAttribute('src', '/rows');
      await new Promise((r) => setTimeout(r, 0));
      const flying = window.__watch.flying;
      t.remove();
      await new Promise((r) => setTimeout(r, 50));
      return { flying, after: window.__watch.flying };
    });
    check(before.after === 0, `a removed table aborts its requests (${before.flying} in flight, then ${before.after})`);
    await close(page);
  }

  check(csp.length === 0, 'no CSP violations ' + csp.join(' '));
} finally {
  await browser.close();
  for (const p of hosts) p.kill();
  rmSync(dir, { recursive: true, force: true });
}

console.log(`${failures.length ? failures.length + ' failed' : 'all passed'} in ${((Date.now() - started) / 1000).toFixed(1)} s`);
process.exit(failures.length ? 1 : 0);
