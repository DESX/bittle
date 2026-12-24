// <bittle-table src="/sessions/table" label="Sessions">: the standard table.
//
// It reads pages of rows from its endpoint, which answers
//
//   GET src?offset=0&limit=100&sort=name&q=text
//   {total, columns?: [{name, label?, kind?, sortable?, priority?}], rows: [{id, cells: {name: value}}]}
//
// total is the number of rows the query has; rows are at most limit of them,
// from offset on. A page short of what total promises means the rows changed
// under the table, which then reads the screen again once. sort is a column's
// name, or the name after a minus for the other way round. kind is "text" (the
// default), "num", "time" (milliseconds since 1970, or a date string) or
// "state" (a coloured dot by data-state, from bittle.css). A column sorts only
// if sortable is true. On a narrow screen the columns with the highest
// priority go first (the default priority is the column's place). Columns the
// page gives the element (its columns property, or attribute as JSON) win over
// the endpoint's, so an endpoint may leave them out.
//
// src must be on the page's own origin: the table refuses another, so the
// token never leaves it. Only the rows on screen, and a few around them, are
// in the page. A spacer as tall as all the rows gives the scrollbar its size,
// and the pages around the screen are fetched ahead once scrolling rests; a
// page that leaves the screen is no longer waited for. A page that fails or
// does not answer in time is tried again, later each time, and its error stays
// until it comes. Click a header to sort. Up, down, Page Up, Page Down, Home
// and End move the cursor; Enter or a click selects a row and fires `select`
// with {id, row}.
//
// Attributes: src, sort (the first sort), label (the grid's name), columns,
// search (show a search box), follow (changed() reads the rows on screen
// again, and a table at its end stays at its end). Properties: token (sent as
// a bearer token), selected (a row id), columns, timeout (ms per request).
// Methods: refresh() reads the rows on screen again; changed() does so in
// follow mode.

const PAGE = 100;     // rows per request
const MARGIN = 8;     // rows drawn above and below the screen
const KEEP = 30;      // pages kept in memory
const TALLEST = 8e6;  // px; browsers cap an element's height, so many rows share a pixel past this
const SETTLE = 60;    // ms of rest after scrolling before pages are asked for
const STEADY = 250;   // ms; during a long scroll, pages are asked for at least this often
const RETRY = [1000, 2000, 4000, 8000, 15000]; // ms before a failed page is tried again
const WIDTH = { text: 140, num: 80, time: 170, state: 110 }; // the least each kind needs, in px
const GROW = { text: 3, num: 1, time: 1, state: 1 };

const two = (n) => String(n).padStart(2, '0');
const number = new Intl.NumberFormat('en-US');
let made = 0;

// format turns a cell into its text.
export function format(kind, v) {
  if (v === null || v === undefined || v === '') return '';
  if (kind === 'num' && typeof v === 'number') return number.format(v);
  if (kind === 'time') {
    const d = new Date(typeof v === 'number' ? v : Date.parse(v));
    if (isNaN(d)) return String(v);
    const clock = two(d.getHours()) + ':' + two(d.getMinutes()) + ':' + two(d.getSeconds());
    if (d.toDateString() === new Date().toDateString()) return clock;
    return d.getFullYear() + '-' + two(d.getMonth() + 1) + '-' + two(d.getDate()) + ' ' + clock;
  }
  return String(v);
}

function el(tag, cls, role) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (role) e.setAttribute('role', role);
  return e;
}

const same = (a, b) => JSON.stringify(a) === JSON.stringify(b);

export class BittleTable extends HTMLElement {
  static observedAttributes = ['src', 'sort', 'label', 'columns'];

  // request is how every table fetches. It is the one seam for web's
  // client.js: once that exists, it sets BittleTable.request to its own fetch.
  static request = (url, init) => fetch(url, init);

  token = '';
  timeout = 15000;
  #id = 'bittle-table-' + ++made;
  #built = false;
  #given = null;        // the columns the page gave, or null
  #served = [];         // the columns the endpoint gave
  #shown = [];          // the columns that fit
  #total = 0;
  #known = false;       // whether an answer has come for this query
  #pages = new Map();   // page number -> rows, for this query
  #flying = new Map();  // page number -> {stop, done}, the requests under way
  #failed = new Map();  // page number -> {tries, until, message}
  #refused = '';        // why the table asks for nothing at all
  #epoch = 0;           // goes up when what was asked for no longer counts
  #sort = '';
  #q = '';
  #cursor = -1;         // the row the keys move
  #selected = null;     // a row id
  #rowH = 28;
  #top = 0;             // where the screen starts in the full, unsqueezed list, in px
  #seen = -1;           // the scrollTop that #top belongs to
  #drawn = [];          // the row elements, top to bottom
  #reloading = false;
  #again = false;
  #shortAt = -Infinity; // when a short page last led to a refresh
  #timers = {};         // search, settle, retry
  #restless = 0;        // when the current scroll began, or 0
  #observer = null;

  get selected() { return this.#selected; }
  set selected(id) {
    this.#selected = id ?? null;
    if (this.#built) this.#draw();
  }
  get total() { return this.#total; }
  get columns() { return this.#given ?? this.#served; }
  set columns(list) {
    this.#given = Array.isArray(list) ? list : null;
    if (this.#built) this.#fit();
  }

  connectedCallback() {
    if (!this.#built) {
      this.#built = true;
      this.#sort = this.getAttribute('sort') || '';
      this.#build();
      this.#query();
      this.#attribute('label');
      this.#attribute('columns');
    } else this.#draw();
    this.#observer.observe(this);
    this.#observer.observe(this.probe);
  }

  // Nothing outlives a table taken out of the page; put back, it reads again.
  disconnectedCallback() {
    this.#observer.disconnect();
    for (const t of Object.values(this.#timers)) clearTimeout(t);
    this.#restless = 0;
    for (const f of this.#flying.values()) f.stop.abort();
    this.#flying.clear();
  }

  attributeChangedCallback(name, old, now) {
    if (!this.#built || old === now) return;
    if (name === 'label' || name === 'columns') { this.#attribute(name); return; }
    if (name === 'sort') this.#sort = now || '';
    this.#query();
  }

  #attribute(name) {
    const v = this.getAttribute(name);
    if (name === 'label') { this.scroller.setAttribute('aria-label', v || 'Table'); return; }
    if (v === null) return;
    try { this.columns = JSON.parse(v); } catch { this.#refused = 'columns is not JSON'; this.#problem(); }
  }

  // refresh reads the rows on screen again and forgets the others. Calls
  // while a read is under way lead to one more read after it.
  async refresh() {
    if (!this.#built) return;
    if (this.#reloading) { this.#again = true; return; }
    this.#reloading = true;
    try {
      const s = this.scroller;
      const atEnd = this.#known && s.scrollTop + s.clientHeight >= s.scrollHeight - 2;
      const epoch = ++this.#epoch;
      for (const f of this.#flying.values()) f.stop.abort();
      this.#flying.clear();
      for (const f of this.#failed.values()) f.until = 0;
      const [lo, hi] = this.#window();
      for (const p of [...this.#pages.keys()]) if (p < lo || p > hi) this.#pages.delete(p);
      const reads = [];
      for (let p = lo; p <= hi; p++) reads.push(this.#get(p));
      await Promise.all(reads);
      // A new sort or search while reading has its own place: the top.
      if (epoch === this.#epoch && atEnd && this.hasAttribute('follow')) {
        s.scrollTop = s.scrollHeight;
        this.#draw();
      }
    } finally {
      this.#reloading = false;
    }
    if (this.#again) { this.#again = false; this.refresh(); }
  }

  // changed tells a table in follow mode that its rows changed.
  changed() { if (this.hasAttribute('follow')) this.refresh(); }

  #build() {
    this.classList.add('bittle-table');
    const bar = el('div', 'b-bar');
    if (this.hasAttribute('search')) {
      const box = el('input');
      box.type = 'search';
      box.placeholder = 'Search';
      box.setAttribute('aria-label', 'Search');
      box.addEventListener('input', () => {
        clearTimeout(this.#timers.search);
        this.#timers.search = setTimeout(() => { this.#q = box.value.trim(); this.#query(); }, 250);
      });
      bar.append(box);
    }
    this.problem = el('span', 'bittle-error');
    this.where = el('span', 'b-where');
    for (const e of [this.problem, this.where]) {
      e.setAttribute('aria-live', 'polite');
      e.setAttribute('aria-atomic', 'true');
    }
    bar.append(this.problem, this.where);

    this.scroller = el('div', 'b-scroller', 'grid');
    this.scroller.tabIndex = 0;
    this.head = el('div', 'b-head b-line', 'row');
    this.head.setAttribute('aria-rowindex', '1');
    this.space = el('div', 'b-space', 'rowgroup');
    this.rows = el('div', 'b-rows');
    // probe is a row no one sees, measured for the row height; when its size
    // changes (a font, --bittle-row), the table measures again.
    this.probe = el('div', 'b-row b-line b-probe');
    this.probe.setAttribute('aria-hidden', 'true');
    this.space.append(this.probe, this.rows);
    this.scroller.append(this.head, this.space);
    this.append(bar, this.scroller);

    this.scroller.addEventListener('scroll', () => this.#draw(false), { passive: true });
    this.scroller.addEventListener('keydown', (e) => this.#key(e));
    this.rows.addEventListener('click', (e) => {
      const tr = e.target.closest('.b-row');
      if (!tr || !getSelection().isCollapsed) return; // selecting text is not picking
      this.#cursor = Number(tr.dataset.i);
      this.#pick();
    });
    this.#observer = new ResizeObserver(() => this.#fit());
  }

  // query starts again from the top, for a new endpoint, sort or search.
  #query() {
    this.#epoch++;
    for (const f of this.#flying.values()) f.stop.abort();
    this.#flying.clear();
    this.#failed.clear();
    this.#pages.clear();
    this.#refused = '';
    this.#known = false;
    this.#cursor = -1;
    this.scroller.scrollTop = 0;
    this.#top = 0;
    this.#seen = 0;
    this.#header();
    this.#problem();
    this.#draw();
  }

  // get asks for page p, unless it is under way; it settles, never throws.
  #get(p) {
    if (this.#flying.has(p)) return this.#flying.get(p).done;
    const src = this.getAttribute('src');
    if (!src || this.#refused) return;
    const url = new URL(src, location.href);
    if (url.origin !== location.origin) {
      this.#refused = `src must be on this page's origin, not ${url.origin}`;
      this.#problem();
      return;
    }
    url.searchParams.set('offset', p * PAGE);
    url.searchParams.set('limit', PAGE);
    if (this.#sort) url.searchParams.set('sort', this.#sort);
    if (this.#q) url.searchParams.set('q', this.#q);
    const headers = this.token ? { Authorization: 'Bearer ' + this.token } : {};
    const epoch = this.#epoch;
    const job = { stop: new AbortController() };
    const signal = AbortSignal.any([job.stop.signal, AbortSignal.timeout(this.timeout)]);
    job.done = (async () => {
      let page;
      try {
        const res = await BittleTable.request(url, { credentials: 'same-origin', cache: 'no-store', headers, signal });
        if (!res.ok) throw new Error(`${res.status} ${(await res.text()).trim() || res.statusText}`);
        page = await res.json();
        if (!page || !Array.isArray(page.rows)) throw new Error('the answer has no rows');
      } catch (err) {
        if (job.stop.signal.aborted) return; // the table let it go
        if (this.#flying.get(p) === job) this.#flying.delete(p);
        if (epoch !== this.#epoch) return;
        const f = this.#failed.get(p) ?? { tries: 0 };
        f.until = performance.now() + RETRY[Math.min(f.tries++, RETRY.length - 1)];
        f.message = err.name === 'TimeoutError' ? `No answer in ${this.timeout / 1000} s; trying again`
          : `${err.message || err}; trying again`;
        this.#failed.set(p, f);
        this.#problem();
        this.#retry();
        return;
      }
      if (this.#flying.get(p) === job) this.#flying.delete(p);
      if (epoch !== this.#epoch) return;
      this.#took(p, page);
    })();
    this.#flying.set(p, job);
    return job.done;
  }

  #took(p, page) {
    this.#failed.delete(p);
    this.#problem();
    this.#pages.set(p, page.rows);
    this.#total = Math.max(0, Math.floor(Number(page.total)) || 0);
    this.#known = true;
    if (this.#cursor >= this.#total) this.#cursor = this.#total - 1;
    if (page.rows.length < Math.min(PAGE, this.#total - p * PAGE) && performance.now() - this.#shortAt > 2000) {
      this.#shortAt = performance.now();
      queueMicrotask(() => this.refresh());
    }
    if (page.columns && !same(page.columns, this.#served)) {
      this.#served = page.columns;
      this.#fit();
    } else this.#draw();
  }

  #problem() {
    const text = this.#refused || this.#failed.values().next().value?.message || '';
    if (this.problem.textContent !== text) this.problem.textContent = text;
  }

  // retry wakes the table when the next failed page may be tried again.
  #retry() {
    clearTimeout(this.#timers.retry);
    let next = Infinity;
    for (const f of this.#failed.values()) next = Math.min(next, f.until);
    if (next < Infinity) this.#timers.retry = setTimeout(() => this.#fetchAhead(), Math.max(0, next - performance.now()) + 5);
  }

  // fit measures a row and picks the columns that fit the width: the lowest
  // priority stays longest.
  #fit() {
    if (!this.isConnected) return;
    const h = this.probe.getBoundingClientRect().height;
    if (h > 0 && Math.abs(h - this.#rowH) > 0.01) {
      const row = this.#geometry().top / this.#rowH;
      this.#rowH = h;
      this.#scrollTo(row * h);
    }
    const columns = this.columns;
    let room = this.scroller.clientWidth || Infinity;
    const keep = new Set();
    const ranked = columns.map((c, i) => ({ c, p: c.priority ?? i })).sort((a, b) => a.p - b.p);
    for (const [k, { c }] of ranked.entries()) {
      room -= WIDTH[c.kind] || WIDTH.text;
      if (room < 0 && k > 0) break;
      keep.add(c);
    }
    const shown = columns.filter((c) => keep.has(c));
    this.scroller.setAttribute('aria-colcount', columns.length);
    if (shown.length === this.#shown.length && shown.every((c, i) => c === this.#shown[i])) { this.#draw(); return; }
    this.#shown = shown;
    this.style.setProperty('--b-columns', shown.map((c) =>
      `minmax(${WIDTH[c.kind] || WIDTH.text}px, ${GROW[c.kind] || GROW.text}fr)`).join(' '));
    for (const tr of this.#drawn) tr.replaceChildren();
    this.#header();
    this.#draw();
  }

  #cells(role) {
    const columns = this.columns;
    return this.#shown.map((c) => {
      const td = el('div', 'b-cell b-' + (c.kind || 'text'), role);
      td.setAttribute('aria-colindex', columns.indexOf(c) + 1);
      return td;
    });
  }

  #header() {
    const sort = this.#sort;
    const cells = this.#cells('columnheader');
    this.#shown.forEach((c, j) => {
      const th = cells[j];
      const way = sort === c.name ? 'ascending' : sort === '-' + c.name ? 'descending' : 'none';
      th.setAttribute('aria-sort', way);
      if (!c.sortable) { th.textContent = c.label ?? c.name; return; }
      const b = el('button');
      b.type = 'button';
      b.textContent = (c.label ?? c.name) + (way === 'ascending' ? ' ▲' : way === 'descending' ? ' ▼' : '');
      b.addEventListener('click', () => {
        this.#sort = sort === c.name ? '-' + c.name : c.name;
        this.#query();
      });
      th.append(b);
    });
    this.head.replaceChildren(...cells);
  }

  // The geometry. Past TALLEST the spacer is squeezed: a pixel of scrolling
  // moves more than a pixel of rows. top is where the screen starts in the
  // full, unsqueezed list; the table keeps it while the scrollbar stays where
  // the table put it, since the scrollbar's pixels are too coarse to hold it.
  #geometry() {
    const s = this.scroller;
    const area = Math.max(this.#rowH, s.clientHeight - this.head.offsetHeight);
    const full = this.#total * this.#rowH;
    const height = Math.min(full, TALLEST);
    const room = Math.max(0, height - area);
    const at = Math.min(s.scrollTop, room);
    const most = Math.max(0, full - area);
    if (at !== this.#seen) {
      this.#top = room > 0 ? at * most / room : 0;
      this.#seen = at;
    }
    const top = Math.min(this.#top, most);
    return { area, full, height, room, at, top, most };
  }

  #scrollTo(top) {
    const g = this.#geometry();
    top = Math.max(0, Math.min(g.most, top));
    this.scroller.scrollTop = g.most > 0 ? top * g.room / g.most : 0;
    this.#top = top;
    this.#seen = Math.min(this.scroller.scrollTop, g.room);
  }

  // window gives the first and last page that the screen needs, with some ahead.
  #window() {
    if (!this.#known) return [0, 0];
    const { area, top } = this.#geometry();
    const lo = Math.max(0, Math.floor((top - area) / this.#rowH));
    const hi = Math.max(0, Math.min(this.#total - 1, Math.ceil((top + 2 * area) / this.#rowH)));
    return [Math.floor(lo / PAGE), Math.floor(hi / PAGE)];
  }

  // draw puts the rows on screen; now says whether to ask for pages at once,
  // or (while scrolling) once it rests.
  #draw(now = true) {
    const g = this.#geometry();
    const n = this.#total;
    const rh = this.#rowH;
    const first = Math.floor(g.top / rh);
    const start = Math.max(0, first - MARGIN);
    const end = Math.min(n, Math.ceil((g.top + g.area) / rh) + MARGIN);
    this.space.style.height = g.height + 'px';
    this.rows.style.transform = `translateY(${g.at + start * rh - g.top}px)`;
    this.scroller.setAttribute('aria-rowcount', n + 1);

    const want = Math.max(0, end - start);
    while (this.#drawn.length < want) {
      const tr = el('div', 'b-row b-line', 'row');
      this.rows.append(tr);
      this.#drawn.push(tr);
    }
    while (this.#drawn.length > want) this.#drawn.pop().remove();
    for (let k = 0; k < want; k++) this.#fill(this.#drawn[k], start + k);
    if (this.#cursor >= start && this.#cursor < end) {
      this.scroller.setAttribute('aria-activedescendant', this.#drawn[this.#cursor - start].id);
    } else this.scroller.removeAttribute('aria-activedescendant');

    const last = Math.min(n, Math.floor((g.top + g.area) / rh));
    const where = !this.#known ? 'Loading' : n === 0 ? 'No rows'
      : `${number.format(Math.min(first + 1, n))}–${number.format(Math.max(last, first + 1))} of ${number.format(n)}`;
    if (this.where.textContent !== where) this.where.textContent = where;
    this.#drop();
    if (now) this.#fetchAhead();
    else this.#rest();
  }

  #fill(tr, i) {
    const page = this.#pages.get(Math.floor(i / PAGE));
    const row = page?.[i % PAGE];
    if (tr.childElementCount !== this.#shown.length) {
      tr.replaceChildren(...this.#cells('gridcell'));
      tr.row = undefined;
    }
    tr.dataset.i = i;
    tr.id = this.#id + '-' + i;
    tr.setAttribute('aria-rowindex', i + 2);
    tr.classList.toggle('b-loading', !page); // a held page short of this row shows it empty
    tr.classList.toggle('b-cursor', i === this.#cursor);
    tr.setAttribute('aria-selected', row !== undefined && row.id === this.#selected);
    if (tr.row === row) return;
    tr.row = row;
    this.#shown.forEach((c, j) => {
      const td = tr.children[j];
      const v = row?.cells?.[c.name];
      const text = format(c.kind, v);
      if (td.textContent !== text) td.textContent = text;
      if (c.kind === 'state') td.dataset.state = v ?? '';
    });
  }

  // rest asks for pages once scrolling has rested, or every STEADY ms of it.
  #rest() {
    clearTimeout(this.#timers.settle);
    const now = performance.now();
    this.#restless ||= now;
    if (now - this.#restless >= STEADY) this.#fetchAhead();
    else this.#timers.settle = setTimeout(() => this.#fetchAhead(), SETTLE);
  }

  // drop lets go of the requests and failures the screen no longer needs, and
  // forgets far pages.
  #drop() {
    const [lo, hi] = this.#window();
    const out = (p) => p < lo || p > hi;
    for (const [p, f] of this.#flying) if (out(p)) { f.stop.abort(); this.#flying.delete(p); }
    for (const p of this.#failed.keys()) if (out(p)) this.#failed.delete(p);
    this.#problem();
    if (this.#pages.size <= KEEP) return;
    const far = [...this.#pages.keys()].sort((a, b) => Math.abs(b - lo) - Math.abs(a - lo));
    for (const p of far.slice(0, this.#pages.size - KEEP)) if (out(p)) this.#pages.delete(p);
  }

  // fetchAhead asks for the pages the screen needs that are not held, under
  // way, or waiting to be tried again.
  #fetchAhead() {
    clearTimeout(this.#timers.settle);
    this.#restless = 0;
    if (!this.isConnected) return;
    const [lo, hi] = this.#window();
    const now = performance.now();
    for (let p = lo; p <= hi; p++) {
      if (!this.#pages.has(p) && !this.#flying.has(p) && !(this.#failed.get(p)?.until > now)) this.#get(p);
    }
    this.#retry();
  }

  #key(e) {
    const n = this.#total;
    if (e.target !== this.scroller || !n) return;
    const g = this.#geometry();
    const onScreen = Math.max(1, Math.floor(g.area / this.#rowH));
    const at = this.#cursor < 0 ? Math.ceil(g.top / this.#rowH) - 1 : this.#cursor;
    const to = { ArrowDown: at + 1, ArrowUp: at - 1, PageDown: at + onScreen, PageUp: at - onScreen, Home: 0, End: n - 1 }[e.key];
    if (e.key === 'Enter') this.#pick();
    else if (to !== undefined) this.#move(Math.max(0, Math.min(n - 1, to)));
    else return;
    e.preventDefault();
  }

  // move puts the cursor on row i and scrolls it into view.
  #move(i) {
    this.#cursor = i;
    const g = this.#geometry();
    const y = i * this.#rowH;
    let top = g.top;
    if (y < top) top = y;
    else if (y + this.#rowH > top + g.area) top = y + this.#rowH - g.area;
    if (top !== g.top) this.#scrollTo(top);
    this.#draw();
  }

  #pick() {
    const i = this.#cursor;
    const row = this.#pages.get(Math.floor(i / PAGE))?.[i % PAGE];
    if (!row) return;
    this.#selected = row.id;
    this.#draw();
    this.dispatchEvent(new CustomEvent('select', { detail: { id: row.id, row }, bubbles: true }));
  }
}

customElements.define('bittle-table', BittleTable);
