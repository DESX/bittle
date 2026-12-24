// `bittle serve` in headless Chromium, the whole way a person goes. It
// installs nothing: it takes playwright-core and a Chromium from the
// environment.
//
//   PLAYWRIGHT=/path/to/node_modules/playwright-core \
//   CHROMIUM=/path/to/chrome-headless-shell \
//   node cmd/bittle/browser.mjs        # from the repository's root
//
// It serves a fake OpenAI-style endpoint itself, whose replies follow the
// start call, builds bittle and runs `bittle serve` with a temporary HOME and
// -data, logs in through the printed link, adds a connection (method none)
// to the fake, starts a session from the form, sends a message and sees the
// agent's answer in the chat. The agent's job also asks for a tunnel, which
// waits in the tunnels widget until the person refuses it. The cli then lists
// the session and shows the same answer. Guard's CSP is never broken and
// nothing is logged as an error.

import { spawn, execFileSync } from 'node:child_process';
import { createServer } from 'node:http';
import { createRequire } from 'node:module';
import { mkdirSync, mkdtempSync, rmSync } from 'node:fs';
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

// The fake model: a person's message gets a job that opens with the start
// call and asks for a tunnel; anything else (a program's end) gets a lone done.
const ANSWER = 'Hello from the fake model';
let asked = 0;
const fake = createServer((req, res) => {
  let body = '';
  req.on('data', (d) => { body += d; });
  req.on('end', () => {
    asked++;
    const messages = JSON.parse(body || '{}').messages || [];
    const last = String(messages.at(-1)?.content || '');
    const content = /user:/.test(last) ? `bittle start 1 "${ANSWER}"\nbittle tunnel open ops@far.invalid 10.0.0.5:2375 --name metrics\nbittle done` : 'bittle done';
    res.setHeader('Content-Type', 'application/json');
    res.end(JSON.stringify({ choices: [{ message: { role: 'assistant', content }, finish_reason: 'stop' }] }));
  });
});
await new Promise((resolve) => fake.listen(0, '127.0.0.1', resolve));
const fakeURL = `http://127.0.0.1:${fake.address().port}/v1`;

const dir = mkdtempSync(join(tmpdir(), 'bittle-serve-'));
const bin = join(dir, 'bittle');
execFileSync('go', ['build', '-o', bin, './cmd/bittle'], { stdio: 'inherit' });
const env = { ...process.env, HOME: join(dir, 'home'), XDG_CONFIG_HOME: join(dir, 'home', '.config') };
const data = join(dir, 'data', 'bittle.trak');
mkdirSync(env.HOME, { mode: 0o700 }); // programs start in the home folder

const server = spawn(bin, ['serve', '-data', data, '-addr', '127.0.0.1:0'], { env, stdio: ['ignore', 'pipe', 'pipe'] });
let log = '';
const started = new Promise((resolve, reject) => {
  let out = '';
  server.stdout.on('data', (d) => {
    out += d;
    const link = out.match(/http:\/\/([\d.:]+)\/_bittle\/login\?code=\w+/);
    if (link) resolve({ link: link[0], addr: link[1] });
  });
  server.stderr.on('data', (d) => { log += d; });
  server.on('exit', (code) => reject(new Error(`bittle serve exited ${code}: ${log}`)));
});
const cli = (...args) => {
  try {
    return { code: 0, out: execFileSync(bin, ['-data', data, ...args], { env, encoding: 'utf8' }) };
  } catch (e) {
    return { code: e.status, out: String(e.stdout) + String(e.stderr) };
  }
};

let browser;
try {
  const { link, addr } = await started;
  browser = await chromium.launch({ executablePath: CHROMIUM });
  const page = await browser.newPage();
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on('console', (m) => { if (m.type() === 'error') errors.push(m.text()); });
  page.on('pageerror', (e) => errors.push(String(e)));
  await page.addInitScript(() => {
    window.__csp = [];
    document.addEventListener('securitypolicyviolation', (e) => window.__csp.push(e.violatedDirective + ' ' + e.blockedURI));
  });

  await page.goto(link);
  await page.waitForURL(`http://${addr}/`);
  await page.locator('#connection', { hasText: 'Live' }).waitFor();
  check(true, 'logged in through the printed link; the event stream is live');

  // A connection to the fake, with no login.
  const conns = page.locator('bittle-connections');
  await conns.getByRole('button', { name: 'Add a connection' }).click();
  await conns.getByLabel('Name', { exact: true }).fill('main');
  await conns.getByLabel('URL').fill(fakeURL);
  await conns.getByLabel('Model').fill('fake-model');
  await conns.getByLabel('Login method').selectOption('none');
  await conns.getByLabel('Model').press('Enter');
  await conns.locator('tr.b-row', { hasText: 'main' }).waitFor();
  check(true, 'added the connection main, method none');

  // A session from the form; the model field has the default, main.
  await page.locator('#new-box summary').click();
  const form = page.locator('#new');
  await page.waitForFunction(() => document.querySelector('#new .b-fields input')?.value === 'main');
  await form.getByLabel('Name').fill('first');
  await form.getByRole('button', { name: 'Start' }).click();
  await page.locator('#status .b-what', { hasText: 'idle' }).waitFor();
  check(new URL(page.url()).searchParams.get('session') === '1', 'started session 1 from the form; it is shown');
  await page.locator('#sessions', { hasText: 'first' }).waitFor();
  check(true, 'the sessions table lists it');

  const box = page.getByLabel('Message', { exact: true });
  await box.fill('hello there');
  await box.press('Enter');
  await page.locator('#chat', { hasText: 'hello there' }).waitFor();
  await page.locator('#chat', { hasText: ANSWER }).waitFor();
  check(asked >= 1, `the agent's message is in the chat (${asked} requests to the fake)`);
  await page.locator('#status .b-what', { hasText: 'idle' }).waitFor();
  const chat = await page.locator('#chat').textContent();
  check(!/could not start|not run|refused/.test(chat) && (chat.match(new RegExp(ANSWER, 'g')) || []).length === 1,
    'one answer, its program ran, nothing was refused');

  // The agent's tunnel waits for the person, apart from the tunnels; they refuse it.
  const request = page.locator('bittle-tunnels .b-asked tr', { hasText: 'metrics' });
  await request.waitFor();
  check((await request.textContent()).includes('ops@far.invalid10.0.0.5:2375'), "the agent's tunnel waits in the tunnels widget");
  await request.getByRole('button', { name: 'Refuse metrics' }).click();
  await request.waitFor({ state: 'detached' });
  await page.locator('bittle-tunnels .b-none').waitFor();
  check(true, 'the person refused it; no tunnel is open');

  // The cli, against the same server.
  const list = cli('list');
  check(list.code === 0 && /^1\s+idle\s+first/m.test(list.out), `bittle list: ${list.out.trim()}`);
  const show = cli('show', '1', '--kind', 'agent');
  check(show.code === 0 && show.out.includes(`agent ${ANSWER}`), `bittle show 1 --kind agent: ${show.out.trim()}`);
  const another = cli('link');
  check(another.code === 0 && another.out.includes('/_bittle/login?code='), 'bittle link makes a login link');

  const csp = await page.evaluate(() => window.__csp);
  check(csp.length === 0, `no CSP violations ${csp.join(', ')}`);
  check(errors.length === 0, `no console errors ${errors.join(' | ')}`);
} catch (err) {
  check(false, String(err.stack || err));
  if (log) console.log(log.slice(-2000));
} finally {
  await browser?.close();
  server.removeAllListeners('exit');
  server.kill('SIGKILL');
  fake.close();
  rmSync(dir, { recursive: true, force: true });
}
const took = (Date.now() - began) / 1000;
check(took < 40, 'under 40 s');
console.log(`${failures.length ? 'FAIL' : 'ok'} in ${took.toFixed(1)} s`);
process.exit(failures.length ? 1 : 0);
