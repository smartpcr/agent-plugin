// The composer island <dsh-composer> (C77, ui-chat.md §6.1). Its child form is
// the fallback and works without it; keys are ui.keys' (keys.js performs the
// composer's commands on the form's data-command elements). The island owns the
// draft: it saves the text at its revision (PUT composer.draft) after a pause
// in typing and when the page is hidden or left, and keeps the latest edit in
// this browser (localStorage) until the host has it, so an edit made while a
// save was in flight, or left unsaved by a reload, is restored and saved when
// the composer next appears.
const SAVE_DELAY = 600;
const RETRY_MAX = 30000;

export default class Composer extends HTMLElement {
  connectedCallback() {
    const form = this.querySelector('form.composer-form');
    if (!form || this.form === form) return;
    this.form = form;
    this.text = form.elements.text;
    this.strip = this.querySelector('.composer-strip');
    this.local = 'dsh.composer:' + form.dataset.draft;
    this.delay = SAVE_DELAY;
    this.dirty = false;
    this.saving = null;
    this.inflight = null;
    this.ghost = null;
    // stored is the text the host holds, so a 409 over it alone (an upload
    // listed on the draft since) is no other tab's edit.
    this.stored = this.text.value;
    this.syncing = null;
    // unsynced: an upload moved the draft and no read of its revision has
    // succeeded since, so Send waits (a send at the old revision would leave
    // the sent text in the draft).
    this.unsynced = false;
    this.syncDelay = SAVE_DELAY;
    this.onInput = () => { this.keep(); this.changed(SAVE_DELAY); };
    this.onSubmit = (e) => this.submit(e);
    this.onBusy = (e) => this.hold(e.detail.busy);
    this.onHide = () => { if (document.visibilityState === 'hidden') this.save(true); };
    this.onLeave = () => this.save(true);
    this.text.addEventListener('input', this.onInput);
    this.addEventListener('submit', this.onSubmit);
    this.addEventListener('dsh:upload-busy', this.onBusy);
    document.addEventListener('visibilitychange', this.onHide);
    window.addEventListener('pagehide', this.onLeave);
    this.restore();
    this.dataset.ready = 'yes';
  }

  disconnectedCallback() {
    if (!this.form) return;
    clearTimeout(this.timer);
    clearTimeout(this.syncTimer);
    this.text.removeEventListener('input', this.onInput);
    this.removeEventListener('submit', this.onSubmit);
    this.removeEventListener('dsh:upload-busy', this.onBusy);
    document.removeEventListener('visibilitychange', this.onHide);
    window.removeEventListener('pagehide', this.onLeave);
    this.form = null;
  }

  // keep records the latest edit: the text, the host revision it was made
  // over, and the text of a save still in flight from that revision.
  keep() {
    const f = this.form.elements;
    this.write({ id: f.requestId.value, rev: Number(f.rev.value), text: this.text.value, pending: this.inflight });
  }

  write(rec) {
    try {
      if (rec) localStorage.setItem(this.local, JSON.stringify(rec));
      else localStorage.removeItem(this.local);
    } catch (_) { /* no storage: the host's draft alone */ }
  }

  read() {
    try {
      return JSON.parse(localStorage.getItem(this.local) || 'null');
    } catch (_) {
      return null;
    }
  }

  // restore puts back an edit the host did not get before the page went away.
  // It is saved over the revision it was made on, or over the next one when
  // that is the in-flight save landing; any other write since, another tab's,
  // makes the save a 409 that shows it.
  restore() {
    const rec = this.read();
    const f = this.form.elements;
    if (!rec || rec.id !== f.requestId.value || rec.text === this.text.value) {
      this.write(null);
      return;
    }
    const host = Number(f.rev.value);
    const landed = rec.pending !== null && host === rec.rev + 1 && this.text.value === rec.pending;
    this.ghost = rec.pending;
    this.text.value = rec.text;
    this.set(landed ? host : rec.rev);
    this.dirty = true;
    this.save(false);
  }

  // submit posts a form of the island itself (an hx-post form is htmx's): fetch
  // keeps the island's draft and attachments in the page rather than navigating. The
  // host's answer is then shown as the post would show it: its 303 followed, any
  // other success redrawn in place, a refusal drawn as the page. The message form waits for a save in flight, so
  // it posts the revision that save stored and the host clears exactly what was
  // sent.
  submit(e) {
    const form = e.target;
    // A submit <dsh-upload> took (its form's files) is not the island's.
    if (e.defaultPrevented || !(form instanceof HTMLFormElement) || form.method !== 'post' || form.hasAttribute('hx-post')) return;
    e.preventDefault();
    if (this.sending || (form === this.form && this.uploading)) return;
    // Sent: no longer ready for input until the page the answer leads to is.
    delete this.dataset.ready;
    const by = e.submitter;
    const own = form === this.form;
    if (own) {
      clearTimeout(this.timer);
      this.dirty = false;
    }
    this.sending = (async () => {
      if (own && this.saving) await this.saving.catch(() => {});
      if (own && this.unsynced && !this.syncing) this.sync();
      if (own && this.syncing) await this.syncing.catch(() => {});
      if (own && this.unsynced) {
        // The revision is still unknown: nothing is sent, the text stays.
        this.say('unsynced');
        this.dataset.ready = 'yes';
        return;
      }
      let r;
      try {
        r = await fetch(form.action, { method: 'POST', body: new FormData(form, by), credentials: 'same-origin' });
      } catch (_) {
        // No answer: leave it to the browser, as without the island.
        form.submit();
        return;
      }
      if (r.ok) {
        // Only a followed redirect names a page; a plain 200 (an upload's
        // JSON) is redrawn from the page we are on, so it shows the change.
        if (r.redirected) location.assign(r.url);
        else location.reload();
        return;
      }
      const doc = new DOMParser().parseFromString(await r.text(), 'text/html');
      document.replaceChild(document.adoptNode(doc.documentElement), document.documentElement);
    })().finally(() => { this.sending = null; });
  }

  // hold keeps Send from posting while <dsh-upload> still has files to send,
  // so the message goes with every attachment it shows.
  hold(busy) {
    this.uploading = busy;
    if (!busy && this.form) this.sync();
    this.release();
  }

  release() {
    const send = this.form && this.form.querySelector('#composer-send');
    if (send) send.disabled = !!(this.uploading || this.unsynced);
  }

  // sync takes the revision each upload listed itself on the draft at, so the
  // next save and Send go over it. A read and a save never overlap: this one
  // waits for the sync and save before it, and save waits for it, so a late
  // answer never puts back a revision a later save moved past. A failed read
  // is said in the strip and retried with a growing pause; Send waits.
  sync() {
    clearTimeout(this.syncTimer);
    const prev = this.syncing;
    this.unsynced = true;
    const p = (async () => {
      if (prev) await prev.catch(() => {});
      while (this.saving) await this.saving.catch(() => {});
      await this.refresh();
    })();
    this.syncing = p;
    p.then(() => {
      if (this.syncing !== p) return;
      this.unsynced = false;
      this.syncDelay = SAVE_DELAY;
      if (this.strip && this.strip.textContent === (this.strip.dataset.unsynced || '')) this.say('');
    }, () => {
      if (this.syncing !== p || !this.form) return;
      this.say('unsynced');
      this.syncDelay = Math.min(this.syncDelay * 2, RETRY_MAX);
      this.syncTimer = setTimeout(() => this.sync(), this.syncDelay);
    }).finally(() => {
      if (this.syncing === p) this.syncing = null;
      if (!this.form) return;
      this.release();
      if (this.dirty && !this.saving) this.changed(SAVE_DELAY);
    });
  }

  changed(delay) {
    this.dirty = true;
    clearTimeout(this.timer);
    this.timer = setTimeout(() => this.save(false), delay);
  }

  say(key, extra) {
    if (this.strip) this.strip.textContent = key ? (this.strip.dataset[key] || '') + (extra || '') : '';
  }

  // set takes the revision and request id of the draft the host stored.
  set(rev, requestId) {
    const f = this.form.elements;
    f.rev.value = rev;
    this.form.dataset.rev = rev;
    if (requestId) f.requestId.value = requestId;
  }

  async save(leaving) {
    clearTimeout(this.timer);
    if (!this.dirty || !this.form) return;
    if (this.saving || this.syncing) {
      // Saved once the one out ends (an unsent edit is kept in this browser).
      if (!leaving) this.changed(SAVE_DELAY);
      return;
    }
    this.dirty = false;
    const f = this.form.elements;
    const text = this.text.value;
    const base = Number(f.rev.value);
    let lost = false;
    this.inflight = text;
    this.keep();
    const body = new URLSearchParams({ _token: f._token.value, text, rev: f.rev.value, requestId: f.requestId.value });
    const done = (async () => {
      const r = await fetch(this.form.dataset.draft, { method: 'PUT', body, keepalive: leaving, credentials: 'same-origin', headers: { Accept: 'application/json' } });
      if (r.ok) {
        const d = await r.json();
        this.ghost = null;
        this.stored = text;
        this.set(d.rev, d.requestId);
        this.say('');
        this.delay = SAVE_DELAY;
        return;
      }
      if (r.status !== 409) throw new Error('draft save: ' + r.status);
      const p = await r.json();
      await this.refresh();
      if (this.ghost !== null && (p.detail || '') === this.ghost) {
        // The stored text is this browser's own earlier save, landed after the
        // page that sent it went away: save the latest edit over it.
        this.ghost = null;
        this.dirty = true;
        return;
      }
      if ((p.detail || '') === this.stored) {
        // Only the attachments moved (an upload landed between): save again
        // over the revision just read.
        this.dirty = true;
        return;
      }
      // Another tab saved, or the draft was sent: show what is stored and take
      // its revision, so the next edit here saves over it ("keep mine").
      lost = true;
      this.say('stale', p.detail || '');
    })();
    this.saving = done;
    try {
      await done;
    } catch (_) {
      this.say('unsaved');
      this.dirty = true;
      this.delay = Math.min(this.delay * 2, RETRY_MAX);
    } finally {
      this.saving = null;
      this.inflight = null;
      if (lost) {
        // Kept here at the revision it lost to, so a reload shows the conflict again.
        this.write({ id: f.requestId.value, rev: base, text: this.text.value, pending: null });
      } else if (this.form) {
        if (this.text.value === text && !this.dirty) this.write(null);
        else this.keep();
      }
      if (this.dirty && !leaving) this.changed(this.delay);
    }
  }

  // refresh reads the host's draft revision and request id from composer.view.
  async refresh() {
    const r = await fetch(this.form.dataset.view, { credentials: 'same-origin', cache: 'no-store' });
    if (!r.ok) throw new Error('composer view: ' + r.status);
    const doc = new DOMParser().parseFromString(await r.text(), 'text/html');
    const g = doc.querySelector('form.composer-form');
    if (g && this.form) this.set(g.elements.rev.value, g.elements.requestId.value);
  }
}