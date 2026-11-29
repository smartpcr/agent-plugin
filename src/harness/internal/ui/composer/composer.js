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
    this.onInput = () => { this.keep(); this.changed(SAVE_DELAY); };
    this.onSubmit = (e) => this.submit(e);
    this.onHide = () => { if (document.visibilityState === 'hidden') this.save(true); };
    this.onLeave = () => this.save(true);
    this.text.addEventListener('input', this.onInput);
    form.addEventListener('submit', this.onSubmit);
    document.addEventListener('visibilitychange', this.onHide);
    window.addEventListener('pagehide', this.onLeave);
    this.restore();
    this.dataset.ready = 'yes';
  }

  disconnectedCallback() {
    if (!this.form) return;
    clearTimeout(this.timer);
    this.text.removeEventListener('input', this.onInput);
    this.form.removeEventListener('submit', this.onSubmit);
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

  // submit lets a save in flight land first, so the form posts the revision
  // that save stored and the host clears exactly what was sent.
  submit(e) {
    clearTimeout(this.timer);
    this.dirty = false;
    if (this.saving) {
      e.preventDefault();
      const by = e.submitter;
      this.saving.finally(() => this.form && this.form.requestSubmit(by));
    }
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
    if (this.saving) {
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
    const r = await fetch(this.form.dataset.view, { credentials: 'same-origin' });
    if (!r.ok) throw new Error('composer view: ' + r.status);
    const doc = new DOMParser().parseFromString(await r.text(), 'text/html');
    const g = doc.querySelector('form.composer-form');
    if (g && this.form) this.set(g.elements.rev.value, g.elements.requestId.value);
  }
}