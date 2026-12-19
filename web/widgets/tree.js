// <bittle-tree>: all sessions, in folders. Folders are virtual: they exist
// only because some session has them in its path.
//
// Drag a session onto a folder to move it, double-click or F2 renames it.
// Only the rows on screen are in the page, so the number of sessions does not
// matter.
import { client, Widget, make, button, setText, saved } from './client.js';

const ROW = 26; // px, the height of a row; bittle.css has the same
const PAGE = 1000;
const DRAG = 'text/x-session';

// cleanPath gives a path one spelling: no empty parts, no outer slashes.
function cleanPath(p) {
  return String(p || '').split('/').map((s) => s.trim()).filter(Boolean).join('/');
}

class BittleTree extends Widget {
  static observedAttributes = ['selected', 'all'];
  gap = 300;
  #rows = [];           // all sessions; the position is the session's number
  #whole = true;        // everything has to be read again
  #changed = new Set(); // numbers of sessions to read again
  #items = [];          // the open rows of the tree, top to bottom
  #shut = new Set(saved.get('tree.shut', []));
  #folder = '';
  #at = null;           // the key of the row the keyboard is on
  #editing = null;
  #nodes = new Map();

  get selected() { return this.getAttribute('selected'); }
  set selected(id) { if (id) this.setAttribute('selected', id); else this.removeAttribute('selected'); }
  get folder() { return this.#folder; }
  set folder(path) { this.#folder = path || ''; this.#draw(); }

  build() {
    this.classList.add('bittle-tree');
    this.setAttribute('role', 'tree');
    this.setAttribute('aria-label', 'Sessions');
    this.tabIndex = 0;
    this.space = make('div', 'space');
    this.empty = make('div', 'empty', 'No sessions yet');
    this.empty.hidden = true;
    this.append(this.space, this.empty);
    this.addEventListener('scroll', () => this.#draw(), { passive: true });
    this.addEventListener('click', (e) => this.#click(e));
    this.addEventListener('dblclick', (e) => {
      const el = e.target.closest('.b-session');
      if (el && !e.target.closest('button, input')) this.#rename(el.item);
    });
    this.addEventListener('keydown', (e) => this.#key(e));
    this.addEventListener('dragstart', (e) => {
      const el = e.target.closest?.('.b-session');
      if (!el || client.readOnly) { e.preventDefault(); return; }
      e.dataTransfer.setData(DRAG, el.item.row.key);
      e.dataTransfer.effectAllowed = 'move';
    });
    this.addEventListener('dragover', (e) => {
      if (client.readOnly || !e.dataTransfer.types.includes(DRAG)) return;
      e.preventDefault();
      this.#mark(e.target.closest('.b-folder'));
    });
    this.addEventListener('dragleave', (e) => { if (!this.contains(e.relatedTarget)) this.#mark(null); });
    this.addEventListener('drop', (e) => {
      const id = e.dataTransfer.getData(DRAG);
      this.#mark(null);
      if (!id || client.readOnly) return;
      e.preventDefault();
      // Dropped outside any folder means the top level.
      const path = e.target.closest('.b-folder')?.item.path || '';
      const row = this.#rows[Number(id.slice(1))];
      if (row && cleanPath(row.cells.path) !== path) this.run('session', 'path', id, path);
    });
  }

  attached() { this.listen('hello', () => { this.#whole = true; }); }
  resized() { this.#draw(); }
  writable() { this.#draw(); }

  cares(paths) {
    let any = false;
    for (const p of paths) {
      const m = /^sessions(?:\.(\d+)(?:\.(state|name|path)\b|$)|$)/.exec(p);
      if (!m) continue;
      any = true;
      if (m[1]) this.#changed.add(Number(m[1])); else this.#whole = true;
    }
    return any;
  }

  renew(why) {
    if (why === 'selected') { this.#draw(); return; }
    if (why === undefined) this.#whole = true; // another moment
    super.renew();
  }

  async refresh() {
    const epoch = this.epoch;
    const read = (from, n) => client.get('view/sessions', { 'p.all': 1, from, n });
    const some = [...this.#changed].sort((a, b) => a - b);
    const whole = this.#whole || some.length > 0 && some[some.length - 1] - some[0] >= PAGE;
    this.#changed.clear();
    this.#whole = false;
    try {
      if (whole) {
        const rows = [];
        for (let total = 1; rows.length < total;) {
          const page = await read(rows.length, PAGE);
          if (epoch !== this.epoch) { this.#whole = true; return; }
          total = page.total;
          if (!page.rows.length) break;
          rows.push(...page.rows);
        }
        this.#rows = rows;
      } else if (some.length) {
        const page = await read(some[0], some[some.length - 1] - some[0] + 1);
        if (epoch !== this.epoch) { this.#whole = true; return; }
        for (const r of page.rows) this.#rows[r.n] = r;
        // Sessions that began in between would leave a hole.
        if (Object.keys(this.#rows).length !== this.#rows.length) { this.#whole = true; this.stale(); return; }
      }
    } catch (err) {
      this.#whole = true; // what was asked for is still missing
      throw err;
    }
    this.#flatten();
  }

  #flatten() {
    const root = { path: '', folders: new Map(), sessions: [] };
    const all = this.hasAttribute('all');
    for (const row of this.#rows) {
      if (row.cells.hidden === 'yes' && !all) continue;
      let at = root;
      for (const part of cleanPath(row.cells.path).split('/').filter(Boolean)) {
        if (!at.folders.has(part)) at.folders.set(part, { path: at.path ? at.path + '/' + part : part, folders: new Map(), sessions: [] });
        at = at.folders.get(part);
      }
      at.sessions.push(row);
    }
    const out = [];
    const walk = (node, depth) => {
      for (const [name, f] of [...node.folders].sort((a, b) => a[0].localeCompare(b[0]))) {
        out.push({ key: 'f:' + f.path, path: f.path, name, depth });
        if (!this.#shut.has(f.path)) walk(f, depth + 1);
      }
      for (const row of node.sessions) out.push({ key: 's:' + row.key, row, depth });
    };
    walk(root, 0);
    this.#items = out;
    this.#draw();
  }

  #draw() {
    if (!this.space) return;
    const items = this.#items;
    const top = this.scrollTop, high = this.clientHeight; // read first, then write
    const lo = Math.max(0, Math.floor(top / ROW) - 5);
    const hi = Math.min(items.length, Math.ceil((top + high) / ROW) + 5);
    this.empty.hidden = items.length > 0;
    this.space.style.height = items.length * ROW + 'px';
    const keep = new Set();
    for (let i = lo; i < hi; i++) {
      const item = items[i];
      keep.add(item.key);
      let el = this.#nodes.get(item.key);
      if (!el) {
        el = this.#make(item);
        this.#nodes.set(item.key, el);
        this.space.append(el);
      }
      el.style.top = i * ROW + 'px';
      this.#fill(el, item);
    }
    for (const [k, el] of this.#nodes) {
      if (keep.has(k) || k === this.#editing) continue; // never pull a name out from under someone typing it
      el.remove();
      this.#nodes.delete(k);
    }
    const on = this.#at && this.#nodes.get(this.#at);
    if (on) this.setAttribute('aria-activedescendant', on.id); else this.removeAttribute('aria-activedescendant');
  }

  #make(item) {
    const el = make('div', item.row ? 'session' : 'folder');
    el.id = 'bittle-tree-' + item.key.replace(/[^\w-]/g, (c) => '_' + c.codePointAt(0).toString(16));
    el.setAttribute('role', 'treeitem');
    el.mark = make('span', item.row ? 'dot' : 'twist');
    el.label = make('span', 'label');
    el.append(el.mark, el.label);
    if (item.row) {
      el.tag = make('span', 'tag');
      el.hide = button('', () => this.run('session', el.item.row.cells.hidden === 'yes' ? 'unhide' : 'hide', el.item.row.key), 'hide');
      el.hide.tabIndex = -1;
      el.append(el.tag, el.hide);
    }
    return el;
  }

  #fill(el, item) {
    el.item = item;
    el.style.paddingLeft = 8 + item.depth * 14 + 'px';
    el.setAttribute('aria-level', item.depth + 1);
    el.classList.toggle('b-at', item.key === this.#at);
    if (!item.row) {
      const open = !this.#shut.has(item.path);
      setText(el.mark, open ? '▾' : '▸');
      setText(el.label, item.name);
      el.setAttribute('aria-expanded', String(open));
      el.setAttribute('aria-selected', String(item.path === this.#folder));
      return;
    }
    const c = item.row.cells;
    const state = c.state || 'idle';
    el.mark.dataset.state = state;
    if (this.#editing !== item.key) setText(el.label, c.name || item.row.key);
    setText(el.tag, [c.parent ? 'child of ' + c.parent : '', state === 'idle' ? '' : state, c.hidden === 'yes' ? 'hidden' : ''].filter(Boolean).join(', '));
    setText(el.hide, c.hidden === 'yes' ? 'Unhide' : 'Hide');
    el.hide.hidden = client.readOnly;
    el.draggable = !client.readOnly && this.#editing !== item.key;
    el.setAttribute('aria-selected', String(item.row.key === this.selected));
  }

  #mark(el) {
    for (const x of this.querySelectorAll('.b-drop')) if (x !== el) x.classList.remove('b-drop');
    el?.classList.add('b-drop');
  }

  #toggle(path) {
    if (this.#shut.has(path)) this.#shut.delete(path); else this.#shut.add(path);
    saved.set('tree.shut', [...this.#shut]);
    this.#flatten();
  }

  #click(e) {
    const el = e.target.closest('[role=treeitem]');
    if (!el || e.target.closest('input, button')) return;
    this.#at = el.item.key;
    if (el.item.row) {
      // The second click of a double-click belongs to renaming.
      if (e.detail < 2) this.fire('select', { id: el.item.row.key });
    } else if (e.target.closest('.b-twist')) {
      this.#toggle(el.item.path);
    } else {
      this.fire('folder', { path: el.item.path });
    }
    this.#draw();
  }

  #key(e) {
    if (e.target !== this || !this.#items.length) return;
    const i = this.#items.findIndex((x) => x.key === this.#at);
    const item = this.#items[i];
    const go = (n) => {
      n = Math.max(0, Math.min(this.#items.length - 1, n));
      this.#at = this.#items[n].key;
      if (n * ROW < this.scrollTop) this.scrollTop = n * ROW;
      else if ((n + 1) * ROW > this.scrollTop + this.clientHeight) this.scrollTop = (n + 1) * ROW - this.clientHeight;
      this.#draw();
    };
    switch (e.key) {
      case 'ArrowDown': go(i + 1); break;
      case 'ArrowUp': go(i - 1); break;
      case 'Home': go(0); break;
      case 'End': go(this.#items.length - 1); break;
      case 'ArrowRight': if (item?.path && this.#shut.has(item.path)) this.#toggle(item.path); break;
      case 'ArrowLeft': if (item?.path && !this.#shut.has(item.path)) this.#toggle(item.path); break;
      case 'Enter':
      case ' ':
        if (item?.row) this.fire('select', { id: item.row.key });
        else if (item) this.fire('folder', { path: item.path });
        break;
      case 'F2': if (item?.row) this.#rename(item); break;
      case 'Delete': if (item?.row && !client.readOnly && item.row.cells.hidden !== 'yes') this.run('session', 'hide', item.row.key); break;
      default: return;
    }
    e.preventDefault();
  }

  #rename(item) {
    const el = this.#nodes.get(item.key);
    if (client.readOnly || this.#editing || !el) return;
    const old = item.row.cells.name || '';
    const box = make('input');
    box.value = old;
    box.setAttribute('aria-label', 'Session name');
    this.#editing = item.key;
    el.draggable = false;
    el.label.replaceChildren(box);
    box.focus();
    box.select();
    let over = false;
    const finish = async (keep) => {
      if (over) return;
      over = true;
      this.#editing = null;
      const name = box.value.trim();
      el.label.textContent = keep && name ? name : old || item.row.key;
      if (keep && name && name !== old) {
        item.row.cells.name = name; // until the engine says it
        if (await this.run('session', 'name', item.row.key, name) === null) item.row.cells.name = old;
      }
      this.#draw();
    };
    box.addEventListener('keydown', (e) => {
      e.stopPropagation();
      if (e.key === 'Enter' && !e.isComposing) { finish(true); this.focus(); }
      if (e.key === 'Escape') { finish(false); this.focus(); }
    });
    box.addEventListener('blur', () => finish(true));
  }
}
customElements.define('bittle-tree', BittleTree);
