// The dsh stream script (ui/assets, C68; architecture.md F5, §5.4): the page's
// one EventSource, its fragments applied through htmx, its state in #ui-state,
// reconnecting on the shell's plan (assets.ReconnectPlan). No HTML from strings.
(() => {
  'use strict';

  // htmx swaps no 4xx or 5xx answer. One host.web retargeted (a refused form's
  // notice, sent into #notices) is swapped, so the refusal is shown.
  document.addEventListener('htmx:beforeSwap', (e) => {
    const d = e.detail;
    if (d.isError && d.xhr && d.xhr.getResponseHeader('HX-Retarget')) d.shouldSwap = true;
  });

  const ui = document.getElementById('ui-state');
  if (!ui || typeof window.EventSource !== 'function') return;
  const body = document.body;
  const retry = ui.querySelector('[data-ui-retry]');
  const delays = (ui.dataset.reconnectDelays || '').split(/\s+/).filter(Boolean).map(Number)
    .filter((n) => Number.isFinite(n) && n >= 0);
  const declared = parseInt(ui.dataset.reconnectGiveUp || '', 10);
  const giveUp = Number.isFinite(declared) && declared >= 0 ? Math.min(declared, delays.length) : delays.length;
  // A refused stream (429, 503) waits the plan's longest delay, covering any
  // Retry-After (operator decision retry-after-eventsource); EventSource shows no
  // status, so a refusal is read from resource timing (refused, below).
  const longest = delays.length ? Math.max(...delays) : 0;
  const session = body.dataset.session || '';
  const tab = tabId();
  const applied = ['session', 'live', 'interaction', 'shell', 'view', 'notice'];

  let es = null;
  let opened = false;
  let retries = 0;
  let timer = 0;
  let lastId = null;
  let state = '';
  let attempt = null; // { href, start } of the stream last requested
  let waiting = null; // { attempt, planned, at } while a failed attempt's status is unknown
  let pendingReset = false; // #main could not be refetched; the next stream retries
  let resetGen = 0; // the reset in flight; an older one's answer is dropped
  let resetAbort = null;
  let held = []; // region frames waiting on a reset

  function tabId() {
    try {
      return JSON.parse(body.getAttribute('hx-headers') || '{}')['X-Dsh-Tab'] || '';
    } catch (e) { return ''; }
  }

  function show(s) {
    state = s;
    ui.dataset.state = s;
    ui.hidden = false;
    for (const el of ui.querySelectorAll('[data-ui-state]')) el.hidden = el.dataset.uiState !== s;
    if (retry) retry.hidden = s !== 'stalled';
  }

  // after is the last seq this page has: that of the last event id seen, else
  // the one before the page's cursor (the seq its next record takes).
  function after() {
    if (lastId !== null) {
      const s = seq(lastId);
      return Number.isFinite(s) ? String(s) : '';
    }
    const head = parseInt(body.dataset.cursor || '', 10);
    return head > 0 ? String(head - 1) : '';
  }

  function seq(id) {
    const s = id || '';
    return parseInt(s.slice(s.lastIndexOf(':') + 1), 10);
  }

  function streamURL() {
    const q = new URLSearchParams({ tab });
    // The shell event draws the side panel's selected tabs.
    const sp = new URLSearchParams(location.search);
    for (const k of ['side', 'side2']) if (sp.get(k)) q.set(k, sp.get(k));
    if (!session) return '/events?' + q;
    const a = after();
    if (a !== '') q.set('after', a);
    return '/sessions/' + encodeURIComponent(session) + '/live?' + q;
  }

  function close() {
    clearTimeout(timer);
    waiting = null;
    resetGen++;
    held = [];
    if (resetAbort) {
      resetAbort.abort();
      resetAbort = null;
    }
    if (es) {
      es.close();
      es = null;
    }
  }

  function connect() {
    clearTimeout(timer);
    if (es) return;
    if (navigator.onLine === false) {
      show('offline');
      return;
    }
    opened = false;
    const url = streamURL();
    attempt = { href: new URL(url, location.href).href, start: now() };
    const src = new EventSource(url);
    es = src;
    src.onopen = () => {
      if (es === src) {
        opened = true;
        if (pendingReset) {
          reset();
        } else { show('live'); }
      }
    };
    src.onerror = () => {
      if (es === src) failed();
    };
    for (const name of applied) {
      src.addEventListener(name, (e) => {
        if (es === src) {
          seen(e);
          if (pendingReset) {
            held.push([e.data, name, e.lastEventId]);
          } else { apply(e.data, name === 'shell'); }
        }
      });
    }
    src.addEventListener('reset', (e) => {
      if (es === src) {
        seen(e);
        reset();
      }
    });
    src.addEventListener('park', () => {
      if (es === src) {
        close();
        show('parked');
      }
    });
  }

  // An event with no id (a region) keeps the cursor; a reset's empty id clears it.
  function seen(e) {
    if (session && (e.lastEventId || e.type === 'reset')) lastId = e.lastEventId || '';
    if (!pendingReset) retries = 0;
  }

  function parse(html) {
    return new DOMParser().parseFromString(html, 'text/html').body;
  }

  // failed follows one ended or refused attempt: the plan's next delay, or
  // stalled once spent. The EventSource is closed so it never retries itself.
  function failed() {
    close();
    if (navigator.onLine === false) {
      show('offline');
      return;
    }
    if (retries >= giveUp) {
      show('stalled');
      return;
    }
    const planned = delays[retries];
    retries++;
    show('reconnecting');
    // An unopened stream is refused unless its timing shows otherwise.
    const status = opened ? 0 : refusal(attempt);
    if (status < 0) {
      waiting = { attempt, planned, at: now() };
    }
    timer = setTimeout(connect, status !== 0 ? Math.max(planned, longest) : planned);
  }

  function now() {
    return window.performance && typeof performance.now === 'function' ? performance.now() : Date.now();
  }

  // refused is 1 for a refused (429, 503) stream's timing entry, else 0; with
  // status 0 (Chromium), an answer that never opened is one.
  function refused(e) {
    if (e.responseStatus) return e.responseStatus === 429 || e.responseStatus === 503 ? 1 : 0;
    return e.responseStart > 0 ? 1 : 0;
  }

  // refusal is refused for stream request a, or -1 before its timing reports.
  function refusal(a) {
    if (!window.performance || typeof performance.getEntriesByName !== 'function') return -1;
    const entry = performance.getEntriesByName(a.href, 'resource').filter((e) => e.startTime >= a.start).pop();
    return entry ? refused(entry) : -1;
  }

  // Timing may report after the error: showing no refusal, it cuts the longest
  // delay set to the planned one.
  function observe() {
    if (typeof window.PerformanceObserver !== 'function') return;
    try {
      new PerformanceObserver((list) => {
        for (const e of list.getEntries()) {
          const w = waiting;
          if (!w || e.name !== w.attempt.href || e.startTime < w.attempt.start) continue;
          waiting = null;
          if (refused(e) === 0) {
            clearTimeout(timer);
            timer = setTimeout(connect, Math.max(w.planned - (now() - w.at), 0));
          }
        }
      }).observe({ type: 'resource' });
    } catch (e) {
      // no resource timing: a stream that never opened waits the longest delay
    }
  }

  // dv: a field's stored value. A succeeded data-discard request (a reset)
  // returns the fields it names to theirs.
  const dv = (el) => el.tagName === 'SELECT'
    ? ([...el.options].find((o) => o.defaultSelected) || el.options[0] || el).value : el.defaultValue;
  document.addEventListener('htmx:afterRequest', (e) => {
    const q = e.detail.successful && e.target.dataset.discard;
    if (q) for (const el of document.querySelectorAll(q)) { el.value = dv(el); el.removeAttribute('data-conflict'); }
  });

  // drafts saves unsent edits under root; its result restores one to a replaced
  // field the server kept (or set to the draft: this tab's save), or one
  // data-keep-draft, marked data-conflict while a value it never had is stored.
  function drafts(root) {
    const saved = [];
    for (const el of root.querySelectorAll('textarea, select, input:not([type]), input[type=text], input[type=search], input[type=number]')) {
      if (el.value === dv(el)) continue;
      const key = el.id ? '#' + CSS.escape(el.id) : el.name
        ? (el.form && el.form.id ? '#' + CSS.escape(el.form.id) + ' ' : '') + '[name="' + CSS.escape(el.name) + '"]' : '';
      if (key) saved.push({ key, el, value: el.value, def: dv(el), c: el.hasAttribute('data-conflict'), f: el === document.activeElement,
        start: el.selectionStart, end: el.selectionEnd });
    }
    return () => {
      for (const s of saved) {
        const now = document.querySelector(s.key);
        const d = now && dv(now);
        if (!now || now === s.el || d !== s.def && d !== s.value && !now.hasAttribute('data-keep-draft')) continue;
        now.toggleAttribute('data-conflict', (s.c || d !== s.def) && d !== s.value);
        now.value = s.value;
        if (s.f) {
          now.focus();
          try { now.setSelectionRange(s.start, s.end); } catch (e) {} // no selection
        }
      }
    };
  }

  function apply(html, shell) {
    if (!html) return;
    if (shell) {
      const mark = parse(html).querySelector('[data-shell-epoch]');
      if (mark) ui.dataset.epoch = mark.dataset.shellEpoch;
    }
    if (window.htmx && typeof window.htmx.swap === 'function') {
      const keep = drafts(body);
      window.htmx.swap(body, html, { swapStyle: 'none' });
      keep();
    }
  }

  // reset refetches #main (the stream could not resume), keeping unsent text;
  // frames wait in held. A newer reset or a close aborts it; a failed one is a
  // failed attempt, and the next stream refetches.
  function reset() {
    const src = es;
    const gen = ++resetGen;
    if (resetAbort) resetAbort.abort();
    const ctl = typeof AbortController === 'function' ? new AbortController() : null;
    resetAbort = ctl;
    const current = () => gen === resetGen && es === src;
    pendingReset = true;
    show('reset');
    const main = document.getElementById('main');
    if (!main) {
      pendingReset = false;
      show('live');
      return;
    }
    fetch(location.pathname + location.search, {
      headers: { 'HX-Request': 'true', 'X-Dsh-Tab': tab }, credentials: 'same-origin', cache: 'no-store',
      signal: ctl ? ctl.signal : undefined
    }).then((r) => (r.ok ? r.text() : Promise.reject(new Error('reset: ' + r.status))))
      .then((html) => {
        if (!current()) return false;
        const keep = drafts(main);
        const doc = parse(html);
        const mark = doc.querySelector('template[data-reset-cursor]');
        const cut = mark ? parseInt(mark.dataset.resetCursor, 10) : NaN;
        if (mark) mark.remove();
        main.replaceChildren(...doc.childNodes);
        try {
          if (window.htmx && typeof window.htmx.process === 'function') window.htmx.process(main);
        } finally {
          keep(); // the draft survives a refetch that fails once #main is replaced
        }
        return { cut };
      })
      .then((snap) => {
        if (snap && current() && state === 'reset') {
          // The snapshot has journal frames below its cut, and frames held before
          // one that redraws all they target (a settled tail).
          const done = new Set();
          held.splice(0).reverse().filter(([h, n, id]) => {
            const t = [...parse(h).children].map((e) => e.id);
            if (n === 'session' && seq(id) < snap.cut) {
              t.forEach((x) => done.add(x));
              return false;
            }
            return !(t.length && t.every((x) => x && done.has(x)));
          }).reverse().forEach(([h, n]) => apply(h, n === 'shell'));
          if (Number.isFinite(snap.cut) && !(seq(lastId) >= snap.cut)) {
            body.dataset.cursor = String(snap.cut);
            lastId = null;
          }
          resetAbort = null;
          pendingReset = false;
          retries = 0;
          show('live');
        }
      })
      .catch(() => {
        if (current() && state === 'reset') failed();
      });
  }

  if (retry) {
    retry.addEventListener('click', () => {
      if (state === 'stalled') {
        show('reconnecting');
        connect();
      }
    });
  }
  window.addEventListener('focus', () => {
    if (state === 'parked') {
      retries = 0;
      show('reconnecting');
      connect();
    }
  });
  window.addEventListener('offline', () => {
    if (state !== 'stalled' && state !== 'parked' && state !== 'stopped') {
      close();
      show('offline');
    }
  });
  window.addEventListener('online', () => {
    if (state === 'offline') {
      retries = 0;
      show('reconnecting');
      connect();
    }
  });
  window.addEventListener('pagehide', () => {
    close();
    show('stopped');
  });
  window.addEventListener('pageshow', (e) => {
    if (e.persisted && state === 'stopped') {
      retries = 0;
      show('connecting');
      connect();
    }
  });

  observe();
  show('connecting');
  connect();
})();

// The island loader (C68, DH-D-UICORE-4, F-5): an island keeps its fallback
// (M3-C-4) until shown (a hidden one: at once), then its tag is imported; a
// framed one gets a hidden iframe that says ready, gets init first, then says
// mounted (shown) or failed. A failure retries when next seen.
(() => {
  'use strict';

  if (!window.customElements || !document.querySelectorAll) return;
  const loading = new Map();
  const seen = new WeakSet();
  const frames = new Map();
  const drop = (f) => {
    frames.delete(f);
    f.remove();
  };
  window.addEventListener('message', (e) => {
    const d = e.data;
    if (e.origin !== location.origin || !d) return;
    for (const [f, el] of frames) {
      if (f.contentWindow !== e.source) continue;
      if (d.dsh === 'ready') {
        e.source.postMessage({ dsh: 'init', init: el.dataset.init || '' }, location.origin);
      } else if (d.dsh === 'mounted') {
        frames.delete(f);
        while (el.firstChild !== f) el.firstChild.remove();
        f.hidden = false;
        if (watch) watch.unobserve(el);
      } else if (d.dsh === 'failed') {
        drop(f);
      }
    }
  });
  // show reports whether el needs watching no more.
  const show = (el) => {
    const tag = el.localName;
    if (el.dataset.frame) {
      if (!el.querySelector(':scope > iframe')) {
        const f = document.createElement('iframe');
        f.hidden = true;
        f.title = tag;
        f.src = el.dataset.frame;
        f.onload = () => {
          const d = f.contentDocument;
          if (frames.has(f) && !(d && d.documentElement.dataset.dsh)) drop(f);
        };
        frames.set(f, el);
        el.appendChild(f);
      }
      return false;
    }
    if (customElements.get(tag)) return true;
    if (loading.has(tag)) return false;
    const css = el.dataset.stylesheet;
    if (css && !document.querySelector('link[data-island-style="' + tag + '"]')) {
      const link = document.createElement('link');
      link.rel = 'stylesheet';
      link.href = css;
      link.dataset.islandStyle = tag;
      document.head.appendChild(link);
    }
    loading.set(tag, import(tag).then((m) => {
      if (!customElements.get(tag) && typeof m.default === 'function') customElements.define(tag, m.default);
    }).catch(() => {
      loading.delete(tag);
      seen.delete(el);
    }));
    return false;
  };
  const watch = typeof window.IntersectionObserver === 'function'
    ? new IntersectionObserver((entries) => {
      for (const e of entries) if (e.isIntersecting && show(e.target)) watch.unobserve(e.target);
    })
    : null;
  const scan = (root) => {
    if (!root || !root.querySelectorAll) return;
    const found = Array.from(root.querySelectorAll('[data-island]'));
    if (root.hasAttribute && root.hasAttribute('data-island')) found.push(root);
    for (const el of found) {
      if (!seen.has(el)) {
        seen.add(el);
        if (watch && !el.hidden) {
          watch.observe(el);
        } else { show(el); }
      }
    }
  };
  document.addEventListener('htmx:load', (e) => scan(e.target));
  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', () => scan(document.body));
  } else { scan(document.body); }
})();