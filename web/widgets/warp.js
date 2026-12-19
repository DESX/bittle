// <bittle-warp>: a bar over the whole history of the file. Dragging it back
// makes every widget show that moment; at the right end it is now.
import { client, Widget, make, button, setText, format } from './client.js';

class BittleWarp extends Widget {
  #asked = 0;
  #frame = 0;
  #next = null;

  build() {
    this.classList.add('bittle-warp');
    this.range = make('input');
    this.range.type = 'range';
    this.range.min = 1;
    this.range.step = 1;
    this.range.setAttribute('aria-label', 'Moment in the history');
    this.range.addEventListener('input', () => {
      this.#next = Number(this.range.value) >= Number(this.range.max) ? null : Number(this.range.value);
      this.#frame ||= requestAnimationFrame(() => { this.#frame = 0; client.v = this.#next; });
    });
    this.label = make('span', 'moment');
    this.when = make('input');
    this.when.type = 'datetime-local';
    this.when.step = 1;
    this.when.setAttribute('aria-label', 'Go to a date and time');
    this.when.addEventListener('change', async () => {
      const at = new Date(this.when.value).getTime();
      if (Number.isNaN(at)) return;
      try {
        const m = await client.get('version', { at, v: null });
        client.v = m.v >= m.latest ? null : m.v;
      } catch (err) { this.fail(err); }
    });
    this.back = button('Now', () => { client.v = null; });
    this.append(this.range, this.label, this.when, this.back);
  }

  attached() { this.listen('append', () => this.#place()); }

  #place() {
    // The far end is always now: it moves on while the past is on show.
    this.range.max = Math.max(1, client.latest);
    this.range.value = client.v ?? this.range.max;
    this.back.disabled = client.v === null;
  }

  async refresh() {
    this.#place();
    this.classList.toggle('b-past', client.v !== null);
    if (client.v === null) { setText(this.label, 'Now'); return; }
    const mine = ++this.#asked;
    const v = client.v;
    const m = await client.get('version', { v });
    if (mine !== this.#asked || client.v !== v) return;
    client.pastTime = m.time;
    setText(this.label, format.time(m.time));
    const d = new Date(m.time);
    this.when.value = new Date(d - d.getTimezoneOffset() * 60000).toISOString().slice(0, 19);
  }
}
customElements.define('bittle-warp', BittleWarp);
