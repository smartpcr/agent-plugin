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

  function table() {
    var el = document.getElementById('ui-keys');
    try {
      return JSON.parse((el && el.textContent) || '{}').commands || [];
    } catch (_) {
      return [];
    }
  }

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
    if (el.form && (el.type === 'submit' || el.tagName === 'BUTTON') && el.form.requestSubmit) {
      el.form.requestSubmit(el);
      return true;
    }
    el.click();
    return true;
  }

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
