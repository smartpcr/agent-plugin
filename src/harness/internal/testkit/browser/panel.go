package browser

import (
	"strconv"
	"sync/atomic"
)

// The stream draws dsh's page header again on each connect and each change of the
// session's status. That closes the session panel in it and replaces the panel's
// forms, so a control seen by one evaluation may be gone at the next. The
// expressions here do in one evaluation what no redraw may part; a caller polls them.

var presses atomic.Int64

// PanelShows is the expression that opens the session panel when it is closed and is
// true when the element at the CSS selector sel is in view in it.
func PanelShows(sel string) string {
	return `(() => {
  const el = document.querySelector(` + strconv.Quote(sel) + `), panel = document.querySelector('#session-panel');
  if (!el || !panel?.contains(el)) return false;
  if (!panel.matches(':popover-open')) document.querySelector('#session-panel-toggle').click();
  return el.offsetParent !== null;
})()`
}

// PressControl is the expression that presses the control at the CSS selector sel once,
// however often it is evaluated on one page, and is true when it was pressed. It opens the
// session panel for a control in it and closes it for one outside. It presses only
// a control that is drawn with nothing over its centre, whose form htmx has taken
// over, and only when the expression ready, which may set what the press sends,
// holds; b is the control there. window.dshAnswers has the answer to each write that
// the page made with htmx since its first press, as its path, status and text.
func PressControl(sel, ready string) string {
	return `(() => {
  const id = ` + strconv.FormatInt(presses.Add(1), 10) + `;
  if (window.dshPressed === id) return true;
  const b = document.querySelector(` + strconv.Quote(sel) + `), panel = document.querySelector('#session-panel');
  if (!b) return false;
  if (panel && panel.contains(b) !== panel.matches(':popover-open')) document.querySelector('#session-panel-toggle').click();
  const form = b.closest('form[hx-post]');
  if (form && !form['htmx-internal-data']) return false;
  b.scrollIntoView({block: 'center'});
  const box = b.getBoundingClientRect();
  if (!(box.height > 0) || !b.contains(document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2))) return false;
  if (!(` + ready + `)) return false;
  if (!window.dshAnswers) {
    window.dshAnswers = [];
    // On the request itself: a form that was redrawn meanwhile gets no more events.
    document.addEventListener('htmx:beforeRequest', (e) => {
      const {xhr, requestConfig: {verb, path}} = e.detail;
      if (verb !== 'get') xhr.addEventListener('loadend', () => window.dshAnswers.push(path + ' ' + xhr.status + ' ' + xhr.responseText.slice(0, 300)));
    });
  }
  window.dshPressed = id;
  b.click();
  return true;
})()`
}

// PressState is the expression, a JSON string, that says for a failure what became
// of the presses on this page: the last one, window.dshAnswers, whether the session
// panel is open, and the texts of the creation's card and of the panel.
const PressState = `JSON.stringify([window.dshPressed ?? null, window.dshAnswers ?? null, document.querySelector('#session-panel')?.matches(':popover-open') ?? null,
  document.querySelector('#forge-worktree-op')?.textContent ?? null, document.querySelector('#session-panel')?.textContent ?? null])`
