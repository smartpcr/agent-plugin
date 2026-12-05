// dsh-notify (C157, DH-D-WEBAPP-4): the "this browser" notification choice.
// The click is the gesture a browser needs before it asks for permission; once
// granted the choice is the dsh-notify cookie, and a test notification shows it
// works. Without the module, or without the Notification API, the choice is
// read-only text.
export default class extends HTMLElement {
  connectedCallback() {
    if (this.wired || !('Notification' in window)) {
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

  // attend is the every-page instance: while dsh-notify is on and permission
  // granted, the one tab holding the dsh-attention lock opens the attention
  // stream and shows each waiting item once, unless a visible tab shows its
  // session; a click opens that session.
  attend(att) {
    const on = () => /(^|;\s*)dsh-notify=on(;|$)/.test(document.cookie) && Notification.permission === 'granted';
    if (!on() || !navigator.locks) {
      return;
    }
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
    const told = () => JSON.parse(localStorage.getItem('dsh-notified') || '[]');
    // A page left keeps nothing: pagehide gives the lock up (a cached page
    // would hold it), and a page restored from the cache asks again.
    const lead = () => {
      const stop = new AbortController();
      addEventListener('pagehide', () => stop.abort(), { once: true });
      navigator.locks.request('dsh-attention', { signal: stop.signal }, () => new Promise((release) => {
        const es = new EventSource(att.dataset.attentionStream);
        this.dataset.leading = '';
        stop.signal.addEventListener('abort', () => {
          es.close();
          delete this.dataset.leading;
          release();
        });
        es.addEventListener('attention', async (e) => {
          const i = new DOMParser().parseFromString(e.data, 'text/html').querySelector('[data-attention]');
          if (i && on() && !told().includes(i.dataset.attention) && !(await seen(i.dataset.session))) {
            localStorage.setItem('dsh-notified', JSON.stringify([...told(), i.dataset.attention].slice(-100)));
            const n = new Notification(i.textContent || 'dsh', { body: i.dataset.body, tag: i.dataset.attention });
            n.onclick = () => {
              window.focus();
              location.assign(page + i.dataset.session);
            };
          }
          this.dataset.heard = (+this.dataset.heard || 0) + 1;
        });
      })).catch(() => {});
    };
    lead();
    addEventListener('pageshow', (e) => e.persisted && lead());
  }
}
