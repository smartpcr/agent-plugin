// k-context (DH-D-UIKIT-7): the page's context menu. A right-click, the
// ContextMenu key or Shift+F10 on an element with data-menu (an address drawn
// with the page, so the target cannot change under the pointer), or a click on
// its "more actions" link, fetches that menu and shows it at the pointer or
// below the element. Text fields and untargeted elements keep the browser's
// menu. Escape, Tab, a click outside or a used item closes it.
const FIELD = 'input,textarea,select,[contenteditable=""],[contenteditable="true"]';
export default class extends HTMLElement {
  connectedCallback() {
    if (this.wired) {
      return;
    }
    this.wired = true;
    // Every listener goes with the element: a host a partial navigation
    // replaced stops answering, and one put back listens once again.
    this.ac = new AbortController();
    const o = { signal: this.ac.signal };
    const d = document;
    d.addEventListener('contextmenu', (e) => {
      const t = this.target(e.target);
      if (t) {
        e.preventDefault();
        this.open(t, e.clientX, e.clientY);
      }
    }, o);
    d.addEventListener('keydown', (e) => {
      const t = (e.key === 'ContextMenu' || (e.key === 'F10' && e.shiftKey)) && this.target(e.target);
      if (t) {
        e.preventDefault();
        this.open(t);
      }
    }, { capture: true, signal: o.signal });
    d.addEventListener('click', (e) => {
      const t = e.target.closest && e.target.closest('a.k-more[data-menu]');
      if (t && !e.defaultPrevented && !e.button && !e.ctrlKey && !e.metaKey && !e.shiftKey) {
        e.preventDefault();
        this.open(t);
      }
    }, o);
    d.addEventListener('pointerdown', (e) => this.hidden || this.contains(e.target) || this.close(), o);
    this.addEventListener('keydown', (e) => this.key(e), o);
    this.addEventListener('submit', () => setTimeout(() => this.close()), o);
    this.addEventListener('click', (e) => {
      if (e.target.closest('a[role="menuitem"]')) {
        setTimeout(() => this.close());
      }
    }, o);
  }
  disconnectedCallback() {
    this.ac.abort();
    this.wired = false;
    this.close();
  }
  target(el) {
    return el instanceof Element && !el.closest(FIELD) ? el.closest('[data-menu]') : null;
  }
  items() {
    return Array.from(this.querySelectorAll('[role="menuitem"]'));
  }
  async open(t, x, y) {
    const n = (this.seq = (this.seq || 0) + 1);
    this.from = t;
    if (x === undefined) {
      const r = t.getBoundingClientRect();
      x = r.left;
      y = r.bottom;
    }
    let m = null;
    try {
      const res = await fetch(t.dataset.menu, {
        headers: { Accept: 'text/html', 'HX-Request': 'true' },
        credentials: 'same-origin',
      });
      if (res.ok) {
        m = new DOMParser().parseFromString(await res.text(), 'text/html').querySelector('ul[role="menu"]');
      }
    } catch {
      m = null;
    }
    if (n !== this.seq) {
      return;
    }
    if (!m) {
      m = document.createElement('p');
      m.setAttribute('role', 'alert');
      m.tabIndex = -1;
      m.textContent = this.dataset.failed || '';
    }
    this.replaceChildren(m);
    window.htmx?.process(this);
    this.hidden = false;
    this.style.setProperty('--k-x', Math.max(0, Math.min(x, innerWidth - this.offsetWidth)) + 'px');
    this.style.setProperty('--k-y', Math.max(0, Math.min(y, innerHeight - this.offsetHeight)) + 'px');
    (this.items()[0] || m).focus();
  }
  close(back) {
    this.seq = (this.seq || 0) + 1;
    this.hidden = true;
    this.replaceChildren();
    if (back && this.from && this.from.isConnected) {
      this.from.focus();
    }
  }
  key(e) {
    if (e.key === 'Escape') {
      e.preventDefault();
      return this.close(true);
    }
    if (e.key === 'Tab') {
      return this.close();
    }
    const l = this.items();
    const i = l.indexOf(document.activeElement);
    const n = { ArrowDown: i + 1, ArrowUp: i - 1, Home: 0, End: l.length - 1 }[e.key];
    if (n !== undefined && l.length) {
      e.preventDefault();
      l[(n + l.length) % l.length].focus();
    }
  }
}
