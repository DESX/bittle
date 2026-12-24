// <bittle-secret src="api/secret/">: a question of ssh for the person. It
// shows the target that the application knows, the prompt marked as written
// by the other side, and a password box or the host key's fingerprints. The
// value goes in one request and leaves the page at once.

const el = (tag, text = '', cls = '') => {
  const e = document.createElement(tag);
  if (text) e.textContent = text;
  if (cls) e.className = 'b-' + cls;
  return e;
};

const where = (t) => `${t.user}@${t.host}${t.port && t.port !== 22 ? ':' + t.port : ''}` +
  (t.hop > 1 ? `, hop ${t.hop}` : '') + (t.purpose ? ` (${t.purpose})` : '');

class BittleSecret extends HTMLElement {
  #shown = null;
  #timer = null;
  #cut = false; // a question ended while the person was at it

  // It looks every second; a page can call load() at once on web's
  // "a question is waiting" event.
  connectedCallback() {
    this.hidden = true;
    this.base = new URL(this.getAttribute('src') || 'api/secret/', document.baseURI);
    this.#timer = setInterval(() => this.load(), 1000);
    this.load();
  }

  disconnectedCallback() {
    clearInterval(this.#timer);
    this.#clear();
  }

  #clear() {
    this.#shown = null;
    this.replaceChildren(); // the password box goes with its value
  }

  async load() {
    try {
      const r = await fetch(this.base, { cache: 'no-store' });
      this.#show((await r.json())[0] || null);
    } catch { /* the next look tries again */ }
  }

  #show(q) {
    this.hidden = !q;
    if (q?.id === this.#shown) return;
    // The person may be typing into the question that just ended: never
    // move their keys into another's box. A replacement waits for a click.
    const busy = this.#cut || this.#shown !== null &&
      (this.contains(document.activeElement) || !!this.querySelector('input')?.value);
    this.#clear();
    this.#cut = busy && !q; // until the next question comes
    if (!q) return;
    this.#shown = q.id;
    if (busy) {
      const show = el('button', 'Show it');
      show.type = 'button';
      show.addEventListener('click', () => { if (this.#shown === q.id) this.#render(q, true); });
      this.append(el('h3', 'The question changed'),
        el('p', 'The one you were answering has ended. This one is for ' + where(q.target) + '.', 'warn'), show);
      return;
    }
    // Not away from something the person is typing into.
    const now = document.activeElement;
    this.#render(q, !now || now === document.body);
  }

  #render(q, focus) {
    this.replaceChildren();
    const id = q.id;
    const head = {
      secret: 'ssh asks for a secret',
      hostkey: 'ssh does not know this host key',
      newkeytype: 'This host is known by a key of another type',
      changedkey: 'This host key has changed',
      notice: 'ssh could not go on',
    }[q.kind] || 'ssh asks';
    this.append(el('h3', head), el('p', 'For ' + where(q.target), 'target'));
    if (q.again) this.append(el('p', `Asked again: ${q.again} before this in the last hour.`, 'warn'));
    if (q.kind === 'newkeytype') {
      this.append(el('p', 'A host that is known by one key seldom offers a new type of key. ' +
        'Someone in the middle may be offering it. Accept only if you know why.', 'warn'));
    }
    if (q.prompt) {
      this.append(el('p', q.remote ? 'Written by ssh or the remote side, not by this application:' : '', 'dim'),
        el('pre', q.prompt, 'prompt'));
    }
    if (q.kind === 'notice') {
      this.append(this.#buttons(['Dismiss', () => this.#post(id, 'cancel')]));
      return;
    }
    if (q.kind === 'changedkey') this.append(el('p', 'Old key:', 'dim'), el('pre', q.old || 'none found', 'fp'));
    if (q.kind !== 'secret') {
      this.append(el('p', q.kind === 'changedkey' ? 'New key:' : 'Fingerprint:', 'dim'), el('pre', q.fingerprint || 'not shown', 'fp'));
      this.append(this.#buttons(['Accept', () => this.#post(id, 'accept')], ['Refuse', () => this.#post(id, 'cancel')]));
      return;
    }
    const box = el('input');
    box.type = 'password';
    box.autocomplete = 'off';
    box.spellcheck = false;
    box.setAttribute('aria-label', 'Secret for ' + where(q.target));
    const form = el('form');
    form.addEventListener('submit', (e) => {
      e.preventDefault();
      const value = box.value;
      box.value = '';
      if (value) this.#post(id, 'answer', value);
    });
    form.append(box, this.#buttons(['Send', null], ['Cancel', () => { box.value = ''; this.#post(id, 'cancel'); }]));
    this.append(form);
    if (focus) box.focus();
  }

  #buttons(...list) {
    const div = el('div', '', 'actions');
    for (const [text, f] of list) {
      const b = el('button', text);
      b.type = f ? 'button' : 'submit';
      if (f) b.addEventListener('click', f);
      div.append(b);
    }
    return div;
  }

  // Each post names the question it was typed for; the server refuses it
  // if that one has ended.
  async #post(id, what, body) {
    if (id !== this.#shown) return;
    this.#clear();
    this.hidden = true;
    try {
      await fetch(new URL(what + '?id=' + encodeURIComponent(id), this.base),
        { method: 'POST', headers: { 'X-Bittle': '1', 'Content-Type': 'text/plain' }, body, cache: 'no-store' });
    } catch { /* the question stays, or ended */ }
    this.load();
  }
}
customElements.define('bittle-secret', BittleSecret);
