// <bittle-tunnels api="api/tunnel/">: the person's tunnels, with their state.
// A pending one, which the agent asked for, waits here for a yes. "Show"
// opens a tunnel in a <bittle-frame>, or in a new tab without frame.js.
import { make, button, setText } from './client.js';

class BittleTunnels extends HTMLElement {
  #timer = null;

  connectedCallback() {
    if (!this.list) this.build();
    this.refresh();
    this.#timer = setInterval(() => this.refresh(), 2000);
  }

  disconnectedCallback() { clearInterval(this.#timer); }

  async call(path, body) {
    const r = await fetch(new URL(path, new URL(this.getAttribute('api') || 'api/tunnel/', document.baseURI)), {
      method: body ? 'POST' : 'GET',
      cache: 'no-store',
      headers: body ? { 'Content-Type': 'application/json', 'X-Bittle': '1' } : {},
      body: body ? JSON.stringify(body) : undefined,
    });
    const v = await r.json().catch(() => ({ error: r.statusText }));
    if (!r.ok) throw new Error(v.error || r.statusText);
    return v;
  }

  // act runs a call and shows its failure, if any.
  async act(path, body) {
    try {
      const v = await this.call(path, body);
      setText(this.error, '');
      this.refresh();
      return v;
    } catch (err) {
      setText(this.error, err.message);
      return null;
    }
  }

  build() {
    const input = (name, hint) => { const i = make('input'); i.name = name; i.placeholder = hint; return i; };
    const target = input('target', 'user@host'), remote = input('remote', '[host:]port'), name = input('name', 'name (optional)');
    const form = make('form', 'tunnel-open', target, remote, name, make('button', '', 'Open'));
    form.addEventListener('submit', (e) => {
      e.preventDefault();
      this.act('open', { target: target.value, remote: remote.value, name: name.value });
    });
    this.list = make('table', 'bittle-table');
    this.error = make('div', 'bittle-error');
    this.error.setAttribute('role', 'alert');
    this.frames = make('div', 'tunnel-frames');
    this.append(this.list, form, this.error, this.frames);
  }

  async refresh() {
    let tunnels;
    try { tunnels = await this.call('list'); } catch (err) { setText(this.error, err.message); return; }
    const rows = tunnels.map((t) => {
      const actions = make('td');
      // Each action names this row's tunnel and what it shows, so a tunnel
      // replaced under the same name since is refused, not acted on.
      const ref = { id: t.id, target: t.target, remote: t.remote };
      if (t.state === 'pending') actions.append(button('Allow', () => this.act('approve', ref)));
      else actions.append(button('Show', () => this.show(t, ref)));
      actions.append(button(t.state === 'pending' ? 'Refuse' : 'Close', () => this.act('close', ref)));
      // The target is the module's own record, not text from the far end.
      const state = t.state + (t.by_agent ? ', asked by the agent' : '') + (t.error ? ': ' + t.error : '');
      return make('tr', '', make('td', '', t.name), make('td', '', t.target), make('td', '', t.remote), make('td', '', state), actions);
    });
    this.list.replaceChildren(make('tr', '', ...['Name', 'Target', 'Remote', 'State', ''].map((h) => make('th', '', h))), ...rows);
  }

  async show(t, ref) {
    const v = await this.act('login', ref);
    if (!v) return;
    if (!customElements.get('bittle-frame')) {
      window.open(v.url, '_blank', 'noopener,noreferrer');
      return;
    }
    const f = make('bittle-frame');
    f.setAttribute('title', t.name + ' (' + t.target + ' ' + t.remote + ')');
    f.setAttribute('home', t.origin + '/'); // the login link works once; reload goes here
    f.setAttribute('src', v.url);
    this.frames.append(f);
  }
}

customElements.define('bittle-tunnels', BittleTunnels);
