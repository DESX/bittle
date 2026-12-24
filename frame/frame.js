// <bittle-frame src="…" title="…" home="…">: an untrusted page in a window
// inside the application, with a title, reload and close.
//
// The page must come from its own origin, such as a tunnel's: it keeps that
// origin (allow-same-origin), never the application's. The sandbox gives it no
// top navigation and no popups, and no referrer goes with it. Reload goes to
// home, if given, since src may be a link that works only once.

const SANDBOX = 'allow-scripts allow-same-origin allow-forms';

// safe passes only an http(s) page of another origin. The frame keeps its
// origin (allow-same-origin), so the application's own origin, or a
// javascript: URL, would run with the application's rights.
function safe(src) {
  try {
    const u = new URL(src, location.href);
    if ((u.protocol === 'http:' || u.protocol === 'https:') && u.origin !== location.origin) return u.href;
  } catch { /* not a URL */ }
  return 'about:blank';
}

class BittleFrame extends HTMLElement {
  static observedAttributes = ['src', 'title'];

  connectedCallback() {
    if (this.frame) return;
    const bar = document.createElement('div');
    bar.className = 'b-frame-bar';
    this.label = document.createElement('span');
    this.label.className = 'b-frame-title';
    bar.append(this.label, this.#button('Reload', () => this.reload()), this.#button('Close', () => this.close()));

    this.frame = document.createElement('iframe');
    this.frame.setAttribute('sandbox', SANDBOX);
    this.frame.setAttribute('referrerpolicy', 'no-referrer');
    this.frame.setAttribute('allow', ''); // no camera, microphone, and the like
    this.frame.style.cssText = 'display:block;width:100%;height:100%;border:0;flex:1';
    this.style.cssText = 'display:flex;flex-direction:column;min-height:20rem;border:1px solid var(--bittle-line, #8884)';
    this.append(bar, this.frame);
    this.#show();
  }

  attributeChangedCallback() { if (this.frame) this.#show(); }

  #button(text, f) {
    const b = document.createElement('button');
    b.type = 'button';
    b.textContent = text;
    b.addEventListener('click', f);
    return b;
  }

  #show() {
    const title = this.getAttribute('title') || '';
    this.label.textContent = title;
    this.frame.title = title;
    const src = safe(this.getAttribute('src'));
    if (this.frame.getAttribute('src') !== src) this.frame.setAttribute('src', src);
  }

  reload() {
    // A cross-origin frame can't be told to reload; setting src again can.
    const to = safe(this.getAttribute('home') || this.getAttribute('src'));
    this.frame.setAttribute('src', 'about:blank');
    requestAnimationFrame(() => this.frame.setAttribute('src', to));
  }

  close() {
    this.dispatchEvent(new CustomEvent('close'));
    this.remove();
  }
}

customElements.define('bittle-frame', BittleFrame);
