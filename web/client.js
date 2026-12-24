// client.js: how every widget talks to web. It is small on purpose, and
// stable: widgets import nothing else of web.
//
//   setBase(path)               where web is mounted; the default is the
//                               content of <meta name="bittle-base">, else "/"
//   url(path, params)           an absolute URL under the base
//   request(url, init)          fetch on this origin: the cookie, no cache, and
//                               X-Bittle: 1 on anything but GET; it is also
//                               every <bittle-table>'s BittleTable.request
//   get(path, params)           GET, the answer's JSON; a failure throws an
//   post(path, body)            Error whose message is the server's, with .status
//   subscribe(fn)               fn(event) for each event of the stream, until
//                               the returned function is called. An event is
//                               {session, kind, path?, text?, program?, prompt?,
//                               version} as host tells it, or {kind: "reset",
//                               version} when the stream opened without its
//                               past: read again what is shown, or the record's
//                               items after version, the last one this page had
//                               (0: none)
//   connection(fn)              fn({state, error}) now and on each change; state
//                               is "connecting", "open" or "down"
//
// The event stream is one fetch per page, opened by the first subscriber and
// closed after the last. It resumes with Last-Event-ID, and comes back after
// a drop, a server restart or a missed heartbeat, waiting longer each time it
// fails (half a second, doubling, at most 15 s); the wait starts over only
// after a stream that stayed open for three beats.

const meta = document.querySelector('meta[name="bittle-base"]');
let base = new URL(meta?.content || '/', location.href);

export function setBase(path) {
  base = new URL(path.endsWith('/') ? path : path + '/', location.href);
}

export function url(path, params) {
  const u = new URL(String(path).replace(/^\/+/, ''), base);
  for (const [k, v] of Object.entries(params || {})) {
    if (v !== undefined && v !== null && v !== '') u.searchParams.set(k, v);
  }
  return u;
}

export async function request(input, init = {}) {
  const u = new URL(input, location.href);
  if (u.origin !== location.origin) throw new Error(`web is on this page's origin, not ${u.origin}`);
  const headers = new Headers(init.headers);
  const method = (init.method || 'GET').toUpperCase();
  if (method !== 'GET' && method !== 'HEAD') headers.set('X-Bittle', '1');
  try {
    return await fetch(u, { cache: 'no-store', ...init, credentials: 'same-origin', headers });
  } catch (err) {
    if (err.name === 'AbortError' || err.name === 'TimeoutError') throw err;
    throw new Error('the server can not be reached');
  }
}

// problem is the Error for an answer that is not ok.
async function problem(res) {
  let text = (await res.text().catch(() => '')).trim();
  try { text = JSON.parse(text).error || text; } catch { /* plain text, as guard sends */ }
  const err = new Error(`${text || res.statusText} (${res.status})`);
  err.status = res.status;
  return err;
}

async function json(res) {
  if (!res.ok) throw await problem(res);
  return res.json();
}

export async function get(path, params, init) {
  return json(await request(url(path, params), init));
}

export async function post(path, body = {}, init) {
  return json(await request(url(path), {
    ...init, method: 'POST', body: JSON.stringify(body), headers: { 'Content-Type': 'application/json' },
  }));
}

// The event stream.

const listeners = new Set();
const watchers = new Set();
let status = { state: 'down', error: '' };
let running = null;   // the AbortController of the stream, while one is wanted
let lastId = '';

function tell(state, error = '') {
  if (status.state === state && status.error === error) return;
  status = { state, error };
  for (const fn of watchers) fn(status);
}

function deliver(event) {
  for (const fn of [...listeners]) {
    try { fn(event); } catch (err) { console.error(err); }
  }
}

export function connection(fn) {
  watchers.add(fn);
  fn(status);
  return () => watchers.delete(fn);
}

export function subscribe(fn) {
  listeners.add(fn);
  if (!running) stream((running = new AbortController()).signal);
  return () => {
    listeners.delete(fn);
    if (!listeners.size && running) {
      running.abort();
      running = null;
      tell('down');
    }
  };
}

const sleep = (ms, signal) => new Promise((done) => {
  const t = setTimeout(done, ms);
  signal.addEventListener('abort', () => { clearTimeout(t); done(); }, { once: true });
});

// stream keeps one connection open until stop, a signal, is aborted.
async function stream(stop) {
  let tries = 0;
  while (!stop.aborted) {
    tell('connecting', status.error);
    const one = new AbortController();
    const end = () => one.abort();
    stop.addEventListener('abort', end, { once: true });
    let quiet;
    let opened = 0; // when hello came
    let beat = 15000;
    const alive = (ms) => { clearTimeout(quiet); quiet = setTimeout(() => one.abort(new Error('no heartbeat')), ms); };
    alive(20000);
    try {
      const headers = lastId ? { 'Last-Event-ID': lastId } : {};
      const res = await request(url('events'), { headers, signal: one.signal });
      if (!res.ok) throw await problem(res);
      const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
      let buf = '';
      for (;;) {
        const { value, done } = await reader.read();
        if (done) break;
        buf += value.replace(/\r\n?/g, '\n');
        let i;
        while ((i = buf.indexOf('\n\n')) >= 0) {
          const ev = parse(buf.slice(0, i));
          buf = buf.slice(i + 2);
          if (ev.id) lastId = ev.id;
          if (ev.event === 'hello') {
            const hello = JSON.parse(ev.data);
            beat = hello.beat || beat;
            opened = Date.now();
            tell('open');
            if (!hello.resumed) deliver({ kind: 'reset', version: hello.version || 0 });
          } else if (ev.event === 'message' && ev.data) {
            deliver(JSON.parse(ev.data));
          }
          alive(beat * 2.5);
        }
      }
      if (!stop.aborted) tell('connecting'); // the server ended it: come back
    } catch (err) {
      if (stop.aborted) break;
      const why = one.signal.aborted ? (one.signal.reason?.message || 'no heartbeat') : err.message;
      tell('down', why);
    } finally {
      clearTimeout(quiet);
      stop.removeEventListener('abort', end);
    }
    // A stream that lived a few beats was fine: the next try is quick. One
    // that ends at once after its hello still backs off.
    if (opened && Date.now() - opened >= 3 * beat) tries = 0;
    const wait = Math.min(15000, 500 * 2 ** tries++);
    await sleep(wait * (0.75 + Math.random() / 2), stop);
  }
}

// parse reads one event of the stream: its field lines, comments ignored.
function parse(block) {
  const ev = { event: 'message', data: '', id: '' };
  const data = [];
  for (const line of block.split('\n')) {
    if (!line || line.startsWith(':')) continue;
    const at = line.indexOf(':');
    const field = at < 0 ? line : line.slice(0, at);
    const value = at < 0 ? '' : line.slice(at + 1).replace(/^ /, '');
    if (field === 'data') data.push(value);
    else if (field === 'event') ev.event = value;
    else if (field === 'id') ev.id = value;
  }
  ev.data = data.join('\n');
  return ev;
}

// Every table fetches through request, once table.js is loaded.
customElements.whenDefined('bittle-table').then((Table) => { Table.request = request; });
