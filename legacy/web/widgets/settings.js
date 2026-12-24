// <bittle-settings scope="defaults | global | s12">: an editor drawn from the
// engine's own list of settings.
import { client, Widget, make, button, setText } from './client.js';

const GROUPS = { output: 'Output', watchdog: 'Watchdog', retry: 'Trouble', allow: 'What the agent may do', children: 'Child sessions', limits: 'Limits', pace: 'Pace', prompts: 'Prompts' };

class BittleSettings extends Widget {
  static observedAttributes = ['scope'];
  #values = {};
  #changed = new Map(); // key -> new value
  #drawn = '';
  #boxes = new Map();
  #names = [];          // connected backends
  #busy = false;

  get scope() { return this.getAttribute('scope') || ''; }
  get dirty() { return this.#changed.size > 0; }

  build() {
    this.classList.add('bittle-settings');
    this.form = make('form');
    this.fields = make('div', 'fields');
    this.applyButton = button('Apply', () => this.apply(), 'primary');
    this.revertButton = button('Revert', () => { this.#changed.clear(); this.#fill(); });
    this.note = make('span', 'note');
    this.form.append(this.fields, make('div', 'actions', this.applyButton, this.revertButton, this.note));
    this.form.addEventListener('submit', (e) => { e.preventDefault(); this.apply(); });
    this.append(this.form);
  }

  attached() { this.listen('backend', () => this.stale()); }

  cares(paths) {
    const under = /^s\d+$/.test(this.scope) ? `sessions.${this.scope.slice(1)}.settings.` : this.scope + '.';
    return paths.some((p) => p.startsWith(under) || under.startsWith(p + '.'));
  }

  renew(why) {
    if (why === 'scope') { this.#changed.clear(); this.#drawn = ''; }
    super.renew();
  }

  async refresh() {
    if (!this.scope) { this.fields.replaceChildren(); this.#drawn = ''; return; }
    const epoch = this.epoch;
    const [page, backends] = await Promise.all([client.get('settings', { scope: this.scope }), client.get('backends')]);
    if (epoch !== this.epoch) return;
    this.#values = page.values;
    this.#names = backends.map((b) => b.name);
    const sum = JSON.stringify([page.scope, page.fields, this.#names]);
    if (sum !== this.#drawn) { this.#drawn = sum; this.#draw(page.fields); }
    this.#fill();
  }

  #draw(fields) {
    this.#boxes.clear();
    this.fields.replaceChildren();
    let group = null;
    for (const f of fields) {
      const g = f.key.includes('.') ? f.key.split('.')[0] : '';
      if (g !== group) {
        group = g;
        if (g) this.fields.append(make('h3', '', GROUPS[g] || g));
      }
      const box = this.#box(f);
      box.id = `bittle-${this.scope}-${f.key}`.replaceAll('.', '-');
      const label = make('label', '', f.label);
      label.htmlFor = box.id;
      const line = make('div', 'field ' + f.kind, label, make('div', 'value', box, ...(f.unit ? [make('span', 'unit', f.unit)] : [])));
      if (f.desc) line.append(make('div', 'desc', f.desc));
      box.addEventListener('input', () => {
        if (box.value === this.#values[f.key]) this.#changed.delete(f.key); else this.#changed.set(f.key, box.value);
        this.#marks();
      });
      this.#boxes.set(f.key, { box, line });
      this.fields.append(line);
    }
  }

  #box(f) {
    const words = f.key === 'backend' ? this.#names : f.kind === 'enum' ? f.words : null;
    if (words) {
      const sel = make('select');
      for (const w of words) sel.append(new Option(w, w));
      return sel;
    }
    if (f.kind === 'text') {
      const area = make('textarea');
      area.rows = 8;
      area.spellcheck = false;
      return area;
    }
    const box = make('input');
    if (f.kind === 'num') box.inputMode = 'decimal';
    box.placeholder = f.default ? `default: ${f.default}` : '';
    return box;
  }

  // fill shows the current values, and leaves alone what is being changed.
  #fill() {
    for (const [key, { box }] of this.#boxes) {
      const v = this.#changed.get(key) ?? this.#values[key] ?? '';
      if (box.tagName === 'SELECT' && ![...box.options].some((o) => o.value === v)) box.append(new Option(v + ' (not connected)', v));
      if (box.value !== v) box.value = v;
    }
    for (const [k, v] of [...this.#changed]) if (v === this.#values[k]) this.#changed.delete(k);
    this.#marks();
  }

  #marks() {
    for (const [key, { line }] of this.#boxes) line.classList.toggle('b-changed', this.#changed.has(key));
    const n = this.#changed.size;
    this.applyButton.disabled = !n || client.readOnly || this.#busy;
    this.revertButton.disabled = !n || this.#busy;
    setText(this.note, n ? `${n} not applied` : '');
  }

  writable() {
    for (const { box } of this.#boxes.values()) box.disabled = client.readOnly;
    this.#marks();
  }

  async apply() {
    if (!this.dirty || client.readOnly || this.#busy) return;
    const scope = this.scope;
    const sent = new Map(this.#changed);
    this.#busy = true;
    this.#marks();
    const out = await this.run('settings', 'set', scope, ...[...sent].map(([k, v]) => `${k}=${v}`));
    this.#busy = false;
    if (out !== null && scope === this.scope) {
      for (const [k, v] of sent) {
        this.#values[k] = v;
        if (this.#changed.get(k) === v) this.#changed.delete(k);
      }
      this.fire('applied', { scope });
    }
    this.#marks();
  }
}
customElements.define('bittle-settings', BittleSettings);
