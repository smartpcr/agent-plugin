# Editing Word documents

Use this to create or change a .docx file.

The office tools render, convert and recalculate; they do not edit. Edit a
.docx with a script in the user's own Python, using the `python-docx`
library if it is installed. Check with `python -c "import docx"`; if it is
missing, ask the user before installing anything.

Guidance:

- Open the existing file and change it in place; do not rebuild a document
  from its text, which loses styles, numbering, headers and comments.
- Change text run by run. A paragraph's text is split across runs that carry
  the formatting; replacing the paragraph's text drops that formatting.
- Use the document's own styles (`Heading 1`, `List Bullet`, ...) rather than
  setting fonts and sizes directly, so the result matches the rest.
- Save to a new file name first, render it with `office_render`, and replace
  the original only after the pages look right.
- Tracked changes, fields and embedded objects are easy to damage with a
  script. Leave them alone unless the task is about them, and say so.

To hand over a PDF, use `office_convert` with the target `pdf`.
