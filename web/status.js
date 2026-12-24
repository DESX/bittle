// <bittle-status session="3">: one session's state, what it is doing, and
// for how long. It reads GET sessions/N through client.js, again on each of
// the session's events and after a reset, and counts the time each second.
// Property session (a number); method refresh(). It shows the error of a
// broken session, and its own if it can't read the session.

import { get, subscribe } from './client.js';

const QUIET = new Set(['part', 'events', 'kernel', 'prompts', 'replies', 'inbox']); // no change to show

function span(cls) {
  const e = document.createElement('span');
  e.className = cls;
  return e;
}

// long says a duration in ms the short way: 12 s, 3 min 4 s, 2 h 5 min.
export function long(ms) {
  const s = Math.max(0, Math.floor(ms / 1000));
  if (s < 60) return `${s} s`;
  if (s < 3600) return `${Math.floor(s / 60)} min ${s % 60} s`;
  if (s < 86400) return `${Math.floor(s / 3600)} h ${Math.floor(s / 60) % 60} min`;
  return `${Math.floor(s / 86400)} d ${Math.floor(s / 3600) % 24} h`;
}

export class BittleStatus extends HTMLElement {
  static observedAttributes = ['session'];
  #e = null; // the parts: state, name, what, time, doing, problem
  #data = null;
  #error = '';
  #off = null;
  #tick = 0;
  #busy = false;
  #again = false;

  get session() { return Number(this.getAttribute('session')) || 0; }
  set session(n) { this.setAttribute('session', String(n)); }

  connectedCallback() {
    if (!this.#e) {
      this.classList.add('bittle-status');
      this.setAttribute('role', 'status');
      this.#e = {};
      for (const k of ['state', 'name', 'what', 'time', 'doing']) this.#e[k] = span('b-' + k);
      this.#e.problem = span('bittle-error');
      this.append(...Object.values(this.#e));
    }
    this.#off = subscribe((e) => {
      if (e.kind === 'reset' || (e.session === this.session && !QUIET.has(e.kind))) this.refresh();
    });
    this.#tick = setInterval(() => this.#draw(), 1000);
    this.refresh();
  }

  disconnectedCallback() {
    this.#off?.();
    clearInterval(this.#tick);
  }

  attributeChangedCallback() {
    this.#data = null;
    if (this.isConnected && this.#e) this.refresh();
  }

  // refresh reads the session again; calls while one is under way make one more.
  async refresh() {
    if (this.#busy) { this.#again = true; return; }
    const n = this.session;
    if (!n) { this.#data = null; this.#error = ''; this.#draw(); return; }
    this.#busy = true;
    try {
      const data = await get(`sessions/${n}`);
      if (n === this.session) { this.#data = data; this.#error = ''; }
    } catch (err) {
      if (n === this.session) this.#error = err.message;
    } finally {
      this.#busy = false;
    }
    this.#draw();
    if (this.#again) { this.#again = false; this.refresh(); }
  }

  #draw() {
    if (!this.#e) return;
    const d = this.#data;
    const e = this.#e;
    e.state.dataset.state = e.what.dataset.state = d ? d.state : '';
    e.name.textContent = d ? d.name : this.session ? '' : 'No session';
    e.what.textContent = d ? d.state : '';
    e.time.textContent = d && d.since ? 'for ' + long(Date.now() - d.since) : '';
    e.doing.textContent = d && d.program ? `program ${d.program}: ${d.doing || ''}` : '';
    e.problem.textContent = this.#error || (d && d.error) || '';
  }
}

customElements.define('bittle-status', BittleStatus);
