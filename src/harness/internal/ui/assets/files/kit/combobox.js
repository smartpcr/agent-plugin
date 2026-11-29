// k-combobox (C72, DH-D-UIKIT-4): a pick list with filtering. Typing filters
// (htmx re-renders the listbox), Down opens, Up and Down move the active
// option, Enter chooses it, Escape closes and then clears; the number of
// results is announced through #announce. Without the module the listbox is
// a row of submit buttons and Filter reloads the page with the query.
export default class extends HTMLElement {
  connectedCallback() {
    if (this.wired) {
      return;
    }
    this.wired = true;
    const input = this.querySelector('[role="combobox"]');
    if (!input) {
      return;
    }
    const box = () => document.getElementById(input.getAttribute('aria-controls'));
    const opts = () => {
      const b = box();
      return b ? Array.from(b.querySelectorAll('[role="option"]')) : [];
    };
    let active = -1;
    const move = (n) => {
      const l = opts();
      active = l.length ? n : -1;
      l.forEach((o, i) => o.setAttribute('aria-selected', String(i === active)));
      if (active >= 0) {
        input.setAttribute('aria-activedescendant', l[active].id);
        l[active].scrollIntoView({ block: 'nearest' });
      } else {
        input.removeAttribute('aria-activedescendant');
      }
    };
    const open = (on) => {
      input.setAttribute('aria-expanded', String(on));
      const b = box();
      if (b) {
        b.hidden = !on;
      }
      if (!on) {
        move(-1);
      }
    };
    const shown = () => input.getAttribute('aria-expanded') === 'true';
    for (const b of this.querySelectorAll('[data-pick-filter]')) {
      b.hidden = true;
    }
    open(false);
    // With the listbox shown htmx has already filtered; Enter does not reload.
    if (input.form) {
      input.form.addEventListener('submit', (e) => {
        if (shown()) {
          e.preventDefault();
        }
      });
    }
    input.addEventListener('keydown', (e) => {
      const l = opts();
      switch (e.key) {
        case 'ArrowDown':
          e.preventDefault();
          if (!shown()) {
            open(true);
            move(0);
          } else if (l.length) {
            move((active + 1) % l.length);
          }
          break;
        case 'ArrowUp':
          if (shown() && l.length) {
            e.preventDefault();
            move(active <= 0 ? l.length - 1 : active - 1);
          }
          break;
        case 'Enter':
          if (shown() && active >= 0 && !e.isComposing) {
            e.preventDefault();
            l[active].click();
          }
          break;
        case 'Escape':
          if (shown()) {
            e.preventDefault();
            open(false);
          } else if (input.value) {
            e.preventDefault();
            input.value = '';
            input.dispatchEvent(new Event('input', { bubbles: true }));
          }
          break;
      }
    });
    input.addEventListener('input', () => {
      if (!shown()) {
        open(true);
      }
    });
    this.addEventListener('htmx:afterSwap', () => {
      active = -1;
      input.removeAttribute('aria-activedescendant');
      const b = box();
      const say = document.getElementById('announce');
      if (b) {
        b.hidden = !shown();
        if (say && b.dataset.results) {
          say.textContent = b.dataset.results;
        }
      }
    });
  }
}
