// <bittle-connections>: the model connections, each with its state, and the
// forms to add, edit and delete one, to log in, log out and check. It talks
// to the connections handler under client.js's base (attribute path, default
// "connections"). It follows web's event stream: it reads the list again on
// a change of the record's connections (from any client), after a reset, on
// a session's state change (a failed request may change a connection's
// state), when the page is seen again, and after each of its own actions
// (a login, a logout, a check) ends. A login's state is held in memory and
// has no event of its own, and the list is no longer read every 3 s: a
// login or logout in another tab, or a token that expires, shows here on
// the next event that reads the list or when this tab is seen again.
// A typed secret goes in one POST, and its box is cleared at once.

import { get, post, subscribe } from './client.js';

const el = (tag, text = '', cls = '') => {
  const e = document.createElement(tag);
  if (text) e.textContent = text;
  if (cls) e.className = 'b-' + cls;
  return e;
};

// What a definition holds besides name, URL, model and method, by method.
const DEF = {
  header: [['header', 'Header name']], env: [['env', 'Environment variable']], file: [['file', 'Key file']],
  token: [['token', 'Token URL'], ['scope', 'Scope']],
};
const METHODS = { none: 'None', bearer: 'Bearer token', header: 'Key in a header', basic: 'User and password',
  token: 'Key ID and secret, for a token', env: 'Key in an environment variable', file: 'Key in a file' };

let uid = 0;
function input(form, name, label, value = '', type = 'text') {
  const id = `b-conn-${++uid}`;
  const l = el('label', label);
  l.htmlFor = id;
  const i = el('input');
  // A password manager ignores "off" on a password box, but not "new-password".
  Object.assign(i, { id, name, type, value, autocomplete: type === 'password' ? 'new-password' : 'off', spellcheck: false });
  form.append(l, i);
  return i;
}

function buttons(...list) {
  const div = el('div', '', 'actions');
  for (const [text, fn, label] of list) {
    const b = el('button', text);
    b.type = fn ? 'button' : 'submit';
    if (label) b.setAttribute('aria-label', label);
    if (fn) b.addEventListener('click', fn);
    div.append(b);
  }
  return div;
}

class BittleConnections extends HTMLElement {
  #list; #panel; #error; #methods = {}; #seen = ''; #stop = null; #reading = null; #again = false;

  get path() { return (this.getAttribute('path') || 'connections').replace(/\/+$/, ''); }

  connectedCallback() {
    if (!this.#list) {
      this.classList.add('bittle-connections');
      const add = buttons(['Add a connection', () => this.#edit(null)]);
      this.#list = el('table', '', 'list');
      this.#list.append(el('caption', 'Model connections'));
      this.#panel = el('section', '', 'panel');
      this.#panel.hidden = true;
      this.#error = el('p');
      this.#error.className = 'bittle-error';
      this.#error.setAttribute('role', 'alert');
      this.append(add, this.#list, this.#panel, this.#error);
    }
    this.#stop = subscribe((e) => {
      if (e.kind === 'root.connections' || e.kind === 'reset' || e.kind === 'state') this.refresh();
    });
    document.addEventListener('visibilitychange', this.#seenAgain);
    this.refresh();
  }

  disconnectedCallback() {
    this.#stop?.();
    this.#stop = null;
    document.removeEventListener('visibilitychange', this.#seenAgain);
    this.#close();
  }

  #seenAgain = () => { if (document.visibilityState === 'visible') this.refresh(); };

  // refresh reads the list; asked while a read is under way, it reads once
  // more after it, so a burst of events is two reads.
  refresh() {
    if (this.#reading) { this.#again = true; return this.#reading; }
    this.#reading = (async () => {
      do { this.#again = false; await this.#read(); } while (this.#again);
      this.#reading = null;
    })();
    return this.#reading;
  }

  async #read() {
    try {
      const page = await get(this.path, { limit: 1000 });
      this.#methods = page.methods || {};
      const text = JSON.stringify(page.rows);
      if (text !== this.#seen) { this.#seen = text; this.#draw(page.rows); }
    } catch (err) { this.#error.textContent = err.message; }
  }

  // act runs one request, shows its error, and reads the list again.
  async #act(fn) {
    this.#error.textContent = '';
    try { await fn(); return true; } catch (err) { this.#error.textContent = err.message; return false; } finally { this.refresh(); }
  }

  #draw(rows) {
    const had = document.activeElement?.dataset?.key; // keep the focus on the same button
    for (const tr of [...this.#list.querySelectorAll('tr')]) tr.remove();
    const head = el('tr');
    for (const h of ['Name', 'State', 'Model', 'URL', 'Login', 'Actions']) { const th = el('th', h); th.scope = 'col'; head.append(th); }
    this.#list.append(head);
    if (!rows.length) {
      const tr = el('tr');
      const td = el('td', 'No connections yet.', 'dim');
      td.colSpan = 6;
      tr.append(td);
      this.#list.append(tr);
    }
    for (const { cells: c } of rows) {
      const tr = el('tr', '', 'row');
      tr.dataset.name = c.name;
      const name = el('th', c.name);
      name.scope = 'row';
      const state = el('td', '', 'state');
      state.dataset.state = c.state;
      state.append(el('span', c.state, 'what'));
      if (c.error) state.append(el('span', ' ' + c.error, 'why'));
      tr.append(name, state, el('td', c.model || ''), el('td', c.url), el('td', METHODS[c.method] || c.method));
      const acts = [];
      if (this.#methods[c.method]) acts.push(['Log in', () => this.#login(c), `Log in to ${c.name}`]);
      if (this.#methods[c.method] && c.state !== 'needs login') acts.push(['Log out', () => this.#act(() => post(`${this.path}/${c.name}/logout`)), `Log out of ${c.name}`]);
      acts.push(['Check', () => this.#act(() => post(`${this.path}/${c.name}/check`)), `Check ${c.name}`],
        ['Edit', () => this.#edit(c), `Edit ${c.name}`],
        ['Delete', () => { if (confirm(`Delete the connection ${c.name}?`)) this.#act(() => post(`${this.path}/${c.name}/delete`)); }, `Delete ${c.name}`]);
      const td = el('td');
      td.append(buttons(...acts));
      for (const b of td.querySelectorAll('button')) b.dataset.key = c.name + ' ' + b.textContent;
      tr.append(td);
      this.#list.append(tr);
    }
    if (had) this.querySelector(`button[data-key="${CSS.escape(had)}"]`)?.focus();
  }

  #open(title, form) {
    this.#close();
    form.autocomplete = 'off';
    form.setAttribute('aria-label', title);
    this.#panel.append(el('h3', title), form);
    this.#panel.hidden = false;
    form.querySelector('input, select')?.focus();
    form.addEventListener('keydown', (e) => { if (e.key === 'Escape') this.#close(); });
  }

  #close() {
    this.#panel.replaceChildren(); // a password box goes with its value
    this.#panel.hidden = true;
  }

  // The add and edit form; c is null for a new connection.
  #edit(c) {
    const form = el('form', '', 'edit');
    const f = {};
    for (const [n, label] of [['name', 'Name'], ['url', 'URL'], ['model', 'Model']]) f[n] = input(form, n, label, c ? c[n] || '' : '');
    f.url.placeholder = 'http://127.0.0.1:11434/v1';
    const l = el('label', 'Login method');
    const method = el('select');
    method.id = l.htmlFor = `b-conn-${++uid}`;
    for (const [k, v] of Object.entries(METHODS)) method.append(new Option(v, k, false, c ? c.method === k : k === 'bearer'));
    form.append(l, method);
    const more = el('div', '', 'more');
    const fill = () => {
      more.replaceChildren();
      for (const [n, label] of DEF[method.value] || []) f[n] = input(more, n, label, c ? c[n] || '' : '');
    };
    method.addEventListener('change', fill);
    fill();
    const plain = input(form, 'plain_http', 'Allow a login over plain http:// to another machine', '', 'checkbox');
    plain.checked = !!c?.plain_http;
    form.append(more, buttons(['Save'], ['Cancel', () => this.#close()]));
    form.addEventListener('submit', async (e) => {
      e.preventDefault();
      const d = { method: method.value, plain_http: plain.checked };
      for (const [n, i] of Object.entries(f)) if (i.isConnected) d[n] = i.value;
      if (await this.#act(() => post(c ? `${this.path}/${c.name}` : this.path, d))) this.#close();
    });
    this.#open(c ? `Edit ${c.name}` : 'Add a connection', form);
  }

  // The login form of c's method: what is typed leaves in one POST, with
  // the URL shown, so a login is refused if another tab changed it.
  #login(c) {
    const form = el('form', '', 'login');
    form.append(el('p', `To ${c.url}`, 'where'));
    const boxes = (this.#methods[c.method] || []).map((fd) =>
      input(form, fd.name, fd.label + (fd.optional ? ' (if needed)' : ''), '', fd.secret ? 'password' : 'text'));
    form.append(buttons(['Log in'], ['Cancel', () => this.#close()]));
    form.addEventListener('submit', async (e) => {
      e.preventDefault();
      const typed = { url: c.url };
      for (const b of boxes) { typed[b.name] = b.value; b.value = ''; }
      if (await this.#act(() => post(`${this.path}/${c.name}/login`, typed))) this.#close();
    });
    this.#open(`Log in to ${c.name}`, form);
  }
}

customElements.define('bittle-connections', BittleConnections);
