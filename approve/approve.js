// <bittle-approve session="N" src="approve/">: the job that waits in session N
// for the person, with Approve, Edit (a textarea; Ctrl+Enter runs it, Escape
// leaves it) and Reject (with a reason the agent is told; Enter rejects). It
// reads GET src?session=N through client.js (src is under web's base), again
// on the session's state and approvals events and after a reset. Hidden while
// nothing waits. It loads approve.css beside itself.
import { get, post, subscribe } from './client.js';

const CAP = 100000; // characters of a program shown; Edit has all of it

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
if (!document.querySelector('link[data-bittle-approve]')) {
  const css = el('link');
  Object.assign(css, { rel: 'stylesheet', href: new URL('approve.css', import.meta.url) });
  css.dataset.bittleApprove = '';
  document.head.append(css);
}

export class BittleApprove extends HTMLElement {
  static observedAttributes = ['session'];
  #e = null;
  #p = null; // the job shown
  #off = null;
  #busy = false;
  #again = false;

  get session() { return Number(this.getAttribute('session')) || 0; }
  set session(n) { this.setAttribute('session', String(n)); }
  get src() { return this.getAttribute('src') || 'approve/'; }

  connectedCallback() {
    if (!this.#e) this.#build();
    this.#off = subscribe((e) => {
      if (e.kind === 'reset' || (e.session === this.session && /^(state|approvals)$/.test(e.kind))) this.refresh();
    });
    this.refresh();
  }
  disconnectedCallback() { this.#off?.(); }
  attributeChangedCallback() { if (this.#e) { this.#show(null); this.refresh(); } }

  #build() {
    this.classList.add('bittle-approve');
    this.setAttribute('role', 'region');
    this.setAttribute('aria-label', 'Approval');
    this.hidden = true;
    const e = this.#e = { head: el('h3', 'b-head'), program: el('pre', 'b-program'), more: el('p', 'b-more'),
      edit: el('textarea', 'b-edit'), reason: el('input', 'b-reason'), error: el('p', 'bittle-error') };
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
    this.append(e.head, e.program, e.more, e.edit, actions, e.error);
  }

  // refresh reads the waiting job again; calls meanwhile make one more.
  async refresh() {
    if (this.#busy) { this.#again = true; return; }
    this.#busy = true;
    const n = this.session;
    try {
      const d = n ? await get(this.src, { session: n }) : { pending: null };
      if (n === this.session) this.#show(d.pending);
    } catch (err) {
      this.#e.error.textContent = err.message;
    } finally {
      this.#busy = false;
    }
    if (this.#again) { this.#again = false; this.refresh(); }
  }

  #show(p) {
    const e = this.#e;
    this.hidden = !p;
    if (p && this.#p && p.session === this.#p.session && p.prompt === this.#p.prompt) return; // keep an edit
    this.#p = p;
    this.#editing(false);
    e.reason.value = e.error.textContent = '';
    e.head.textContent = p ? `Program ${p.program} waits for your approval` : '';
    e.program.textContent = p ? p.text.slice(0, CAP) : '';
    e.more.textContent = p && p.text.length > CAP ? `… ${p.text.length - CAP} more characters: Edit shows them all` : '';
  }

  #editing(on) {
    const e = this.#e;
    e.edit.hidden = e.run.hidden = e.cancel.hidden = !on;
    e.open.hidden = on;
    if (on) { e.edit.value = this.#p?.text || ''; e.edit.focus(); } else e.edit.value = '';
  }

  async #decide(decision) {
    const p = this.#p;
    const e = this.#e;
    if (!p || e.approve.disabled) return;
    const body = { prompt: p.prompt, decision };
    if (decision === 'edit') body.text = e.edit.value;
    if (decision === 'reject') body.reason = e.reason.value.trim();
    for (const b of [e.approve, e.open, e.run, e.cancel, e.reject]) b.disabled = true;
    try {
      await post(`${this.src}decide?session=${p.session}`, body);
      e.error.textContent = '';
    } catch (err) {
      e.error.textContent = err.message;
    } finally {
      for (const b of [e.approve, e.open, e.run, e.cancel, e.reject]) b.disabled = false;
    }
    this.refresh();
  }
}

customElements.define('bittle-approve', BittleApprove);
