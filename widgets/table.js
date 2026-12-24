// <bittle-table src="/sessions/table">: the standard table.
//
// It reads pages of rows from its endpoint, which answers
//
//   GET src?offset=0&limit=100&sort=name&q=text
//   {total, columns: [{name, label, kind, sortable, priority}], rows: [{id, cells: {name: value}}]}
//
// sort is a column's name, or the name after a minus for the other way round.
// kind is "text" (the default), "num", "time" (milliseconds since 1970, or a
// date string) or "state" (a coloured dot by data-state, from bittle.css).
// A column sorts only if sortable is true. On a narrow screen the columns with
// the highest priority go first (the default priority is the column's place).
//
// Only the rows on screen, and a few around them, are in the page. A spacer as
// tall as all the rows gives the scrollbar its size, and the pages around the
// screen are fetched ahead. Click a header to sort. Up, down, Page Up, Page
// Down, Home and End move the cursor; Enter or a click selects a row and fires
// `select` with {id, row}.
//
// Attributes: src, sort (the first sort), search (show a search box), follow
// (changed() reads the rows on screen again, and a table at its end stays at
// its end). Properties: token (sent as a bearer token), selected (a row id).
// Methods: refresh() reads the rows on screen again; changed() does so in
// follow mode.

const PAGE = 100;     // rows per request
const MARGIN = 8;     // rows drawn above and below the screen
const KEEP = 30;      // pages kept in memory
const TALLEST = 8e6;  // px; browsers cap an element's height, so many rows share a pixel past this
const WIDTH = { text: 140, num: 80, time: 170, state: 110 }; // the least each kind needs, in px
const GROW = { text: 3, num: 1, time: 1, state: 1 };

const two = (n) => String(n).padStart(2, '0');
const number = new Intl.NumberFormat('en-US');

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

export class BittleTable extends HTMLElement {
  static observedAttributes = ['src', 'sort'];

  token = '';
  #built = false;
  #columns = [];
  #shown = [];          // the columns that fit
  #total = 0;
  #known = false;       // whether an answer has come for this query
  #pages = new Map();   // page number -> rows, for this query
  #asked = new Set();   // page numbers in flight, or failed, for this epoch
  #epoch = 0;           // goes up when what was asked for no longer counts
  #sort = '';
  #q = '';
  #cursor = -1;         // the row the keys move
  #selected = null;     // a row id
  #rowH = 28;
  #drawn = [];          // the row elements, top to bottom
  #reloading = false;
  #again = false;

  get selected() { return this.#selected; }
  set selected(id) {
    this.#selected = id ?? null;
    if (this.#built) this.#draw();
  }
  get total() { return this.#total; }

  connectedCallback() {
    if (this.#built) return;
    this.#built = true;
    this.#sort = this.getAttribute('sort') || '';
    this.#build();
    this.#query();
  }

  attributeChangedCallback(name, old, now) {
    if (!this.#built || old === now) return;
    if (name === 'sort') this.#sort = now || '';
    this.#query();
  }

  // refresh reads the rows on screen again and forgets the others. Calls
  // while a read is under way lead to one more read after it.
  async refresh() {
    if (!this.#built) return;
    if (this.#reloading) { this.#again = true; return; }
    this.#reloading = true;
    const s = this.scroller;
    const atEnd = this.#known && s.scrollTop + s.clientHeight >= s.scrollHeight - 2;
    this.#epoch++;
    this.#asked.clear();
    const [lo, hi] = this.#window();
    for (const p of [...this.#pages.keys()]) if (p < lo || p > hi) this.#pages.delete(p);
    const reads = [];
    for (let p = lo; p <= hi; p++) reads.push(this.#get(p));
    await Promise.all(reads);
    this.#reloading = false;
    if (atEnd && this.hasAttribute('follow')) s.scrollTop = s.scrollHeight;
    if (this.#again) { this.#again = false; this.refresh(); }
  }

  // changed tells a table in follow mode that its rows changed.
  changed() { if (this.hasAttribute('follow')) this.refresh(); }

  #build() {
    this.classList.add('bittle-table');
    this.#rowH = parseFloat(getComputedStyle(this).getPropertyValue('--bittle-row')) || 28;
    const bar = el('div', 'b-bar');
    if (this.hasAttribute('search')) {
      const box = el('input');
      box.type = 'search';
      box.placeholder = 'Search';
      box.setAttribute('aria-label', 'Search');
      let timer;
      box.addEventListener('input', () => {
        clearTimeout(timer);
        timer = setTimeout(() => { this.#q = box.value.trim(); this.#query(); }, 250);
      });
      bar.append(box);
    }
    this.problem = el('span', 'bittle-error');
    this.where = el('span', 'b-where');
    bar.append(this.problem, this.where);

    this.scroller = el('div', 'b-scroller', 'grid');
    this.scroller.tabIndex = 0;
    this.head = el('div', 'b-head b-line', 'row');
    this.head.setAttribute('aria-rowindex', '1');
    this.space = el('div', 'b-space', 'rowgroup');
    this.rows = el('div', 'b-rows');
    this.space.append(this.rows);
    this.scroller.append(this.head, this.space);
    this.append(bar, this.scroller);

    this.scroller.addEventListener('scroll', () => this.#draw(), { passive: true });
    this.scroller.addEventListener('keydown', (e) => this.#key(e));
    this.rows.addEventListener('click', (e) => {
      const tr = e.target.closest('.b-row');
      if (!tr || !getSelection().isCollapsed) return; // selecting text is not picking
      this.#cursor = Number(tr.dataset.i);
      this.#pick();
    });
    new ResizeObserver(() => this.#fit()).observe(this);
  }

  // query starts again from the top, for a new endpoint, sort or search.
  #query() {
    this.#epoch++;
    this.#pages.clear();
    this.#asked.clear();
    this.#known = false;
    this.#cursor = -1;
    this.scroller.scrollTop = 0;
    this.#header();
    this.#draw();
  }

  async #get(p) {
    const src = this.getAttribute('src');
    if (!src || this.#asked.has(p)) return;
    const epoch = this.#epoch;
    this.#asked.add(p);
    const url = new URL(src, location.href);
    url.searchParams.set('offset', p * PAGE);
    url.searchParams.set('limit', PAGE);
    if (this.#sort) url.searchParams.set('sort', this.#sort);
    if (this.#q) url.searchParams.set('q', this.#q);
    // TODO: fetch through web's widgets/client.js once it exists.
    const headers = this.token ? { Authorization: 'Bearer ' + this.token } : {};
    let page;
    try {
      const res = await fetch(url, { credentials: 'same-origin', headers });
      if (!res.ok) throw new Error(`${res.status} ${(await res.text()).trim() || res.statusText}`);
      page = await res.json();
    } catch (err) {
      // It stays asked for, so it is not tried again on every scroll; refresh() does.
      if (epoch === this.#epoch) this.problem.textContent = String(err.message || err);
      return;
    }
    if (epoch !== this.#epoch) return;
    this.#asked.delete(p);
    this.problem.textContent = '';
    this.#pages.set(p, page.rows || []);
    this.#total = Math.max(0, page.total | 0);
    this.#known = true;
    if (this.#cursor >= this.#total) this.#cursor = this.#total - 1;
    if (page.columns && JSON.stringify(page.columns) !== JSON.stringify(this.#columns)) {
      this.#columns = page.columns;
      this.#fit();
    } else this.#draw();
  }

  // fit picks the columns that fit the width: the lowest priority stays longest.
  #fit() {
    if (!this.scroller) return;
    let room = this.scroller.clientWidth || Infinity;
    const keep = new Set();
    const ranked = this.#columns.map((c, i) => ({ c, p: c.priority ?? i })).sort((a, b) => a.p - b.p);
    for (const [k, { c }] of ranked.entries()) {
      room -= WIDTH[c.kind] || WIDTH.text;
      if (room < 0 && k > 0) break;
      keep.add(c);
    }
    const shown = this.#columns.filter((c) => keep.has(c));
    if (shown.length === this.#shown.length && shown.every((c, i) => c === this.#shown[i])) { this.#draw(); return; }
    this.#shown = shown;
    this.style.setProperty('--b-columns', shown.map((c) =>
      `minmax(${WIDTH[c.kind] || WIDTH.text}px, ${GROW[c.kind] || GROW.text}fr)`).join(' '));
    for (const tr of this.#drawn) tr.replaceChildren();
    this.#header();
    this.#draw();
  }

  #header() {
    const sort = this.#sort;
    this.head.replaceChildren(...this.#shown.map((c) => {
      const th = el('div', 'b-cell b-' + (c.kind || 'text'), 'columnheader');
      const way = sort === c.name ? 'ascending' : sort === '-' + c.name ? 'descending' : 'none';
      th.setAttribute('aria-sort', way);
      if (!c.sortable) { th.textContent = c.label ?? c.name; return th; }
      const b = el('button');
      b.type = 'button';
      b.textContent = (c.label ?? c.name) + (way === 'ascending' ? ' ▲' : way === 'descending' ? ' ▼' : '');
      b.addEventListener('click', () => {
        this.#sort = sort === c.name ? '-' + c.name : c.name;
        this.#query();
      });
      th.append(b);
      return th;
    }));
  }

  // The geometry. Past TALLEST the spacer is squeezed: a pixel of scrolling
  // moves more than a pixel of rows. top is where the screen starts in the
  // full, unsqueezed list.
  #geometry() {
    const s = this.scroller;
    const area = Math.max(this.#rowH, s.clientHeight - this.head.offsetHeight);
    const full = this.#total * this.#rowH;
    const height = Math.min(full, TALLEST);
    const room = Math.max(0, height - area);
    const at = Math.min(s.scrollTop, room);
    const top = room > 0 ? at * (full - area) / room : 0;
    return { area, full, height, room, at, top };
  }

  // window gives the first and last page that the screen needs, with some ahead.
  #window() {
    if (!this.#known) return [0, 0];
    const { area, top } = this.#geometry();
    const lo = Math.max(0, Math.floor((top - area) / this.#rowH));
    const hi = Math.max(0, Math.min(this.#total - 1, Math.ceil((top + 2 * area) / this.#rowH)));
    return [Math.floor(lo / PAGE), Math.floor(hi / PAGE)];
  }

  #draw() {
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

    const last = Math.min(n, Math.floor((g.top + g.area) / rh));
    this.where.textContent = !this.#known ? 'Loading' : n === 0 ? 'No rows'
      : `${number.format(Math.min(first + 1, n))}–${number.format(Math.max(last, first + 1))} of ${number.format(n)}`;
    this.#fetchAhead();
  }

  #fill(tr, i) {
    const row = this.#pages.get(Math.floor(i / PAGE))?.[i % PAGE];
    if (tr.childElementCount !== this.#shown.length) {
      tr.replaceChildren(...this.#shown.map((c) => el('div', 'b-cell b-' + (c.kind || 'text'), 'gridcell')));
      tr.row = undefined;
    }
    tr.dataset.i = i;
    tr.setAttribute('aria-rowindex', i + 2);
    tr.classList.toggle('b-loading', !row);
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

  // fetchAhead asks for the pages the screen needs, and forgets far ones.
  #fetchAhead() {
    const [lo, hi] = this.#window();
    for (let p = lo; p <= hi; p++) if (!this.#pages.has(p)) this.#get(p);
    if (this.#pages.size <= KEEP) return;
    const far = [...this.#pages.keys()].sort((a, b) => Math.abs(b - lo) - Math.abs(a - lo));
    for (const p of far.slice(0, this.#pages.size - KEEP)) if (p < lo || p > hi) this.#pages.delete(p);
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
    if (top !== g.top) {
      this.scroller.scrollTop = g.full > g.area ? top * g.room / (g.full - g.area) : 0;
    }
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
