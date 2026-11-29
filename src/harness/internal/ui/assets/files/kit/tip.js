// k-tip (C72, DH-D-UIKIT-4): shows the tooltip it holds while the control that
// names it in aria-describedby has keyboard focus or, where the device hovers,
// while the pointer is over the control or the tooltip; Escape hides it without
// moving focus. Without the module the description is still read with the
// control.
export default class extends HTMLElement {
  connectedCallback() {
    if (this.wired) {
      return;
    }
    this.wired = true;
    const tip = this.querySelector('[role="tooltip"][popover]');
    if (!tip || typeof tip.showPopover !== 'function') {
      return;
    }
    const ctl = Array.from(document.querySelectorAll('[aria-describedby]'))
      .find((c) => c.getAttribute('aria-describedby').split(/\s+/).includes(tip.id));
    if (!ctl) {
      return;
    }
    let over = 0;
    const open = () => tip.matches(':popover-open');
    const show = () => {
      if (!open()) {
        const r = ctl.getBoundingClientRect();
        tip.style.setProperty('--k-tip-x', r.left + 'px');
        tip.style.setProperty('--k-tip-y', r.bottom + 'px');
        tip.showPopover();
      }
    };
    const hide = () => {
      if (open()) {
        tip.hidePopover();
      }
    };
    const later = () => setTimeout(() => {
      if (!over && document.activeElement !== ctl) {
        hide();
      }
    }, 100);
    ctl.addEventListener('focus', show);
    ctl.addEventListener('blur', later);
    ctl.addEventListener('keydown', (e) => {
      if (e.key === 'Escape' && open()) {
        e.preventDefault();
        e.stopPropagation();
        hide();
      }
    });
    if (matchMedia('(hover: hover)').matches) {
      for (const el of [ctl, tip]) {
        el.addEventListener('pointerenter', () => {
          over++;
          show();
        });
        el.addEventListener('pointerleave', () => {
          over = Math.max(0, over - 1);
          later();
        });
      }
    }
  }
}
