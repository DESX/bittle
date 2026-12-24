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
    this.#clear();
    if (!q) return;
    this.#shown = q.id;
    const head = {
      secret: 'ssh asks for a secret',
      hostkey: 'ssh does not know this host key',
      newkeytype: 'This host is known by a key of another type',
      changedkey: 'This host key has changed',
    }[q.kind] || 'ssh asks';
    this.append(el('h3', head), el('p', 'For ' + where(q.target), 'target'));
    if (q.kind === 'newkeytype') {
      this.append(el('p', 'A host that is known by one key seldom offers a new type of key. ' +
        'Someone in the middle may be offering it. Accept only if you know why.', 'warn'));
    }
    if (q.prompt) {
      this.append(el('p', q.remote ? 'Written by ssh or the remote side, not by this application:' : '', 'dim'),
        el('pre', q.prompt, 'prompt'));
    }
    if (q.kind === 'changedkey') this.append(el('p', 'Old key:', 'dim'), el('pre', q.old || 'none found', 'fp'));
    if (q.kind !== 'secret') {
      this.append(el('p', q.kind === 'changedkey' ? 'New key:' : 'Fingerprint:', 'dim'), el('pre', q.fingerprint || 'not shown', 'fp'));
      this.append(this.#buttons(['Accept', () => this.#post('accept')], ['Refuse', () => this.#post('cancel')]));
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
      if (value) this.#post('answer', value);
    });
    form.append(box, this.#buttons(['Send', null], ['Cancel', () => { box.value = ''; this.#post('cancel'); }]));
    this.append(form);
    // Not away from something the person is typing into.
    const now = document.activeElement;
    if (!now || now === document.body) box.focus();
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

  async #post(what, body) {
    const id = this.#shown;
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
