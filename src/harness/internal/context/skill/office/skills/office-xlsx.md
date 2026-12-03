# Editing spreadsheets

Use this to create or change a .xlsx workbook.

The office tools render, convert and recalculate; they do not edit. Edit a
workbook with a script in the user's own Python, using the `openpyxl`
library if it is installed. Check with `python -c "import openpyxl"`; if it
is missing, ask the user before installing anything.

Guidance:

- Write formulas as formulas (`=SUM(B2:B9)`), not as numbers you computed;
  the workbook must stay live for whoever opens it next.
- A script that writes cells does not recalculate. Run `office_recalculate`
  on the saved file before reading any computed value back, and before you
  report a result from it.
- Opening a workbook with cached values only and saving it drops every
  formula. Keep one handle for formulas and, if you need values, open a
  second read-only copy after recalculating.
- Keep the existing sheets, names, number formats and column widths; add
  new data next to them rather than rewriting the sheet.
- To look at a sheet, render it with `office_render` (`sheet` picks the
  worksheet); to hand one sheet over as data, convert it to `csv`.
