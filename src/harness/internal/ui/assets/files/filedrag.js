// dsh-filedrag (C235, DH-D-UICHAT-9): the gallery's island. A click on an image
// link opens its lightbox template in #dialogs, where k-dialog shows it modal;
// the lightbox's buttons switch fit and actual size. Dragging a marked element
// carries its byte route as DownloadURL (absolute on this origin) and as a
// link; the copy button puts a file's absolute byte route, or an image's PNG, on
// the clipboard and says beside it which of the two it was, or that it failed. Without
// script the image link opens the bytes and the download link downloads.
const absolute = (u) => new URL(u, location.origin).href;

// modal has k-dialog (the kit's island, by its import-map name) show the
// appended lightbox: an element a script inserts is not scanned by the island
// loader, so on a page that has not loaded k-dialog yet this loads and defines
// it, which upgrades the element. Without the module the dialog is shown modal
// here and removed when it closes.
const modal = (wrap, d) => {
  if (customElements.get('k-dialog')) {
    return;
  }
  import('k-dialog').then((m) => {
    if (!customElements.get('k-dialog') && typeof m.default === 'function') {
      customElements.define('k-dialog', m.default);
    }
  }).catch(() => {
    if (d && !d.open && typeof d.showModal === 'function') {
      d.addEventListener('close', () => wrap.remove(), { once: true });
      d.showModal();
    }
  });
};

export default class extends HTMLElement {
  connectedCallback() {
    if (this.wired) {
      return;
    }
    this.wired = true;
    this.addEventListener('click', (e) => {
      const open = e.target.closest('a[data-lightbox]');
      if (open && this.contains(open)) {
        const t = document.getElementById(open.dataset.lightbox);
        const region = document.getElementById('dialogs');
        if (t && region && t.content) {
          e.preventDefault();
          region.append(t.content.cloneNode(true));
          const wrap = region.lastElementChild;
          const d = wrap && wrap.querySelector('dialog');
          if (d) {
            modal(wrap, d);
            d.addEventListener('click', (ev) => {
              const b = ev.target.closest('[data-view-set]');
              const stage = d.querySelector('.fa-stage');
              if (b && stage) {
                stage.dataset.view = b.dataset.viewSet;
              }
            });
          }
        }
        return;
      }
      const copy = e.target.closest('button[data-copy]');
      if (copy && this.contains(copy)) {
        const status = copy.parentElement.querySelector('.fa-status');
        const say = (text) => {
          if (status) {
            status.textContent = text || '';
          }
        };
        say('');
        const image = copy.hasAttribute('data-copy-image');
        const failed = () => say(copy.dataset.copyFailed);
        // Off a secure context the page has no clipboard at all.
        if (!navigator.clipboard) {
          failed();
          return;
        }
        const link = () => navigator.clipboard.writeText(absolute(copy.dataset.copy))
          .then(() => say(image ? copy.dataset.copiedLink : copy.dataset.copied), failed);
        if (image && typeof ClipboardItem === 'function' && navigator.clipboard.write) {
          // An image is copied as the host-made PNG (DH-ADR-UICHAT-9); the
          // item takes the pending blob so the write stays in the click.
          const png = fetch(copy.dataset.copy + '?variant=png', { credentials: 'same-origin' }).then((r) => {
            if (!r.ok) {
              throw new Error('png variant ' + r.status);
            }
            return r.blob();
          });
          navigator.clipboard.write([new ClipboardItem({ 'image/png': png })]).then(() => say(copy.dataset.copied), link);
          return;
        }
        link();
      }
    });
    this.addEventListener('dragstart', (e) => {
      const el = e.target.closest('[data-drag]');
      if (!el || !this.contains(el) || !e.dataTransfer) {
        return;
      }
      const fig = el.closest('[data-name]');
      const href = absolute(el.dataset.drag);
      // DownloadURL is <type>:<name>:<url>: a colon in the name, which message
      // text chooses, would put another address in the url's place.
      const name = (fig ? fig.dataset.name : '').replace(/[:\p{Cc}]/gu, '_');
      e.dataTransfer.setData('DownloadURL', 'application/octet-stream:' + name + ':' + href);
      e.dataTransfer.setData('text/uri-list', href);
      e.dataTransfer.setData('text/plain', href);
      if (fig && fig.dataset.ref) {
        // The stored object by reference, for a drop on the composer
        // (dsh-upload stages it through session.attach, no re-upload).
        e.dataTransfer.setData('application/x-dsh-attachment', JSON.stringify({ ref: fig.dataset.ref, name: fig.dataset.name }));
      }
      e.dataTransfer.effectAllowed = 'copy';
    });
  }
}
