// The framed island loader (C68, DH-D-UICORE-4). A framed island's document,
// served by its own Frame route under its frame policy, holds the island's empty
// element, data-island and data-module set, and a modulepreload link carrying
// the module's sha384 integrity. It is the same document for every instance.
// This script marks the document bootstrapped (data-dsh), then relays the
// closed message set with the page that framed it, both of this origin, checking
// the sender's origin and window: it says ready, waits for init, which comes
// first and once, sets the instance's initialization on
// the element as data-init (JSON), imports the module, whose default export is
// the element's class, defines the element and answers mounted, or failed if
// the import fails, so the page keeps its fallback and frames it again later.
(() => {
  'use strict';

  if (!window.customElements || window.parent === window) {
    return;
  }
  // The page drops, at its load, a frame without this mark: one whose loader
  // never ran.
  document.documentElement.dataset.dsh = 'ready';
  const tell = (dsh) => window.parent.postMessage({ dsh }, location.origin);
  let started = false;
  window.addEventListener('message', (e) => {
    if (started || e.source !== window.parent || e.origin !== location.origin ||
      !e.data || e.data.dsh !== 'init') {
      return;
    }
    started = true;
    const el = document.querySelector('[data-island][data-module]');
    if (!el) {
      tell('failed');
      return;
    }
    el.dataset.init = typeof e.data.init === 'string' ? e.data.init : '';
    import(el.dataset.module).then((m) => {
      if (typeof m.default !== 'function') {
        throw new TypeError('no element class');
      }
      if (!customElements.get(el.localName)) {
        customElements.define(el.localName, m.default);
      }
      tell('mounted');
    }).catch(() => tell('failed'));
  });
  tell('ready');
})();
