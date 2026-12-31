package scenario

// OpenFeedbackForm is the expression that opens the session page's feedback
// form (#feedback-dialog) and is true once it is open; a wait evaluates it
// until then. The page's stream draws the header, and the button in it, again
// as it connects, so finding the button, checking it and pressing it are one
// evaluation that no redraw can part (P-281 (3)). It presses only a button that
// is drawn with nothing over its centre, and never while the form is open: that
// press would close it.
func OpenFeedbackForm() string {
	return `(() => {
  const form = document.querySelector('#feedback-dialog'), b = document.querySelector('#feedback-open');
  if (!form || !b) return false;
  if (form.matches(':popover-open')) return true;
  b.scrollIntoView({block: 'center'});
  const box = b.getBoundingClientRect();
  if (!(box.height > 0) || !b.contains(document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2))) return false;
  b.click();
  return form.matches(':popover-open');
})()`
}
