// Two panels that show only when something waits for the person:
// <bittle-ask>, a question of a run context, and <bittle-approval>, a script
// in approval mode.
import { client, Widget, make, button, setText } from './client.js';

class BittleAsk extends Widget {
  unseen = true;
  #waiting = new Map();
  #shown = null;

  build() {
    this.classList.add('bittle-ask');
    this.hidden = true;
    this.who = make('h3');
    this.text = make('pre', 'question');
    this.box = make('input');
    this.box.setAttribute('aria-label', 'Answer');
    this.box.autocomplete = 'off';
    this.remember = make('input');
    this.remember.type = 'checkbox';
    this.rememberText = make('span');
    this.rememberLine = make('label', 'remember', this.remember, ' ', this.rememberText);
    this.yes = button('Yes', () => this.#answer('yes'));
    this.no = button('No', () => this.#answer('no'));
    this.ok = make('button', 'primary', 'Answer');
    this.form = make('form', '', this.who, this.text, this.box, this.rememberLine,
      make('div', 'actions', this.ok, this.yes, this.no, button('Cancel', () => this.#answer(null))));
    this.form.addEventListener('submit', (e) => { e.preventDefault(); this.#answer(this.box.value); });
    this.append(this.form);
  }

  attached() {
    this.listen('ask', (q) => {
      if (q.gone) this.#waiting.delete(q.id); else this.#waiting.set(q.id, q);
      this.#next();
    });
  }

  async refresh() {
    this.#waiting = new Map((await client.get('asks')).map((q) => [q.id, q]));
    this.#next();
  }

  #next() {
    const q = client.v === null ? this.#waiting.values().next().value : null;
    this.hidden = !q;
    if (q?.id === this.#shown) return;
    this.#shown = q?.id ?? null;
    this.box.value = '';
    this.remember.checked = false;
    if (!q) return;
    const choice = !q.secret && /yes\/no/i.test(q.text);
    setText(this.who, `The run context of ${q.session} asks`);
    setText(this.text, q.text);
    this.box.type = q.secret ? 'password' : 'text';
    this.box.hidden = this.ok.hidden = choice;
    this.yes.hidden = this.no.hidden = !choice;
    this.rememberLine.hidden = !q.canRemember;
    setText(this.rememberText, `Remember the answer ${q.held}.`);
    if (!choice) this.box.focus();
  }

  async #answer(text) {
    const id = this.#shown;
    if (id === null) return;
    const args = text === null ? ['--cancel'] : this.remember.checked ? [text, '--remember'] : [text];
    this.box.value = '';
    await this.run('answer', id, ...args);
  }
}
customElements.define('bittle-ask', BittleAsk);

class BittleApproval extends Widget {
  static observedAttributes = ['session'];
  unseen = true;
  #turn = null;
  #script = '';

  build() {
    this.classList.add('bittle-approval');
    this.hidden = true;
    this.heading = make('h3');
    this.area = make('textarea');
    this.area.spellcheck = false;
    this.area.rows = 10;
    this.area.setAttribute('aria-label', 'The script, which you can edit');
    this.reason = make('input');
    this.reason.placeholder = 'Reason, if you reject it';
    this.reason.setAttribute('aria-label', 'Reason');
    this.yes = button('Approve', () => this.#decide(true), 'primary');
    this.no = button('Reject', () => this.#decide(false));
    this.area.addEventListener('input', () => this.#label());
    this.append(this.heading, this.area, make('div', 'actions', this.yes, this.no, this.reason));
  }

  get session() { return this.getAttribute('session') || ''; }
  attached() { this.listen('live', (d) => { if (d.session === this.session && (d.state === 'approval') === this.hidden) this.stale(); }); }
  cares(paths) { return !!this.session && paths.some((p) => p.startsWith(`sessions.${this.session.slice(1)}.`) && /\.(state|launch)\.\d+$/.test(p)); }

  async refresh() {
    const epoch = this.epoch;
    const w = this.session && client.v === null ? await client.get('waiting', { session: this.session }) : { waiting: false };
    if (epoch !== this.epoch) return;
    this.hidden = !w.waiting;
    const turn = w.waiting ? this.session + '.' + w.turn : null;
    if (turn === this.#turn) return; // leave what is being edited
    this.#turn = turn;
    this.#script = w.script || '';
    this.area.value = this.#script;
    this.reason.value = '';
    setText(this.heading, w.waiting ? `Turn ${w.turn} waits for your approval` : '');
    this.#label();
  }

  #label() { setText(this.yes, this.area.value === this.#script ? 'Approve' : 'Approve with changes'); }
  writable() { this.yes.disabled = this.no.disabled = client.readOnly; }

  async #decide(ok) {
    const edited = this.area.value !== this.#script;
    const args = ok ? ['approve', this.session, ...(edited ? ['--edit', this.area.value] : [])] : ['reject', this.session, ...(this.reason.value ? [this.reason.value] : [])];
    this.yes.disabled = this.no.disabled = true;
    await this.run('session', ...args);
    this.writable();
    this.stale();
  }
}
customElements.define('bittle-approval', BittleApproval);
