// The model backends: <bittle-backends> one status for each, <bittle-login>
// the login panel of one, <bittle-connect> to add, change and remove them.
import { client, Widget, make, button, setText, format } from './client.js';

const WORDS = { ready: 'ready', login: 'login needed', expired: 'login expired', quota: 'quota used up', broken: 'not working', failing: 'failing' };

// What a person asked the page to remember for logging in again. It is only
// here: a refresh of the page forgets it.
const held = new Map(); // backend -> {method, values}
const trying = new Set();

const loginArgs = (name, method, values) => ['backend', 'login', name, method, ...Object.entries(values).map(([k, v]) => `${k}=${v}`)];

async function again(name) {
  const h = held.get(name);
  if (!h || trying.has(name) || client.readOnly) return;
  trying.add(name);
  try {
    await client.command(loginArgs(name, h.method, h.values));
  } catch {
    held.delete(name); // it is refused now; trying on could lock an account
  }
  trying.delete(name);
  client.dispatchEvent(new CustomEvent('held', { detail: { name } }));
}
client.addEventListener('backend', (e) => {
  if (e.detail.state === 'expired' || e.detail.state === 'login') again(e.detail.name);
  if (e.detail.state === 'removed') held.delete(e.detail.name);
});
client.addEventListener('hello', async () => { // a login may have expired while the line was down
  if (!held.size) return;
  try {
    for (const b of await client.get('backends')) if (b.state === 'expired' || b.state === 'login') again(b.name);
  } catch { /* the next one tries again */ }
});

class BackendWidget extends Widget {
  attached() {
    this.listen('backend', () => this.stale());
    this.listen('held', () => this.stale());
  }
  cares(paths) { return paths.some((p) => p.startsWith('backends.') || p.startsWith('defaults.backend')); }
}

class BittleBackends extends BackendWidget {
  build() { this.classList.add('bittle-backends'); this.unseen = true; }
  async refresh() {
    const list = await client.get('backends');
    const want = list.map((b) => b.name).join('\n');
    if (this.drawn !== want) {
      this.drawn = want;
      for (const b of this.querySelectorAll('button')) b.remove();
      this.append(...list.map((b) => button('', () => this.fire('open', { name: b.name }))));
    }
    list.forEach((b, i) => {
      const el = this.querySelectorAll('button')[i];
      el.dataset.state = b.state;
      setText(el, `${b.name}: ${WORDS[b.state] || b.state}`);
    });
  }
}
customElements.define('bittle-backends', BittleBackends);

// fieldsFor builds the boxes of a form and returns how to read them.
function fieldsFor(list, values = {}) {
  const boxes = {};
  const nodes = list.map((f) => {
    let box;
    if (f.words?.length) {
      box = make('select');
      for (const w of f.words) box.append(new Option(w, w));
    } else {
      box = make('input');
      if (f.secret) { box.type = 'password'; box.autocomplete = 'off'; }
    }
    box.value = values[f.name] ?? f.default ?? '';
    boxes[f.name] = box;
    const label = make('label', 'field', make('span', '', f.label + (f.optional ? ' (optional)' : '')), box);
    if (f.desc) label.append(make('span', 'desc', f.desc));
    return label;
  });
  return { nodes, read: () => Object.fromEntries(Object.entries(boxes).map(([k, b]) => [k, b.value])), boxes };
}

class BittleLogin extends BackendWidget {
  static observedAttributes = ['backend'];
  #methods = '';
  #form = null;
  #info = null;

  get backend() { return this.getAttribute('backend') || ''; }

  build() {
    this.classList.add('bittle-login');
    this.title_ = make('h3');
    this.status = make('p', 'status');
    this.kept = make('p', 'kept');
    this.method = make('select');
    this.method.setAttribute('aria-label', 'Login method');
    this.method.addEventListener('change', () => this.#draw());
    this.place = make('div', 'fields');
    this.remember = make('input');
    this.remember.type = 'checkbox';
    this.rememberLine = make('label', 'remember', this.remember, ' Log in again by itself when the login expires. What you type is then kept in the memory of this page, until you refresh or close it.');
    this.go = make('button', 'primary', 'Log in');
    this.out = button('Log out', async () => { held.delete(this.backend); await this.run('backend', 'logout', this.backend); this.stale(); });
    this.forget = button('Forget it', () => { held.delete(this.backend); this.stale(); });
    this.form = make('form', '', this.method, this.place, this.rememberLine, make('div', 'actions', this.go, this.out, this.forget));
    this.form.addEventListener('submit', (e) => { e.preventDefault(); this.#login(); });
    this.append(this.title_, this.status, this.kept, this.form);
  }

  renew(why) {
    if (why === 'backend') this.#methods = '';
    super.renew();
  }

  async refresh() {
    const epoch = this.epoch;
    const list = await client.get('backends');
    if (epoch !== this.epoch) return;
    const b = list.find((x) => x.name === this.backend);
    this.#info = b;
    this.form.hidden = !b;
    setText(this.title_, b ? `${b.name} (${b.label})` : this.backend);
    if (!b) { setText(this.status, this.backend ? 'This backend is not connected.' : ''); setText(this.kept, ''); return; }
    let text = WORDS[b.state] || b.state;
    if (b.note) text += ': ' + b.note;
    if (b.expires) text += b.state === 'quota' ? `, until ${format.time(b.expires)}` : `, expires ${format.time(b.expires)}`;
    setText(this.status, text);
    this.status.dataset.state = b.state;
    const where = [];
    if (b.held) where.push(`The credential is stored ${b.held}.`);
    if (held.has(b.name)) where.push('What you typed is stored in the memory of this page, for logging in again.');
    setText(this.kept, where.join(' '));
    this.forget.hidden = !held.has(b.name);
    this.out.hidden = !b.held;
    const sum = JSON.stringify([b.name, b.methods]);
    if (sum !== this.#methods) {
      this.#methods = sum;
      this.method.replaceChildren(...b.methods.map((m) => new Option(m.label, m.name)));
      this.#draw();
    }
    const none = !b.methods.length;
    this.method.hidden = b.methods.length < 2;
    this.go.hidden = none;
    this.rememberLine.hidden = none;
    this.writable();
  }

  #draw() {
    const m = this.#info?.methods.find((x) => x.name === this.method.value);
    this.#form = fieldsFor(m?.fields || []);
    this.place.replaceChildren(...this.#form.nodes);
  }

  writable() { for (const b of [this.go, this.out]) b.disabled = client.readOnly; }

  async #login() {
    const name = this.backend;
    const method = this.method.value;
    const values = this.#form.read();
    this.go.disabled = true;
    const out = await this.run(...loginArgs(name, method, values));
    this.go.disabled = client.readOnly;
    if (out === null) return;
    if (this.remember.checked) held.set(name, { method, values }); else held.delete(name);
    for (const box of Object.values(this.#form.boxes)) if (box.type === 'password') box.value = '';
    this.stale();
  }
}
customElements.define('bittle-login', BittleLogin);

class BittleConnect extends BackendWidget {
  #kinds = [];
  #list = [];
  #editing = null; // the connection in the form, or null for a new one
  #form = null;
  #drawn = '';

  build() {
    this.classList.add('bittle-connect');
    this.list = make('div', 'connections');
    this.heading = make('h3', '', 'Add a connection');
    this.name = make('input');
    this.kind = make('select');
    this.kind.addEventListener('change', () => this.#draw());
    this.place = make('div', 'fields');
    this.save = make('button', 'primary', 'Connect');
    this.cancel = button('Cancel', () => this.#edit(null));
    this.form = make('form', '', this.heading, make('label', 'field', make('span', '', 'Name'), this.name),
      make('label', 'field', make('span', '', 'Kind'), this.kind), this.place, make('div', 'actions', this.save, this.cancel));
    this.form.addEventListener('submit', (e) => { e.preventDefault(); this.#save(); });
    this.append(this.list, this.form);
  }

  async refresh() {
    const [list, kinds] = await Promise.all([client.get('backends'), client.get('kinds')]);
    this.#list = list;
    if (!this.#kinds.length) {
      this.#kinds = kinds;
      this.kind.replaceChildren(...kinds.map((k) => new Option(k.label, k.name)));
      this.kind.value = kinds.some((k) => k.name === 'http') ? 'http' : kinds[0]?.name;
      this.#edit(null);
    }
    const sum = JSON.stringify(list.map((b) => [b.name, b.label, b.state, b.default, b.options]));
    if (sum !== this.#drawn) {
      this.#drawn = sum;
      this.list.replaceChildren(...list.map((b) => make('div', 'connection',
        make('strong', '', b.name), make('span', 'desc', `${b.label}, ${WORDS[b.state] || b.state}`),
        b.default ? make('span', 'desc', 'used by new sessions') : button('Use for new sessions', () => this.run('settings', 'set', 'defaults', 'backend=' + b.name)),
        button('Change', () => this.#edit(b)),
        button('Disconnect', () => this.run('backend', 'remove', b.name)))));
    }
    this.writable();
  }

  #edit(b) {
    this.#editing = b;
    setText(this.heading, b ? `Change ${b.name}` : 'Add a connection');
    setText(this.save, b ? 'Save' : 'Connect');
    this.cancel.hidden = !b;
    this.name.value = b?.name || '';
    this.name.readOnly = !!b;
    if (b) this.kind.value = b.kind;
    this.kind.disabled = !!b;
    this.#draw();
  }

  #draw() {
    const k = this.#kinds.find((x) => x.name === this.kind.value);
    this.#form = fieldsFor(k?.options || [], this.#editing?.options || {});
    this.place.replaceChildren(...this.#form.nodes);
  }

  writable() {
    for (const b of this.querySelectorAll('.b-connection button')) b.disabled = client.readOnly;
    this.save.disabled = client.readOnly;
  }

  async #save() {
    const options = Object.entries(this.#form.read()).filter(([, v]) => v !== '').map(([k, v]) => `${k}=${v}`);
    const out = await this.run('backend', 'add', this.name.value.trim(), this.kind.value, ...options);
    if (out !== null) this.#edit(null);
    this.stale();
  }
}
customElements.define('bittle-connect', BittleConnect);
