// k-panes (DH-D-UIKIT-6): the dock's two panes of tabs. Each strip's tabs rove
// (Left/Right wrap, Home/End jump; Enter, Space or a click shows one). Every
// control submits its pane's intent form with the revision it was drawn at; the
// island posts it itself and applies the answer, a k-panes of the same id: new
// strips, and per cell its pane and visibility. A cell it already has stays the
// same node where it is, so live content survives a move; the answer's body for
// it is unused. Without the module each intent is a plain POST.
export default class extends HTMLElement {
  connectedCallback() {
    if (this.wired) {
      return;
    }
    this.wired = true;
    this.addEventListener('submit', (e) => this.send(e));
    this.addEventListener('keydown', (e) => this.key(e));
    this.paint();
  }
  paint() {
    const r = parseFloat(this.dataset.ratio);
    if (r > 0 && r < 1) {
      this.style.setProperty('--k-a', r + 'fr');
      this.style.setProperty('--k-b', (1 - r) + 'fr');
    }
    for (const t of this.querySelectorAll('[role="tab"]')) {
      t.tabIndex = t.getAttribute('aria-selected') === 'true' ? 0 : -1;
    }
  }
  key(e) {
    const list = e.target.closest('[role="tablist"]');
    if (!list || !this.contains(list)) {
      return;
    }
    const l = Array.from(list.querySelectorAll('[role="tab"]'));
    const i = l.indexOf(e.target);
    const s = getComputedStyle(list).direction === 'rtl' ? -1 : 1;
    const n = { ArrowRight: i + s, ArrowLeft: i - s, Home: 0, End: l.length - 1 }[e.key];
    if (i < 0 || n === undefined) {
      return;
    }
    e.preventDefault();
    l[(n + l.length) % l.length].focus();
  }
  async send(e) {
    const f = e.target;
    if (this.native || !(f instanceof HTMLFormElement) || f.closest('k-panes') !== this) {
      return;
    }
    e.preventDefault();
    if (this.busy) {
      return;
    }
    this.busy = true;
    this.setAttribute('aria-busy', 'true');
    const by = e.submitter;
    let next = null;
    try {
      const res = await fetch(f.action, {
        method: 'POST',
        body: new URLSearchParams(new FormData(f, by)),
        headers: { Accept: 'text/html' },
        credentials: 'same-origin',
      });
      const doc = new DOMParser().parseFromString(await res.text(), 'text/html');
      next = doc.getElementById(this.id);
    } catch {
      next = null;
    }
    this.busy = false;
    this.removeAttribute('aria-busy');
    if (!next || next.localName !== 'k-panes') {
      // No layout came back: post the form as the page would.
      this.native = true;
      f.requestSubmit(by && by.isConnected ? by : null);
      return;
    }
    const had = this.contains(document.activeElement) ? document.activeElement.id : '';
    this.apply(next);
    const to = (had && document.getElementById(had)) || this.querySelector('[role="tab"][aria-selected="true"]');
    if (to && this.contains(to)) {
      to.focus();
    }
  }
  apply(next) {
    for (const a of ['data-arrangement', 'data-rev', 'data-ratio']) {
      if (next.hasAttribute(a)) {
        this.setAttribute(a, next.getAttribute(a));
      } else {
        this.removeAttribute(a);
      }
    }
    const kept = new Map();
    for (const c of this.querySelectorAll(':scope > .dockcell')) {
      kept.set(c.id, c);
    }
    for (const s of this.querySelectorAll(':scope > .dockstrip')) {
      s.remove();
    }
    this.prepend(...next.querySelectorAll(':scope > .dockstrip'));
    for (const c of next.querySelectorAll(':scope > .dockcell')) {
      const old = kept.get(c.id);
      kept.delete(c.id);
      if (!old) {
        this.append(c);
        continue;
      }
      old.dataset.pane = c.dataset.pane;
      old.hidden = c.hidden;
    }
    for (const c of kept.values()) {
      c.remove();
    }
    this.paint();
  }
}
