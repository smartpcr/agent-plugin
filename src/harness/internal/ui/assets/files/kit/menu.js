// k-menu (C72, DH-D-UIKIT-4): the keyboard of a popover menu. Opening by key
// focuses the first item; Up and Down move and wrap, Home and End jump, a letter
// moves to the next item starting with it, Enter or Space activates, Escape or
// Tab closes, and closing returns focus to the opener. Without the module the
// popover is a list of buttons, forms and links reached by Tab.
const items = (pop) => Array.from(pop.querySelectorAll('[role="menuitem"]'));

export default class extends HTMLElement {
  connectedCallback() {
    if (this.wired) {
      return;
    }
    this.wired = true;
    const opener = this.querySelector(':scope > [popovertarget]');
    const pop = opener && document.getElementById(opener.getAttribute('popovertarget'));
    if (!pop || typeof pop.showPopover !== 'function') {
      return;
    }
    let byKey = false;
    opener.addEventListener('keydown', (e) => {
      byKey = ['ArrowDown', 'ArrowUp', 'Enter', ' '].includes(e.key);
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        e.preventDefault();
        pop.showPopover();
      }
    });
    pop.addEventListener('beforetoggle', (e) => {
      if (e.newState === 'closed' && pop.contains(document.activeElement)) {
        opener.focus();
      }
    });
    pop.addEventListener('toggle', (e) => {
      const open = e.newState === 'open';
      opener.setAttribute('aria-expanded', String(open));
      const l = items(pop);
      if (open && byKey && l.length) {
        l[0].focus();
      }
      byKey = false;
    });
    pop.addEventListener('click', (e) => {
      const it = e.target.closest('[role="menuitem"]');
      if (it && it.getAttribute('aria-disabled') !== 'true') {
        queueMicrotask(() => pop.hidePopover());
      }
    });
    pop.addEventListener('keydown', (e) => {
      const l = items(pop);
      const i = l.indexOf(document.activeElement);
      let n = -1;
      switch (e.key) {
        case 'ArrowDown': n = (i + 1) % l.length; break;
        case 'ArrowUp': n = (i - 1 + l.length) % l.length; break;
        case 'Home': n = 0; break;
        case 'End': n = l.length - 1; break;
        case 'Escape':
          e.preventDefault();
          opener.focus();
          pop.hidePopover();
          return;
        case 'Tab':
          opener.focus();
          pop.hidePopover();
          return;
        case ' ':
          // A button activates on Space by itself; a link does not.
          if (i >= 0 && l[i].localName === 'a') {
            e.preventDefault();
            if (l[i].getAttribute('aria-disabled') !== 'true') {
              l[i].click();
            }
          }
          return;
        default:
          if (e.key.length === 1 && e.key.trim() && !e.ctrlKey && !e.metaKey && !e.altKey) {
            const k = e.key.toLowerCase();
            for (let j = 1; j <= l.length; j++) {
              const c = (i + j) % l.length;
              if (l[c].textContent.trim().toLowerCase().startsWith(k)) {
                n = c;
                break;
              }
            }
          }
      }
      if (n >= 0 && l.length) {
        e.preventDefault();
        l[n].focus();
      }
    });
  }
}
