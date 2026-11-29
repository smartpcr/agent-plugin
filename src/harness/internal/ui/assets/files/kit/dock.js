// k-dock (DH-D-UIKIT-5): draws dock.Attrs' stored widths from 1024 px up and
// folds the side panel (data-aside-fold) where #main is under 400 px; below
// 768 px #nav is a modal drawer: the page behind is inert, Tab stays in,
// Escape closes, focus returns. Without script #nav:target is the drawer.
const NARROW = 768, WIDE = 1024, RAIL = 56, CENTRE = 400;
const TABBABLE = 'a[href],button:not([disabled]),input:not([disabled]),select:not([disabled]),textarea:not([disabled]),[tabindex]:not([tabindex="-1"])';
const clamp = (v, lo, hi) => Math.min(Math.max(v, lo), hi);

export default class extends HTMLElement {
  connectedCallback() {
    this.inerted = [];
    this.onChange = () => { this.arrange(); this.sync(); };
    this.onKey = (e) => this.key(e);
    this.watch = new MutationObserver(() => this.arrange());
    this.watch.observe(document.body, { attributes: true, attributeFilter: ['data-nav', 'data-nav-width', 'data-aside-width'] });
    document.body.dataset.dock = '';
    addEventListener('resize', this.onChange);
    addEventListener('hashchange', this.onChange);
    this.onChange();
  }

  disconnectedCallback() {
    removeEventListener('resize', this.onChange);
    removeEventListener('hashchange', this.onChange);
    this.watch.disconnect();
    this.close(false);
    const b = document.body;
    b.removeAttribute('data-dock');
    b.removeAttribute('data-aside-fold');
    b.style.removeProperty('--frame-nav');
    b.style.removeProperty('--frame-aside-share');
  }

  arrange() {
    const b = document.body, d = b.dataset, f = innerWidth;
    const nav = clamp(+d.navWidth || 280, 264, 420);
    const n = f < NARROW ? 0 : (f < WIDE || d.nav === 'rail') ? RAIL : nav;
    const a = clamp(f >= WIDE && +d.asideWidth ? +d.asideWidth : Math.round(0.45 * f), 300, Math.floor(0.7 * f));
    b.style.setProperty('--frame-nav', nav + 'px');
    b.style.setProperty('--frame-aside-share', a + 'px');
    b.toggleAttribute('data-aside-fold', f >= NARROW && f - n - a < CENTRE);
  }

  get opener() { return this.querySelector('.frame-drawer-open'); }
  get closer() { return this.querySelector('.frame-drawer-close'); }

  sync() {
    const open = location.hash === '#nav' && innerWidth < NARROW;
    if (open !== !!this.open) {
      open ? this.show() : this.close(true);
    }
  }

  stops() {
    const nav = document.getElementById('nav');
    const s = nav ? Array.from(nav.querySelectorAll(TABBABLE)).filter((el) => el.getClientRects().length) : [];
    return this.closer ? s.concat(this.closer) : s;
  }

  show() {
    const nav = document.getElementById('nav');
    if (!nav) return;
    this.open = true;
    const a = document.activeElement;
    this.back = a && a !== document.body && !nav.contains(a) ? a : null;
    for (const el of document.body.children) {
      if (el !== nav && el !== this && !el.inert) {
        el.inert = true;
        this.inerted.push(el);
      }
    }
    this.opener?.setAttribute('aria-expanded', 'true');

    document.addEventListener('keydown', this.onKey);
    const first = this.stops()[0];
    if (first && first !== this.closer) {
      first.focus();
    } else {
      nav.tabIndex = -1;
      nav.focus();
    }
  }

  close(restore) {
    if (!this.open) return;
    this.open = false;
    for (const el of this.inerted) el.inert = false;
    this.inerted = [];
    document.removeEventListener('keydown', this.onKey);
    this.opener?.setAttribute('aria-expanded', 'false');

    const to = this.back && this.back.isConnected ? this.back : this.opener;
    if (restore && to) {
      to.focus();
    }
  }

  key(e) {
    if (e.defaultPrevented) return; // a widget in the drawer handled it
    if (e.key === 'Escape') {
      e.preventDefault();
      location.replace('#');
      return;
    }
    if (e.key !== 'Tab') return;
    const s = this.stops();
    if (!s.length) return;
    e.preventDefault();
    const i = s.indexOf(document.activeElement);
    const next = i < 0 ? (e.shiftKey ? s.length - 1 : 0) : (i + (e.shiftKey ? -1 : 1) + s.length) % s.length;
    s[next].focus();
  }
}
