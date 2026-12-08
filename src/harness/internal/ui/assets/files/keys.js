// The keymap dispatcher (ui.keys, Stage 3.8): a key pressed on the page is read
// as a chord in canonical form (Ctrl, Alt, Shift, Meta, then the key), looked up
// in the #ui-keys table in the scope of the focused element (its closest
// [data-key-scope]) and then in the global scope, and the command found is
// performed by the element that names it with data-command (a space-separated
// list of command ids) in that scope: a button is pressed, which submits its
// form; a text field takes a line break where its selection is. Enter or Space
// on a control that those keys already activate (a button, link, checkbox…) is
// left to that control, and a control of one form never performs a command on
// another form in its scope. A key pressed
// while an input method composes is left to it. The table is read at each key,
// so a rebinding the stream redraws applies at once.
//
// A person may also rebind a command on this device only (DH-D-UICORE-6,
// DH-D-UIKIT-8): window.dshKeys.list, set and reset keep those overrides in
// localStorage under "dsh.keys", read at each key like the table, so a change
// applies at once and in every tab. set refuses a chord another command of the
// same scope holds, and an unreadable record is left as it is: the host's
// table applies and nothing is written until it is reset.
(function () {
  'use strict';

  function chordOf(e) {
    var k = e.key;
    if (!k || k === 'Control' || k === 'Alt' || k === 'Shift' || k === 'Meta') return '';
    if (k === ' ') k = 'Space';
    else if (k === 'Esc') k = 'Escape';
    else if (k.length === 1) k = k.toUpperCase();
    var c = '';
    if (e.ctrlKey) c += 'Ctrl+';
    if (e.altKey) c += 'Alt+';
    if (e.shiftKey) c += 'Shift+';
    if (e.metaKey) c += 'Meta+';
    return c + k;
  }

  var STORE = 'dsh.keys';
  var CHORD = /^(Ctrl\+)?(Alt\+)?(Shift\+)?(Meta\+)?([A-Z0-9]|F[1-9][0-9]?|Enter|Escape|Space|Tab|Backspace|Delete|Insert|Home|End|PageUp|PageDown|Arrow(Up|Down|Left|Right)|[^A-Za-z0-9\s])$/;

  function host() {
    var el = document.getElementById('ui-keys');
    try {
      return JSON.parse((el && el.textContent) || '{}').commands || [];
    } catch (_) {
      return [];
    }
  }

  // device is this browser's record, {v: 1, bindings: {"scope id": chord}}
  // ("" unbinds), or null when what is stored cannot be read.
  function device() {
    var raw;
    try {
      raw = localStorage.getItem(STORE);
    } catch (_) {
      return { v: 1, bindings: {} };
    }
    if (raw === null) return { v: 1, bindings: {} };
    try {
      var rec = JSON.parse(raw);
      if (!rec || rec.v !== 1 || !rec.bindings || typeof rec.bindings !== 'object' || Array.isArray(rec.bindings)) return null;
      for (var k in rec.bindings) {
        var c = rec.bindings[k];
        if (typeof c !== 'string' || (c !== '' && !CHORD.test(c))) return null;
      }
      return rec;
    } catch (_) {
      return null;
    }
  }

  // table is the host's commands with this device's bindings over them. A
  // chord bound here holds its scope: a host binding that came to the same
  // chord later (the keymap changed under it) gives way on this device, as
  // does a second device binding of one chord after the first in the host's
  // order; either is unbound here and names the command it gave way to
  // (shadowed), so one chord never performs two commands.
  function table() {
    var commands = host();
    var rec = device();
    if (!rec) return commands;
    var claimed = {};
    var out = commands.map(function (c) {
      var k = c.scope + ' ' + c.id;
      if (!Object.prototype.hasOwnProperty.call(rec.bindings, k)) return c;
      var d = { id: c.id, scope: c.scope, chord: rec.bindings[k], default: c.default, device: true };
      if (d.chord) {
        var at = d.scope + ' ' + d.chord;
        if (claimed[at]) {
          d.shadowed = claimed[at];
          d.chord = '';
        } else claimed[at] = d.id;
      }
      return d;
    });
    return out.map(function (c) {
      var o = !c.device && c.chord && claimed[c.scope + ' ' + c.chord];
      return o ? { id: c.id, scope: c.scope, chord: '', default: c.default, shadowed: o } : c;
    });
  }

  function save(rec) {
    try {
      if (Object.keys(rec.bindings).length) localStorage.setItem(STORE, JSON.stringify(rec));
      else localStorage.removeItem(STORE);
      return '';
    } catch (_) {
      return 'unstored';
    }
  }

  function find(commands, id) {
    for (var i = 0; i < commands.length; i++) if (commands[i].id === id) return commands[i];
    return null;
  }

  window.dshKeys = {
    // shortcut is the command a key is performing right now ('' otherwise):
    // a submit handler that sends its own request (the composer's fetch) reads
    // it while the key's submit event is dispatched and names it in
    // X-Dsh-Shortcut, as htmx:configRequest does below for htmx's requests.
    shortcut: function () {
      return shortcut;
    },
    // list is every command with the chord that applies here, its default,
    // and whether this device overrides it; editable is false while the
    // stored record cannot be read.
    list: function () {
      var editable = device() !== null;
      return table().map(function (c) {
        return { id: c.id, scope: c.scope, chord: c.chord || '', default: c.default || '', device: !!c.device, shadowed: c.shadowed || '', editable: editable };
      });
    },
    // set binds id to chord ("" unbinds) on this device: {ok} or
    // {ok: false, reason, owner} where reason is unknown, invalid, clash,
    // unreadable or unstored.
    set: function (id, chord) {
      var rec = device();
      if (!rec) return { ok: false, reason: 'unreadable' };
      var commands = table();
      var c = find(commands, id);
      if (!c) return { ok: false, reason: 'unknown' };
      if (chord !== '' && !CHORD.test(chord)) return { ok: false, reason: 'invalid' };
      var owner = chord && bound(commands, c.scope, chord);
      if (owner && owner !== id) return { ok: false, reason: 'clash', owner: owner };
      var k = c.scope + ' ' + id;
      var base = find(host(), id);
      if (base && (base.chord || '') === chord) delete rec.bindings[k];
      else rec.bindings[k] = chord;
      var e = save(rec);
      return e ? { ok: false, reason: e } : { ok: true };
    },
    // reset drops this device's override of id, or every override with no id.
    // It refuses (clash, owner) while another command of the scope holds id's
    // default here, so a reset never leaves one chord on two commands.
    reset: function (id) {
      var rec = device();
      if (!rec && id) return { ok: false, reason: 'unreadable' };
      if (!rec || !id) rec = { v: 1, bindings: {} };
      else {
        var c = find(host(), id);
        if (c) {
          var owner = c.chord && bound(table(), c.scope, c.chord);
          if (owner && owner !== id) return { ok: false, reason: 'clash', owner: owner };
          delete rec.bindings[c.scope + ' ' + id];
        }
      }
      var e = save(rec);
      return e ? { ok: false, reason: e } : { ok: true };
    }
  };

  function bound(commands, scope, chord) {
    for (var i = 0; i < commands.length; i++) {
      if (commands[i].scope === scope && commands[i].chord === chord) return commands[i].id;
    }
    return '';
  }

  // A control that Enter or Space already activates (a button, link, checkbox,
  // select…) keeps that key: the focused control acts, not a bound command.
  function activates(t, chord) {
    if (chord !== 'Enter' && chord !== 'Space') return false;
    var tag = t.tagName;
    if (tag === 'BUTTON' || tag === 'SELECT' || tag === 'SUMMARY') return true;
    if (tag === 'A' && t.hasAttribute('href')) return true;
    if (tag === 'INPUT') return /^(button|submit|reset|image|checkbox|radio|file|color)$/.test(t.type);
    var role = t.getAttribute('role');
    return role === 'button' || role === 'link' || role === 'checkbox' || role === 'menuitem' || role === 'tab';
  }

  // shortcut is the command a key is performing while its element issues its
  // request: htmx names it in X-Dsh-Shortcut, so the host can count the use
  // (ui.usage) for a person who opted in to analytics. Nothing else is sent.
  var shortcut = '';
  document.addEventListener('htmx:configRequest', function (e) {
    if (shortcut && e.detail && e.detail.headers) e.detail.headers['X-Dsh-Shortcut'] = shortcut;
  });

  function perform(root, id, t) {
    var el = root.querySelector('[data-command~="' + id.replace(/["\\]/g, '') + '"]');
    if (!el || el.disabled) return false;
    // A control of another form in the same scope never drives this one.
    if (t && t.form && el.form && t.form !== el.form) return false;
    if (el.tagName === 'TEXTAREA') {
      el.setRangeText('\n', el.selectionStart, el.selectionEnd, 'end');
      el.dispatchEvent(new Event('input', { bubbles: true }));
      return true;
    }
    shortcut = id;
    try {
      if (el.form && (el.type === 'submit' || el.tagName === 'BUTTON') && el.form.requestSubmit) el.form.requestSubmit(el);
      else el.click();
    } finally {
      shortcut = '';
    }
    return true;
  }

  // The keymap page's device controls (#keymap, DH-D-UIKIT-8): each row shows
  // this device's override, Record takes the next chord typed (Escape cancels)
  // and sets it here, Reset restores the default here, and a refusal (a clash
  // names the command holding the chord) is said in the row's note. With an
  // unreadable record only "reset this device's shortcuts" is offered.
  var recording = null;

  function page() {
    return document.getElementById('keymap');
  }

  function label(name) {
    var p = page();
    return (p && p.getAttribute('data-label-' + name)) || '';
  }

  function row(id) {
    var p = page();
    return p && p.querySelector('[data-command-row="' + id.replace(/["\\]/g, '') + '"]');
  }

  function paint() {
    var p = page();
    if (!p) return;
    var editable = device() !== null;
    p.querySelectorAll('[data-keys-unreadable]').forEach(function (el) { el.hidden = editable; });
    window.dshKeys.list().forEach(function (c) {
      var r = row(c.id);
      if (!r) return;
      var d = r.querySelector('[data-keys-device]');
      var rec = r.querySelector('[data-keys-record]');
      var rs = r.querySelector('[data-keys-reset]');
      if (d) {
        d.hidden = !c.device;
        d.textContent = c.device ? label('device') + (c.chord || label('unbound')) : '';
      }
      if (rec) rec.hidden = !editable;
      if (rs) rs.hidden = !editable || !c.device;
      var n = r.querySelector('[data-keys-note]');
      if (n) n.textContent = c.shadowed ? label('shadowed') + named(c.shadowed) : '';
    });
  }

  function named(id) {
    var o = row(id);
    var l = o && o.querySelector('label');
    return l ? l.textContent : id;
  }

  function say(r, res) {
    var n = r && r.querySelector('[data-keys-note]');
    if (!n) return;
    if (res.ok) n.textContent = '';
    else if (res.reason === 'clash') n.textContent = label('clash') + named(res.owner);
    else n.textContent = label(res.reason) || res.reason;
  }

  function stop() {
    if (!recording) return;
    recording.textContent = recording.getAttribute('data-idle');
    recording.removeAttribute('aria-pressed');
    recording = null;
  }

  document.addEventListener('click', function (e) {
    var t = e.target instanceof Element ? e.target.closest('[data-keys-record],[data-keys-reset],[data-keys-reset-all]') : null;
    if (!t || !page() || !page().contains(t)) return;
    stop();
    if (t.hasAttribute('data-keys-record')) {
      recording = t;
      t.setAttribute('data-idle', t.textContent);
      t.setAttribute('aria-pressed', 'true');
      t.textContent = label('recording');
      return;
    }
    var all = t.hasAttribute('data-keys-reset-all');
    var res = all ? window.dshKeys.reset() : window.dshKeys.reset(t.getAttribute('data-keys-reset'));
    paint();
    say(all ? null : t.closest('[data-command-row]'), res);
  });

  // While recording, the chord typed is the new binding, not a command.
  window.addEventListener('keydown', function (e) {
    if (!recording || e.isComposing) return;
    var chord = chordOf(e);
    if (!chord) return;
    e.preventDefault();
    e.stopImmediatePropagation();
    var b = recording;
    stop();
    if (chord === 'Escape') return;
    var res = window.dshKeys.set(b.getAttribute('data-keys-record'), chord);
    paint();
    say(b.closest('[data-command-row]'), res);
    b.focus();
  }, true);

  window.addEventListener('storage', function (e) { if (e.key === STORE) paint(); });
  document.addEventListener('htmx:afterSettle', paint);
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', paint);
  else paint();

  document.addEventListener('keydown', function (e) {
    if (e.defaultPrevented || e.isComposing || e.keyCode === 229) return;
    var chord = chordOf(e);
    if (!chord) return;
    var commands = table();
    if (!commands.length) return;
    var t = e.target instanceof Element ? e.target : document.body;
    if (activates(t, chord)) return;
    var scoped = t.closest('[data-key-scope]');
    if (scoped) {
      var id = bound(commands, scoped.getAttribute('data-key-scope'), chord);
      if (id && perform(scoped, id, t)) {
        e.preventDefault();
        return;
      }
    }
    var g = bound(commands, 'global', chord);
    if (g && perform(document, g)) e.preventDefault();
  });
})();
