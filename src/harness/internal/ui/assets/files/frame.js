// The framed island loader (C68, DH-D-UICORE-4). A framed island's document,
// served by its own Frame route under its frame policy, holds the island's
// element with its server-rendered fallback, data-island and data-module set,
// and a modulepreload link carrying the module's sha384 integrity. This script
// imports that module, whose default export is the element's class, and defines
// the element; if the import fails the fallback stays.
(() => {
  'use strict';

  if (!window.customElements || !document.querySelectorAll) {
    return;
  }
  const start = () => {
    for (const el of document.querySelectorAll('[data-island][data-module]')) {
      const tag = el.localName;
      if (customElements.get(tag)) {
        continue;
      }
      import(el.dataset.module).then((m) => {
        if (!customElements.get(tag) && typeof m.default === 'function') {
          customElements.define(tag, m.default);
        }
      }).catch(() => {});
    }
  };
  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', start);
  } else {
    start();
  }
})();
