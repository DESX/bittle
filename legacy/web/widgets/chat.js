// <bittle-chat>: the turns of a session, one row each. The same element with
// its rows opened is the full log.
import { client, make, named, button, setText, format } from './client.js';
import { BittleTable } from './table.js';

const PARTS = [['prompt', 'Sent to the model'], ['reply', 'Received from the model'], ['output', 'Output of the script']];
const CUT = 100000; // characters of one part in the page until all of it is asked for
const TEXTS = ['message', 'summary', 'chat', 'result'];

class BittleChat extends BittleTable {
  static observedAttributes = ['session', 'open'];
  #open = new Map();  // key -> 0 closed, 1 in a box, 2 in full
  #texts = new Map(); // key -> parts of a finished turn
  #live = null;       // the last live event of this session
  #reading = false;

  get viewName() { return 'turns'; }
  get prefsKey() { return 'columns.' + (this.getAttribute('name') || 'chat'); }
  get session() { return this.getAttribute('session'); }
  get level() { return Math.min(2, Math.max(0, Number(this.getAttribute('open')) || 0)); }
  params() { return { 'p.session': this.session }; }

  build() {
    this.setAttribute('follow', '');
    super.build();
    this.classList.add('bittle-chat');
    this.head.hidden = true;
    this.gear.setAttribute('aria-label', 'Choose what rows show');
  }

  attached() {
    this.rowsAtOnce = this.level ? 30 : 120;
    this.listen('live', (d) => { if (client.v === null && d.session === this.session) this.#tick(d); });
  }

  renew(why) {
    if (why === 'open') this.rowsAtOnce = this.level ? 30 : 120;
    if (why === 'session' || why === 'open' || why === undefined) {
      this.#open.clear();
      this.#texts.clear();
      this.#live = null;
    }
    super.renew(why);
  }

  header() {} // rows are blocks, not cells under headings

  openness(key) { return this.#open.get(key) ?? this.level; }

  // The texts of opened rows are loaded before the rows are drawn, so that
  // nothing jumps afterwards.
  async prepare(page) {
    await Promise.all(page.rows.map((r) => this.openness(r.key) && this.#load(r, CUT)));
  }

  async #load(row, max) {
    const have = this.#texts.get(row.key);
    if (have?.final && (have.max === 0 || have.max === max)) return;
    const parts = await client.get('text', { turn: row.key, part: 'all', max });
    this.#texts.set(row.key, { parts, max: have?.max === 0 ? 0 : max, final: !row.cells.live && row.cells.state !== 'waiting' });
    if (this.#texts.size > 400) this.#texts.delete(this.#texts.keys().next().value);
  }

  makeRow(row) {
    const tr = make('tr');
    tr.meta = make('td', 'meta');
    tr.block = make('div', 'block');
    tr.arrow = button('▸', () => this.#step(tr), 'arrow');
    tr.texts = make('div', 'texts');
    tr.tail = make('pre', 'tail');
    tr.counts = make('div', 'counts');
    tr.boxes = make('div', 'boxes');
    tr.block.append(tr.arrow, tr.texts, tr.tail, tr.counts, tr.boxes);
    tr.append(tr.meta, make('td', 'content', tr.block));
    return tr;
  }

  fillRow(tr, row) {
    const c = row.cells;
    tr.dataset.kind = c.kind;
    tr.classList.toggle('b-indented', c.depth > 0);
    const after = c.depth > 0 && c.offset !== undefined ? '+' + format.duration(c.offset) : format.time(c.started);
    setText(tr.meta, `${row.key.split('.')[1]} ${c.kind}\n${after}`);

    const shown = this.shown();
    const texts = shown.filter((x) => TEXTS.includes(x.name) && c[x.name]);
    while (tr.texts.children.length > texts.length) tr.texts.lastElementChild.remove();
    texts.forEach((x, i) => {
      let p = tr.texts.children[i];
      if (!p) { p = make('div'); tr.texts.append(p); }
      named(p, x.name);
      setText(p, String(c[x.name]));
    });
    this.#counters(tr, c, shown);
    this.#tail(tr);

    const level = this.openness(row.key);
    setText(tr.arrow, level === 0 ? '▸' : level === 1 ? '▾' : '▴');
    tr.arrow.setAttribute('aria-label', ['Show the full text in a box', 'Show all of it', 'Close'][level]);
    tr.arrow.setAttribute('aria-expanded', String(level > 0));
    tr.dataset.open = level;
    this.#boxes(tr, row, level);
  }

  #counters(tr, c, shown) {
    const parts = [];
    for (const x of shown) {
      if (TEXTS.includes(x.name) || x.name === 'kind' || x.name === 'started') continue;
      const v = format.cell(x.kind, c[x.name]);
      if (v === '') continue;
      parts.push([x.name, x.kind === 'state' ? v : `${x.label.toLowerCase()} ${v}`]);
    }
    while (tr.counts.children.length > parts.length) tr.counts.lastElementChild.remove();
    parts.forEach(([name, text], i) => {
      let el = tr.counts.children[i];
      if (!el) { el = make('span'); tr.counts.append(el); }
      named(el, name);
      if (name === 'state') el.dataset.state = c.state;
      setText(el, text);
    });
  }

  // The closed row of a running turn shows the end of what is coming in.
  #tail(tr) {
    const d = this.#live;
    const key = tr.row?.key;
    const on = client.v === null && d && key === `${d.session}.${d.turn}` && tr.row.cells.live && !this.openness(key);
    setText(tr.tail, on ? d.text : '');
    tr.tail.hidden = !tr.tail.textContent;
  }

  #boxes(tr, row, level) {
    const have = level ? this.#texts.get(row.key) : null;
    if (!have) { if (tr.boxes.firstChild) tr.boxes.replaceChildren(); return; }
    if (!tr.boxes.firstChild) {
      for (const [part, label] of PARTS) {
        const pre = make('pre');
        pre.tabIndex = 0;
        pre.setAttribute('aria-label', label);
        const more = button('', async () => {
          try {
            await this.#load(tr.row, 0);
            this.fillRow(tr, tr.row);
          } catch (err) { this.fail(err); }
        }, 'more');
        const box = make('section', part, make('h4', '', label), pre, more);
        box.pre = pre;
        box.more = more;
        tr.boxes.append(box);
      }
    }
    PARTS.forEach(([part], i) => {
      const box = tr.boxes.children[i];
      const { text, size } = have.parts[part];
      const pre = box.pre;
      const atEnd = pre.scrollTop + pre.clientHeight >= pre.scrollHeight - 4;
      grow(pre, text);
      if (row.cells.live && atEnd) pre.scrollTop = pre.scrollHeight;
      box.hidden = !size;
      box.more.hidden = have.max === 0 || size <= have.max;
      setText(box.more, `Show all ${format.bytes(size)}`);
    });
  }

  async #step(tr) {
    const key = tr.row.key;
    const next = (this.openness(key) + 1) % 3;
    this.#open.set(key, next);
    try {
      if (next) await this.#load(tr.row, CUT);
      this.fillRow(tr, tr.row);
      this.fail(null);
    } catch (err) { this.fail(err); }
  }

  #tick(d) {
    this.#live = d;
    const tr = this.nodes.get(`${d.session}.${d.turn}`);
    if (!tr?.row.cells.live) return;
    const c = tr.row.cells;
    if (d.state !== 'idle' && d.state !== 'auditing') c.state = d.state;
    if (d.received) c.received = d.received;
    if (d.bash) c.bash = d.bash;
    this.#counters(tr, c, this.shown());
    this.#tail(tr);
    if (this.openness(tr.row.key)) this.#reread(tr);
    if (this.following) this.toEnd();
  }

  async #reread(tr) {
    if (this.#reading) return;
    this.#reading = true;
    const { key } = tr.row;
    try {
      await this.#load(tr.row, CUT);
      if (this.nodes.get(key) === tr) {
        this.#boxes(tr, tr.row, this.openness(key));
        if (this.following) this.toEnd();
      }
    } catch { /* the next event tries again */ }
    this.#reading = false;
  }
}
customElements.define('bittle-chat', BittleChat);

// grow appends to a text that became longer, so that a selection in it stays.
function grow(pre, text) {
  const old = pre.textContent;
  if (old === text) return;
  if (old && text.startsWith(old) && pre.lastChild?.nodeType === Node.TEXT_NODE) pre.lastChild.appendData(text.slice(old.length));
  else pre.textContent = text;
}
