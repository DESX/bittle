// <bittle-compose session="3">: the box a person writes to a session in. It
// posts through web's send (POST sessions/N/send). Enter sends, Shift+Enter
// starts a new line, and Enter while an input method composes picks a word.
// Each session keeps its draft, for the page's tab (sessionStorage); a send
// that fails keeps it and says why. Sending waits while the event stream is
// not connected or the session is broken, and says so; the draft can still
// be written. A Stop button shows while the session works. It fires `sent`
// with {session, text} after each send. It needs bittle.css and chat.css.

import { get, post, subscribe, connection } from './client.js';

const RESTING = new Set(['idle', 'broken', '']);

function make(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

export class BittleCompose extends HTMLElement {
  static observedAttributes = ['session'];
  #built = false;
  #off = [];
  #live = false;   // the event stream is open
  #state = '';     // the session's, as web last said
  #error = '';     // a broken session's
  #sending = false;

  get session() { return Number(this.getAttribute('session')) || 0; }
  set session(n) { this.setAttribute('session', String(n)); }

  connectedCallback() {
    if (!this.#built) {
      this.#built = true;
      this.classList.add('bittle-compose');
      this.box = make('textarea');
      this.box.rows = 2;
      this.box.placeholder = 'Message (Enter sends, Shift+Enter: a new line)';
      this.box.setAttribute('aria-label', 'Message');
      this.sendButton = make('button', 'b-send', 'Send');
      this.stopButton = make('button', 'b-stop', 'Stop');
      this.sendButton.type = this.stopButton.type = 'button';
      this.note = make('div', 'bittle-error');
      this.note.setAttribute('role', 'alert');
      const row = make('div', 'b-actions');
      this.reason = make('span', 'b-why');
      row.append(this.sendButton, this.stopButton, this.reason);
      this.append(this.box, row, this.note);
      this.box.addEventListener('keydown', (e) => {
        if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) { e.preventDefault(); this.send(); }
      });
      this.box.addEventListener('input', () => this.#keep(this.box.value));
      this.sendButton.addEventListener('click', () => this.send());
      this.stopButton.addEventListener('click', () => this.#act(() => post(`sessions/${this.session}/stop`)));
    }
    this.#off = [
      connection((c) => { this.#live = c.state === 'open'; this.#draw(); }),
      subscribe((e) => {
        if (e.kind === 'reset') this.#read();
        else if (e.session === this.session && e.kind === 'state') { this.#state = e.text; this.#read(); }
      }),
    ];
    this.#open();
  }

  disconnectedCallback() { for (const off of this.#off) off(); }

  attributeChangedCallback(_, old, now) { if (this.#built && this.isConnected && old !== now) this.#open(); }

  #key() { return 'bittle-draft-' + this.session; }

  #keep(text) {
    try { if (text) sessionStorage.setItem(this.#key(), text); else sessionStorage.removeItem(this.#key()); } catch { /* storage off */ }
  }

  #open() {
    try { this.box.value = sessionStorage.getItem(this.#key()) || ''; } catch { this.box.value = ''; }
    this.#state = this.#error = '';
    this.#say('');
    this.#read();
  }

  // read asks web for the session's state.
  async #read() {
    const n = this.session;
    if (!n) return this.#draw();
    try {
      const s = await get(`sessions/${n}`);
      if (n === this.session) [this.#state, this.#error] = [s.state, s.error || ''];
    } catch (err) {
      if (n === this.session) this.#say(err.message);
    }
    this.#draw();
  }

  // why is what keeps a message from going, or "".
  #why() {
    if (!this.session) return 'No session';
    if (!this.#live) return 'Not connected';
    if (this.#state === 'broken') return 'This session is broken' + (this.#error ? ': ' + this.#error : '');
    return '';
  }

  #draw() {
    const why = this.#why();
    this.sendButton.disabled = !!why || this.#sending;
    this.sendButton.title = why;
    this.stopButton.hidden = RESTING.has(this.#state);
    this.reason.textContent = why;
  }

  #say(text) { this.note.textContent = text; }

  async #act(fn) {
    try { this.#say(''); return await fn(); } catch (err) { this.#say(err.message); }
  }

  // send posts the box's text. It goes only while nothing keeps it.
  async send() {
    const text = this.box.value, n = this.session;
    if (!text.trim() || this.#sending) return;
    const why = this.#why();
    if (why) { this.#say(why + ': the message is kept'); return; }
    this.#sending = true;
    this.#draw();
    const ok = await this.#act(() => post(`sessions/${n}/send`, { text }));
    this.#sending = false;
    if (ok && n === this.session) {
      if (this.box.value === text) this.box.value = '';
      this.#keep(this.box.value);
      this.dispatchEvent(new CustomEvent('sent', { detail: { session: n, text }, bubbles: true }));
    }
    this.#draw();
  }
}

customElements.define('bittle-compose', BittleCompose);
