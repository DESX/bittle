import { get, subscribe } from '/widgets/client.js';
customElements.define('x-cards', class extends HTMLElement {
  #n = 0;
  set session(n) { this.#n = n; this.refresh(); }
  connectedCallback() { subscribe((e) => { if (e.kind === 'reset' || (e.session === this.#n && e.kind === 'cards')) this.refresh(); }); }
  async refresh() {
    if (!this.#n) return;
    let cards = [];
    try { cards = await get('cards', { session: this.#n }); } catch (err) { this.textContent = err.message; return; }
    this.replaceChildren(...cards.map((c) => { const d = document.createElement('article'); d.textContent = `${c.title}: ${c.text}`; return d; }));
  }
});
