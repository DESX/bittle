// <bittle-approve session="N" src="approve/">: the job that waits in session N
// for the person, with Approve, Edit (a textarea; Ctrl+Enter runs it, Escape
// leaves it) and Reject (with a reason the agent is told; Enter rejects), and
// the session's past decisions, folded. It reads GET src?session=N through
// client.js (src is under web's base), again on the session's state and
// approvals events and after a reset, and src/decisions when the past is open.
// Approve does nothing until the program has stayed put on the screen for a
// second, so a program that comes under the pointer is not approved unseen.
// Hidden while nothing waits and nothing was decided. The page links
// approve.css, beside it, after bittle.css.
import { get, post, subscribe } from './client.js';

const CAP = 100000; // characters of a program shown; Edit has all of it
const ARM = 1000;   // ms a new or moved program waits before Approve works
const PAST = 10;    // past decisions shown
const DID = { approve: 'approved', edit: 'edited', reject: 'rejected' };

const el = (tag, cls, text) => {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text) e.textContent = text;
  return e;
};
const button = (text, fn) => {
  const b = el('button', '', text);
  b.type = 'button';
  b.addEventListener('click', fn);
  return b;
};

export class BittleApprove extends HTMLElement {
  static observedAttributes = ['session'];
  #e = null;
  #p = null; // the job shown
  #off = null;
  #busy = false;
  #again = false;
  #sending = false;
  #at = '';    // where the program and Approve were in the last frame
  #since = 0;  // since when they are there
  #frame = 0;

  get session() { return Number(this.getAttribute('session')) || 0; }
  set session(n) { this.setAttribute('session', String(n)); }
  get src() { return this.getAttribute('src') || 'approve/'; }

  connectedCallback() {
    if (!this.#e) this.#build();
    // Moved in the page: Approve waits a second again, watched anew.
    this.#e.approve.disabled = true;
    this.#at = '';
    if (this.#p && !this.#frame) this.#watch();
    this.#off = subscribe((e) => {
      if (e.kind === 'reset' || (e.session === this.session && /^(state|approvals)$/.test(e.kind))) this.refresh();
    });
    this.refresh();
  }
  disconnectedCallback() { this.#off?.(); cancelAnimationFrame(this.#frame); this.#frame = 0; }
  attributeChangedCallback() { if (this.#e) { this.#show(null, 0); this.refresh(); } }

  #build() {
    this.classList.add('bittle-approve');
    this.setAttribute('role', 'region');
    this.setAttribute('aria-label', 'Approval');
    this.hidden = true;
    const e = this.#e = { job: el('div', 'b-job'), head: el('h3', 'b-head'), program: el('pre', 'b-program'),
      more: el('p', 'b-more'), unchecked: el('p', 'b-more', 'An edit is not checked: it runs without a syntax check.'),
      edit: el('textarea', 'b-edit'), reason: el('input', 'b-reason'), error: el('p', 'bittle-error'),
      past: el('details', 'b-past'), summary: el('summary'), list: el('ol', 'b-list') };
    e.head.setAttribute('aria-live', 'polite');
    e.program.tabIndex = 0; // scrolled with the keys
    e.program.setAttribute('aria-label', 'The program the agent wants to run');
    Object.assign(e.edit, { rows: 10, spellcheck: false, hidden: true });
    e.edit.setAttribute('aria-label', 'The program to run instead');
    e.edit.addEventListener('keydown', (k) => {
      if (k.key === 'Enter' && (k.ctrlKey || k.metaKey)) this.#decide('edit');
      if (k.key === 'Escape') this.#editing(false);
    });
    Object.assign(e.reason, { placeholder: 'Reason, told to the agent', maxLength: 4096 });
    e.reason.setAttribute('aria-label', 'Reason for rejecting');
    e.reason.addEventListener('keydown', (k) => { if (k.key === 'Enter') this.#decide('reject'); });
    e.error.setAttribute('role', 'alert');
    e.approve = button('Approve', () => this.#decide('approve'));
    e.open = button('Edit', () => this.#editing(true));
    e.run = button('Run edited', () => this.#decide('edit'));
    e.cancel = button('Cancel edit', () => this.#editing(false));
    e.reject = button('Reject', () => this.#decide('reject'));
    const actions = el('div', 'b-actions');
    actions.append(e.approve, e.open, e.run, e.cancel, e.reject, e.reason);
    e.job.append(e.head, e.program, e.more, e.edit, e.unchecked, actions);
    e.past.append(e.summary, e.list);
    e.past.addEventListener('toggle', () => this.#past());
    this.append(e.job, e.error, e.past);
  }

  // refresh reads the waiting job again; calls meanwhile make one more.
  async refresh() {
    if (this.#busy) { this.#again = true; return; }
    this.#busy = true;
    const n = this.session;
    try {
      const d = n ? await get(this.src, { session: n }) : { pending: null, decided: 0 };
      if (n === this.session) { this.#show(d.pending, d.decided); await this.#past(); }
    } catch (err) {
      this.#e.error.textContent = err.message;
    } finally {
      this.#busy = false;
    }
    if (this.#again) { this.#again = false; this.refresh(); }
  }

  #show(p, decided) {
    const e = this.#e;
    this.hidden = !p && !decided;
    e.job.hidden = !p;
    e.past.hidden = !decided;
    e.summary.textContent = `Past decisions (${decided})`;
    if (p && this.#p && p.session === this.#p.session && p.prompt === this.#p.prompt) return; // keep an edit
    this.#p = p;
    this.#editing(false);
    e.reason.value = e.error.textContent = '';
    e.head.textContent = p ? `Program ${p.program} waits for your approval` : '';
    e.program.textContent = p ? p.text.slice(0, CAP) : '';
    e.more.textContent = p && p.text.length > CAP ? `… ${p.text.length - CAP} more characters: Edit shows them all` : '';
    e.approve.disabled = true;
    this.#at = '';
    if (p && !this.#frame) this.#watch();
  }

  // watch disarms Approve while the program or Approve came or moved on the
  // screen, or the page is not seen, and arms it once they stayed put for
  // ARM ms. It runs while a job is shown.
  #watch() {
    this.#frame = 0;
    if (!this.#p || !this.isConnected) return;
    const e = this.#e;
    const [a, b] = [e.approve.getBoundingClientRect(), e.program.getBoundingClientRect()];
    const seen = document.visibilityState === 'visible' && a.height > 0 && b.height > 0;
    const at = seen ? [a.left, a.top, b.left, b.top, b.width, b.height].join() : '';
    const now = performance.now();
    if (!at || at !== this.#at) { this.#at = at; this.#since = now; }
    const armed = !!at && now - this.#since >= ARM && !this.#sending;
    if (e.approve.disabled === armed) e.approve.disabled = !armed;
    this.#frame = requestAnimationFrame(() => this.#watch());
  }

  // past lists the latest decisions while the past is open.
  async #past() {
    const e = this.#e;
    if (!e.past.open || !this.session) return;
    const n = this.session;
    const d = await get(`${this.src}decisions`, { session: n, limit: PAST });
    if (n !== this.session) return;
    e.list.replaceChildren(...d.rows.map(({ cells: c }) => {
      const li = el('li', '', `Program ${c.program} ${DID[c.decision] || c.decision}, ${new Date(c.time).toLocaleString()}`);
      if (c.reason) li.append(el('span', 'b-why', `: ${c.reason}`));
      li.append(el('code', 'b-line', (c.ran || c.proposed).split('\n')[0].slice(0, 200)));
      return li;
    }));
  }

  #editing(on) {
    const e = this.#e;
    e.edit.hidden = e.run.hidden = e.cancel.hidden = !on;
    e.open.hidden = on;
    e.unchecked.hidden = !on || !!this.#p?.checked;
    if (on) { e.edit.value = this.#p?.text || ''; e.edit.focus(); } else e.edit.value = '';
  }

  // decide sends the decision for the job shown, named by its prompt.
  async #decide(decision) {
    const p = this.#p;
    const e = this.#e;
    if (!p || this.#sending || (decision === 'approve' && e.approve.disabled)) return;
    const body = { prompt: p.prompt, decision };
    if (decision === 'edit') body.text = e.edit.value;
    if (decision === 'reject') body.reason = e.reason.value.trim();
    const buttons = [e.open, e.run, e.cancel, e.reject];
    this.#sending = true;
    e.approve.disabled = true;
    buttons.forEach((b) => { b.disabled = true; });
    try {
      await post(`${this.src}decide?session=${p.session}`, body);
      e.error.textContent = '';
    } catch (err) {
      e.error.textContent = err.message; // a syntax error: the edit stays, to be fixed
      if (decision === 'edit') e.edit.focus();
    }
    this.#sending = false;
    buttons.forEach((b) => { b.disabled = false; });
    this.refresh();
  }
}

customElements.define('bittle-approve', BittleApprove);
