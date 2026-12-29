// The dsh page state script (ui/assets, P-266): the reload prompt for a page
// another release drew, and the dismissal of a pushed notice. It never reloads
// by itself: a page may hold a draft. No HTML from strings.
(() => {
  'use strict';

  const notices = document.getElementById('notices');

  // The page's release is on #ui-state, drawn once; the host's is on
  // #release-notice, which arrives hidden with every redraw of the region.
  function compare() {
    const notice = document.getElementById('release-notice');
    if (!notice) return;
    const page = document.getElementById('ui-state')?.dataset.release;
    const host = notice.dataset.release;
    notice.hidden = !page || !host || page === host;
  }

  document.addEventListener('click', (e) => {
    const on = (sel) => e.target instanceof Element && e.target.closest(sel);
    if (on('#release-reload')) location.reload();
    else if (on('[data-notice-dismiss]')) on('[data-notice]')?.remove();
  });

  if (!notices) return;
  // hidden is an attribute, so showing the prompt is no change of the list.
  new MutationObserver(compare).observe(notices, { childList: true, subtree: true });
  compare();
})();
