// <bittle-sessions label="Sessions" search>: the sessions list, with what a
// person does to a session in it. It is a <bittle-table> on web's GET
// sessions, a "Show hidden" switch, and for the picked session a group with
// Rename, Move (to a folder), Hide or Unhide, and Stop, each through web's
// POSTs. It follows web's event stream: a session's state or one of web's
// lists changing, from this page or another, reads the rows on screen and
// the picked session again (at most a few times a second), and a reset
// does too. An input the person changed keeps their text until they send
// it, or pick another session; an answer that came back after a later one
// is not shown. When a button they are on turns off (Stop, once the
// session stopped), the focus goes to the group's legend, not the page.
//
// Picking a row, by click or by Enter, fires `select` with {n}, the
// session's number; the application shows that session's chat and status.
// Property selected (a session number, 0 for none) picks one without the
// event. Method refresh(). Attributes: label (the list's name), search
// (a search box). Everything goes through client.js; it writes text only,
// and needs nothing inline. Its look is in bittle.css.

import { get, post, subscribe, url } from './client.js';
import './table.js';

const LIVE = new Set(['state', 'reset', 'web_name', 'web_folder', 'web_hidden']);
let made = 0;

function el(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text) e.textContent = text;
  return e;
}

// field is a labelled input with its button, in a form of its own.
function field(cls, label, button) {
  const form = el('form', cls);
  const id = `bittle-sessions-${++made}`;
  const l = el('label', '', label);
  l.htmlFor = id;
  const input = el('input');
  input.id = id;
  input.autocomplete = 'off';
  form.append(l, input, el('button', '', button));
  return { form, input };
}

export class BittleSessions extends HTMLElement {
  #e = null;        // the parts
  #n = 0;           // the picked session
  #data = null;     // it, as web last showed it
  #shown = new Map(); // input -> the value web last put in it
  #asked = 0;       // requests made, in order
  #seen = 0;        // the latest of them whose answer is shown
  #off = null;
  #soon = 0;

  get selected() { return this.#n; }
  set selected(n) { this.#pick(Number(n) || 0, false); }

  connectedCallback() {
    if (!this.#e) this.#build();
    this.#src();
    this.#off = subscribe((e) => {
      if (!LIVE.has(e.kind)) return;
      if (!this.#soon) this.#soon = setTimeout(() => { this.#soon = 0; this.refresh(); }, 150);
    });
  }

  disconnectedCallback() {
    this.#off?.();
    clearTimeout(this.#soon);
    this.#soon = 0;
  }

  // refresh reads the rows on screen and the picked session again.
  refresh() {
    this.#e?.table.refresh();
    if (this.#n) this.#read();
  }

  #build() {
    const e = this.#e = {};
    this.classList.add('bittle-sessions');
    this.setAttribute('role', 'region');
    this.setAttribute('aria-label', this.getAttribute('label') || 'Sessions');

    const tools = el('div', 'b-tools');
    const show = el('label', 'b-show');
    e.hidden = el('input');
    e.hidden.type = 'checkbox';
    e.hidden.addEventListener('change', () => this.#src());
    show.append(e.hidden, ' Show hidden');
    tools.append(show);

    e.table = el('bittle-table');
    e.table.setAttribute('label', this.getAttribute('label') || 'Sessions');
    e.table.setAttribute('follow', '');
    if (this.hasAttribute('search')) e.table.setAttribute('search', '');
    // The table's select, and an input's native one (text was selected),
    // are not this element's.
    e.table.addEventListener('select', (ev) => {
      ev.stopPropagation();
      if (ev.target === e.table && ev.detail?.id) this.#pick(Number(ev.detail.id), true);
    });

    const box = e.box = el('fieldset', 'b-actions');
    box.disabled = true;
    e.legend = el('legend', '', 'No session picked');
    e.legend.tabIndex = -1; // where the focus goes from a button that turned off
    const rename = field('b-rename', 'Name', 'Rename');
    const move = field('b-move', 'Folder', 'Move');
    e.name = rename.input;
    e.folder = move.input;
    e.hide = el('button', 'b-hide', 'Hide');
    e.hide.type = 'button';
    e.stop = el('button', 'b-stop', 'Stop');
    e.stop.type = 'button';
    e.problem = el('p', 'bittle-error');
    e.problem.setAttribute('role', 'alert');
    box.append(e.legend, rename.form, move.form, e.hide, e.stop);
    box.addEventListener('select', (ev) => ev.stopPropagation());

    rename.form.addEventListener('submit', (ev) => {
      ev.preventDefault();
      this.#act('rename', { name: e.name.value }, e.name);
    });
    move.form.addEventListener('submit', (ev) => {
      ev.preventDefault();
      this.#act('move', { folder: e.folder.value }, e.folder);
    });
    e.hide.addEventListener('click', () => this.#act('hide', { hidden: !this.#data?.hidden }));
    e.stop.addEventListener('click', () => this.#act('stop', {}));

    this.append(tools, e.table, box, e.problem);
  }

  #src() {
    this.#e.table.setAttribute('src', url('sessions', { hidden: this.#e.hidden.checked ? '1' : '' }).href);
  }

  #pick(n, tell) {
    if (!this.#e) this.#build();
    if (n !== this.#n) {
      this.#n = n;
      this.#data = null;
      this.#e.problem.textContent = '';
      this.#e.name.value = this.#e.folder.value = '';
      this.#shown.clear();
    }
    this.#e.table.selected = n ? String(n) : null;
    this.#draw();
    if (n) this.#read();
    if (tell) this.dispatchEvent(new CustomEvent('select', { detail: { n }, bubbles: true }));
  }

  async #read() {
    const n = this.#n;
    const t = ++this.#asked;
    try {
      const s = await get(`sessions/${n}`);
      if (n === this.#n) this.#show(s, t);
    } catch (err) {
      if (n === this.#n) this.#e.problem.textContent = err.message;
    }
  }

  // act POSTs what the person did; own is the input it sends, if one does.
  async #act(what, body, own = null) {
    const n = this.#n;
    if (!n) return;
    const t = ++this.#asked;
    this.#e.problem.textContent = '';
    try {
      const s = await post(`sessions/${n}/${what}`, body);
      if (n === this.#n) this.#show(s, t, own);
      this.#e.table.refresh();
    } catch (err) {
      if (n === this.#n) this.#e.problem.textContent = err.message;
    }
  }

  // show takes the session as web gave it, in answer to request t, unless
  // a later one's answer is shown. An input the person changed (its value
  // is not the one web last put there) keeps their text, but for own, the
  // input they sent.
  #show(s, t, own = null) {
    if (t < this.#seen) return;
    this.#seen = t;
    this.#data = s;
    for (const [input, v] of [[this.#e.name, s.name], [this.#e.folder, s.folder]]) {
      const changed = this.#shown.has(input) ? input.value !== this.#shown.get(input) : input.value !== '';
      if (input === own || !changed || input.value === v) {
        input.value = v;
        this.#shown.set(input, v);
      }
    }
    this.#draw();
  }

  #draw() {
    const e = this.#e;
    const s = this.#data;
    const focus = document.activeElement;
    e.box.disabled = !this.#n;
    e.legend.textContent = !this.#n ? 'No session picked' : s ? `Session ${s.n}: ${s.name}` : `Session ${this.#n}`;
    e.hide.textContent = s?.hidden ? 'Unhide' : 'Hide';
    e.stop.disabled = !s || s.state === 'idle' || s.state === 'broken';
    if (focus !== e.legend && e.box.contains(focus) && focus.matches(':disabled')) e.legend.focus();
  }
}

customElements.define('bittle-sessions', BittleSessions);
