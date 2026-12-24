// <bittle-timing session="s12">: what the session did over time, as coloured
// bars. The wheel scrolls, the wheel with Ctrl, Shift or Alt zooms, dragging
// moves, a double click shows everything.
import { client, Widget, make, setText, format } from './client.js';

const NAMES = { generating: 'generating', waiting: 'waiting', bash: 'running bash', watchdog: 'watchdog', approval: 'approval', trouble: 'trouble', auditing: 'auditing', idle: 'idle' };
const LEAST = 200; // ms: the closest zoom

class BittleTiming extends Widget {
  static observedAttributes = ['session'];
  gap = 250;
  #width = 10 * 60 * 1000; // ms on screen
  #right = null;           // the time at the right edge; null: now
  #data = null;
  #timer = 0;
  #mouse = null;

  build() {
    this.classList.add('bittle-timing');
    this.canvas = make('canvas');
    this.canvas.setAttribute('role', 'img');
    this.canvas.setAttribute('aria-label', 'What the session did over time');
    this.caption = make('span', 'caption');
    this.legend = make('span', 'legend', ...Object.entries(NAMES).map(([k, v]) => {
      const el = make('span', '', v);
      el.dataset.state = k;
      return el;
    }));
    this.append(this.canvas, make('div', 'under', this.caption, this.legend));
    const c = this.canvas;
    c.addEventListener('wheel', (e) => this.#wheel(e), { passive: false });
    c.addEventListener('pointermove', (e) => { this.#mouse = e.offsetX; this.#say(); });
    c.addEventListener('pointerleave', () => { this.#mouse = null; this.#say(); });
    c.addEventListener('pointerdown', (e) => this.#drag(e));
    c.addEventListener('dblclick', () => {
      if (!this.#data) return;
      this.#right = null;
      this.#width = Math.max(LEAST, this.#end() - this.#data.start);
      this.moved();
    });
  }

  attached() {
    clearInterval(this.#timer);
    this.#timer = setInterval(() => { if (client.v === null && this.#right === null && this.offsetWidth) this.#draw(); }, 250);
  }
  disconnectedCallback() {
    clearInterval(this.#timer);
    super.disconnectedCallback();
  }
  resized() { this.stale(); }
  renew(why) {
    if (why === 'session') { this.#right = null; this.#data = null; }
    super.renew();
  }
  cares(paths) {
    const s = this.getAttribute('session');
    return !!s && paths.some((p) => p.startsWith(`sessions.${s.slice(1)}.state.`) || p === `sessions.${s.slice(1)}`);
  }

  #end() { return client.v === null ? client.now() : this.#data?.end ?? client.now(); }
  #range() {
    const to = this.#right ?? this.#end();
    return [to - this.#width, to];
  }

  async refresh() {
    const session = this.getAttribute('session');
    if (!session) { this.#data = null; this.#draw(); return; }
    const epoch = this.epoch;
    const [from, to] = this.#range();
    const pad = this.#width / 2; // more than is seen, so that moving shows something at once
    const data = await client.get('timeline', { session, from: Math.max(1, Math.floor(from - pad)), to: Math.ceil(to + pad), px: this.canvas.clientWidth * 2 });
    if (epoch !== this.epoch) return;
    this.#data = data;
    this.#draw();
  }

  moved() { this.#draw(); this.stale(); }

  #draw() {
    const c = this.canvas;
    const w = c.clientWidth, h = c.clientHeight, dpr = devicePixelRatio || 1;
    if (!w) return;
    if (c.width !== Math.round(w * dpr) || c.height !== Math.round(h * dpr)) { c.width = Math.round(w * dpr); c.height = Math.round(h * dpr); }
    const g = c.getContext('2d');
    g.setTransform(dpr, 0, 0, dpr, 0, 0);
    g.clearRect(0, 0, w, h);
    if (this.#data) {
      const style = getComputedStyle(this);
      const colour = {};
      for (const k of Object.keys(NAMES)) colour[k] = style.getPropertyValue('--bittle-' + k).trim() || 'gray';
      const [from, to] = this.#range();
      const x = (t) => ((t - from) / (to - from)) * w;
      const spans = this.#data.spans;
      // Each column of pixels gets one state, so that short spans don't blend
      // into the colour of another one: the state with the largest share, and
      // idle only where nothing was done.
      const columns = Math.round(w * dpr);
      const best = new Array(columns).fill(null), most = new Float64Array(columns);
      let share = new Map(), column = -1;
      const settle = () => {
        for (const [k, n] of share) {
          const rank = k === 'idle' ? n / 1e9 : n;
          if (rank > most[column]) { most[column] = rank; best[column] = k; }
        }
        share = new Map();
      };
      const live = client.v === null;
      spans.forEach(([a, b, state], i) => {
        if (live && i === spans.length - 1 && b >= this.#data.end) b = Math.max(b, this.#end()); // it goes on
        const l = Math.max(0, x(a) * dpr), r = Math.min(columns, x(b) * dpr);
        for (let p = Math.floor(l); p < r; p++) {
          if (p !== column) { settle(); column = p; }
          share.set(state, (share.get(state) || 0) + Math.min(r, p + 1) - Math.max(l, p));
        }
      });
      settle();
      for (let p = 0, q; p < columns; p = q) {
        for (q = p + 1; q < columns && best[q] === best[p]; q++);
        if (!best[p]) continue;
        const thin = best[p] === 'idle';
        g.fillStyle = colour[best[p]] || 'gray';
        g.fillRect(p / dpr, thin ? h * 0.75 : 0, (q - p) / dpr, thin ? h * 0.25 : h);
      }
    }
    this.#say();
  }

  #say() {
    const [from, to] = this.#range();
    let text = this.#data ? `${format.time(from)} to ${this.#right === null && client.v === null ? 'now' : format.time(to)}, ${format.duration(to - from)}` : '';
    if (this.#mouse !== null && this.#data) {
      const t = from + (this.#mouse / this.canvas.clientWidth) * (to - from);
      const span = this.#data.spans.find(([a, b]) => a <= t && t < b);
      text = format.time(t) + (span ? `: ${NAMES[span[2]] || span[2]} for ${format.duration(span[1] - span[0])}` : '');
    }
    setText(this.caption, text);
  }

  #clamp(right) {
    if (right >= this.#end()) return null;
    return Math.max(right, (this.#data?.start ?? 0) + this.#width * 0.1);
  }

  #wheel(e) {
    e.preventDefault();
    const w = this.canvas.clientWidth;
    // Shift turns the wheel sideways in some browsers.
    const d = (Math.abs(e.deltaY) > Math.abs(e.deltaX) ? e.deltaY : e.deltaX) * (e.deltaMode === 1 ? 16 : 1);
    const [from, to] = this.#range();
    if (e.ctrlKey || e.shiftKey || e.altKey || e.metaKey) {
      const at = from + (e.offsetX / w) * (to - from);
      const most = Math.max(60000, (this.#end() - (this.#data?.start ?? this.#end())) * 1.5);
      const width = Math.min(most, Math.max(LEAST, this.#width * 1.0015 ** d));
      const right = at + (to - at) * (width / this.#width);
      const stay = this.#right === null;
      this.#width = width;
      this.#right = stay ? null : this.#clamp(right); // at now, zooming keeps now in view
    } else {
      this.#right = this.#clamp(to + (d / w) * this.#width);
    }
    this.moved();
  }

  #drag(e) {
    if (e.button !== 0) return;
    const c = this.canvas;
    c.setPointerCapture(e.pointerId);
    const x = e.clientX;
    const [, to] = this.#range();
    let dragged = false;
    const move = (m) => {
      if (!dragged && Math.abs(m.clientX - x) < 4) return;
      dragged = true;
      this.#right = this.#clamp(to - ((m.clientX - x) / c.clientWidth) * this.#width);
      this.moved();
    };
    c.addEventListener('pointermove', move);
    const up = (u) => {
      c.removeEventListener('pointermove', move);
      if (!dragged && u.type === 'pointerup') {
        const [a, b] = this.#range();
        this.fire('pick', { time: Math.round(a + (u.offsetX / c.clientWidth) * (b - a)) });
      }
    };
    c.addEventListener('pointerup', up, { once: true });
    c.addEventListener('pointercancel', up, { once: true });
  }
}
customElements.define('bittle-timing', BittleTiming);
