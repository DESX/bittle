// <bittle-tunnels src="tunnel/">: the person's tunnels, with their state, a
// form to open one, and, in a block of their own, the tunnels the agent asks
// for. src is tunnel's Handler under web's base (client.js). The page links
// tunnels.css, beside it, after bittle.css; frame.js, if loaded, shows a
// tunnel in a <bittle-frame>, else Show opens it in a tab, as Tab always does.
//
// The agent can change the rows at will, so a click aimed at one button must
// not land on another. A pending request is never among the other rows, and
// rows keep their place: the person's come first, then the agent's, each in
// the order they came. Allow does nothing for a second after its row came or
// moved on the screen, and only opens a dialog that names the tunnel, its
// target and remote and who asked; that dialog's Allow waits a second too.
import { get, post } from './client.js';

const ARM = 1000;   // ms a fresh or moved Allow, and a new dialog's, waits
const EVERY = 2000; // ms between reads of the list, while the page is seen

const el = (tag, cls, text) => {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text) e.textContent = text;
  return e;
};
const button = (text, label, fn) => {
  const b = el('button', '', text);
  b.type = 'button';
  if (label) b.setAttribute('aria-label', label);
  b.addEventListener('click', fn);
  return b;
};
const set = (e, text) => { if (e.textContent !== text) e.textContent = text; };
// A ref names the tunnel as the person saw it; a tunnel replaced since is refused.
const refOf = (t) => ({ id: t.id, target: t.target, remote: t.remote });

export class BittleTunnels extends HTMLElement {
  #e = null;
  #rows = new Map();  // "main:ID" or "asked:ID" -> {tr, cells, t, allow?, at?, since?}
  #seen = new Map();  // id -> when it was first listed, by a counter
  #count = 0;
  #timer = 0;
  #frame = 0;         // the watch's animation frame
  #asking = null;     // the tunnel the dialog asks about
  #busy = false;
  #again = false;

  get src() { return this.getAttribute('src') || 'tunnel/'; }

  connectedCallback() {
    if (!this.#e) this.#build();
    this.refresh();
    this.#timer = setInterval(() => { if (document.visibilityState === 'visible') this.refresh(); }, EVERY);
  }

  disconnectedCallback() {
    clearInterval(this.#timer);
    cancelAnimationFrame(this.#frame);
    this.#frame = 0;
  }

  #build() {
    this.classList.add('bittle-tunnels');
    const e = this.#e = {};
    const head = (...names) => {
      const tr = el('tr');
      for (const n of names) {
        const th = el('th', '', n);
        th.scope = 'col';
        tr.append(th);
      }
      const th = el('th');
      th.append(el('span', 'b-sr', 'Actions'));
      tr.append(th);
      return el('thead').appendChild(tr).parentNode;
    };

    e.list = el('tbody');
    const table = el('table', 'b-list');
    table.append(el('caption', '', 'Tunnels'), head('Name', 'Through', 'To', 'State'), e.list);
    e.none = el('p', 'b-none', 'No tunnels are open.');

    const field = (name, text, hint) => {
      const label = el('label', '', text);
      const input = el('input');
      Object.assign(input, { name, placeholder: hint, autocomplete: 'off', spellcheck: false });
      label.append(input);
      return [label, input];
    };
    const [l1, target] = field('target', 'Through', 'user@host');
    const [l2, remote] = field('remote', 'To', '[host:]port');
    const [l3, name] = field('name', 'Name', 'optional');
    const open = el('button', '', 'Open');
    open.type = 'submit';
    const form = el('form', 'b-open');
    form.setAttribute('aria-label', 'Open a tunnel');
    form.append(l1, l2, l3, open);
    form.addEventListener('submit', async (ev) => {
      ev.preventDefault();
      if (await this.#act('open', { target: target.value.trim(), remote: remote.value.trim(), name: name.value.trim() })) {
        form.reset();
      }
    });

    // The agent's requests: their own block, after everything of the person's.
    e.asked = el('section', 'b-asked');
    e.asked.hidden = true;
    const h = el('h3', '', 'The agent asks for these tunnels');
    h.id = 'bittle-tunnels-asked-' + Math.random().toString(36).slice(2);
    e.asked.setAttribute('aria-labelledby', h.id);
    e.askedCount = el('p', 'b-sr');
    e.askedCount.setAttribute('aria-live', 'polite');
    e.askedList = el('tbody');
    const asked = el('table', 'b-list');
    asked.append(head('Name', 'Through', 'To', 'Asked by'), e.askedList);
    e.asked.append(h, e.askedCount, asked);

    e.error = el('p', 'bittle-error');
    e.error.setAttribute('role', 'alert');

    e.dialog = this.#dialog();
    e.frames = el('div', 'b-frames');
    this.append(table, e.none, form, e.asked, e.error, e.dialog, e.frames);
  }

  // dialog is the confirm step of Allow.
  #dialog() {
    const d = el('dialog', 'b-confirm');
    const title = el('h3', '', 'Allow the agent\'s tunnel?');
    title.id = 'bittle-tunnels-confirm-' + Math.random().toString(36).slice(2);
    d.setAttribute('aria-labelledby', title.id);
    const facts = el('dl');
    this.#e.facts = {};
    for (const [k, label] of [['by', 'Asked by'], ['name', 'Name'], ['target', 'Through'], ['remote', 'To']]) {
      const dd = el('dd');
      facts.append(el('dt', '', label), dd);
      this.#e.facts[k] = dd;
    }
    const note = el('p', 'b-note', 'Allowing starts an SSH forward through that target to that remote. '
      + 'Allow only what you meant to.');
    this.#e.yes = button('Allow', '', () => this.#confirm());
    const no = button('Cancel', '', () => d.close());
    const actions = el('div', 'b-actions');
    actions.append(this.#e.yes, no);
    d.append(title, facts, note, actions);
    d.addEventListener('close', () => { this.#asking = null; });
    return d;
  }

  // refresh reads the list again; calls meanwhile make one more.
  async refresh() {
    if (!this.#e) return;
    if (this.#busy) { this.#again = true; return; }
    this.#busy = true;
    try {
      this.#show(await get(this.src + 'list'));
    } catch (err) {
      set(this.#e.error, err.message);
    } finally {
      this.#busy = false;
    }
    if (this.#again) { this.#again = false; this.refresh(); }
  }

  #show(tunnels) {
    for (const t of tunnels) if (!this.#seen.has(t.id)) this.#seen.set(t.id, ++this.#count);
    const ids = new Set(tunnels.map((t) => t.id));
    for (const id of this.#seen.keys()) if (!ids.has(id)) this.#seen.delete(id);
    const first = (a, b) => this.#seen.get(a.id) - this.#seen.get(b.id);
    const asked = tunnels.filter((t) => t.state === 'pending').sort(first);
    const main = tunnels.filter((t) => t.state !== 'pending')
      .sort((a, b) => (a.by_agent - b.by_agent) || first(a, b));

    const keys = new Set([...main.map((t) => 'main:' + t.id), ...asked.map((t) => 'asked:' + t.id)]);
    for (const [k, r] of this.#rows) if (!keys.has(k)) { r.tr.remove(); this.#rows.delete(k); }
    this.#place(this.#e.list, main.map((t) => this.#row('main', t)));
    this.#place(this.#e.askedList, asked.map((t) => this.#row('asked', t)));

    this.#e.none.hidden = main.length > 0;
    this.#e.asked.hidden = asked.length === 0;
    set(this.#e.askedCount, asked.length ? `The agent asks for ${asked.length} tunnel${asked.length > 1 ? 's' : ''}` : '');
    if (this.#asking && !ids.has(this.#asking.id)) this.#e.dialog.close();
    if (asked.length && !this.#frame) this.#frame = requestAnimationFrame(() => this.#watch());
  }

  // place puts rows in tbody in that order; rows already there never move
  // (and keep the focus), since the order of the rows seen before stays.
  #place(tbody, rows) {
    let at = tbody.firstElementChild;
    for (const r of rows) {
      if (r.tr === at) at = at.nextElementSibling;
      else tbody.insertBefore(r.tr, at);
    }
  }

  #row(block, t) {
    const key = block + ':' + t.id;
    let r = this.#rows.get(key);
    if (!r) {
      r = { tr: el('tr'), cells: [el('td'), el('td'), el('td'), el('td')], t };
      const actions = el('td', 'b-actions');
      const ref = refOf(t); // fixed: the tunnel as this row first showed it
      if (block === 'asked') {
        r.allow = button('Allow…', `Allow ${t.name}…`, () => this.#ask(r));
        r.allow.disabled = true;
        r.since = performance.now();
        actions.append(r.allow, button('Refuse', `Refuse ${t.name}`, () => this.#act('close', ref)));
      } else {
        actions.append(button('Show', `Show ${t.name}`, () => this.#open(r.t, ref, true)),
          button('Tab', `Open ${t.name} in a tab`, () => this.#open(r.t, ref, false)),
          button('Close', `Close ${t.name}`, () => this.#act('close', ref)));
      }
      r.tr.append(...r.cells, actions);
      this.#rows.set(key, r);
    }
    r.t = t;
    // The target and remote are the module's own record, not text from the far end.
    const state = block === 'asked' ? 'the agent'
      : t.state + (t.by_agent ? ', opened by the agent' : '') + (t.error ? ': ' + t.error : '');
    [t.name, t.target, t.remote, state].forEach((text, i) => set(r.cells[i], text));
    r.cells[3].dataset.state = t.state;
    return r;
  }

  // watch disarms each Allow whose row came or moved on the screen, and arms
  // it again once it has stayed put for ARM ms. It runs while any is shown.
  #watch() {
    this.#frame = 0;
    const now = performance.now();
    let any = false;
    for (const r of this.#rows.values()) {
      if (!r.allow) continue;
      any = true;
      const box = r.tr.getBoundingClientRect();
      const at = `${box.left},${box.top},${box.width}`;
      if (at !== r.at) { r.at = at; r.since = now; }
      const armed = now - r.since >= ARM && box.height > 0;
      if (r.allow.disabled === armed) r.allow.disabled = !armed;
    }
    if (any && this.isConnected) this.#frame = requestAnimationFrame(() => this.#watch());
  }

  // ask opens the confirm step for a pending tunnel, naming what it is.
  #ask(r) {
    if (r.allow.disabled) return;
    const t = r.t;
    const f = this.#e.facts;
    this.#asking = { ...refOf(t), name: t.name };
    f.by.textContent = t.by_agent ? 'the agent' : 'you';
    f.name.textContent = t.name;
    f.target.textContent = t.target;
    f.remote.textContent = t.remote;
    this.#e.yes.textContent = `Allow ${t.remote} through ${t.target}`;
    this.#e.yes.disabled = true;
    const d = this.#e.dialog;
    if (!d.open) d.showModal();
    const asking = this.#asking;
    setTimeout(() => { if (this.#asking === asking) this.#e.yes.disabled = false; }, ARM);
  }

  async #confirm() {
    const a = this.#asking;
    if (!a || this.#e.yes.disabled) return;
    this.#e.dialog.close();
    await this.#act('approve', { id: a.id, target: a.target, remote: a.remote });
  }

  // act posts to the handler and shows its failure, if any.
  async #act(path, body) {
    try {
      const v = await post(this.src + path, body);
      set(this.#e.error, '');
      this.refresh();
      return v ?? {};
    } catch (err) {
      set(this.#e.error, err.message);
      return null;
    }
  }

  // open gets a one-time login link and shows the tunnel in a frame, or in
  // a tab: when asked, or when frame.js is not loaded.
  async #open(t, ref, framed) {
    const v = await this.#act('login', ref);
    if (!v?.url) return;
    if (!framed || !customElements.get('bittle-frame')) {
      window.open(v.url, '_blank', 'noopener,noreferrer');
      return;
    }
    for (const old of this.#e.frames.children) if (old.dataset.id === t.id) old.remove();
    const f = el('bittle-frame');
    f.dataset.id = t.id;
    f.setAttribute('title', `${t.name} (${t.target} ${t.remote})`);
    f.setAttribute('home', t.origin + '/'); // the login link works once; reload goes here
    f.setAttribute('src', v.url);
    this.#e.frames.append(f);
  }
}

customElements.define('bittle-tunnels', BittleTunnels);
