// <bittle-settings scope="defaults|global|session" session="N" api="settings">:
// the editor of one scope's settings, an input for each by its kind. A value
// is sent when it is changed (Enter, or leaving the input); what the server
// refuses is shown under it, and the input keeps the text. Reset takes a
// scope's own value away. api is where settings is mounted, under web's base.
// Each editor reads again when another changes something on the page, and
// on web's event stream when the record's settings change, from any client,
// or after a reset; an input that has the focus keeps what is typed in it.
//
// Exports control(item), Hops and follow, which <bittle-new-session> uses too.

import { get, post, subscribe } from './client.js';

let ids = 0;

// follow calls fn when the record's settings change, or the stream was
// reset; it returns what stops it.
export function follow(fn) {
  return subscribe((e) => { if (e.kind === 'root.settings' || e.kind === 'reset') fn(); });
}

export function el(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

const KINDS = [['ssh', 'SSH', 'user@host'], ['docker', 'Container', 'container'], ['wsl', 'WSL', 'distribution']];
const PORT = /^(.*[^:\]]|.*\]):([0-9]{1,5})$/;

// Hops edits a run context as hops: a kind, a target and for SSH a port. Its
// value is the text form, "local" for none. It fires change on the element
// when a complete context changed.
export class Hops {
  constructor(label) {
    this.node = el('fieldset', 'b-hops');
    this.list = el('ol');
    this.none = el('p', 'b-local', 'local: this machine');
    const add = el('button', '', 'Add hop');
    add.type = 'button';
    add.addEventListener('click', () => { this.#row({ kind: 'ssh', target: '', port: '' }).target.focus(); this.#told(); });
    this.node.append(el('legend', '', label), this.none, this.list, add);
  }

  get value() {
    const hops = [...this.list.children].map((li) => {
      const port = li.kind.value === 'ssh' && li.port.value.trim() ? ':' + li.port.value.trim() : '';
      return `${li.kind.value}:${li.target.value.trim()}${port}`;
    });
    return hops.length ? hops.join(' > ') : 'local';
  }

  set value(text) {
    this.list.replaceChildren();
    for (const part of String(text || '').split('>').map((p) => p.trim())) {
      if (!part || part === 'local') continue;
      const [kind, ...rest] = part.split(':');
      let target = rest.join(':'), port = '';
      const m = kind === 'ssh' && target.match(PORT);
      if (m) [, target, port] = m;
      this.#row({ kind, target, port });
    }
    this.#told(false);
  }

  #row(h) {
    const li = el('li');
    const n = () => [...this.list.children].indexOf(li) + 1;
    li.kind = el('select');
    for (const [k, label] of KINDS) li.kind.append(new Option(label, k));
    li.kind.value = h.kind;
    li.target = el('input');
    li.target.value = h.target;
    li.port = el('input', 'b-port');
    li.port.value = h.port;
    li.port.inputMode = 'numeric';
    const remove = el('button', '', 'Remove');
    remove.type = 'button';
    remove.addEventListener('click', () => { li.remove(); this.#told(); });
    li.port.placeholder = 'port';
    li.label = () => {
      li.target.placeholder = KINDS.find((k) => k[0] === li.kind.value)?.[2] || '';
      li.kind.setAttribute('aria-label', `Hop ${n()}: kind`);
      li.target.setAttribute('aria-label', `Hop ${n()}: ${li.target.placeholder}`);
      li.port.setAttribute('aria-label', `Hop ${n()}: port`);
      remove.setAttribute('aria-label', `Remove hop ${n()}`);
      li.port.hidden = li.kind.value !== 'ssh';
    };
    for (const e of [li.kind, li.target, li.port]) e.addEventListener('change', (ev) => { ev.stopPropagation(); this.#told(); });
    li.append(li.kind, li.target, li.port, remove);
    this.list.append(li);
    return li;
  }

  // told relabels the hops, and tells of a change once every hop has a target.
  #told(fire = true) {
    for (const li of this.list.children) li.label();
    this.none.hidden = this.list.children.length > 0;
    if (fire && [...this.list.children].every((li) => li.target.value.trim())) this.node.dispatchEvent(new Event('change', { bubbles: true }));
  }
}

// control is the input for an item of a Page: {node, get value, set value},
// its node firing change when the person changed it.
export function control(item, id) {
  let input;
  switch (item.kind) {
    case 'context': {
      const h = new Hops(item.label);
      return { node: h.node, get value() { return h.value; }, set value(v) { if (v !== h.value) h.value = v; } };
    }
    case 'bool':
      input = el('input');
      input.type = 'checkbox';
      input.id = id;
      return { node: input, get value() { return String(input.checked); }, set value(v) { input.checked = v === 'true'; } };
    case 'enum':
      input = el('select');
      for (const c of item.choices || []) input.append(new Option(c, c));
      break;
    default:
      input = el('input');
      if (item.kind === 'number') {
        input.inputMode = item.integer ? 'numeric' : 'decimal';
      } else if (item.kind === 'duration') {
        input.placeholder = 'such as 90s, 5m, 1h30m';
      }
      input.spellcheck = false;
  }
  input.id = id;
  return { node: input, get value() { return input.value; }, set value(v) { input.value = v; } };
}

export class BittleSettings extends HTMLElement {
  static observedAttributes = ['scope', 'session', 'api'];
  #rows = new Map(); // name -> {c, line, error, help, reset}
  #drawn = '';
  #problem = el('p', 'bittle-error');

  #again = () => this.refresh();
  #stop = null;

  connectedCallback() {
    this.classList.add('bittle-settings');
    this.#problem.setAttribute('role', 'alert');
    document.addEventListener('bittle-settings-changed', this.#again);
    this.#stop = follow(this.#again);
    this.refresh();
  }

  disconnectedCallback() {
    document.removeEventListener('bittle-settings-changed', this.#again);
    this.#stop?.();
    this.#stop = null;
  }
  attributeChangedCallback() { if (this.isConnected) this.refresh(); }

  get #where() {
    const scope = this.getAttribute('scope') || 'defaults';
    return { scope, session: scope === 'session' ? Number(this.getAttribute('session')) || 0 : 0 };
  }

  #api(path) { return `${(this.getAttribute('api') || 'settings').replace(/\/+$/, '')}/${path}`; }

  #asked = 0; // the last read asked for: an older answer is dropped

  async refresh() {
    const w = this.#where;
    const n = ++this.#asked;
    if (w.scope === 'session' && !w.session) { this.replaceChildren(); this.#drawn = ''; return; }
    try {
      const page = await get(this.#api('values'), w);
      if (n !== this.#asked || JSON.stringify(w) !== JSON.stringify(this.#where)) return;
      this.#show(page);
      this.#problem.textContent = '';
    } catch (err) {
      this.#problem.textContent = err.message;
      if (!this.#problem.isConnected) this.append(this.#problem);
    }
  }

  // show puts a page in the inputs; one with the focus keeps its text,
  // unless sent is its row, whose value the server just took.
  #show(page, sent) {
    const sum = JSON.stringify([page.scope, page.session, page.settings.map((s) => [s.name, s.kind, s.choices])]);
    if (sum !== this.#drawn) this.#draw(page, sum);
    for (const it of page.settings) {
      const r = this.#rows.get(it.name);
      r.item = it;
      const typing = r !== sent && r.line.contains(document.activeElement);
      if (!r.error.textContent && !typing) r.c.value = it.value; // a refused text stays until it is fixed
      r.line.classList.toggle('b-own', it.own);
      r.reset.disabled = !it.own;
      r.help.textContent = [it.help, `${page.scope === 'session' ? 'inherited' : 'default'}: ${it.base === '' ? '(empty)' : it.base}`].filter(Boolean).join(' · ');
    }
  }

  #draw(page, sum) {
    this.#drawn = sum;
    this.#rows.clear();
    const form = el('div', 'b-fields');
    form.setAttribute('role', 'group');
    form.setAttribute('aria-label', page.scope === 'session' ? `Settings of session ${page.session}` : page.scope === 'global' ? 'Global settings' : 'Defaults for new sessions');
    for (const it of page.settings) {
      const id = `bittle-setting-${++ids}`;
      const c = control(it, id);
      const line = el('div', 'b-setting');
      line.dataset.name = it.name;
      const help = el('small', 'b-help');
      const error = el('span', 'bittle-error');
      help.id = id + '-help';
      error.id = id + '-error';
      error.setAttribute('role', 'alert');
      c.node.setAttribute('aria-describedby', `${help.id} ${error.id}`);
      const reset = el('button', 'b-reset', 'Reset');
      reset.type = 'button';
      reset.setAttribute('aria-label', `Reset ${it.label || it.name}`);
      const r = { c, line, help, error, reset, item: it };
      c.node.addEventListener('change', () => this.#send(r, 'set', { value: c.value }));
      reset.addEventListener('click', () => this.#send(r, 'reset', {}));
      if (it.kind === 'context') {
        line.append(c.node);
      } else {
        const label = el('label', '', it.label || it.name);
        label.htmlFor = id;
        line.append(label, c.node);
      }
      line.append(reset, help, error);
      this.#rows.set(it.name, r);
      form.append(line);
    }
    this.replaceChildren(form, this.#problem);
  }

  async #send(r, what, extra) {
    const input = r.c.node;
    try {
      const page = await post(this.#api(what), { ...this.#where, name: r.item.name, ...extra });
      r.error.textContent = '';
      input.removeAttribute('aria-invalid');
      this.#asked++; // a read under way is older than this
      this.#show(page, r);
      document.dispatchEvent(new CustomEvent('bittle-settings-changed', { detail: { scope: page.scope, session: page.session } }));
    } catch (err) {
      r.error.textContent = err.message;
      input.setAttribute('aria-invalid', 'true');
    }
  }
}

customElements.define('bittle-settings', BittleSettings);
