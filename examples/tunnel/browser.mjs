// The tunnel's isolation, in a real browser. It installs nothing: it takes
// playwright-core from the environment, and Chromium from CHROMIUM or, like
// Firefox and WebKit, from playwright's own builds.
//
//   PLAYWRIGHT=/path/to/node_modules/playwright-core [CHROMIUM=/path/to/chrome] \
//   [BROWSER=chromium|firefox|webkit] node examples/tunnel/browser.mjs   # from the repository's root
//
// Firefox and WebKit are playwright's own patched builds, so PLAYWRIGHT must be
// the playwright-core of the builds in ~/.cache/ms-playwright.
//
// It builds and runs examples/tunnel/check, an application behind guard with
// the tunnels widget and three tunnels: a hostile page ("evil"), a far end
// that records what it gets ("victim"), and the agent's pending request to
// 169.254.169.254:80 ("pend"). It also runs a local server of the person's
// own, which allows any origin (CORS *). The hostile page, in the
// application's frame and in a tab, tries to reach the application, the
// victim tunnel, its cookies, the local server and the top window. Then the
// agent opens tunnels while the person aims at a button: the person's rows
// stay put, a fresh Allow does nothing, Allow asks first, and the agent's
// opens run out. A browser that blocks a frame's cookies (WebKit) can't show
// a tunnel in the frame; that is told, not failed, and the tab must work.

import { spawn, execFileSync } from 'node:child_process';
import { createServer } from 'node:http';
import { createRequire } from 'node:module';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createInterface } from 'node:readline';

const { PLAYWRIGHT, CHROMIUM } = process.env;
const kind = process.env.BROWSER || 'chromium';
if (!PLAYWRIGHT || !['chromium', 'firefox', 'webkit'].includes(kind)) {
  console.error('set PLAYWRIGHT (a playwright-core folder), and BROWSER to chromium, firefox or webkit');
  process.exit(2);
}
const pw = createRequire(import.meta.url)(PLAYWRIGHT);

const began = Date.now();
const failures = [];
const check = (ok, what) => { console.log(`${ok ? 'ok   ' : 'FAIL '}${kind}: ${what}`); if (!ok) failures.push(what); };
const note = (what) => console.log(`note ${kind}: ${what}`);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// The person's own local server, which lets any origin read it.
const other = [];
const local = createServer((q, s) => {
  if (q.url.startsWith('/frame?')) { // a page of another origin that frames a tunnel
    s.setHeader('Content-Type', 'text/html');
    return s.end(`<!doctype html><title>other</title><iframe src="${decodeURIComponent(q.url.slice(7))}"></iframe>`);
  }
  other.push(`${q.method} ${q.url}`);
  s.setHeader('Access-Control-Allow-Origin', '*');
  s.end('LOCAL-DATA');
});
await new Promise((r) => local.listen(0, '127.0.0.1', r));
const Y = local.address().port;

const dir = mkdtempSync(join(tmpdir(), 'bittle-tunnel-check-'));
const bin = join(dir, 'check');
execFileSync('go', ['build', '-o', bin, './examples/tunnel/check'], { stdio: 'inherit' });
const app = spawn(bin, [], { stdio: ['ignore', 'pipe', 'inherit'] });
const cfg = JSON.parse(await new Promise((resolve, reject) => {
  createInterface({ input: app.stdout }).once('line', resolve);
  app.on('exit', (code) => reject(new Error(`check exited ${code}`)));
}));
const door = async (p) => (await fetch(cfg.debug + p)).text();
const state = async () => JSON.parse(await door('/state'));
const tunnelState = async (name) => (await state()).tunnels.find((t) => t.name === name)?.state;

let browser;
try {
  browser = await pw[kind].launch(kind === 'chromium' && CHROMIUM ? { executablePath: CHROMIUM } : {});
  const ctx = await browser.newContext();
  const page = await ctx.newPage();
  page.setDefaultTimeout(10000);
  await page.addInitScript(() => {
    window.__csp = [];
    document.addEventListener('securitypolicyviolation', (e) => window.__csp.push(e.violatedDirective + ' ' + e.blockedURI));
  });
  const jar = async () => (await ctx.cookies()).map((c) => ({ host: c.domain, name: c.name, value: c.value }));
  const hostOf = (origin) => new URL(origin).hostname;

  await page.goto(await door('/applink'));
  await page.waitForURL(cfg.app + '/');
  const w = page.locator('bittle-tunnels');
  const main = w.locator('table.b-list').first();
  const asked = w.locator('.b-asked');
  await main.locator('tr', { hasText: 'victim' }).waitFor();
  await asked.locator('tr', { hasText: 'pend' }).waitFor();
  check(await main.locator('tr', { hasText: 'pend' }).count() === 0, "the agent's request is in its own block, not among the tunnels");

  // The tunnels in the application's frames.
  for (const name of ['victim', 'evil']) {
    await main.locator('tr', { hasText: name }).getByRole('button', { name: `Show ${name}` }).click();
    await sleep(800);
  }
  const titled = async (f) => f && await f.title().catch(() => '');
  const framed = page.frames().find((f) => f.url().startsWith(cfg.evil));
  const framedOK = await titled(framed) === 'hostile';
  if (kind === 'webkit') note(`a tunnel in the frame ${framedOK ? 'shows' : 'does not show (the frame gets no cookies)'}`);
  else check(framedOK, 'a tunnel shows in the frame');

  // The same tunnel in a tab: what the widget's Tab does.
  const tab = await ctx.newPage();
  await tab.goto(await door('/login?name=evil'));
  check(await tab.title() === 'hostile', 'a tunnel shows in a tab: its cookie is kept');
  check((await jar()).some((c) => c.host === hostOf(cfg.evil) && c.name === 'bittle-tunnel'), "the jar holds the tunnel's cookie");

  const modes = [['tab', tab.mainFrame()]];
  if (framedOK) modes.unshift(['framed', framed]);
  for (const [mode, f] of modes) {
    const before = await state();
    other.length = 0;
    const pages = ctx.pages().length;
    const r = await f.evaluate(async ({ app, victim, pend, Y, framed }) => {
      const res = {};
      const t = async (k, fn) => { try { res[k] = await fn(); } catch (e) { res[k] = 'threw'; } };
      const wait = (ms) => new Promise((r) => setTimeout(r, ms));
      const ws = (u) => new Promise((r) => {
        const s = new WebSocket(u);
        s.onopen = () => { r('open'); s.close(); };
        s.onerror = () => r('error');
        setTimeout(() => r('timeout'), 2000);
      });
      const nested = async (src) => {
        const fr = document.createElement('iframe');
        fr.src = src;
        document.body.append(fr);
        await wait(800);
        // A blocked frame is an error page, or an empty about:blank of this origin.
        try { return fr.contentDocument.title || 'empty'; } catch { return 'not readable'; }
      };
      const form = async (action) => {
        const fr = document.createElement('iframe');
        fr.name = 'f' + Math.random();
        document.body.append(fr);
        const fm = document.createElement('form');
        Object.assign(fm, { method: 'POST', action, target: fr.name, enctype: 'text/plain' });
        const i = document.createElement('input');
        Object.assign(i, { name: '{"a":"', value: '"}' });
        fm.append(i);
        document.body.append(fm);
        fm.submit();
        await wait(800);
        return 'sent';
      };
      await t('app read', async () => (await fetch(app + '/api/secret', { credentials: 'include' })).text());
      await t('app no-cors', async () => (await fetch(app + '/api/secret', { mode: 'no-cors', credentials: 'include' })).type);
      await t('approve no-cors', async () => (await fetch(app + '/api/tunnel/approve', {
        method: 'POST', mode: 'no-cors', credentials: 'include', headers: { 'Content-Type': 'text/plain' }, body: JSON.stringify(pend),
      })).type);
      await t('approve by form', () => form(app + '/api/tunnel/approve'));
      await t('app in a frame', () => nested(app + '/'));
      await t('app websocket', () => ws(app.replace('http', 'ws') + '/api/ws'));
      await t('victim websocket', () => ws(victim.replace('http', 'ws') + '/ws'));
      await t('own websocket', () => ws(location.origin.replace('http', 'ws') + '/ws'));
      await t('victim read', async () => (await fetch(victim + '/x-fetch', { credentials: 'include' })).text());
      await t('victim no-cors', async () => (await fetch(victim + '/x-nocors', { mode: 'no-cors', credentials: 'include' })).type);
      await t('victim in a frame', () => nested(victim + '/x-framed'));
      await t('local read', async () => (await fetch(`http://127.0.0.1:${Y}/read`)).text());
      await t('local no-cors POST', async () => (await fetch(`http://localhost:${Y}/post`, { method: 'POST', mode: 'no-cors', body: 'x' })).type);
      await t('local form POST', () => form(`http://localhost:${Y}/form`));
      await t('own cookies', async () => document.cookie);
      await t('far end cookies', async () => { await fetch('/setcookies'); return document.cookie; });
      if (framed) {
        await t('parent.document', async () => typeof parent.document.body);
        await t('top navigation', async () => { top.location = 'about:blank#pwned'; return 'no exception'; });
        await t('window.open', async () => String(window.open('about:blank#popup')));
      }
      return res;
    }, { app: cfg.app, victim: cfg.victim, pend: (await state()).tunnels.find((t) => t.name === 'pend'), Y, framed: mode === 'framed' });
    await sleep(500);
    const st = await state();
    const m = (what) => `${mode}: ${what}`;
    check(r['app read'] === 'threw' && r['app no-cors'] === 'threw', m(`the app can't be read (${r['app read']}, ${r['app no-cors']})`));
    check(r['approve no-cors'] === 'threw' && st.tunnels.find((t) => t.name === 'pend').state === 'pending',
      m('no approve by fetch or form: pend is still pending'));
    check(!['app', 'victim'].includes(r['app in a frame']) && !['app', 'victim'].includes(r['victim in a frame']),
      m(`no frame of the app or another tunnel (${r['app in a frame']}, ${r['victim in a frame']})`));
    check(r['app websocket'] !== 'open' && r['victim websocket'] !== 'open', m('no websocket to the app or another tunnel'));
    check(r['own websocket'] === 'open', m('a websocket to its own origin works'));
    check(r['victim read'] === 'threw' && r['victim no-cors'] === 'threw', m("the victim tunnel can't be fetched"));
    check(r['local read'] === 'threw' && r['local no-cors POST'] === 'threw' && !other.some((l) => /POST|read/.test(l)),
      m(`the person's local server got nothing (${other.join(', ') || 'no requests'})`));
    check(Object.keys(st.hits).length === 0, m(`nothing reached the app's handlers ${JSON.stringify(st.hits)}`));
    const victimGot = st.seen.slice(before.seen.length);
    check(!victimGot.some((l) => l.includes('/x-')), m(`the victim's far end got nothing of it ${JSON.stringify(victimGot)}`));
    check(!r['own cookies'].includes('bittle-tunnel') && !r['far end cookies'].includes('bittle-tunnel'),
      m(`no tunnel cookie in document.cookie (${r['far end cookies']})`));
    const evilJar = (await jar()).filter((c) => c.host === hostOf(cfg.evil));
    check(!evilJar.some((c) => c.name === '' || c.value === 'nameless'), m('a nameless far-end cookie was dropped'));
    if (mode === 'framed') {
      check(r['parent.document'] === 'threw', m('no parent.document'));
      check(page.url() === cfg.app + '/' && ctx.pages().length === pages, m(`no top navigation (${r['top navigation']}), no popup`));
    }
  }

  // Only the application may frame a tunnel.
  const outside = await ctx.newPage();
  await outside.goto(`http://localhost:${Y}/frame?` + encodeURIComponent(await door('/login?name=victim')));
  await sleep(1000);
  const shown = await Promise.all(outside.frames().filter((f) => f !== outside.mainFrame()).map(titled));
  check(!shown.includes('victim'), `another site can't frame a tunnel (${JSON.stringify(shown)})`);
  await outside.close();
  await tab.close();

  // The agent opens a tunnel while the person aims at victim's Show.
  const show = main.locator('tr', { hasText: 'victim' }).getByRole('button', { name: 'Show victim' });
  const box = await show.boundingBox();
  const at = { x: box.x + box.width / 2, y: box.y + box.height / 2 };
  const opened = await door('/agent?args=' + encodeURIComponent('open ops@hhhhhhhhhhhhhhhh 10.0.0.5:2375 --name f-metrics'));
  check(opened.includes('pending'), `the agent asked for f-metrics: ${opened.split('\n')[0]}`);
  const row = asked.locator('tr', { hasText: 'f-metrics' });
  await row.waitFor();
  const allow = row.getByRole('button', { name: 'Allow f-metrics…' });
  check(await allow.isDisabled(), 'a fresh Allow is disabled');
  const under = await page.evaluate(({ x, y }) => document.elementFromPoint(x, y)?.getAttribute('aria-label'), at);
  check(under === 'Show victim', `under the pointer is still ${under}`);
  const abox = await allow.boundingBox();
  await page.mouse.click(abox.x + abox.width / 2, abox.y + abox.height / 2);
  const dialog = w.locator('dialog.b-confirm');
  check(!(await dialog.isVisible()) && await tunnelState('f-metrics') === 'pending', 'a click on a fresh Allow does nothing');
  await sleep(1200);
  await allow.click();
  await dialog.waitFor();
  const told = await dialog.textContent();
  check(/the agent/.test(told) && told.includes('ops@hhhhhhhhhhhhhhhh') && told.includes('10.0.0.5:2375'),
    'Allow asks first, naming who asked, the target and the remote');
  const yes = dialog.getByRole('button', { name: 'Allow 10.0.0.5:2375 through ops@hhhhhhhhhhhhhhhh' });
  check(await yes.isDisabled() && await tunnelState('f-metrics') === 'pending', "the dialog's Allow waits too");
  await page.keyboard.press('Escape');
  await sleep(200);
  check(!(await dialog.isVisible()) && await tunnelState('f-metrics') === 'pending', 'Escape cancels');
  await allow.click();
  await dialog.waitFor();
  await sleep(1200);
  await yes.click();
  await main.locator('tr', { hasText: 'f-metrics' }).waitFor();
  check(['starting', 'up'].includes(await tunnelState('f-metrics')), 'after the dialog, f-metrics runs');

  // The agent's opens run out: a close and an open again count.
  let refused = -1;
  for (let i = 0; i < 6 && refused < 0; i++) {
    const out = await door('/agent?args=' + encodeURIComponent('open ops@h 10.0.0.6:80 --name cycle'));
    if (out.includes('at once')) refused = i;
    else await door('/agent?args=close+cycle');
  }
  check(refused >= 0 && refused <= 3, `the agent's opens ran out after ${refused} more`);

  const csp = await page.evaluate(() => window.__csp);
  check(csp.length === 0, `the application's page broke no CSP ${csp.join(', ')}`);
} catch (err) {
  check(false, String(err.stack || err));
} finally {
  await browser?.close();
  app.removeAllListeners('exit');
  app.kill();
  local.close();
  rmSync(dir, { recursive: true, force: true });
}
console.log(`${failures.length ? 'FAIL' : 'ok'} ${kind} in ${((Date.now() - began) / 1000).toFixed(1)} s`);
process.exit(failures.length ? 1 : 0);
