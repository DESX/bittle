// The page's link to the engine: requests, the one event stream with automatic
// reconnect, and the moment in time that all widgets show.

const base = new URL('../', import.meta.url);

const link = document.createElement('link');
link.rel = 'stylesheet';
link.href = new URL('bittle.css', import.meta.url).href;
document.head.prepend(link); // first, so that the page's own rules win

async function problem(r) {
  const body = await r.text();
  let msg = body;
  try { msg = JSON.parse(body).error || body; } catch { /* plain text */ }
  return new Error(msg || r.statusText);
}

class Client extends EventTarget {
  state = 'connecting';
  info = null;
  latest = 0;     // the newest version known
  pastTime = null; // the time of v, in ms, once known
  colours = Object.fromEntries(['generating', 'waiting', 'bash', 'watchdog', 'idle', 'user', 'auto', 'resume',
    'timeout', 'approval', 'trouble', 'auditing', 'compact'].map((k) => [k, '--bittle-' + k]));
  settled = null; // while a moment is looked up: a promise
  #v = null;
  #offset = 0;
  #source = null;
  #heard = 0;
  #wait = 500;

  constructor() {
    super();
    this.#connect();
    setInterval(() => {
      // The engine sends something every 15 seconds. Silence means the line
      // is dead, even if the browser has not noticed.
      if (this.#source && performance.now() - this.#heard > 40000) this.#lost();
    }, 5000);
  }

  get v() { return this.#v; }
  set v(v) {
    v = v === null || v === undefined ? null : Math.max(1, Math.round(Number(v)));
    if (Number.isNaN(v) || v === this.#v) return;
    this.#v = v;
    this.pastTime = null;
    // Widgets wait for this before they draw, so that now() is right.
    this.settled = v === null ? null : this.#fetch('version', { v }).then((m) => {
      if (this.#v === v) this.pastTime = m.time;
    }, () => {});
    this.#tell('warp', { v });
  }

  get readOnly() { return this.#v !== null || this.state !== 'live'; }

  // now is the engine's clock, or the moment looked at.
  now() { return this.#v === null ? Date.now() + this.#offset : this.pastTime ?? Date.now() + this.#offset; }

  #tell(type, detail) { this.dispatchEvent(new CustomEvent(type, { detail })); }

  #set(state) {
    if (state === this.state) return;
    this.state = state;
    this.#tell('state', { state });
  }

  #connect() {
    const source = new EventSource(new URL('api/events', base));
    this.#source = source;
    this.#heard = performance.now();
    source.onmessage = async (e) => {
      this.#heard = performance.now();
      const ev = JSON.parse(e.data);
      if (ev.type === 'beat') return;
      if (ev.v) this.latest = Math.max(this.latest, ev.v);
      if (ev.type === 'hello') {
        this.#offset = ev.time - Date.now();
        this.#wait = 500;
        try {
          this.info = await this.#fetch('info', {});
        } catch {
          if (this.#source === source) this.#lost();
          return;
        }
        if (this.#source !== source) return;
        this.latest = this.info.v; // it can be another file now
        this.#set('live');
      }
      this.#tell(ev.type, ev);
    };
    source.onerror = () => { if (this.#source === source) this.#lost(); };
  }

  #lost() {
    this.#source.close();
    this.#source = null;
    this.#set('lost');
    setTimeout(() => this.#connect(), this.#wait);
    this.#wait = Math.min(this.#wait * 2, 5000);
  }

  async #fetch(path, params, text = false) {
    const url = new URL('api/' + path, base);
    for (const [k, v] of Object.entries(params)) {
      if (v !== null && v !== undefined && v !== '') url.searchParams.set(k, v);
    }
    const r = await fetch(url, { cache: 'no-store' });
    if (!r.ok) throw await problem(r);
    return text ? r.text() : r.json();
  }

  get(path, params = {}) { return this.#fetch(path, { v: this.#v, ...params }); }
  text(path, params = {}) { return this.#fetch(path, { v: this.#v, ...params }, true); }

  async command(args) {
    if (this.#v !== null) throw new Error('Read only: the page shows the past');
    const r = await fetch(new URL('api/command', base), {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-Bittle': '1' },
      body: JSON.stringify({ args: args.map(String) }),
    });
    if (!r.ok) throw await problem(r);
    const { code, out } = await r.json();
    if (code !== 0) throw new Error(out.trim() || 'failed');
    return out;
  }

  async json(args) { return JSON.parse(await this.command(['--json', ...args])); }
}

export const client = new Client();

// Widget is the base of every element. refresh() loads and draws; stale() asks
// for it soon: never twice at once, at most every `gap` ms, and always once
// more after the last change. A widget out of sight waits until it is shown.
export class Widget extends HTMLElement {
  gap = 100;
  epoch = 0; // counts changes of what is shown; an answer of an older one is dropped
  #asked = false;
  #running = false;
  #built = false;
  #off = null;
  #size = null;

  connectedCallback() {
    if (!this.#built) {
      this.#built = true;
      this.build();
    }
    this.#off = new AbortController();
    const signal = this.#off.signal;
    this.listen = (type, f) => client.addEventListener(type, (e) => f(e.detail), { signal });
    this.listen('append', (d) => { if (client.v === null && this.cares(d.paths)) this.stale(); });
    this.listen('hello', () => this.stale());
    this.listen('warp', () => this.renew());
    this.listen('state', () => this.writable());
    this.listen('warp', () => this.writable());
    let was = 0;
    this.#size = new ResizeObserver(() => {
      const is = this.offsetWidth;
      if (is && (!was || this.#asked)) this.stale();
      was = is;
      this.resized();
    });
    this.#size.observe(this);
    this.attached();
    this.writable();
    this.stale();
  }

  disconnectedCallback() {
    this.#off?.abort();
    this.#size?.disconnect();
  }

  attributeChangedCallback(name, old, now) {
    if (old !== now && this.#built) this.renew(name);
  }

  build() {}
  attached() {}
  resized() {}
  writable() {}
  cares() { return false; }
  async refresh() {}

  // renew drops what is shown: it is about something else now.
  renew() {
    this.epoch++;
    this.stale();
  }

  stale() {
    this.#asked = true;
    if (this.#running) return;
    this.#running = true;
    requestAnimationFrame(async () => {
      while (this.#asked && this.isConnected && (this.offsetWidth || this.unseen)) {
        this.#asked = false;
        const began = performance.now();
        if (client.state === 'live') {
          try {
            await client.settled;
            await this.refresh();
            this.fail(null);
          } catch (err) {
            this.fail(err);
          }
        }
        const left = this.gap - (performance.now() - began);
        if (left > 0 && this.#asked) await new Promise((r) => setTimeout(r, left));
        await new Promise((r) => requestAnimationFrame(r));
      }
      this.#running = false;
    });
  }

  // fail shows an error inside the widget; null takes it away.
  fail(err) {
    let el = this.querySelector(':scope > .bittle-error');
    if (!err) { el?.remove(); return; }
    if (!el) {
      el = make('div', 'bittle-error');
      el.setAttribute('role', 'alert');
      this.append(el);
    }
    el.textContent = err.message || String(err);
  }

  // run gives a command and shows a failure in the widget.
  async run(...args) {
    try {
      const out = await client.command(args);
      this.fail(null);
      return out;
    } catch (err) {
      this.fail(err);
      return null;
    }
  }

  fire(type, detail = {}) { this.dispatchEvent(new CustomEvent(type, { detail })); }
}

// named gives an element classes of the widgets' own. They begin with b-,
// because the elements live among the page's and must not take its rules.
export function named(el, cls) {
  const all = cls.split(' ').filter(Boolean).map((c) => (c.startsWith('bittle-') ? c : 'b-' + c)).join(' ');
  if (el.className !== all) el.className = all;
}

// make builds an element with classes, text and children.
export function make(tag, cls = '', ...children) {
  const el = document.createElement(tag);
  if (cls) named(el, cls);
  el.append(...children);
  return el;
}

export function button(text, f, cls = '') {
  const b = make('button', cls, text);
  b.type = 'button';
  b.addEventListener('click', f);
  return b;
}

// setText changes a node only if it has to, so that a selection survives.
export function setText(el, text) {
  if (el.textContent !== text) el.textContent = text;
}

// saved keeps how a person arranged things, in this browser.
export const saved = {
  get(key, otherwise) {
    try {
      const v = localStorage.getItem('bittle.' + key);
      return v === null ? otherwise : JSON.parse(v);
    } catch { return otherwise; }
  },
  set(key, value) {
    try { localStorage.setItem('bittle.' + key, JSON.stringify(value)); } catch { /* private window */ }
  },
};

const two = (n) => String(n).padStart(2, '0');

export const format = {
  num: (v) => Number(v).toLocaleString('en-US'),
  bytes(v) {
    if (v < 10000) return Number(v).toLocaleString('en-US') + ' B';
    if (v < 1e6) return (v / 1000).toFixed(1) + ' kB';
    return (v / 1e6).toFixed(1) + ' MB';
  },
  tokens: (v) => (v < 10000 ? Number(v).toLocaleString('en-US') : (v / 1000).toFixed(0) + 'k') + ' tok',
  duration(ms) {
    if (ms < 0) ms = 0;
    if (ms < 1000) return Math.round(ms) + ' ms';
    const s = ms / 1000;
    if (s < 60) return s.toFixed(1) + ' s';
    if (s < 3600) return Math.floor(s / 60) + ' m ' + two(Math.floor(s % 60)) + ' s';
    if (s < 86400) return Math.floor(s / 3600) + ' h ' + two(Math.floor(s / 60) % 60) + ' m';
    return Math.floor(s / 86400) + ' d ' + Math.floor(s / 3600) % 24 + ' h';
  },
  time(ms) {
    if (!(ms > 0)) return '';
    const d = new Date(ms);
    const clock = two(d.getHours()) + ':' + two(d.getMinutes()) + ':' + two(d.getSeconds());
    if (d.toDateString() === new Date().toDateString()) return clock;
    return d.getFullYear() + '-' + two(d.getMonth() + 1) + '-' + two(d.getDate()) + ' ' + clock;
  },
  cell(kind, v) {
    if (v === null || v === undefined || v === '') return '';
    switch (kind) {
      case 'num': case 'bytes': case 'tokens': case 'duration': case 'time': return format[kind](v);
      case 'since': return format.duration(client.now() - v);
    }
    return String(v);
  },
};
