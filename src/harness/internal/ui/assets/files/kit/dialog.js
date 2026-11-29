// k-dialog (C72, DH-D-UIKIT-4): the <dialog data-modal> it holds is drawn open
// so it works without script; here it is re-opened modal, so the page behind
// is inert, Tab wraps inside it and Escape closes it, and closing returns focus
// to the element that had it when the dialog arrived. A closed dialog in
// #dialogs is removed, so the region holds only open ones.
const tabbable = 'a[href], button:not([disabled]), input:not([disabled]):not([type="hidden"]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';

export default class extends HTMLElement {
  connectedCallback() {
    if (this.wired) {
      return;
    }
    this.wired = true;
    const d = this.querySelector('dialog[data-modal]');
    if (!d || typeof d.showModal !== 'function') {
      return;
    }
    const was = document.activeElement;
    const opener = was && !this.contains(was) ? was : null;
    const done = () => {
      if (d.open) {
        return; // the close() below, delivered after showModal
      }
      d.removeEventListener('close', done);
      if (opener && opener.isConnected && typeof opener.focus === 'function') {
        opener.focus();
      }
      if (this.parentElement && this.parentElement.id === 'dialogs') {
        this.remove();
      }
    };
    d.addEventListener('close', done);
    // A modal dialog lets Tab leave the page from its last control; wrap it.
    d.addEventListener('keydown', (e) => {
      if (e.key !== 'Tab') {
        return;
      }
      const l = Array.from(d.querySelectorAll(tabbable)).filter((el) => el.getClientRects().length);
      if (!l.length) {
        return;
      }
      const at = document.activeElement;
      const edge = e.shiftKey ? at === l[0] || !d.contains(at) : at === l[l.length - 1];
      if (edge) {
        e.preventDefault();
        (e.shiftKey ? l[l.length - 1] : l[0]).focus();
      }
    });
    if (d.open && !d.matches(':modal')) {
      d.close();
    }
    if (!d.open) {
      d.showModal();
    }
  }
}
