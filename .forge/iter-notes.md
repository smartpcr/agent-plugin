# Stage 5.3 e2e — remaining parts

These parts stay open after iteration 2. The suite runs every row's own behaviour; 14 of 15 steps pass.

1. **DH-E-UICONV-5 product gaps.** The real Chromium run records `fail` on these four checks. Each is a gap in the tool-card rendering (`internal/ui/toolcard`, `ui/render`). The test is right; the product needs fixing.
   - A command that exits 3 draws `finished`, not `failed`. The `exit_code` appears only in the raw JSON output.
   - Command output is escaped `<pre>` text, with no ANSI colour.
   - The edit card draws no diff and no +/- counts. It shows only "Edited file … replaced 1 occurrence".
   - The calls a script makes through `dsh tool call` draw no child rows under the script's card (`data-parent`).

   These checks pass: the stuck call reads outcome-unknown after the 5s grace and "Returned later: succeeded." after its release; the reload draws identical cards; no process of the host's tree remains.
2. **Signed-in WSL run.** The live run waits for DH-S-17/18/22 to close and for the operator's route (`DSH_SCENARIO_ROUTES`).
3. **Fork target.** A fork target needs a tree mount with `inject: [session.core]`. This is a product gap and an open question.
4. **Unrelated pre-existing failure.** In `internal/boot/builtin`, `TestReleaseStorage6Seed` fails because the committed `test/replay/testdata/storage6-seed/workspace/pixel.png` blob begins `EF BF BD 50 4E 47`: its PNG magic byte was replaced with U+FFFD.
