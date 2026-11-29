// The composer island <dsh-composer> (C77, ui-chat.md §6.1). Its child form is
// the fallback and works without it; the island adds what needs a script: the
// keymap (Enter sends, Shift+Enter breaks the line, as #ui-keys binds them)
// with no key acted on while an input method composes, and the draft saved at
// its revision (PUT composer.draft) after a pause in typing and when the page
// is hidden or left, so unsent text survives a reload.
const SAVE_DELAY = 600;
const RETRY_MAX = 30000;
const DEFAULTS = { Enter: 'composer.submit', 'Shift+Enter': 'composer.newline' };

// chordOf is the canonical chord of a key event (ui/keys chord.go).
function chordOf(e) {
  let k = e.key;
  if (k === ' ') k = 'Space';
  else if (k.length === 1) k = k.toUpperCase();
  const mods = [];
  if (e.ctrlKey) mods.push('Ctrl');
  if (e.altKey) mods.push('Alt');
  if (e.shiftKey) mods.push('Shift');
  if (e.metaKey) mods.push('Meta');
  return mods.concat(k).join('+');
}

// keymap is the composer scope's chords, by chord, from #ui-keys; without a
// table, the defaults.
function keymap() {
  const el = document.getElementById('ui-keys');
  try {
    const m = {};
    for (const c of JSON.parse((el && el.textContent) || '{}').commands || []) {
      if (c.scope === 'composer' && c.chord) m[c.chord] = c.id;
    }
    if (Object.keys(m).length) return m;
  } catch (_) { /* a malformed table: the defaults */ }
  return DEFAULTS;
}

export default class Composer extends HTMLElement {
  connectedCallback() {
    const form = this.querySelector('form.composer-form');
    if (!form || this.form === form) return;
    this.form = form;
    this.text = form.elements.text;
    this.strip = this.querySelector('.composer-strip');
    this.delay = SAVE_DELAY;
    this.dirty = false;
    this.saving = null;
    this.onKey = (e) => this.key(e);
    this.onInput = () => this.changed(SAVE_DELAY);
    this.onSubmit = (e) => this.submit(e);
    this.onHide = () => { if (document.visibilityState === 'hidden') this.save(true); };
    this.onLeave = () => this.save(true);
    this.text.addEventListener('keydown', this.onKey);
    this.text.addEventListener('input', this.onInput);
    form.addEventListener('submit', this.onSubmit);
    document.addEventListener('visibilitychange', this.onHide);
    window.addEventListener('pagehide', this.onLeave);
    this.dataset.ready = 'yes';
  }

  disconnectedCallback() {
    if (!this.form) return;
    clearTimeout(this.timer);
    this.text.removeEventListener('keydown', this.onKey);
    this.text.removeEventListener('input', this.onInput);
    this.form.removeEventListener('submit', this.onSubmit);
    document.removeEventListener('visibilitychange', this.onHide);
    window.removeEventListener('pagehide', this.onLeave);
    this.form = null;
  }

  key(e) {
    if (e.isComposing || e.keyCode === 229) return;
    const cmd = keymap()[chordOf(e)];
    if (cmd === 'composer.submit') {
      e.preventDefault();
      this.form.requestSubmit(this.form.querySelector('[data-command="composer.submit"]'));
    } else if (cmd === 'composer.newline') {
      e.preventDefault();
      const t = this.text;
      t.setRangeText('\n', t.selectionStart, t.selectionEnd, 'end');
      this.changed(SAVE_DELAY);
    }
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
    const body = new URLSearchParams({ _token: f._token.value, text: this.text.value, rev: f.rev.value, requestId: f.requestId.value });
    const done = (async () => {
      const r = await fetch(this.form.dataset.draft, { method: 'PUT', body, keepalive: leaving, credentials: 'same-origin', headers: { Accept: 'application/json' } });
      if (r.ok) {
        const d = await r.json();
        this.set(d.rev, d.requestId);
        this.say('');
        this.delay = SAVE_DELAY;
        return;
      }
      if (r.status !== 409) throw new Error('draft save: ' + r.status);
      // Another tab saved, or the draft was sent: show what is stored and take
      // its revision, so the next edit here saves over it ("keep mine").
      const p = await r.json();
      this.say('stale', p.detail || '');
      await this.refresh();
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
