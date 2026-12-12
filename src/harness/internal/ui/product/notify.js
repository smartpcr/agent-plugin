// dsh-notify (C157, DH-D-WEBAPP-4): the "this browser" notification choice.
// The click is the gesture a browser needs before it asks for permission; once
// granted the choice is the dsh-notify cookie, and a test notification shows it
// works. Without the module, or without the Notification API, the choice is
// read-only text.
export default class extends HTMLElement {
  connectedCallback() {
    if (this.wired || !('Notification' in window)) {
      if (this.lead) {
        this.lead();
      }
      return;
    }
    this.wired = true;
    const att = this.querySelector('[data-attention-stream]');
    if (att) {
      this.attend(att);
      return;
    }
    const toggle = this.querySelector('[data-notify-toggle]');
    const test = this.querySelector('[data-notify-test]');
    const state = this.querySelector('[data-notify]');
    const isOn = () => state && state.dataset.notify === 'on';
    const send = () => {
      if (Notification.permission === 'granted') {
        new Notification(test ? test.dataset.title : 'dsh');
      }
    };
    const reload = () => {
      const card = this.closest('#this-browser');
      if (card && window.htmx && card.dataset.src) {
        window.htmx.ajax('GET', card.dataset.src, { target: card, swap: 'outerHTML' });
      }
    };
    if (toggle) {
      toggle.hidden = false;
      toggle.addEventListener('click', async () => {
        if (isOn()) {
          document.cookie = 'dsh-notify=; max-age=0; samesite=strict';
          reload();
          return;
        }
        if ((await Notification.requestPermission()) !== 'granted') {
          return;
        }
        document.cookie = 'dsh-notify=on; max-age=31536000; samesite=strict';
        send();
        reload();
      });
    }
    if (test && isOn()) {
      test.hidden = false;
      test.addEventListener('click', send);
    }
  }

  // attend is the every-page instance. The one tab holding the dsh-attention
  // lock opens the attention stream whatever the choice, so turning
  // notifications on takes effect at once in every open page: each event is
  // shown, once, while dsh-notify is on and permission granted, unless a
  // visible tab shows its session; a click opens that session. Every tab's
  // title carries a marker while an approval or a question waits.
  attend(att) {
    if (!navigator.locks) {
      return;
    }
    const on = () => /(^|;\s*)dsh-notify=on(;|$)/.test(document.cookie) && Notification.permission === 'granted';
    const page = att.dataset.sessions;
    const shows = (sid) => document.visibilityState === 'visible' && location.pathname === page + sid;
    const bc = 'BroadcastChannel' in window ? new BroadcastChannel('dsh-notify') : null;
    if (bc) {
      bc.onmessage = (m) => m.data.ask && shows(m.data.ask) && bc.postMessage({ seen: m.data.ask });
    }
    const seen = (sid) => new Promise((done) => {
      if (shows(sid) || !bc) {
        done(shows(sid));
        return;
      }
      const h = (m) => m.data.seen === sid && end(true);
      const end = (v) => { clearTimeout(t); bc.removeEventListener('message', h); done(v); };
      const t = setTimeout(() => end(false), 250);
      bc.addEventListener('message', h);
      bc.postMessage({ ask: sid });
    });
    const list = (k) => JSON.parse(localStorage.getItem(k) || '[]');
    // The marker: the waiting ids are shared through localStorage, whose
    // storage event redraws the other tabs; the page's own title is kept.
    const mark = () => {
      const base = document.title.replace(/^\u25CF /, '');
      const want = (list('dsh-waiting').length ? '\u25CF ' : '') + base;
      if (document.title !== want) {
        document.title = want;
      }
    };
    const wait = (ids) => {
      localStorage.setItem('dsh-waiting', JSON.stringify(ids));
      mark();
    };
    addEventListener('storage', (e) => e.key === 'dsh-waiting' && mark());
    const title = document.querySelector('title');
    if (title) {
      new MutationObserver(mark).observe(title, { childList: true, characterData: true, subtree: true });
    }
    mark();
    // A page left keeps nothing: pagehide gives the lock up (a cached page
    // would hold it), and a page restored from the cache asks again. So does
    // an element a swap removes: detached, it would hold the lock (and its
    // stream) while the element drawn in its place waits behind it.
    const lead = () => {
      if (this.stop && !this.stop.signal.aborted) {
        return;
      }
      const stop = new AbortController();
      this.stop = stop;
      addEventListener('pagehide', () => stop.abort(), { once: true });
      // A lock granted after the abort (a swap or pagehide raced the grant)
      // is given straight back.
      navigator.locks.request('dsh-attention', { signal: stop.signal }, () => stop.signal.aborted || new Promise((release) => {
        const es = new EventSource(att.dataset.attentionStream);
        this.dataset.leading = '';
        stop.signal.addEventListener('abort', () => {
          es.close();
          delete this.dataset.leading;
          release();
        });
        // Each (re)connection tells every waiting item again.
        es.addEventListener('open', () => wait([]));
        es.addEventListener('attention', async (e) => {
          const i = new DOMParser().parseFromString(e.data, 'text/html').querySelector('[data-attention]');
          this.dataset.heard = (+this.dataset.heard || 0) + 1;
          if (!i) {
            return;
          }
          const id = i.dataset.attention;
          const rest = list('dsh-waiting').filter((w) => w !== id);
          if ('settled' in i.dataset) {
            wait(rest);
            return;
          }
          if (i.dataset.kind !== 'turn') {
            wait([...rest, id]);
          }
          // The id is claimed before the visibility question is awaited, so
          // the same item delivered again meanwhile (a reconnection) finds it
          // told; an item a visible tab shows counts as told.
          if (!on() || list('dsh-notified').includes(id)) {
            return;
          }
          localStorage.setItem('dsh-notified', JSON.stringify([...list('dsh-notified'), id].slice(-100)));
          if (!(await seen(i.dataset.session))) {
            const n = new Notification(i.textContent || 'dsh', { body: i.dataset.body, tag: id });
            n.onclick = () => {
              window.focus();
              location.assign(page + i.dataset.session);
            };
          }
        });
      })).catch(() => {});
    };
    // Only an element still connected once the task's work is done asks: a
    // swap draws an instance it removes again within the same task (htmx's
    // hx-preserve keeps the old one), and a request aborted that soon after
    // it was made can stay queued in the browser (Chrome), a waiter no
    // element owns that the holder's lock is never free of.
    this.lead = () => queueMicrotask(() => this.isConnected && lead());
    this.lead();
    addEventListener('pageshow', (e) => e.persisted && this.isConnected && lead());
  }

  // A move (htmx keeping the every-page instance across a swap) keeps the
  // element as it is: its lock and stream are not given up.
  connectedMoveCallback() {}

  // Without moveBefore htmx keeps the instance by taking it out and putting it
  // back within the same swap; only an element still detached once that task's
  // work is done was removed, and gives its lock and stream up.
  disconnectedCallback() {
    queueMicrotask(() => {
      if (!this.isConnected && this.stop) {
        this.stop.abort();
      }
    });
  }
}