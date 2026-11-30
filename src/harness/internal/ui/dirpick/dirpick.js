// The directory chooser island <dsh-dirpick> (C83, ui-sidebar-workspace.md
// §6.2). Its child chooser is the fallback and works without it: links walk the
// folders, the path form opens a typed path and the add form posts
// workspace.add. The island makes the folder list one tab stop walked by the
// arrow keys, Home and End (Enter opens the focused folder). Both forms carry a
// next, so workspace.add and directory.create answer a browser by going there
// (303, or HX-Redirect under htmx); a refusal is drawn in #notices by htmx.
const ENTRY = 'a.dirpick-entry';

export default class Dirpick extends HTMLElement {
  connectedCallback() {
    const list = this.querySelector('.dirpick-list');
    if (!list || this.list === list) return;
    this.list = list;
    this.onKey = (e) => this.key(e);
    this.onFocus = (e) => { if (e.target.matches(ENTRY)) this.rove(e.target); };
    list.addEventListener('keydown', this.onKey);
    list.addEventListener('focusin', this.onFocus);
    const first = this.entries()[0];
    if (first) this.rove(first);
    this.dataset.ready = 'yes';
  }

  disconnectedCallback() {
    if (!this.list) return;
    this.list.removeEventListener('keydown', this.onKey);
    this.list.removeEventListener('focusin', this.onFocus);
    this.list = null;
  }

  entries() { return Array.from(this.list.querySelectorAll(ENTRY)); }

  // rove leaves at makes the one entry in the tab order.
  rove(at) {
    for (const a of this.entries()) a.tabIndex = a === at ? 0 : -1;
  }

  key(e) {
    const all = this.entries();
    const i = all.indexOf(document.activeElement);
    if (i < 0 || e.altKey || e.ctrlKey || e.metaKey) return;
    let next = -1;
    switch (e.key) {
      case 'ArrowDown': next = Math.min(i + 1, all.length - 1); break;
      case 'ArrowUp': next = Math.max(i - 1, 0); break;
      case 'Home': next = 0; break;
      case 'End': next = all.length - 1; break;
      default: return;
    }
    e.preventDefault();
    this.rove(all[next]);
    all[next].focus();
  }
}
