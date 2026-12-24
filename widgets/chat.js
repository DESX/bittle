// <bittle-chat session="3">: a session's conversation as a chat. It reads
// history's pages (history/http.go) of the lists inbox, agent, programs and
// replies, so each row is one item of the record, in the record's order:
//
//   - the person's messages (and posts from programs and modules);
//   - the agent's messages: messaging's list, or without it the scripts
//     themselves. Each turn's scripts fold under its first message: a click
//     shows the script, its output's head and tail, the watchdog looks at it
//     (asked for when it opens, wherever they are in the record) and its
//     full output, read from web's output endpoint as it comes;
//   - a reply that did not run, and a compaction, as a marker;
//   - replies that ran and watchdog programs take no room: they are shown
//     inside their job's fold.
//
// Only the rows near the screen are in the page, each as tall as it is:
// heights are measured once shown and guessed from the row's kind until
// then, and the row at the top of the screen keeps its place whenever a
// height above it changes. A spacer as tall as all the rows gives the
// scrollbar its size, squeezed past 8,000,000 px as the table's is. Pages
// are fetched once scrolling rests 40 ms, or every 200 ms of a long scroll.
//
// It follows the session through web's event stream (client.js): an event of
// one of its lists reads the rows after the last version it holds
// (history's after=), so a reconnect loses and repeats nothing; a program's
// end reads that program's row again. At the bottom it stays there; above it,
// a button counts the new messages. Search (history's q=) lists matches,
// newest first, and a click jumps to one; the turn box jumps to a turn.
//
// Attributes: session (from 1), src (history's endpoint; default "history"
// under web's base). Methods: find(turn), reveal(row) for a row of a search
// answer, end(). It needs bittle.css and chat.css.

import { request, url, subscribe, connection } from './client.js';

const PAGE = 200;       // rows per request
const KEEP = 6000;      // rows held around the screen; heights are kept for all
const MOST = 160;       // row elements in the page at most
const TALLEST = 8e6;    // px, as the table's
const SETTLE = 40;      // ms of rest after scrolling before pages are asked for
const STEADY = 200;     // ms; during a long scroll, at least this often
const RETRY = [500, 1000, 2000, 4000, 8000, 15000];
const NEAR = 6;         // rows looked at on each side for a turn's other rows
const LINES = 14;       // a longer text is clipped until "Show all"
const CHARS = 1600;
const OUTPUT = 65536;   // bytes of output read per click
const LISTS = 'inbox,agent,programs,replies';
const GUESS = { user: 64, agent: 72, note: 56, compaction: 30 }; // px, before any is measured

const clock = new Intl.DateTimeFormat(undefined, { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
const number = new Intl.NumberFormat('en-US');

function make(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

function button(text, cls, fn) {
  const b = make('button', cls, text);
  b.type = 'button';
  b.addEventListener('click', fn);
  return b;
}

// clip cuts a text to its first LINES lines or CHARS characters.
function clip(text) {
  let end = Math.min(text.length, CHARS);
  for (let i = 0, k = 0; i < end; i++) if (text[i] === '\n' && ++k === LINES) end = i;
  return text.slice(0, end);
}

function bytes(n) {
  return n < 1024 ? `${n} B` : n < 1048576 ? `${(n / 1024).toFixed(1)} KB` : `${(n / 1048576).toFixed(1)} MB`;
}

async function json(res) {
  if (res.ok) return res.json();
  const text = (await res.text().catch(() => '')).trim();
  throw new Error(`${text || res.statusText} (${res.status})`);
}

export class BittleChat extends HTMLElement {
  static observedAttributes = ['session', 'src'];

  #built = false;
  #n = 0;                    // rows in the lists, as far as the chat knows
  #turns = 0;
  #version = -1;             // every row up to this version of the file is counted in #n
  #rows = new Map();         // index -> row, near the screen
  #ids = new Map();          // row id -> index, of the rows held
  #h = new Float32Array(64); // each row's height
  #how = new Uint8Array(64); // 0 unknown, 1 guessed from its kind, 2 measured
  #tops = new Float64Array(65);
  #dirty = true;
  #avg = GUESS.agent;        // the height of a row never seen
  #seenKinds = {};           // role -> [sum, count] of measured heights
  #els = new Map();          // index -> its element
  #top = 0;                  // where the screen starts in the full, unsqueezed list, in px
  #seen = -1;                // the scrollTop that #top belongs to
  #pinned = true;            // at the bottom: it stays there
  #epoch = 0;                // a new session or src: older answers are dropped
  #flying = new Map();       // page -> AbortController
  #failed = new Map();       // page -> {tries, until}
  #timers = {};
  #restless = 0;
  #open = new Set();         // ids of rows and programs shown in full
  #extra = new Map();        // program id -> {looks, out, offset, more, error, stop}
  #ticks = new Map();        // id -> a counter that changes when its row must be drawn again
  #hit = -1;                 // the row a jump went to
  #fresh = 0;                // new messages while not at the bottom
  #catching = false;
  #again = false;
  #off = [];
  #observer = null;
  #width = 0;
  #queued = false;

  get session() { return Number(this.getAttribute('session')) || 0; }
  set session(n) { this.setAttribute('session', String(n)); }

  connectedCallback() {
    if (!this.#built) this.#build();
    this.#off = [subscribe((e) => this.#event(e)), connection((c) => { if (c.state === 'open') this.#catchUp(); })];
    this.#observer.observe(this.box);
    this.#reset();
  }

  disconnectedCallback() {
    for (const off of this.#off) off();
    this.#observer.disconnect();
    this.#epoch++;
    this.#stop();
  }

  attributeChangedCallback(name, old, now) {
    if (this.#built && this.isConnected && old !== now) this.#reset();
  }

  #build() {
    this.#built = true;
    this.classList.add('bittle-chat');
    const bar = make('div', 'b-bar');
    const find = make('form', 'b-find');
    this.turnBox = make('input');
    Object.assign(this.turnBox, { type: 'number', min: 1, placeholder: 'Turn' });
    this.turnBox.setAttribute('aria-label', 'Turn to go to');
    find.append(this.turnBox, make('button', '', 'Go'));
    find.addEventListener('submit', (e) => { e.preventDefault(); this.find(Number(this.turnBox.value)); });
    const search = make('form', 'b-search');
    search.setAttribute('role', 'search');
    this.searchBox = make('input');
    Object.assign(this.searchBox, { type: 'search', placeholder: 'Search' });
    this.searchBox.setAttribute('aria-label', 'Search the conversation');
    search.append(this.searchBox);
    search.addEventListener('submit', (e) => { e.preventDefault(); this.#search(this.searchBox.value.trim()); });
    this.searchBox.addEventListener('keydown', (e) => { if (e.key === 'Escape') this.#search(''); });
    this.where = make('span', 'b-where');
    this.problem = make('span', 'bittle-error');
    for (const e of [this.where, this.problem]) e.setAttribute('aria-live', 'polite');
    bar.append(find, search, button('Latest', 'b-latest', () => this.end()), this.where, this.problem);
    this.results = make('div', 'b-results');
    this.results.setAttribute('role', 'region');
    this.results.setAttribute('aria-label', 'Search results');
    this.results.hidden = true;
    this.box = make('div', 'b-scroller');
    this.box.tabIndex = 0;
    this.box.setAttribute('role', 'feed');
    this.box.setAttribute('aria-label', 'Conversation');
    this.space = make('div', 'b-space');
    this.win = make('div', 'b-win');
    this.space.append(this.win);
    this.box.append(this.space);
    this.pill = button('', 'b-pill', () => this.end());
    this.pill.hidden = true;
    this.pill.setAttribute('aria-live', 'polite');
    this.append(bar, this.results, this.box, this.pill);
    this.box.addEventListener('scroll', () => this.#scrolled(), { passive: true });
    this.#observer = new ResizeObserver(() => {
      if (this.box.clientWidth !== this.#width) { // every height may change: old ones are guesses now
        this.#width = this.box.clientWidth;
        for (let i = 0; i < this.#n; i++) if (this.#how[i] === 2 && this.#h[i] > 0) this.#how[i] = 1;
        for (const el of this.#els.values()) el.fresh = true;
      }
      this.#draw();
    });
  }

  #stop() {
    for (const t of Object.values(this.#timers)) clearTimeout(t);
    for (const c of this.#flying.values()) c.abort();
    for (const x of this.#extra.values()) x.stop?.abort();
    this.#flying.clear();
    this.#failed.clear();
  }

  // reset forgets everything and opens the session at its end.
  async #reset() {
    this.#epoch++;
    this.#stop();
    this.#n = this.#turns = 0;
    this.#version = -1;
    this.#rows.clear();
    this.#ids.clear();
    this.#extra.clear();
    this.#open.clear();
    this.#how.fill(0);
    this.#seenKinds = {};
    this.#els.clear();
    this.win.replaceChildren();
    this.#pinned = true;
    this.#hit = -1;
    this.#fresh = 0;
    this.#dirty = true;
    this.#say('');
    this.#search('');
    if (!this.session) { this.#draw(); return; }
    const epoch = this.#epoch;
    try {
      const p = await this.#ask({ offset: -PAGE, limit: PAGE });
      if (epoch !== this.#epoch) return;
      this.#grow(p.total);
      this.#version = p.rows.at(-1)?.cells.version ?? 0; // the last row of all: every row up to it is counted
      this.#take(p);
    } catch (err) {
      if (epoch === this.#epoch) { this.#say(err.message); this.#timers.open = setTimeout(() => this.#reset(), 2000); }
    }
  }

  // ask reads a page of history for this session.
  async #ask(params, signal) {
    const u = new URL(this.getAttribute('src') || url('history'), location.href);
    for (const [k, v] of Object.entries({ session: this.session, lists: LISTS, ...params })) u.searchParams.set(k, v);
    return json(await request(u, { signal }));
  }

  #say(text) { if (this.problem.textContent !== text) this.problem.textContent = text; }

  #grow(n) {
    if (n <= this.#n) return;
    if (n > this.#h.length) {
      const size = Math.max(n, this.#h.length * 2);
      const h = new Float32Array(size), how = new Uint8Array(size);
      h.set(this.#h);
      how.set(this.#how);
      [this.#h, this.#how, this.#tops] = [h, how, new Float64Array(size + 1)];
    }
    this.#n = n;
    this.#dirty = true;
  }

  // take puts a page's rows in place; rows past what the chat counts come
  // through catchUp instead, in their order.
  #take(p) {
    this.#turns = Math.max(this.#turns, p.turns || 0);
    if (p.total > this.#n) this.#catchUp();
    this.#keep(() => p.rows.forEach((r, k) => { if (p.offset + k < this.#n) this.#put(p.offset + k, r); }));
    this.#draw();
  }

  #put(i, row) {
    const old = this.#rows.get(i);
    if (old && old.id !== row.id) this.#ids.delete(old.id);
    this.#rows.set(i, row);
    this.#ids.set(row.id, i);
    for (let j = Math.max(0, i - NEAR); j <= Math.min(this.#n - 1, i + NEAR); j++) {
      if (this.#how[j] === 2) continue;
      const v = this.#view(j);
      if (!v) continue;
      this.#h[j] = v.role === 'hidden' ? 0 : this.#guess(v.role);
      this.#how[j] = v.role === 'hidden' && v.row.cells.kind !== 'script' ? 2 : 1;
      this.#dirty = true;
    }
  }

  #guess(role) {
    const [sum, count] = this.#seenKinds[role] || [0, 0];
    return count ? sum / count : GUESS[role];
  }

  // keep runs fn, which changes heights, and keeps the row at the top of the
  // screen where it was.
  #keep(fn) {
    if (this.#dirty) this.#sums();
    const j = this.#at(this.#top), off = this.#top - this.#tops[j];
    fn();
    this.#sums();
    if (!this.#pinned) this.#top = this.#tops[j] + off;
  }

  // sums gives each row its top; a row never seen is as tall as the average.
  #sums() {
    const n = this.#n, h = this.#h, how = this.#how, t = this.#tops;
    let sum = 0, count = 0;
    for (let i = 0; i < n; i++) if (how[i]) { sum += h[i]; count++; }
    const avg = count ? sum / count : GUESS.agent;
    let y = 0;
    for (let i = 0; i < n; i++) { t[i] = y; y += how[i] ? h[i] : avg; }
    t[n] = y;
    this.#avg = avg;
    this.#dirty = false;
  }

  #height(i) { return this.#how[i] ? this.#h[i] : this.#avg; }

  // at is the row at height y.
  #at(y) {
    let lo = 0, hi = Math.max(0, this.#n - 1);
    while (lo < hi) {
      const mid = (lo + hi + 1) >> 1;
      if (this.#tops[mid] <= y) lo = mid; else hi = mid - 1;
    }
    return lo;
  }

  // near gives the rows held next to i, going dir, as far as NEAR.
  #near(i, dir) {
    const out = [];
    for (let j = i + dir; Math.abs(j - i) <= NEAR; j += dir) {
      const r = this.#rows.get(j);
      if (!r) break;
      out.push(r);
    }
    return out;
  }

  // view says how row i is shown: its role, and for an agent's first message
  // of a turn, the turn's scripts.
  #view(i) {
    const row = this.#rows.get(i);
    if (!row) return null;
    const c = row.cells;
    const turn = (kind) => (r) => r.cells.kind === kind && r.cells.turn === c.turn;
    switch (c.kind) {
      case 'user': case 'post': return { row, role: 'user' };
      case 'compaction': return { row, role: 'compaction' };
      case 'reply': return { row, role: c.use === 'run' || c.use === 'failed' ? 'hidden' : 'note' };
      case 'agent': {
        const before = this.#near(i, -1);
        if (before.some(turn('agent'))) return { row, role: 'agent', scripts: [] };
        return { row, role: 'agent', scripts: [...before.reverse(), ...this.#near(i, 1)].filter(turn('script')) };
      }
      case 'script':
        if ([...this.#near(i, -1), ...this.#near(i, 1)].some(turn('agent'))) return { row, role: 'hidden' };
        return { row, role: 'agent', scripts: [row], own: true }; // no message: the script is what the agent said
      default: return { row, role: 'hidden' }; // watchdog and monitor programs: in their job's fold
    }
  }

  #tick(id) { return this.#ticks.get(id) || 0; }

  #bump(id) {
    this.#ticks.set(id, this.#tick(id) + 1);
    this.#later();
  }

  #later() {
    if (this.#queued) return;
    this.#queued = true;
    requestAnimationFrame(() => { this.#queued = false; this.#draw(); });
  }

  #sig(v) {
    if (!v) return 'wait';
    const one = (r) => `${r.id}:${r.cells.how || ''}:${this.#tick(r.id)}:${this.#open.has(r.id)}`;
    return [v.role, one(v.row), ...(v.scripts || []).map(one)].join('|');
  }

  #geo() {
    if (this.#dirty) this.#sums();
    const area = this.box.clientHeight;
    const full = this.#tops[this.#n];
    const height = Math.min(full, TALLEST);
    return { area, full, height, room: Math.max(0, height - area), most: Math.max(0, full - area) };
  }

  #scrolled() {
    const g = this.#geo();
    const at = Math.min(this.box.scrollTop, g.room);
    if (Math.abs(at - this.#seen) < 1) return; // the chat's own
    this.#top = g.room > 0 ? at * g.most / g.room : 0;
    this.#seen = at;
    this.#pinned = at >= g.room - 2;
    this.#draw(false);
  }

  // draw puts the rows around the screen in the page, measures the new ones
  // and goes round again while heights change; now says whether to ask for
  // pages at once or once scrolling rests.
  #draw(now = true) {
    if (!this.#built || !this.isConnected) return;
    let a = 0, g;
    for (let pass = 0; pass < 4; pass++) {
      g = this.#geo();
      if (this.#pinned) this.#top = g.most;
      this.#top = Math.max(0, Math.min(this.#top, g.most));
      a = this.#at(this.#top - g.area / 2);
      this.#place(a, this.#at(this.#top + g.area * 1.5));
      if (!this.#measure()) break;
    }
    g = this.#geo();
    this.space.style.height = g.height + 'px';
    const at = g.most > 0 ? Math.round(this.#top * g.room / g.most) : 0;
    if (Math.abs(this.box.scrollTop - at) >= 1) this.box.scrollTop = at;
    this.#seen = at;
    this.win.style.transform = `translateY(${at + this.#tops[a] - this.#top}px)`;
    this.box.setAttribute('aria-busy', String(this.#version < 0));
    if (this.#pinned) this.#fresh = 0;
    this.pill.hidden = !this.#fresh;
    this.pill.textContent = `${this.#fresh} new message${this.#fresh === 1 ? '' : 's'} ↓`;
    const top = this.#rows.get(this.#at(this.#top + 1));
    const where = !this.#n ? (this.#version < 0 ? 'Loading' : 'No messages yet')
      : top ? `Turn ${number.format(top.cells.turn)} of ${number.format(this.#turns)}` : '';
    if (where && this.where.textContent !== where) this.where.textContent = where;
    if (now) this.#fetch(); else this.#rest();
  }

  // place makes the elements of rows a to b, and only those, in order.
  #place(a, b) {
    for (const [i, el] of this.#els) if (i < a || i > b) { el.remove(); this.#els.delete(i); }
    let prev = null, count = 0;
    for (let i = a; i <= b && i < this.#n && count < MOST; i++) {
      const v = this.#view(i);
      let el = this.#els.get(i);
      if (v?.role === 'hidden') {
        if (el) { el.remove(); this.#els.delete(i); }
        if (this.#h[i] !== 0) { this.#h[i] = 0; this.#dirty = true; }
        continue;
      }
      if (!el) {
        el = make('article');
        el.i = i;
        el.tabIndex = -1;
        el.setAttribute('aria-posinset', i + 1);
        this.#els.set(i, el);
        if (prev) prev.after(el); else this.win.prepend(el);
      }
      const sig = this.#sig(v);
      if (el.sig !== sig) {
        el.sig = sig;
        el.fresh = true;
        this.#fill(el, v);
      }
      if (!v) el.style.height = this.#height(i) + 'px';
      el.setAttribute('aria-setsize', this.#n);
      el.classList.toggle('b-hit', i === this.#hit);
      prev = el;
      count++;
    }
  }

  // measure reads the heights of the rows drawn since the last time; it
  // tells whether one changed.
  #measure() {
    if (this.#dirty) this.#sums();
    const j = this.#at(this.#top), off = this.#top - this.#tops[j];
    let changed = false;
    for (const el of this.#els.values()) {
      if (!el.fresh) continue;
      el.fresh = false;
      if (el.sig === 'wait') continue;
      const h = el.getBoundingClientRect().height;
      if (this.#how[el.i] === 2 && Math.abs(h - this.#h[el.i]) < 0.5) continue;
      const k = (this.#seenKinds[el.role] ||= [0, 0]);
      k[0] += h;
      k[1]++;
      this.#h[el.i] = h;
      this.#how[el.i] = 2;
      changed = true;
    }
    if (!changed && !this.#dirty) return false;
    this.#sums();
    if (!this.#pinned) this.#top = this.#tops[j] + off;
    return true;
  }

  // fill draws a row: a message, a marker, or a row still on its way.
  #fill(el, v) {
    el.replaceChildren();
    el.role = v?.role;
    el.className = 'b-msg b-' + (v ? v.role : 'wait');
    delete el.dataset.say;
    if (v?.row.cells.message) el.dataset.say = v.row.cells.message; // messaging's kind, where history gives it: blocked is a question
    el.toggleAttribute('aria-busy', !v);
    el.style.height = '';
    if (!v) return;
    const c = v.row.cells;
    const head = make('div', 'b-head');
    const who = { user: c.source === 'user' || !c.source ? 'You' : c.source, agent: v.own ? `Agent · script #${c.program}` : c.watchdog ? 'Agent, while a job ran' : 'Agent',
      note: `A reply that was not run (${c.use})`, compaction: '' }[v.role];
    head.append(make('span', 'b-who', who), make('span', 'b-turn', `turn ${number.format(c.turn)}`), make('time', '', clock.format(c.time)));
    if (v.role === 'compaction') {
      const open = this.#open.has(v.row.id);
      const b = button(`Context compacted at turn ${number.format(c.turn)}`, 'b-mark', () => this.#toggle(v.row.id));
      b.setAttribute('aria-expanded', open);
      el.append(b);
      if (open) el.append(this.#text(v.row, 'b-text'));
      return;
    }
    el.append(head);
    if (!v.own) el.append(this.#text(v.row, v.role === 'note' ? 'b-text b-code' : 'b-text'));
    for (const s of v.scripts || []) el.append(this.#fold(s));
  }

  // text is a row's text, clipped until "Show all".
  #text(row, cls, text = row.cells.text) {
    const box = make('div');
    const open = this.#open.has(row.id + ':text');
    const short = clip(text);
    box.append(make('div', cls, open ? text : short));
    if (short.length < text.length) {
      box.append(button(open ? 'Show less' : `Show all (${number.format(text.length)} characters)`, 'b-more',
        () => this.#toggle(row.id + ':text', row.id)));
    }
    return box;
  }

  #toggle(key, id = key) {
    if (!this.#open.delete(key)) this.#open.add(key);
    this.#bump(id);
  }

  // fold is a script under its message: one line, or opened the script, its
  // output and the watchdog looks at it.
  #fold(s) {
    const c = s.cells;
    const open = this.#open.has(s.id);
    const x = this.#extra.get(s.id) || {};
    const box = make('div', 'b-fold');
    const what = `Script #${c.program} · ${c.how || 'running'}${c.how ? ' · ' + bytes(c.bytes || 0) : ''}`;
    const head = button(what, 'b-fold-head', () => this.#unfold(s));
    head.setAttribute('aria-expanded', open);
    box.append(head);
    if (!open) return box;
    box.append(this.#text(s, 'b-code'));
    box.append(make('pre', 'b-out', x.out ?? (c.output || '(no output)')));
    if (x.out === undefined || x.more) {
      box.append(button(x.out === undefined ? 'Full output' : 'More output', 'b-more', () => this.#output(s)));
    }
    for (const w of x.looks || []) {
      const look = make('div', 'b-look');
      look.append(make('div', 'b-head', `Watchdog look #${w.cells.program} · ${w.cells.how || 'running'}`),
        make('pre', 'b-code', clip(w.cells.text)), make('pre', 'b-out', clip(w.cells.output || '')));
      box.append(look);
    }
    if (x.error) box.append(make('div', 'bittle-error', x.error));
    return box;
  }

  #unfold(s) {
    this.#toggle(s.id);
    if (this.#open.has(s.id)) this.#looks(s);
  }

  // looks reads the watchdog programs that looked at job s: those right
  // after it in the programs list, wherever they are among the other rows.
  async #looks(s) {
    const epoch = this.#epoch;
    const x = this.#extra.get(s.id) || {};
    this.#extra.set(s.id, x);
    try {
      const p = await this.#ask({ lists: 'programs', offset: s.cells.program, limit: 50 });
      if (epoch !== this.#epoch) return;
      const end = p.rows.findIndex((r) => r.cells.kind !== 'watchdog' && r.cells.kind !== 'monitor');
      x.looks = end < 0 ? p.rows : p.rows.slice(0, end);
      x.job = s.cells.program;
    } catch (err) {
      x.error = err.message;
    }
    this.#bump(s.id);
  }

  // output reads the next part of a program's output from web, showing it as
  // it comes, live while the program runs.
  async #output(s) {
    const epoch = this.#epoch;
    const x = this.#extra.get(s.id) || {};
    this.#extra.set(s.id, x);
    if (x.stop) return;
    x.stop = new AbortController();
    x.out ??= '';
    x.offset ??= 0;
    x.error = '';
    try {
      const res = await request(url(`sessions/${this.session}/programs/${s.cells.program}/output`, { offset: x.offset, limit: OUTPUT }),
        { signal: x.stop.signal });
      if (!res.ok) await json(res);
      const reader = res.body.getReader();
      const text = new TextDecoder();
      for (;;) {
        const { value, done } = await reader.read();
        if (done || epoch !== this.#epoch) break;
        x.offset += value.length;
        x.out += text.decode(value, { stream: true });
        this.#bump(s.id);
      }
      const size = Number(res.headers.get('X-Bittle-Size'));
      x.more = res.headers.get('X-Bittle-Running') === 'true' || !(x.offset >= size);
    } catch (err) {
      if (err.name !== 'AbortError') x.error = err.message;
    }
    x.stop = null;
    this.#bump(s.id);
  }

  // rest asks for pages once scrolling rests, or every STEADY ms of it.
  #rest() {
    clearTimeout(this.#timers.settle);
    const now = performance.now();
    this.#restless ||= now;
    if (now - this.#restless >= STEADY) this.#fetch();
    else this.#timers.settle = setTimeout(() => this.#fetch(), SETTLE);
  }

  // fetch asks for the pages around the screen that miss a row, lets go of
  // those that left it, and forgets far rows.
  #fetch() {
    clearTimeout(this.#timers.settle);
    this.#restless = 0;
    if (this.#version < 0) return;
    const g = this.#geo();
    const lo = Math.floor(Math.max(0, this.#at(this.#top - g.area) - PAGE / 2) / PAGE);
    const hi = Math.floor(Math.min(this.#n - 1, this.#at(this.#top + 2 * g.area) + PAGE / 2) / PAGE);
    for (const [p, c] of this.#flying) if (p < lo || p > hi) { c.abort(); this.#flying.delete(p); }
    const now = performance.now();
    for (let p = lo; p <= hi; p++) {
      if (this.#flying.has(p) || this.#failed.get(p)?.until > now) continue;
      for (let i = p * PAGE; i < Math.min(this.#n, (p + 1) * PAGE); i++) {
        if (!this.#rows.has(i)) { this.#get(p); break; }
      }
    }
    if (this.#rows.size > KEEP * 1.5) {
      const mid = this.#at(this.#top);
      for (const [i, r] of this.#rows) {
        if (Math.abs(i - mid) > KEEP / 2) { this.#rows.delete(i); this.#ids.delete(r.id); }
      }
    }
  }

  async #get(p) {
    const epoch = this.#epoch;
    const stop = new AbortController();
    this.#flying.set(p, stop);
    try {
      const page = await this.#ask({ offset: p * PAGE, limit: PAGE }, AbortSignal.any([stop.signal, AbortSignal.timeout(15000)]));
      if (epoch !== this.#epoch || this.#flying.get(p) !== stop) return;
      this.#flying.delete(p);
      this.#failed.delete(p);
      this.#say('');
      this.#take(page);
    } catch (err) {
      if (stop.signal.aborted || epoch !== this.#epoch) return;
      this.#flying.delete(p);
      const f = this.#failed.get(p) || { tries: 0 };
      const wait = RETRY[Math.min(f.tries++, RETRY.length - 1)];
      f.until = performance.now() + wait;
      this.#failed.set(p, f);
      this.#say(`${err.message}; trying again`);
      clearTimeout(this.#timers.retry);
      this.#timers.retry = setTimeout(() => this.#fetch(), wait + 5);
    }
  }

  #event(e) {
    if (e.kind === 'reset') { // the stream lost its past: read what changed, and the programs that ran
      this.#catchUp();
      for (const r of this.#rows.values()) if (r.cells.program && !r.cells.how) this.#program(r.cells.program);
      return;
    }
    if (e.session !== this.session) return;
    if (e.version && e.version <= this.#version && !e.kind.startsWith('programs')) return; // already read
    if (['inbox', 'messages', 'replies', 'programs'].includes(e.kind)) this.#catchUp();
    if (/^programs\.\d+\.end$/.test(e.kind)) this.#program(e.program);
    if (e.kind.startsWith('programs')) {
      for (const id of this.#open) {
        const r = this.#rows.get(this.#ids.get(id));
        if (this.#extra.get(id)?.looks && r) this.#looks(r);
      }
    }
  }

  // catchUp reads the rows after the last version it holds, as often as
  // asked, one read at a time. Those rows come after every row counted, so
  // each is added once, in order.
  async #catchUp() {
    if (this.#version < 0) return;
    if (this.#catching) { this.#again = true; return; }
    this.#catching = true;
    const epoch = this.#epoch;
    try {
      for (let more = true; more && epoch === this.#epoch;) {
        const p = await this.#ask({ after: this.#version, limit: 1000 });
        if (epoch !== this.#epoch) break;
        more = p.more ?? p.rows.length === 1000;
        if (p.rows.length) this.#version = p.rows.at(-1).cells.version; // never the page's: see DECISIONS
        this.#turns = Math.max(this.#turns, p.turns);
        this.#keep(() => {
          for (const r of p.rows) {
            if (this.#ids.has(r.id)) { this.#put(this.#ids.get(r.id), r); continue; }
            this.#grow(this.#n + 1);
            this.#put(this.#n - 1, r);
            if (!this.#pinned && (r.cells.kind === 'user' || r.cells.kind === 'agent')) this.#fresh++;
          }
        });
        this.#draw();
      }
    } catch (err) {
      if (epoch === this.#epoch) {
        this.#say(err.message);
        this.#timers.catchUp = setTimeout(() => this.#catchUp(), 2000);
      }
    }
    this.#catching = false;
    if (this.#again && epoch === this.#epoch) { this.#again = false; this.#catchUp(); }
  }

  // program reads program n's row again, as it ended.
  async #program(n) {
    const i = [...this.#ids].find(([id]) => id.endsWith(`.programs.${n - 1}`))?.[1];
    if (i === undefined) return;
    const epoch = this.#epoch;
    try {
      const p = await this.#ask({ lists: 'programs', offset: n - 1, limit: 1 });
      if (epoch === this.#epoch && p.rows[0] && this.#rows.get(i)?.id === p.rows[0].id) {
        this.#keep(() => this.#put(i, p.rows[0]));
        this.#draw();
      }
    } catch (err) {
      if (epoch === this.#epoch) this.#say(err.message);
    }
  }

  // search lists the newest 50 matches; an empty text closes the list.
  async #search(q) {
    const epoch = this.#epoch;
    this.results.replaceChildren();
    this.results.hidden = !q;
    if (!q) return;
    try {
      const p = await this.#ask({ q, offset: -50, limit: 50 });
      if (epoch !== this.#epoch || this.searchBox.value.trim() !== q) return;
      const list = make('ul');
      for (const r of p.rows.reverse()) {
        const li = make('li');
        li.append(button(`Turn ${number.format(r.cells.turn)} · ${r.cells.kind} · ${r.cells.text.slice(0, 120)}`, 'b-result', () => this.reveal(r)));
        list.append(li);
      }
      const count = p.total ? `${number.format(p.total)} match${p.total === 1 ? '' : 'es'}${p.total > 50 ? ', the newest 50' : ''}` : 'No matches';
      this.results.append(make('div', 'b-count', count), list, button('Close', 'b-more', () => { this.searchBox.value = ''; this.#search(''); }));
    } catch (err) {
      this.#say(err.message);
    }
  }

  find(turn) { return turn > 0 ? this.#jump(turn) : Promise.resolve(); }

  reveal(row) { return this.#jump(row.cells.turn, row.id); }

  end() {
    this.#pinned = true;
    this.#hit = -1;
    this.#draw();
  }

  // shown is row i, or if it takes no room, the row of its turn that is
  // shown nearest it; a script found is opened.
  #shown(i) {
    const r = this.#rows.get(i);
    if (!r || this.#view(i).role !== 'hidden') return i;
    if (r.cells.kind === 'script') this.#open.add(r.id);
    for (let d = 1; d <= NEAR; d++) {
      for (const j of [i + d, i - d]) if (this.#rows.get(j)?.cells.turn === r.cells.turn && this.#view(j).role !== 'hidden') return j;
    }
    return i;
  }

  // jump shows a row at the top of the screen: the first of a turn, or the
  // row id. turn= gives its place in one request, about: the row is near.
  async #jump(turn, id) {
    const epoch = this.#epoch;
    try {
      const p = await this.#ask({ turn, limit: 1 });
      if (epoch !== this.#epoch) return;
      id ??= p.rows[0]?.id;
      if (!id) { this.end(); return; }
      if (!this.#ids.has(id)) {
        const near = await this.#ask({ offset: Math.max(0, p.offset - PAGE / 2), limit: PAGE });
        if (epoch !== this.#epoch) return;
        this.#take(near);
      }
      const i = this.#shown(this.#ids.get(id) ?? Math.min(p.offset, this.#n - 1));
      if (this.#dirty) this.#sums();
      this.#pinned = false;
      this.#hit = i;
      this.#top = this.#tops[i];
      this.#draw();
      this.#els.get(i)?.focus({ preventScroll: true });
    } catch (err) {
      if (epoch === this.#epoch) this.#say(err.message);
    }
  }
}

customElements.define('bittle-chat', BittleChat);
