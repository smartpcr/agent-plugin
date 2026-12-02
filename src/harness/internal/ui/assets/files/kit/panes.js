// k-panes (DH-D-UIKIT-6): two panes of tabs. Tabs rove; Delete or a middle click
// closes one. The island posts only strip intent forms (data-intent) and applies
// the answer's k-panes; a kept cell stays the same node, so content stays.
export default class extends HTMLElement {
  connectedCallback() {
    if (this.wired) {
      return;
    }
    this.wired = true;
    this.addEventListener('submit', (e) => this.send(e));
    this.addEventListener('keydown', (e) => this.key(e));
    this.addEventListener('mousedown', (e) => e.button === 1 && this.tab(e) && e.preventDefault());
    this.addEventListener('auxclick', (e) => e.button === 1 && this.close(e));
    this.paint();
  }
  tab(e) {
    const t = e.target.closest('[role="tab"]');
    return t && t.closest('k-panes') === this ? t : null;
  }
  close(e) {
    const t = this.tab(e);
    const x = t && this.querySelector(`.dockstrip-close [aria-describedby="${t.id}"]`);
    if (x) {
      e.preventDefault();
      x.form.requestSubmit(x);
    }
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
    if (!list || list.closest('k-panes') !== this) {
      return;
    }
    if (e.key === 'Delete') {
      return this.close(e);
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
    if (this.native || e.defaultPrevented || !f.dataset.intent || f.parentElement.parentElement !== this) {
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
      // No layout: post as the page would.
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
