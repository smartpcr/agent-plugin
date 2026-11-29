// k-tabs (C72, DH-D-UIKIT-4): a tab list with manual activation. Only the
// selected tab is in the Tab order; Left and Right move focus and wrap, Home and
// End jump, Enter, Space or a click selects and shows its panel. Without the
// module every tab is a link to the page with that tab selected.
export default class extends HTMLElement {
  connectedCallback() {
    if (this.wired) {
      return;
    }
    this.wired = true;
    const list = this.querySelector('[role="tablist"]');
    if (!list) {
      return;
    }
    const tabs = () => Array.from(list.querySelectorAll('[role="tab"]'));
    const select = (t) => {
      for (const o of tabs()) {
        const on = o === t;
        o.setAttribute('aria-selected', String(on));
        o.tabIndex = on ? 0 : -1;
        const p = document.getElementById(o.getAttribute('aria-controls'));
        if (p) {
          p.hidden = !on;
        }
      }
    };
    for (const t of tabs()) {
      t.tabIndex = t.getAttribute('aria-selected') === 'true' ? 0 : -1;
    }
    list.addEventListener('click', (e) => {
      const t = e.target.closest('[role="tab"]');
      if (t && list.contains(t)) {
        e.preventDefault();
        select(t);
        t.focus();
      }
    });
    list.addEventListener('keydown', (e) => {
      const l = tabs();
      const i = l.indexOf(document.activeElement);
      if (i < 0) {
        return;
      }
      const step = getComputedStyle(list).direction === 'rtl' ? -1 : 1;
      let n = -1;
      switch (e.key) {
        case 'ArrowRight': n = (i + step + l.length) % l.length; break;
        case 'ArrowLeft': n = (i - step + l.length) % l.length; break;
        case 'Home': n = 0; break;
        case 'End': n = l.length - 1; break;
        case ' ':
          e.preventDefault();
          select(l[i]);
          return;
      }
      if (n >= 0) {
        e.preventDefault();
        l[n].focus();
      }
    });
  }
}
