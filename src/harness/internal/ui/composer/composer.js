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
    this.onInsertText = (e) => this.insertText(e);
    this.onHide = () => { if (document.visibilityState === 'hidden') this.save(true); };
    this.onLeave = () => this.save(true);
    this.text.addEventListener('input', this.onInput);
    this.addEventListener('submit', this.onSubmit);
    this.addEventListener('dsh:upload-busy', this.onBusy);
    this.addEventListener('dsh:insert-text', this.onInsertText);
    document.addEventListener('visibilitychange', this.onHide);
    window.addEventListener('pagehide', this.onLeave);
    this.restore();
    // Ready once the editor is laid over the textarea, or the page has none:
    // laying it moves Send, so a click aimed before it would land elsewhere.
    this.mount(form).finally(() => {
      if (this.form === form && !this.sending) this.dataset.ready = 'yes';
    });
  }

  // mount lays the Lexical editor (DH-ADR-21) over the form's textarea, which
  // stays the form's field: every edit is mirrored into it (and its input
  // event saves the draft as before), and text typed into it, or a line break
  // ui.keys puts there, is drawn back as the editor's. Without the vendored
  // modules in the page's import map the textarea is the composer.
  async mount(form) {
    let lib;
    try {
      lib = await Promise.all([import('lexical'), import('@lexical/plain-text'), import('@lexical/history')]);
    } catch (_) {
      return;
    }
    if (this.form !== form || this.editor) return;
    this.editor = new Editor(this, lib);
  }

  disconnectedCallback() {
    if (!this.form) return;
    clearTimeout(this.timer);
    clearTimeout(this.syncTimer);
    this.text.removeEventListener('input', this.onInput);
    this.removeEventListener('submit', this.onSubmit);
    this.removeEventListener('dsh:upload-busy', this.onBusy);
    this.removeEventListener('dsh:insert-text', this.onInsertText);
    document.removeEventListener('visibilitychange', this.onHide);
    window.removeEventListener('pagehide', this.onLeave);
    if (this.editor) this.editor.close();
    this.editor = null;
    this.form = null;
  }

  // insertText takes a dsh:insert-text event (ui-chat.md §6.1, P-35): its
  // detail.text goes in at the caret as one undo step, and preventDefault tells
  // the sender the composer took it. The edit saves the draft as typing does.
  insertText(e) {
    const text = e.detail && e.detail.text;
    if (typeof text !== 'string' || text === '' || !this.form) return;
    e.preventDefault();
    if (this.editor) {
      this.editor.insertText(text);
      return;
    }
    const t = this.text;
    t.focus();
    if (t.offsetParent === null || !document.execCommand('insertText', false, text)) {
      t.setRangeText(text, t.selectionStart, t.selectionEnd, 'end');
      t.dispatchEvent(new Event('input', { bubbles: true }));
    }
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
    // The key that submitted, read now: the post below may wait for a save.
    const keys = window.dshKeys;
    const shortcut = keys && typeof keys.shortcut === 'function' ? keys.shortcut() : '';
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
      // Chips taken out since the last save go with the message as detached,
      // so a Send before the autosave does not carry them. The field is the
      // form's own, so the browser's post below (no fetch answer) says it too.
      const gone = own && this.editor ? this.editor.gone(this.text.value) : [];
      let field = form.querySelector('input[name="detach"]');
      if (gone.length && !field) {
        field = document.createElement('input');
        field.type = 'hidden';
        field.name = 'detach';
        form.append(field);
      }
      if (field) field.value = gone.map((li) => li.dataset.ref).join(' ');
      const body = new FormData(form, by);
      try {
        const headers = shortcut ? { 'X-Dsh-Shortcut': shortcut } : {};
        r = await fetch(form.action, { method: 'POST', body, headers, credentials: 'same-origin' });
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
    const gone = this.editor ? this.editor.gone(text) : [];
    if (gone.length) body.set('detach', gone.map((li) => li.dataset.ref).join(' '));
    const done = (async () => {
      const r = await fetch(this.form.dataset.draft, { method: 'PUT', body, keepalive: leaving, credentials: 'same-origin', headers: { Accept: 'application/json' } });
      if (r.ok) {
        const d = await r.json();
        for (const li of gone) li.remove();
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
// A chip is a reference in the text (ui-chat.md §1, DH-ADR-21): a file
// "@path", a session "@[label](dsh-session:id)", an attachment
// "[name](dsh-attachment:ref)" or a picked command "/name". It is one token:
// the caret steps over it, Backspace takes it whole, and its text is what the
// message carries.
const CHIP = /@?\[[^\]\n]*\]\(dsh-(?:session|attachment):[^)\s]+\)|(?<=^|\s)@[^\s@[]+/g;
// COMMAND is a command chip: "/name" (an MCP prompt "/mcp:server:prompt") as
// the message's first word, the only place a command is read.
const COMMAND = /^\/(?:[a-z][a-z0-9-]{0,31}|mcp:[A-Za-z0-9_-]{1,64}:[A-Za-z0-9][A-Za-z0-9_.-]{0,63})(?=\s|$)/;
// token is the tail of an upload's attachment chip, "](dsh-attachment:<ref>)".
const token = (li) => '](dsh-attachment:' + li.dataset.ref + ')';
// TRIGGER is a "/" or "@" word ending at the caret.
const TRIGGER = /(^|\s)([/@])([^\s@]*)$/;
const MENU_DELAY = 120;

let chipClass = null;
function chipOf(L) {
  if (chipClass) return chipClass;
  chipClass = class Chip extends L.TextNode {
    static getType() { return 'dsh-chip'; }
    static clone(n) { return new Chip(n.__text, n.__key); }
    static importJSON(j) { return new Chip(j.text).setMode('token'); }
    exportJSON() { return { ...super.exportJSON(), type: 'dsh-chip', version: 1 }; }
    createDOM(config) {
      const el = super.createDOM(config);
      el.classList.add('composer-chip');
      el.dataset.chip = this.__text;
      return el;
    }
    updateDOM(prev, el, config) {
      const redraw = super.updateDOM(prev, el, config);
      el.classList.add('composer-chip');
      el.dataset.chip = this.__text;
      return redraw;
    }
    isTextEntity() { return true; }
    canInsertTextBefore() { return false; }
    canInsertTextAfter() { return false; }
  };
  return chipClass;
}

// Editor is the composer's Lexical editor: plain text in one paragraph (a new
// line is a line break) with chips, undo history, the "/" and "@" menu
// (session.complete), and a chip for each attachment uploaded while it is up.
// The input method's composition is Lexical's own; nothing is mirrored or
// offered until it ends.
class Editor {
  constructor(host, [L, P, H]) {
    this.host = host;
    this.L = L;
    this.Chip = chipOf(L);
    const text = host.text;
    this.root = document.createElement('div');
    this.root.id = 'composer-editor';
    this.root.className = 'k-input composer-editor';
    this.root.contentEditable = 'true';
    this.root.setAttribute('role', 'textbox');
    this.root.setAttribute('aria-multiline', 'true');
    this.root.setAttribute('aria-autocomplete', 'list');
    this.root.setAttribute('aria-expanded', 'false');
    const label = text.labels && text.labels[0];
    if (label) this.root.setAttribute('aria-label', label.textContent);
    this.menu = document.createElement('ul');
    this.menu.id = 'composer-menu';
    this.menu.className = 'composer-menu';
    this.menu.setAttribute('role', 'listbox');
    this.menu.hidden = true;
    this.root.setAttribute('aria-controls', this.menu.id);
    text.after(this.root, this.menu);
    // The textarea stays the form's field with a box (ui.keys writes a line
    // break there, and a driver may type into it), unseen and out of Tab.
    Object.assign(text.style, { position: 'absolute', width: '1px', height: '1px', opacity: '0', overflow: 'hidden', pointerEvents: 'none' });
    text.tabIndex = -1;
    this.items = [];
    this.active = -1;
    this.want = null;
    this.asked = null;
    this.editor = L.createEditor({ namespace: 'dsh-composer', nodes: [this.Chip], onError: (e) => { throw e; } });
    this.editor.setRootElement(this.root);
    const on = (cmd, fn) => this.editor.registerCommand(cmd, fn, L.COMMAND_PRIORITY_HIGH);
    this.offs = [
      P.registerPlainText(this.editor),
      H.registerHistory(this.editor, H.createEmptyHistoryState(), 300),
      on(L.INSERT_PARAGRAPH_COMMAND, () => {
        const s = L.$getSelection();
        if (L.$isRangeSelection(s)) s.insertLineBreak();
        return true;
      }),
      // Enter with the menu open picks; otherwise it is ui.keys' (composer.submit
      // or whatever the key is bound to), so plain text's own handling is skipped.
      on(L.KEY_ENTER_COMMAND, (e) => (this.open() ? this.key(e, () => { this.swallow = !!e; this.pick(this.active); }) : true)),
      on(L.KEY_TAB_COMMAND, (e) => this.open() && this.key(e, () => this.pick(this.active))),
      on(L.KEY_ARROW_DOWN_COMMAND, (e) => this.open() && this.key(e, () => this.move(1))),
      on(L.KEY_ARROW_UP_COMMAND, (e) => this.open() && this.key(e, () => this.move(-1))),
      on(L.KEY_ESCAPE_COMMAND, (e) => this.open() && this.key(e, () => this.shut())),
      this.editor.registerUpdateListener(({ editorState }) => this.updated(editorState)),
    ];
    this.onText = () => { if (!this.mirroring) this.fill(text.value, text.selectionEnd, false); };
    text.addEventListener('input', this.onText);
    // The Enter that picked from the menu inserts nothing, even where its
    // keypress outlives the keydown it was prevented on (a driven key).
    this.onBefore = (e) => {
      if (this.swallow && e.target === this.root && /^insert(Paragraph|LineBreak)$/.test(e.inputType)) {
        e.preventDefault();
        e.stopImmediatePropagation();
      }
    };
    this.onKeyUp = (e) => { if (e.key === 'Enter') this.swallow = false; };
    host.addEventListener('beforeinput', this.onBefore, true);
    host.addEventListener('keyup', this.onKeyUp, true);
    const list = host.querySelector('#composer-attachments');
    if (list) {
      // A listed upload whose chip is in the text is the chip's: taking the
      // chip out takes it off the draft (gone).
      for (const li of list.querySelectorAll('li[data-ref]')) {
        if (text.value.includes(token(li))) li.dataset.chip = 'yes';
      }
      this.watch = new MutationObserver((rs) => {
        for (const r of rs) {
          for (const li of r.addedNodes) {
            if (li instanceof HTMLElement && li.dataset.ref) {
              li.dataset.chip = 'yes';
              this.insert('[' + (li.textContent || li.dataset.ref).replace(/[[\]\n]/g, ''), token(li));
            }
          }
        }
      });
      this.watch.observe(list, { childList: true });
    }
    this.fill(text.value, text.value.length, true);
  }

  // gone is the listed uploads whose chip text no longer holds.
  gone(text) {
    const list = this.host.querySelector('#composer-attachments');
    if (!list) return [];
    return [...list.querySelectorAll('li[data-ref][data-chip]')].filter((li) => !text.includes(token(li)));
  }

  close() {
    this.shut();
    if (this.abort) this.abort.abort();
    for (const off of this.offs) off();
    if (this.watch) this.watch.disconnect();
    this.host.text.removeEventListener('input', this.onText);
    this.host.removeEventListener('beforeinput', this.onBefore, true);
    this.host.removeEventListener('keyup', this.onKeyUp, true);
    this.editor.setRootElement(null);
  }

  // fill draws value as the editor's text, its chips as chips, the caret at
  // caret; the DOM caret moves only while the editor has focus.
  fill(value, caret, initial) {
    const L = this.L;
    const tag = [];
    if (initial) tag.push(L.HISTORY_MERGE_TAG);
    if (document.activeElement !== this.root) tag.push(L.SKIP_DOM_SELECTION_TAG);
    this.editor.update(() => {
      const root = L.$getRoot();
      root.clear();
      const p = L.$createParagraphNode();
      root.append(p);
      value.split('\n').forEach((line, i) => {
        if (i) p.append(L.$createLineBreakNode());
        let last = 0;
        for (const m of line.matchAll(CHIP)) {
          if (m.index > last) p.append(L.$createTextNode(line.slice(last, m.index)));
          p.append(new this.Chip(m[0]).setMode('token'));
          last = m.index + m[0].length;
        }
        if (last < line.length) p.append(L.$createTextNode(line.slice(last)));
      });
      let at = 0;
      for (const n of p.getChildren()) {
        const len = n.getTextContentSize();
        if (caret <= at + len) {
          if (L.$isTextNode(n) && !(n instanceof this.Chip)) n.select(caret - at, caret - at);
          else {
            const i = n.getIndexWithinParent() + (caret > at ? 1 : 0);
            p.select(i, i);
          }
          return;
        }
        at += len;
      }
      p.selectEnd();
    }, { tag });
    // A leading "/word" is drawn a command chip only once the host knows the
    // command and a space ends it: "/rev" restored mid-query stays text, so
    // typing on completes it.
    const cmd = COMMAND.exec(value);
    if (cmd && /\s/.test(value.charAt(cmd[0].length))) this.confirm(cmd[0]);
  }

  // confirm makes the message's leading word a command chip when session.complete
  // offers exactly that command and the text still starts with it.
  async confirm(word) {
    const base = this.host.form.dataset.draft.replace(/\/draft$/, '');
    let d;
    try {
      const r = await fetch(base + '/completions/command?q=' + encodeURIComponent(word.slice(1)), { credentials: 'same-origin', headers: { Accept: 'application/json' } });
      if (!r.ok) return;
      d = await r.json();
    } catch (_) {
      return;
    }
    if (!(d.groups || []).some((g) => (g.candidates || []).some((c) => c.token === word && !c.drill))) return;
    const L = this.L;
    const tag = [L.HISTORY_MERGE_TAG];
    if (document.activeElement !== this.root) tag.push(L.SKIP_DOM_SELECTION_TAG);
    this.editor.update(() => {
      const p = L.$getRoot().getFirstChild();
      const n = p && p.getFirstChild();
      if (!L.$isTextNode(n) || n instanceof this.Chip) return;
      const s = n.getTextContent();
      if (!s.startsWith(word) || !/^\s/.test(s.slice(word.length))) return;
      const [head] = n.splitText(word.length);
      head.replace(new this.Chip(word).setMode('token'));
    }, { tag });
  }

  // insert puts an attachment's chip, label then tail (token), at the caret or
  // at the end, unless the text already holds one for its ref.
  insert(label, tail) {
    const L = this.L;
    this.editor.update(() => {
      if (L.$getRoot().getTextContent().includes(tail)) return;
      let s = L.$getSelection();
      if (!L.$isRangeSelection(s)) {
        L.$getRoot().selectEnd();
        s = L.$getSelection();
      }
      s.insertNodes([new this.Chip(label + tail).setMode('token'), L.$createTextNode(' ')]);
    }, { tag: L.HISTORY_PUSH_TAG });
  }

  // insertText puts text at the caret, or at the end, as one history step.
  insertText(text) {
    const L = this.L;
    this.editor.update(() => {
      let s = L.$getSelection();
      if (!L.$isRangeSelection(s)) {
        L.$getRoot().selectEnd();
        s = L.$getSelection();
      }
      s.insertText(text);
    }, { tag: L.HISTORY_PUSH_TAG });
  }

  // updated mirrors the text and caret into the textarea, its input event
  // saving the draft, and offers completions for a word being typed.
  updated(state) {
    if (this.editor.isComposing()) return;
    const L = this.L;
    let value = '';
    let caret = null;
    let t = null;
    state.read(() => {
      value = L.$getRoot().getTextContent();
      caret = this.offset();
      if (document.activeElement === this.root) t = this.trigger();
    });
    const text = this.host.text;
    if (text.value !== value) {
      this.mirroring = true;
      text.value = value;
      if (caret !== null) text.setSelectionRange(caret, caret);
      text.dispatchEvent(new Event('input', { bubbles: true }));
      this.mirroring = false;
    } else if (caret !== null && document.activeElement !== text) {
      text.setSelectionRange(caret, caret);
    }
    this.suggest(t);
  }

  // offset is the caret's place in the text.
  offset() {
    const L = this.L;
    const s = L.$getSelection();
    const p = L.$getRoot().getFirstChild();
    if (!L.$isRangeSelection(s) || !p) return null;
    const f = s.focus;
    const node = f.getNode();
    let at = 0;
    if (f.type === 'element') {
      for (const c of node.getChildren().slice(0, f.offset)) at += c.getTextContentSize();
      return node.is(p) ? at : null;
    }
    for (const c of p.getChildren()) {
      if (c.is(node)) return at + f.offset;
      at += c.getTextContentSize();
    }
    return null;
  }

  // trigger is the "/" or "@" word before a collapsed caret: a command only as
  // the message's first word.
  trigger() {
    const L = this.L;
    const s = L.$getSelection();
    if (!L.$isRangeSelection(s) || !s.isCollapsed()) return null;
    const n = s.anchor.getNode();
    if (!L.$isTextNode(n) || n instanceof this.Chip) return null;
    const m = TRIGGER.exec(n.getTextContent().slice(0, s.anchor.offset));
    if (!m) return null;
    const start = m.index + m[1].length;
    if (m[2] === '/' && (start !== 0 || n.getPreviousSibling() !== null)) return null;
    return { key: n.getKey(), start, end: s.anchor.offset, kind: m[2] === '/' ? 'command' : 'mention', q: m[3] };
  }

  suggest(t) {
    if (!t) {
      if (this.want) this.shut();
      return;
    }
    const id = t.kind + ':' + t.q;
    this.want = t;
    if (id === this.asked) return;
    this.asked = id;
    clearTimeout(this.timer);
    this.timer = setTimeout(() => this.ask(t.kind, t.q, id), MENU_DELAY);
  }

  // ask reads session.complete's menu (ui/complete) for q.
  async ask(kind, q, id) {
    if (this.abort) this.abort.abort();
    const ac = new AbortController();
    this.abort = ac;
    const base = this.host.form.dataset.draft.replace(/\/draft$/, '');
    let d;
    try {
      const r = await fetch(base + '/completions/' + kind + '?q=' + encodeURIComponent(q), { credentials: 'same-origin', signal: ac.signal, headers: { Accept: 'application/json' } });
      if (!r.ok) throw new Error('completions: ' + r.status);
      d = await r.json();
    } catch (_) {
      if (this.asked === id) this.draw([]);
      return;
    }
    if (this.asked === id) this.draw(d.groups || []);
  }

  draw(groups) {
    this.menu.replaceChildren();
    this.items = [];
    for (const g of groups) {
      const cs = g.candidates || [];
      if (!g.failed && !cs.length) continue;
      const head = document.createElement('li');
      head.setAttribute('role', 'presentation');
      head.className = 'composer-menu-group';
      head.textContent = g.name;
      if (g.failed) head.dataset.failed = 'yes';
      this.menu.append(head);
      for (const c of cs) {
        const i = this.items.length;
        const li = document.createElement('li');
        li.id = 'composer-option-' + i;
        li.setAttribute('role', 'option');
        li.dataset.token = c.token;
        if (c.drill) li.dataset.drill = 'yes';
        li.textContent = c.label;
        if (c.detail) {
          const small = document.createElement('small');
          small.textContent = ' ' + c.detail;
          li.append(small);
        }
        li.addEventListener('mousedown', (e) => {
          e.preventDefault();
          this.pick(i);
        });
        this.menu.append(li);
        this.items.push(c);
      }
    }
    this.menu.hidden = this.items.length === 0;
    this.root.setAttribute('aria-expanded', String(!this.menu.hidden));
    this.select(this.items.length ? 0 : -1);
  }

  open() { return !this.menu.hidden && this.items.length > 0; }

  key(e, act) {
    if (e) e.preventDefault();
    act();
    return true;
  }

  select(i) {
    this.active = i;
    this.menu.querySelectorAll('[role=option]').forEach((li, j) => li.setAttribute('aria-selected', String(j === i)));
    if (i >= 0) this.root.setAttribute('aria-activedescendant', 'composer-option-' + i);
    else this.root.removeAttribute('aria-activedescendant');
  }

  move(d) {
    const n = this.items.length;
    this.select((this.active + d + n) % n);
  }

  shut() {
    clearTimeout(this.timer);
    this.want = null;
    this.asked = null;
    this.items = [];
    this.menu.hidden = true;
    this.menu.replaceChildren();
    this.root.setAttribute('aria-expanded', 'false');
    this.select(-1);
  }

  // pick puts candidate i over the word typed: a folder as text, so the menu
  // goes on into it; anything else as a chip and a space. It is one step of
  // the history, so undo takes the chip back out.
  pick(i) {
    const c = this.items[i];
    const t = this.want;
    if (!c || !t) return;
    this.shut();
    const L = this.L;
    this.editor.update(() => {
      const n = L.$getNodeByKey(t.key);
      if (!L.$isTextNode(n)) return;
      const s = n.getTextContent();
      const before = s.slice(0, t.start);
      const after = s.slice(t.end);
      if (c.drill) {
        n.setTextContent(before + c.token + after);
        n.select(before.length + c.token.length, before.length + c.token.length);
        return;
      }
      const chip = new this.Chip(c.token).setMode('token');
      const rest = L.$createTextNode(after.startsWith(' ') ? after : ' ' + after);
      n.insertAfter(chip);
      chip.insertAfter(rest);
      rest.select(1, 1);
      if (before) n.setTextContent(before);
      else n.remove();
    }, { tag: L.HISTORY_PUSH_TAG });
  }
}