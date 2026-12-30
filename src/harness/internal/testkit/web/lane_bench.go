//go:build scenario

package web

import "strconv"

// benchSession is the 240-turn workload's session in every speed lane's home.
const benchSession = "ses_00000000000000000000000000000240"

// benchProbe runs before every document of a speed lane. It keeps the page's
// long tasks (benchStalls) and the time from navigation start to the first
// rendering opportunity after DOMContentLoaded (benchOpen). When a send left
// bench-want ({name: text}) and bench-sent in sessionStorage, it keeps, per
// name, when the text was first inserted into the live tail or the last
// transcript node (benchInserted) and when the first rendering opportunity
// after that came (benchShown), both from bench-sent: the send lands on a new
// page, so the clock is carried across it. A rendering opportunity is a frame
// callback and a task after it: two frames after a DOM change prove a chance
// to paint, not a painted frame (DH-ADR-WEBAPP-7).
const benchProbe = `(() => {
  const stalls = window.benchStalls = [];
  try {
    new PerformanceObserver((l) => l.getEntries().forEach((e) => stalls.push(e.duration))).observe({ type: 'longtask', buffered: true });
  } catch (_) {}
  const now = () => performance.timeOrigin + performance.now();
  const shown = (then) => requestAnimationFrame(() => setTimeout(then));
  const sent = +sessionStorage.getItem('bench-sent');
  const wants = JSON.parse(sessionStorage.getItem('bench-want') || '{}');
  const left = Object.keys(wants);
  window.benchInserted = {};
  window.benchShown = {};
  const text = () => (document.getElementById('transcript-live')?.textContent || '') + (document.querySelector('#transcript > article.t-node:last-of-type')?.textContent || '');
  const check = (o) => {
    const t = text();
    for (const k of [...left]) {
      if (!t.includes(wants[k])) continue;
      left.splice(left.indexOf(k), 1);
      window.benchInserted[k] = now() - sent;
      shown(() => { window.benchShown[k] = now() - sent; });
    }
    if (!left.length) {
      sessionStorage.removeItem('bench-want');
      if (o) o.disconnect();
    }
  };
  document.addEventListener('DOMContentLoaded', () => {
    shown(() => { window.benchOpen = performance.now(); });
    if (!left.length) return;
    check();
    if (left.length) new MutationObserver((_, o) => check(o)).observe(document.body, { subtree: true, childList: true, characterData: true });
  });
})()`

// benchEarlier clicks "load earlier" when the page has it, and keeps, as
// benchEarlier, the time to the first rendering opportunity after the earlier
// window is in the transcript and the link moved on (or went, at the first
// turn). It is false when there is nothing earlier. benchSettled is set once
// htmx settled this request's swap: the link it brought is a plain link until
// then.
const benchEarlier = `(() => {
  const link = document.querySelector('#transcript-earlier-link');
  if (!link) return false;
  const href = link.getAttribute('href');
  const nodes = document.querySelectorAll('#transcript article.t-node').length;
  delete window.benchEarlier;
  window.benchSettled = false;
  // Only this request's settle counts: the live stream's swaps settle too.
  document.body.addEventListener('htmx:afterSettle', function h(e) {
    if (!(e.detail?.xhr?.responseURL || '').endsWith(href)) return;
    document.body.removeEventListener('htmx:afterSettle', h);
    window.benchSettled = true;
  });
  const t0 = performance.now();
  const done = () => {
    const l = document.querySelector('#transcript-earlier-link');
    return document.querySelectorAll('#transcript article.t-node').length > nodes && (!l || l.getAttribute('href') !== href);
  };
  new MutationObserver((_, o) => {
    if (!done()) return;
    o.disconnect();
    requestAnimationFrame(() => setTimeout(() => { window.benchEarlier = performance.now() - t0; }));
  }).observe(document.body, { childList: true, subtree: true, attributes: true });
  link.click();
  return true;
})()`

func itoa(n int) string { return strconv.Itoa(n) }
