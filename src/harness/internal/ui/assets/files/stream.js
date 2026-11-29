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
  // Retry-After of a refused stream (429, 503) is within host.web's
  // ReconnectWindow, below the plan's longest delay, which is waited instead:
  // EventSource exposes no response header.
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
    const src = new EventSource(url);
    es = src;
    src.onopen = () => {
      if (es === src) {
        opened = true;
        show('live');
      }
    };
    src.onerror = () => {
      if (es === src) {
        failed(url);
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
    retries = 0;
  }

  function parse(html) {
    return new DOMParser().parseFromString(html, 'text/html').body;
  }

  // failed follows one ended or refused attempt: the next delay of the plan, or
  // stalled once the plan is spent. A stream EventSource would retry by itself
  // is closed first, so every request is one this script chose to make.
  function failed(url) {
    close();
    if (navigator.onLine === false) {
      show('offline');
      return;
    }
    if (retries >= giveUp) {
      show('stalled');
      return;
    }
    let wait = delays[retries];
    const status = opened ? 0 : refusal(url);
    if (status === 429 || status === 503) {
      wait = Math.max(wait, longest);
    }
    retries++;
    show('reconnecting');
    timer = setTimeout(connect, wait);
  }

  // refusal is the status a stream request was answered with, where the
  // browser's resource timing reports it; 0 when it does not.
  function refusal(url) {
    if (!window.performance || typeof performance.getEntriesByName !== 'function') {
      return 0;
    }
    const entries = performance.getEntriesByName(new URL(url, location.href).href);
    const last = entries[entries.length - 1];
    return (last && last.responseStatus) || 0;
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
  // The stream stays open; the composer keeps its unsent text.
  function reset() {
    show('reset');
    const main = document.getElementById('main');
    const done = () => {
      if (es && state === 'reset') {
        show(opened ? 'live' : 'connecting');
      }
    };
    if (!main) {
      done();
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
      })
      .catch(() => {})
      .finally(done);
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

  show('connecting');
  connect();
})();
