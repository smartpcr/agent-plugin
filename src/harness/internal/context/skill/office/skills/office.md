# Office documents

Use this when a task involves a Word, Excel, PowerPoint or OpenDocument file
(.docx, .doc, .odt, .rtf, .xlsx, .xls, .ods, .csv, .pptx, .ppt, .odp) or a PDF
you need to look at.

Loading this skill makes three tools available from your next step:

- `office_render` turns a document into page images you can see. Pass `pages`
  (for example `1-3,7`) to keep to the pages you need; each page costs tokens.
  The answer also lists fonts the document asks for that this machine lacks,
  so a layout that looks wrong may only be a substitute font.
- `office_convert` writes the document in another format to a path you name,
  for example .docx to .pdf, or one worksheet of a workbook to .csv (`sheet`
  is the worksheet's 1-based position).
- `office_recalculate` loads a workbook, recalculates every formula and saves
  it, so the stored results match the formulas. Run it after you change cell
  values with a script, before you read numbers back or hand the file over.

How to work:

1. Look before you edit: render the pages you will change.
2. Make the change with the authoring guide for the format: load
   `office-docx`, `office-xlsx` or `office-pptx`.
3. Check the result: recalculate a workbook, then render the changed pages
   again and compare.

These tools need LibreOffice, installed by the user. When a tool answers
`office/unavailable`, say so and say what the user can install. Every
page image needs LibreOffice, a PDF's included: there is no other renderer.
You can still read a PDF's text or a document's XML with your other tools.
The tools refuse encrypted and macro-enabled documents
(.docm, .xlsm, .pptm); do not try to work around that.
