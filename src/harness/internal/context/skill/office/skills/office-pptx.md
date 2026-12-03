# Editing presentations

Use this to create or change a .pptx presentation.

The office tools render, convert and recalculate; they do not edit. Edit a
presentation with a script in the user's own Python, using the `python-pptx`
library if it is installed. Check with `python -c "import pptx"`; if it is
missing, ask the user before installing anything.

Guidance:

- Build new slides from the presentation's own layouts and fill their
  placeholders, so titles, fonts and positions follow the master.
- Keep text short enough for its placeholder. Text that overflows is not an
  error in the file, only on the rendered slide, so render to check.
- Replace a picture by adding the new one at the old one's position and
  size, then removing the old one.
- Speaker notes, transitions and animations survive an edit only if the
  script does not recreate the slide; change slides in place.
- Render every slide you changed with `office_render` and look at it before
  you say the deck is done; convert to `pdf` to hand it over.
