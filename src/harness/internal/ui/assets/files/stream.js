// The dsh stream script (ui/assets, C68; architecture.md F5, §5.4).
//
// It opens the page's one stream on EventSource -- /sessions/{sid}/live for a
// page that shows a session, /events for any other -- applies each event's
// out-of-band fragments through htmx, and shows the connection in #ui-state as
// one of eight states: connecting, live, reconnecting, stalled, parked, reset,
// offline, stopped.
//
// It holds no schedule of its own: the delay before each reconnect and how many
// it makes are the shell's data-reconnect-delays and data-reconnect-give-up,
// computed in Go (assets.ReconnectPlan). Once they are spent the state is
// stalled and nothing is requested until "try again", which makes exactly one
// attempt. The plan counts consecutive attempts that delivered no event; the
// first event of a stream starts it over. No code is made from strings, no HTML
// is written as a string, and there is no build step (NG-M3-1).
(() => {
  'use strict';

  // htmx swaps no 4xx or 5xx answer. One host.web retargeted (a refused form's
  // notice, sent into #notices) is swapped, so the refusal is shown.
  document.addEventListener('htmx:beforeSwap', (e) => {
    const d = e.detail;
    if (d.isError && d.xhr && d.xhr.getResponseHeader('HX-Retarget')) {
      d.shouldSwap = true;
    }
  });

  const ui = document.getElementById('ui-state');
  if (!ui || typeof window.EventSource !== 'function') {
    return;
  }
  const body = document.body;
  const retry = ui.querySelector('[data-ui-retry]');
  const delays = (ui.dataset.reconnectDelays || '').split(/\s+/).filter(Boolean).map(Number)
    .filter((n) => Number.isFinite(n) && n >= 0);
  const declared = parseInt(ui.dataset.reconnectGiveUp || '', 10);
  const giveUp = Number.isFinite(declared) && declared >= 0 ? Math.min(declared, delays.length) : delays.length;
  // A refused stream (429, 503) waits the plan's longest delay, which covers any
  // Retry-After host.web gives a stream (operator decision retry-after-eventsource):
  // EventSource exposes no status or header, so a refusal is read from the
  // request's resource timing (refused, below).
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

  function tabId() {
    try {
      return JSON.parse(body.getAttribute('hx-headers') || '{}')['X-Dsh-Tab'] || '';
    } catch (e) {
      return '';
    }
  }

  function show(s) {
    state = s;
    ui.dataset.state = s;
    ui.hidden = false;
    for (const el of ui.querySelectorAll('[data-ui-state]')) {
      el.hidden = el.dataset.uiState !== s;
    }
    if (retry) {
      retry.hidden = s !== 'stalled';
    }
  }

  // after is the last seq this page has: that of the last event id seen, else
  // the one before the page's cursor (the seq its next record takes).
  function after() {
    if (lastId !== null) {
      const i = lastId.lastIndexOf(':');
      return i >= 0 ? lastId.slice(i + 1) : '';
    }
    const head = parseInt(body.dataset.cursor || '', 10);
    return head > 0 ? String(head - 1) : '';
  }

  function streamURL() {
    const q = new URLSearchParams({ tab });
    // The shell event draws the keyed aside for the page's side tab.
    const side = new URLSearchParams(location.search).get('side');
    if (side) {
      q.set('side', side);
    }
    if (!session) {
      return '/events?' + q;
    }
    const a = after();
    if (a !== '') {
      q.set('after', a);
    }
    return '/sessions/' + encodeURIComponent(session) + '/live?' + q;
  }

  function close() {
    clearTimeout(timer);
    waiting = null;
    resetGen++;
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
    if (es) {
      return;
    }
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
        } else {
          show('live');
        }
      }
    };
    src.onerror = () => {
      if (es === src) {
        failed();
      }
    };
    for (const name of applied) {
      src.addEventListener(name, (e) => {
        if (es === src) {
          seen(e);
          apply(e.data, name === 'shell');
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

  function seen(e) {
    if (session) {
      lastId = e.lastEventId || '';
    }
    if (!pendingReset) {
      retries = 0;
    }
  }

  function parse(html) {
    return new DOMParser().parseFromString(html, 'text/html').body;
  }

  // failed follows one ended or refused attempt: the next delay of the plan, or
  // stalled once the plan is spent. A stream EventSource would retry by itself
  // is closed first, so every request is one this script chose to make.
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
    // A stream that never opened is taken as refused unless its timing shows it
    // was not: an unknown status waits the longest delay, which the timing,
    // once reported, may only shorten to the planned one.
    const status = opened ? 0 : refusal(attempt);
    if (status < 0) {
      waiting = { attempt, planned, at: now() };
    }
    timer = setTimeout(connect, status !== 0 ? Math.max(planned, longest) : planned);
  }

  function now() {
    return window.performance && typeof performance.now === 'function' ? performance.now() : Date.now();
  }

  // refused is 1 when the timing entry e is of a refused stream request, else 0.
  // Where the browser gives the status it is a 429 or 503; Chromium reports 0
  // for a request EventSource failed, and there one that the server answered
  // (responseStart) without the stream opening is taken as refused, while a
  // network failure has no response.
  function refused(e) {
    if (e.responseStatus) {
      return e.responseStatus === 429 || e.responseStatus === 503 ? 1 : 0;
    }
    return e.responseStart > 0 ? 1 : 0;
  }

  // refusal is refused for the stream request a, or -1 while the browser has
  // not reported its timing.
  function refusal(a) {
    if (!window.performance || typeof performance.getEntriesByName !== 'function') {
      return -1;
    }
    const entry = performance.getEntriesByName(a.href, 'resource').filter((e) => e.startTime >= a.start).pop();
    return entry ? refused(entry) : -1;
  }

  // A stream request's timing may report after its error: one that shows no
  // refusal shortens the longest delay already set to the planned one.
  function observe() {
    if (typeof window.PerformanceObserver !== 'function') {
      return;
    }
    try {
      new PerformanceObserver((list) => {
        for (const e of list.getEntries()) {
          const w = waiting;
          if (!w || e.name !== w.attempt.href || e.startTime < w.attempt.start) {
            continue;
          }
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

  // drafts remembers the unsent text of every field under root; the function it
  // returns puts that text back into a field a swap replaced, unless the server
  // changed the field's stored value (a sent draft is cleared on purpose).
  function drafts(root) {
    const saved = [];
    for (const el of root.querySelectorAll('textarea, input:not([type]), input[type=text], input[type=search]')) {
      if (el.value === el.defaultValue) {
        continue;
      }
      let key = '';
      if (el.id) {
        key = '#' + CSS.escape(el.id);
      } else if (el.name) {
        key = (el.form && el.form.id ? '#' + CSS.escape(el.form.id) + ' ' : '') + '[name="' + CSS.escape(el.name) + '"]';
      }
      if (key) {
        saved.push({ key, el, value: el.value, def: el.defaultValue, focused: el === document.activeElement,
          start: el.selectionStart, end: el.selectionEnd });
      }
    }
    return () => {
      for (const s of saved) {
        const now = document.querySelector(s.key);
        if (!now || now === s.el || now.defaultValue !== s.def) {
          continue;
        }
        now.value = s.value;
        if (s.focused) {
          now.focus();
          try {
            now.setSelectionRange(s.start, s.end);
          } catch (e) {
            // a field without a selection
          }
        }
      }
    };
  }

  function apply(html, shell) {
    if (!html) {
      return;
    }
    if (shell) {
      const mark = parse(html).querySelector('[data-shell-epoch]');
      if (mark) {
        ui.dataset.epoch = mark.dataset.shellEpoch;
      }
    }
    if (window.htmx && typeof window.htmx.swap === 'function') {
      const keep = drafts(body);
      window.htmx.swap(body, html, { swapStyle: 'none' });
      keep();
    }
  }

  // reset refetches #main: the stream could not resume from this page's cursor.
  // The composer keeps its unsent text. Only the latest reset of the open stream
  // may touch #main: a newer reset or a closed stream aborts the fetch, and an
  // answer that still arrives is dropped before any change. A refetch that fails,
  // in the network or while applied, leaves #main stale, so it is never shown
  // live: the stream is dropped and counted as a failed attempt, and the next
  // stream that opens refetches again (stalled once the plan is spent).
  function reset() {
    const src = es;
    const gen = ++resetGen;
    if (resetAbort) {
      resetAbort.abort();
    }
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
        if (!current()) {
          return false;
        }
        const keep = drafts(main);
        main.replaceChildren(...parse(html).childNodes);
        try {
          if (window.htmx && typeof window.htmx.process === 'function') {
            window.htmx.process(main);
          }
        } finally {
          keep(); // the draft survives a refetch that fails once #main is replaced
        }
        return true;
      })
      .then((applied) => {
        if (applied && current() && state === 'reset') {
          resetAbort = null;
          pendingReset = false;
          retries = 0;
          show('live');
        }
      })
      .catch(() => {
        if (current() && state === 'reset') {
          failed();
        }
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
// (M3-C-4) until shown, then its tag is imported (import map, sha384); a framed
// one gets a hidden iframe that says ready, gets init first, then says mounted
// (shown) or failed. A failure is retried when the island is next seen.
(() => {
  'use strict';

  if (!window.customElements || !document.querySelectorAll) {
    return;
  }
  const loading = new Map();
  const seen = new WeakSet();
  const frames = new Map();
  const drop = (f) => {
    frames.delete(f);
    f.remove();
  };
  window.addEventListener('message', (e) => {
    const d = e.data;
    if (e.origin !== location.origin || !d) {
      return;
    }
    for (const [f, el] of frames) {
      if (f.contentWindow !== e.source) {
        continue;
      }
      if (d.dsh === 'ready') {
        e.source.postMessage({ dsh: 'init', init: el.dataset.init || '' }, location.origin);
      } else if (d.dsh === 'mounted') {
        frames.delete(f);
        while (el.firstChild !== f) {
          el.firstChild.remove();
        }
        f.hidden = false;
        if (watch) {
          watch.unobserve(el);
        }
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
          if (frames.has(f) && !(d && d.documentElement.dataset.dsh)) {
            drop(f);
          }
        };
        frames.set(f, el);
        el.appendChild(f);
      }
      return false;
    }
    if (customElements.get(tag)) {
      return true;
    }
    if (loading.has(tag)) {
      return false;
    }
    const css = el.dataset.stylesheet;
    if (css && !document.querySelector('link[data-island-style="' + tag + '"]')) {
      const link = document.createElement('link');
      link.rel = 'stylesheet';
      link.href = css;
      link.dataset.islandStyle = tag;
      document.head.appendChild(link);
    }
    loading.set(tag, import(tag).then((m) => {
      if (!customElements.get(tag) && typeof m.default === 'function') {
        customElements.define(tag, m.default);
      }
    }).catch(() => {
      loading.delete(tag);
      seen.delete(el);
    }));
    return false;
  };
  const watch = typeof window.IntersectionObserver === 'function'
    ? new IntersectionObserver((entries) => {
      for (const e of entries) {
        if (e.isIntersecting && show(e.target)) {
          watch.unobserve(e.target);
        }
      }
    })
    : null;
  const scan = (root) => {
    if (!root || !root.querySelectorAll) {
      return;
    }
    const found = Array.from(root.querySelectorAll('[data-island]'));
    if (root.hasAttribute && root.hasAttribute('data-island')) {
      found.push(root);
    }
    for (const el of found) {
      if (!seen.has(el)) {
        seen.add(el);
        if (watch) {
          watch.observe(el);
        } else {
          show(el);
        }
      }
    }
  };
  document.addEventListener('htmx:load', (e) => scan(e.target));
  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', () => scan(document.body));
  } else {
    scan(document.body);
  }
})();