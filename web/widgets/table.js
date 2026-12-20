// <bittle-table>: a table over a view of the engine, however long it is.
//
// Only a window of rows is in the page. The scroller inside moves through that
// window pixel by pixel, for wheel, touch and keys, and the window moves along
// when an edge comes near. The bar at the right stands for the whole list:
// dragging it jumps anywhere at once. Rows are kept by key and changed in
// place, so a selection of text survives updates.
import { client, Widget, make, button, setText, saved, format } from './client.js';

const edits = { // editable columns and the command that writes them
  name: (id, v) => ['session', 'name', id, v],
  path: (id, v) => ['session', 'path', id, v],
  notify: (id, v) => ['session', 'notify', id, v.trim() || 'none'],
};

export class BittleTable extends Widget {
  static observedAttributes = ['view', 'sort', 'p-session', 'p-under', 'p-all', 'p-path', 'name'];

  rowsAtOnce = 120;
  total = 0;
  columns = [];
  rows = [];
  #lo = 0;
  #target = null;   // where to go next: {row} or {end: true}
  #follow = false;
  #sort = null;     // chosen in the header; null: the attribute
  #query = '';
  #filters = {};
  #prefs = null;
  #selected = null;
  #editing = null;
  #dragging = false;
  #pressed = false; // a button is down in the rows
  #waiting = false; // something new came while held
  #headFor = '';
  nodes = new Map(); // key -> tr

  get viewName() { return this.getAttribute('view') || ''; }
  get selected() { return this.#selected; }
  set selected(key) {
    this.#selected = key ?? null;
    for (const [k, tr] of this.nodes) tr.classList.toggle('b-selected', k === this.#selected);
  }
  get onerow() { return this.hasAttribute('onerow'); }

  params() {
    const p = {};
    for (const a of this.attributes) if (a.name.startsWith('p-')) p['p.' + a.name.slice(2)] = a.value;
    return p;
  }
  // ready is false while the view lacks what it is about.
  ready() { return this.viewName !== '' && !(['turns', 'tasks', 'status'].includes(this.viewName) && !this.params()['p.session']); }

  cares(paths) {
    const s = this.params()['p.session'];
    const under = {
      sessions: 'sessions.', backends: 'backends.', logins: 'logins.',
      turns: s && `sessions.${s.slice(1)}.`, tasks: s && `sessions.${s.slice(1)}.tasks.`, status: s && `sessions.${s.slice(1)}.`,
      list: this.params()['p.path'] + '.',
    }[this.viewName];
    return !!under && paths.some((p) => (p + '.').startsWith(under));
  }

  build() {
    this.classList.add('bittle-table');
    this.#follow = this.hasAttribute('follow');
    if (this.viewName === 'sessions') this.gap = 300;

    this.bar = make('div', 'bar');
    this.searchBox = make('input');
    this.searchBox.type = 'search';
    this.searchBox.placeholder = 'Search';
    this.searchBox.setAttribute('aria-label', 'Search');
    this.searchBox.hidden = !this.hasAttribute('search');
    let timer;
    this.searchBox.addEventListener('input', () => {
      clearTimeout(timer);
      timer = setTimeout(() => { this.#query = this.searchBox.value.trim(); this.renew('search'); }, 250);
    });
    this.where = make('span', 'where');
    this.gear = button('⚙', () => this.#choose(), 'gear');
    this.gear.setAttribute('aria-label', 'Choose columns');
    this.bar.append(this.searchBox, this.where, this.gear);

    this.scroller = make('div', 'scroller');
    this.scroller.tabIndex = 0;
    this.table = make('table');
    this.cols = make('colgroup');
    this.head = make('thead');
    this.body = make('tbody');
    this.table.append(this.cols, this.head, this.body);
    this.scroller.append(this.table);
    this.thumb = make('div', 'thumb');
    this.track = make('div', 'track', this.thumb);
    this.track.setAttribute('role', 'scrollbar');
    this.track.setAttribute('aria-label', 'All rows');
    this.frame = make('div', 'frame', this.scroller, this.track);
    this.append(this.bar, this.frame);

    this.scroller.addEventListener('scroll', () => this.#scrolled(), { passive: true });
    this.scroller.addEventListener('keydown', (e) => this.#key(e));
    this.track.addEventListener('pointerdown', (e) => this.#drag(e));
    this.track.addEventListener('wheel', (e) => { this.scroller.scrollTop += e.deltaY; e.preventDefault(); });
    this.body.addEventListener('pointerdown', (e) => {
      if (e.button !== 0) return;
      this.#pressed = true;
      const up = () => { this.#pressed = false; off.abort(); setTimeout(() => this.#letGo()); };
      const off = new AbortController();
      for (const t of ['pointerup', 'pointercancel']) window.addEventListener(t, up, { signal: off.signal });
    });
    document.addEventListener('selectionchange', () => this.#letGo());
    this.body.addEventListener('click', (e) => this.#click(e));
    this.body.addEventListener('dblclick', (e) => this.#dblclick(e));
  }

  resized() { this.#place(); if (this.#follow) this.toEnd(); }

  renew(why) {
    if (why === 'name' || why === 'view') this.#prefs = null;
    this.#target = this.hasAttribute('follow') ? { end: true } : { row: 0 };
    this.#follow = this.hasAttribute('follow');
    super.renew();
  }

  async refresh() {
    if (!this.ready()) { this.#show({ columns: [], rows: [], total: 0, from: 0, scanning: 1 }, null); return; }
    const epoch = this.epoch;
    const target = this.#target;
    if (!target && this.#follow && this.#held()) { this.#waiting = true; return; }
    const n = this.rowsAtOnce;
    let from = this.#lo;
    if (target?.end || (!target && this.#follow)) from = -n;
    else if (target) from = Math.max(0, target.row - Math.floor(n / 3));
    const ask = { ...this.params(), sort: this.sort, q: this.#query, from, n };
    for (const [k, v] of Object.entries(this.#filters)) ask['f.' + k] = v;
    const page = await client.get('view/' + this.viewName, ask);
    // A short list, or one that shrank: what was asked for is past its end.
    if (from > 0 && !page.rows.length && page.total > 0) {
      if (epoch === this.epoch) { this.#target = { end: true }; this.stale(); }
      return;
    }
    await this.prepare(page);
    if (epoch !== this.epoch) return;
    if (this.#target === target) this.#target = null;
    this.#show(page, target);
    if (page.scanning < 1) setTimeout(() => this.stale(), 300);
  }

  // While a person selects text in the rows, a table that follows stands still.
  #held() {
    const s = getSelection();
    return this.#pressed || !s.isCollapsed && this.body.contains(s.anchorNode);
  }
  #letGo() {
    if (!this.#waiting || this.#held()) return;
    this.#waiting = false;
    this.stale();
  }

  // prepare lets a subclass load more before the rows are drawn.
  async prepare() {}

  get sort() { return this.#sort ?? this.getAttribute('sort') ?? ''; }

  #show(page, target) {
    const s = this.scroller;
    // What stays where it is: the row at the top of the screen.
    let anchor = null;
    if (!target && !this.#follow) {
      const top = this.#topEdge();
      for (const tr of this.body.children) {
        const r = tr.getBoundingClientRect();
        if (r.bottom > top) { anchor = { key: tr.dataset.key, at: r.top }; break; }
      }
    }
    this.columns = page.columns;
    this.total = page.total;
    this.rows = page.rows;
    this.#lo = page.from;
    this.header();
    this.#patch();
    if (target?.end || (!target && this.#follow)) {
      this.toEnd();
    } else if (target) {
      const tr = this.nodes.get(page.rows.find((r) => r.n >= target.row)?.key);
      s.scrollTop = tr ? s.scrollTop + tr.getBoundingClientRect().top - this.#topEdge() : 0;
      if (target.row === 0) s.scrollTop = 0;
    } else if (anchor) {
      const tr = this.nodes.get(anchor.key);
      if (tr) s.scrollTop += tr.getBoundingClientRect().top - anchor.at;
    }
    this.scanning = page.scanning;
    this.#place();
  }

  // The top of the rows' area: below the header, which stays in place.
  #topEdge() { return this.scroller.getBoundingClientRect().top + (this.head.hidden ? 0 : this.head.offsetHeight); }

  toEnd() { if (!this.#held()) this.scroller.scrollTop = this.scroller.scrollHeight; }

  #patch() {
    const keep = new Set();
    let at = this.body.firstElementChild;
    for (const row of this.rows) {
      keep.add(row.key);
      let tr = this.nodes.get(row.key);
      if (!tr) {
        tr = this.makeRow(row);
        tr.dataset.key = row.key;
        this.nodes.set(row.key, tr);
      }
      tr.row = row;
      if (this.#editing?.key !== row.key) this.fillRow(tr, row);
      tr.classList.toggle('b-selected', row.key === this.#selected);
      if (tr === at) at = at.nextElementSibling;
      else this.body.insertBefore(tr, at);
    }
    for (const [k, tr] of this.nodes) if (!keep.has(k)) { tr.remove(); this.nodes.delete(k); }
  }

  makeRow() { return make('tr'); }

  fillRow(tr, row) {
    const cols = this.shown();
    const want = cols.map((c) => c.name).join();
    if (tr.cellsFor !== want) {
      tr.cellsFor = want;
      tr.replaceChildren(...cols.map((c) => {
        const td = make('td', c.kind);
        td.dataset.col = c.name;
        if (c.editable) td.classList.add('b-editable');
        return td;
      }));
    }
    cols.forEach((c, i) => {
      const td = tr.children[i];
      if (td.querySelector('input')) return; // being edited
      const v = row.cells[c.name];
      setText(td, format.cell(c.kind, v));
      if (c.kind === 'state') td.dataset.state = v ?? '';
    });
  }

  // Columns

  get prefsKey() { return 'columns.' + (this.getAttribute('name') || this.viewName); }
  prefs() {
    this.#prefs ??= saved.get(this.prefsKey, null) || { order: [], off: null, width: {} };
    return this.#prefs;
  }
  #savePrefs() { saved.set(this.prefsKey, this.#prefs); }

  ordered() {
    const { order } = this.prefs();
    const place = (c) => { const i = order.indexOf(c.name); return i < 0 ? order.length + this.columns.indexOf(c) : i; };
    return [...this.columns].sort((a, b) => place(a) - place(b));
  }
  isOff(c) {
    const { off } = this.prefs();
    // A column that came with a newer engine follows its own default.
    return off && c.name in off ? off[c.name] : !!c.hidden;
  }
  shown() { return this.ordered().filter((c) => !this.isOff(c)); }

  header() {
    const cols = this.shown();
    const sum = JSON.stringify([cols.map((c) => c.name), this.sort, this.prefs().width]);
    if (sum === this.#headFor) return;
    this.#headFor = sum;
    const width = (c) => this.prefs().width[c.name] || c.width || 120;
    this.cols.replaceChildren(...cols.map((c) => {
      const el = make('col');
      el.style.width = width(c) + 'px';
      return el;
    }));
    this.table.style.width = `max(100%, ${cols.reduce((n, c) => n + width(c), 0)}px)`;
    const sort = this.sort;
    const names = make('tr');
    const boxes = make('tr', 'filters');
    for (const c of cols) {
      const th = make('th', c.kind);
      const mark = sort === c.name ? ' ▲' : sort === '-' + c.name ? ' ▼' : '';
      const b = button(c.label + mark, () => {
        this.#sort = sort === c.name ? '-' + c.name : sort === '-' + c.name ? '' : c.name;
        this.renew('sort');
      });
      if (this.onerow) b.disabled = true;
      th.setAttribute('aria-sort', mark === ' ▲' ? 'ascending' : mark === ' ▼' ? 'descending' : 'none');
      const edge = make('span', 'edge');
      edge.addEventListener('pointerdown', (e) => this.#widen(e, c, width(c)));
      th.append(b, edge);
      names.append(th);
      if (this.hasAttribute('filters')) boxes.append(this.#filterBox(c));
    }
    const typing = this.head.contains(document.activeElement) ? document.activeElement.dataset.filter : null;
    this.head.replaceChildren(names, ...(this.hasAttribute('filters') ? [boxes] : []));
    if (typing) this.head.querySelector(`[data-filter="${CSS.escape(typing)}"]`)?.focus();
  }

  #filterBox(c) {
    const box = make('input');
    box.type = 'search';
    box.dataset.filter = c.name;
    box.value = this.#filters[c.name] || '';
    const number = ['num', 'bytes', 'duration', 'tokens', 'time'].includes(c.kind);
    box.placeholder = number ? '> < =' : c.words ? c.words.join(', ') : 'Filter';
    box.setAttribute('aria-label', 'Filter ' + c.label);
    let timer;
    box.addEventListener('input', () => {
      clearTimeout(timer);
      timer = setTimeout(() => {
        if (box.value.trim()) this.#filters[c.name] = box.value; else delete this.#filters[c.name];
        this.renew('filter');
      }, 250);
    });
    return make('th', '', box);
  }

  #widen(e, c, width) {
    e.preventDefault();
    const edge = e.target;
    edge.setPointerCapture(e.pointerId);
    const from = e.clientX;
    const col = this.cols.children[this.shown().indexOf(c)];
    let now = width;
    const move = (m) => { now = Math.max(36, width + m.clientX - from); col.style.width = now + 'px'; };
    const up = () => {
      edge.removeEventListener('pointermove', move);
      this.prefs().width[c.name] = Math.round(now);
      this.#savePrefs();
      this.header();
    };
    edge.addEventListener('pointermove', move);
    edge.addEventListener('pointerup', up, { once: true });
    edge.addEventListener('pointercancel', up, { once: true });
  }

  // The gear: choose and order columns.
  #choose() {
    const open = this.querySelector(':scope > .b-chooser');
    if (open) { open.remove(); return; }
    const panel = make('div', 'chooser');
    panel.setAttribute('role', 'dialog');
    panel.setAttribute('aria-label', 'Columns');
    const draw = () => {
      const cols = this.ordered();
      panel.replaceChildren(...cols.map((c, i) => {
        const box = make('input');
        box.type = 'checkbox';
        box.checked = !this.isOff(c);
        box.addEventListener('change', () => {
          const p = this.prefs();
          p.off = { ...p.off, [c.name]: !box.checked };
          changed();
        });
        const move = (d) => {
          const names = cols.map((x) => x.name);
          names.splice(i + d, 0, ...names.splice(i, 1));
          this.prefs().order = names;
          changed();
          draw();
        };
        const up = button('↑', () => move(-1));
        const down = button('↓', () => move(1));
        up.disabled = i === 0;
        down.disabled = i === cols.length - 1;
        up.setAttribute('aria-label', `Move ${c.label} left`);
        down.setAttribute('aria-label', `Move ${c.label} right`);
        return make('div', '', make('label', '', box, ' ' + c.label), up, down);
      }), button('Reset', () => {
        this.#prefs = { order: [], off: null, width: {} };
        changed();
        draw();
      }));
    };
    const changed = () => {
      this.#savePrefs();
      this.header();
      for (const tr of this.nodes.values()) this.fillRow(tr, tr.row);
    };
    const close = (e) => {
      if (e.type === 'keydown' ? e.key !== 'Escape' : panel.contains(e.target) || e.target === this.gear) return;
      panel.remove();
    };
    draw();
    this.append(panel);
    const off = new AbortController();
    document.addEventListener('pointerdown', close, { signal: off.signal });
    document.addEventListener('keydown', close, { signal: off.signal });
    new MutationObserver((_, o) => { if (!panel.isConnected) { off.abort(); o.disconnect(); } }).observe(this, { childList: true });
  }

  // Scrolling

  #scrolled() {
    const s = this.scroller;
    const hi = this.#lo + this.rows.length;
    const atEnd = hi >= this.total && s.scrollTop + s.clientHeight >= s.scrollHeight - 4;
    if (this.hasAttribute('follow') && !this.#dragging) this.#follow = atEnd;
    this.#place();
    if (this.#target || this.#follow) return;
    const near = s.clientHeight;
    const step = Math.floor(this.rowsAtOnce / 3);
    if (s.scrollTop < near && this.#lo > 0) this.#move(Math.max(0, this.#lo - step));
    else if (s.scrollHeight - s.scrollTop - s.clientHeight < near && hi < this.total) this.#move(this.#lo + step);
  }

  // move shifts the window; the next refresh keeps the rows on screen in place.
  #move(lo) {
    if (lo === this.#lo) return;
    this.#lo = lo;
    this.stale();
  }

  // seen finds the first row on screen and how many there are.
  seen() {
    const top = this.#topEdge();
    const bottom = this.scroller.getBoundingClientRect().bottom;
    let first = -1, n = 0;
    for (const tr of this.body.children) {
      const r = tr.getBoundingClientRect();
      if (r.bottom <= top + 1) continue;
      if (r.top >= bottom) break;
      if (first < 0) first = tr.row.n + Math.min(1, Math.max(0, (top - r.top) / (r.height || 1)));
      n++;
    }
    return { first: Math.max(first, 0), n: Math.max(n, 1) };
  }

  #place() {
    if (this.onerow || !this.scroller) return;
    const { first, n } = this.seen();
    const all = this.total;
    const h = this.track.clientHeight;
    const s = this.scroller;
    const fits = this.rows.length >= all && s.scrollHeight <= s.clientHeight + 1;
    this.track.classList.toggle('b-off', fits);
    const size = Math.max(28, all ? (h * Math.min(n, all)) / all : h);
    const atEnd = this.#lo + this.rows.length >= all && s.scrollTop + s.clientHeight >= s.scrollHeight - 4;
    const share = atEnd && !fits ? 1 : Math.min(1, first / Math.max(1, all - n));
    if (!this.#dragging) {
      this.thumb.style.height = size + 'px';
      this.thumb.style.transform = `translateY(${share * (h - size)}px)`;
    }
    let text = all ? `${format.num(Math.floor(first) + 1)} of ${format.num(all)}` : 'Empty';
    if (this.scanning < 1) text += ` (searching, ${Math.floor(this.scanning * 100)}%)`;
    setText(this.where, text);
  }

  // jump shows a row of the whole list at the top.
  jump(row) {
    this.#follow = false;
    this.#target = { row: Math.max(0, Math.min(this.total - 1, Math.round(row))) };
    this.stale();
  }
  end() {
    this.#follow = this.hasAttribute('follow');
    this.#target = { end: true };
    this.stale();
  }

  #drag(e) {
    if (e.button !== 0) return;
    e.preventDefault();
    const box = this.track.getBoundingClientRect();
    const size = this.thumb.offsetHeight;
    const on = e.target === this.thumb;
    const grip = on ? e.clientY - this.thumb.getBoundingClientRect().top : size / 2;
    const room = Math.max(1, box.height - size);
    this.#dragging = true;
    this.track.setPointerCapture(e.pointerId);
    const go = (y) => {
      const share = Math.min(1, Math.max(0, (y - box.top - grip) / room));
      this.thumb.style.transform = `translateY(${share * room}px)`;
      if (share >= 1) this.end(); else this.jump(share * this.total);
    };
    if (!on) go(e.clientY);
    const move = (m) => go(m.clientY);
    const up = () => {
      this.#dragging = false;
      this.track.removeEventListener('pointermove', move);
    };
    this.track.addEventListener('pointermove', move);
    this.track.addEventListener('pointerup', up, { once: true });
    this.track.addEventListener('pointercancel', up, { once: true });
  }

  #key(e) {
    if (e.target !== this.scroller) return;
    if (e.key === 'Home') this.jump(0);
    else if (e.key === 'End') this.end();
    else if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      if (this.#selected === null || this.onerow) return;
      const i = this.rows.findIndex((r) => r.key === this.#selected);
      const row = this.rows[i + (e.key === 'ArrowDown' ? 1 : -1)];
      if (i < 0 || !row) return;
      this.#pick(row);
      this.nodes.get(row.key).scrollIntoView({ block: 'nearest' });
    } else if (e.key === 'Enter') {
      const row = this.rows.find((r) => r.key === this.#selected);
      if (row) this.fire('activate', { key: row.key, row });
    } else return;
    e.preventDefault();
  }

  #pick(row) {
    this.selected = row.key;
    this.fire('select', { key: row.key, row });
  }

  #click(e) {
    if (e.target.closest('button, input, textarea, a') || !getSelection().isCollapsed) return; // selecting text is not picking
    const tr = e.target.closest('tr');
    if (tr?.row && !this.onerow) this.#pick(tr.row);
  }

  #dblclick(e) {
    const td = e.target.closest('td');
    const tr = e.target.closest('tr');
    if (!td || !tr?.row || e.target.closest('input, button')) return;
    const c = this.columns.find((x) => x.name === td.dataset.col);
    if (c?.editable && edits[c.name] && !client.readOnly) this.#edit(tr, td, c);
    else if (td.dataset.col) this.fire('activate', { key: tr.row.key, row: tr.row });
  }

  #edit(tr, td, c) {
    if (this.#editing) return;
    const key = tr.row.key;
    const old = String(tr.row.cells[c.name] ?? '');
    const box = make('input');
    box.value = old;
    box.setAttribute('aria-label', c.label);
    this.#editing = { key };
    td.replaceChildren(box);
    box.focus();
    box.select();
    let over = false;
    const finish = async (keep) => {
      if (over) return;
      over = true;
      this.#editing = null;
      const value = box.value;
      td.textContent = keep ? value : old;
      if (keep && value !== old) await this.run(...edits[c.name](key, value));
      this.stale();
    };
    box.addEventListener('keydown', (e) => {
      e.stopPropagation();
      if (e.key === 'Enter' && !e.isComposing) finish(true);
      if (e.key === 'Escape') finish(false);
    });
    box.addEventListener('blur', () => finish(true));
  }

  get following() { return this.#follow; }
}
customElements.define('bittle-table', BittleTable);

// <bittle-status session="s12">: a table of one row, with live numbers.
class BittleStatus extends BittleTable {
  static observedAttributes = ['session'];
  #tick = 0;

  get viewName() { return 'status'; }
  get onerow() { return true; }
  params() { return { 'p.session': this.getAttribute('session') }; }

  attached() {
    this.classList.add('b-onerow');
    this.listen('live', (d) => {
      if (client.v !== null || d.session !== this.getAttribute('session') || !this.rows.length) return;
      const tr = this.nodes.get(d.session);
      if (!tr) return;
      Object.assign(tr.row.cells, { state: d.state, detail: d.detail, since: d.since, turn: d.turn, received: d.received, bash: d.bash, used: d.used });
      this.fillRow(tr, tr.row);
    });
    clearInterval(this.#tick);
    this.#tick = setInterval(() => {
      if (client.v === null && this.offsetWidth) for (const tr of this.nodes.values()) this.fillRow(tr, tr.row);
    }, 500);
  }
  disconnectedCallback() {
    clearInterval(this.#tick);
    super.disconnectedCallback();
  }
}
customElements.define('bittle-status', BittleStatus);
