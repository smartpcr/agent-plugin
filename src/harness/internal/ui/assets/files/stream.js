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
  // A refused stream (429, 503) is retried no sooner than its Retry-After.
  // EventSource exposes no header, so host.web repeats it as Server-Timing
  // retry-after, read from the request's resource timing; until that reports,
  // or where the browser has none, the longest host.web gives is waited.
  const retryMax = Math.max(parseInt(ui.dataset.retryAfterMax || '', 10) || 0, 0);
  const session = body.dataset.session || '';
  const tab = tabId();
  const applied = ['session', 'live', 'interaction', 'shell', 'view', 'notice'];

  let es = null;
  let opened = false;
  let retries = 0;
  let timer = 0;
  let lastId = null;
  let state = '';
  let attempt = null; // { href, start, entry } of the stream last requested
  let waiting = null; // { attempt, planned, at } while a refusal's wait is unknown
  let pendingReset = false; // #main could not be refetched; the next stream retries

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
    attempt = { href: new URL(url, location.href).href, start: now(), entry: null };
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
    const told = opened ? 0 : refusal(attempt);
    if (told < 0) {
      waiting = { attempt, planned, at: now() };
    }
    timer = setTimeout(connect, Math.max(planned, told < 0 ? retryMax : told));
  }

  function now() {
    return window.performance && typeof performance.now === 'function' ? performance.now() : Date.now();
  }

  // refusal is the Retry-After, in ms, of the stream request a (0 when it
  // carried none), or -1 while the browser has not reported one it may carry.
  function refusal(a) {
    let entry = a.entry;
    if (!entry && window.performance && typeof performance.getEntriesByName === 'function') {
      entry = performance.getEntriesByName(a.href, 'resource').filter((e) => e.startTime >= a.start).pop();
    }
    return entry ? toldBy(entry) : -1;
  }

  function toldBy(entry) {
    for (const t of entry.serverTiming || []) {
      if (t.name === 'retry-after') {
        return Math.max(t.duration, 0);
      }
    }
    const status = entry.responseStatus;
    return status === undefined || status === 0 || status === 429 || status === 503 ? -1 : 0;
  }

  // A stream request's timing usually reports after its error: the wait then
  // set, the longest Retry-After, is shortened to the one the response carried.
  function observe() {
    if (typeof window.PerformanceObserver !== 'function') {
      return;
    }
    try {
      new PerformanceObserver((list) => {
        for (const e of list.getEntries()) {
          if (!attempt || e.name !== attempt.href || e.startTime < attempt.start) {
            continue;
          }
          attempt.entry = e;
          const w = waiting;
          const told = w && w.attempt === attempt ? toldBy(e) : -1;
          if (told >= 0) {
            waiting = null;
            clearTimeout(timer);
            timer = setTimeout(connect, Math.max(Math.max(w.planned, told) - (now() - w.at), 0));
          }
        }
      }).observe({ type: 'resource' });
    } catch (e) {
      // no resource timing: refusals wait the longest Retry-After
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
  // The composer keeps its unsent text. A refetch that fails leaves #main stale,
  // so it is never shown live: the stream is dropped and counted as a failed
  // attempt, and the next stream that opens refetches again (stalled once the
  // plan is spent, as for any other failure).
  function reset() {
    const src = es;
    pendingReset = true;
    show('reset');
    const main = document.getElementById('main');
    if (!main) {
      pendingReset = false;
      show('live');
      return;
    }
    fetch(location.pathname + location.search, {
      headers: { 'HX-Request': 'true', 'X-Dsh-Tab': tab }, credentials: 'same-origin', cache: 'no-store'
    }).then((r) => (r.ok ? r.text() : Promise.reject(new Error('reset: ' + r.status))))
      .then((html) => {
        const keep = drafts(main);
        main.replaceChildren(...parse(html).childNodes);
        if (window.htmx && typeof window.htmx.process === 'function') {
          window.htmx.process(main);
        }
        keep();
        if (es === src && state === 'reset') {
          pendingReset = false;
          retries = 0;
          show('live');
        }
      }, () => {
        if (es === src && state === 'reset') {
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
