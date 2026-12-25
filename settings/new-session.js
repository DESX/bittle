// <bittle-new-session fields="model workdir" api="settings">: the form that
// starts a session: its name, its folder in the sessions list, its run
// context as hops if the app declares run_context, and the settings named in
// fields, each filled in with the defaults. Start sends them to settings, which keeps those that differ from
// the defaults as the session's own; the folder then goes to web's move.
// It fires "started" with detail {n, name}. What the server refuses is shown.
// Until the form is touched it follows the defaults: on the page, and on
// web's event stream when the record's settings change.

import { post, get } from './client.js';
import { control, el, follow, Hops } from './settings.js';

let ids = 0;

export class BittleNewSession extends HTMLElement {
  #form = null;
  #extra = new Map(); // name -> control
  #hops = new Hops('Run context');
  #hasHops = false; // the defaults have run_context: shown and sent only then
  #problem = el('p', 'bittle-error');
  #dirty = false;
  #again = () => { if (!this.#dirty) this.refresh(); };

  connectedCallback() {
    if (!this.#form) this.#build();
    document.addEventListener('bittle-settings-changed', this.#again);
    this.#stop = follow(this.#again);
    this.refresh();
  }

  disconnectedCallback() {
    document.removeEventListener('bittle-settings-changed', this.#again);
    this.#stop?.();
    this.#stop = null;
  }
  #stop = null;

  #api(path) { return `${(this.getAttribute('api') || 'settings').replace(/\/+$/, '')}/${path}`; }

  #field(name, label, input) {
    input.id = `bittle-new-${++ids}`;
    const l = el('label', '', label);
    l.htmlFor = input.id;
    const line = el('div', 'b-setting');
    line.append(l, input);
    return line;
  }

  #build() {
    this.classList.add('bittle-new-session');
    this.#form = el('form');
    this.#form.setAttribute('aria-label', 'A new session');
    this.name = el('input');
    this.folder = el('input');
    this.folder.placeholder = 'none';
    this.#problem.setAttribute('role', 'alert');
    const start = el('button', 'b-start', 'Start');
    this.#fields = el('div', 'b-fields');
    this.#hops.node.hidden = true; // until the defaults say the app has run_context
    this.#form.append(this.#field('name', 'Name', this.name), this.#field('folder', 'Folder', this.folder), this.#hops.node, this.#fields, start, this.#problem);
    this.#form.addEventListener('input', () => { this.#dirty = true; });
    this.#form.addEventListener('change', () => { this.#dirty = true; });
    this.#form.addEventListener('submit', (e) => { e.preventDefault(); this.#start(start); });
    this.append(this.#form);
  }
  #fields = null;

  // refresh fills in the defaults, and draws the fields they name.
  async refresh() {
    try {
      const page = await get(this.#api('values'), { scope: 'defaults' });
      const want = (this.getAttribute('fields') || '').split(/\s+/).filter(Boolean);
      let hops = false;
      for (const it of page.settings) {
        if (it.kind === 'context' && it.name === 'run_context') {
          hops = true;
          this.#hops.value = it.value;
        }
        if (!want.includes(it.name) || it.kind === 'context') continue;
        if (!this.#extra.has(it.name)) {
          const c = control(it, `bittle-new-${++ids}`);
          this.#extra.set(it.name, c);
          const line = this.#field(it.name, it.label || it.name, c.node);
          if (it.help) line.append(el('small', 'b-help', it.help));
          this.#fields.append(line);
        }
        this.#extra.get(it.name).value = it.value;
      }
      this.#hasHops = hops;
      this.#hops.node.hidden = !hops;
      this.#dirty = false;
      this.#problem.textContent = '';
    } catch (err) {
      this.#problem.textContent = err.message;
    }
  }

  async #start(button) {
    const values = {};
    if (this.#hasHops) values.run_context = this.#hops.value;
    for (const [name, c] of this.#extra) values[name] = c.value;
    button.disabled = true;
    try {
      const s = await post(this.#api('start'), { name: this.name.value.trim(), values });
      const folder = this.folder.value.trim();
      if (folder) {
        await post(`sessions/${s.n}/move`, { folder }).catch((err) => {
          throw new Error(`session ${s.n} started, but its folder was not set: ${err.message}`);
        });
      }
      this.#problem.textContent = '';
      this.name.value = '';
      this.#dirty = false;
      this.dispatchEvent(new CustomEvent('started', { detail: s, bubbles: true }));
      this.refresh();
    } catch (err) {
      this.#problem.textContent = err.message;
    } finally {
      button.disabled = false;
    }
  }
}

customElements.define('bittle-new-session', BittleNewSession);
