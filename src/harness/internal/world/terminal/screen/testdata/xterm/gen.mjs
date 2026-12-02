// gen.mjs writes the xterm.js reference grid of each recording into its <name>.json
// (DH-T-XTERM-9). The grids are committed; the Go test needs no Node.
//
//   npm ci --prefix <scratch> && node gen.mjs   (run in this directory, with
//   NODE_PATH=<scratch>/node_modules, or after npm ci here)
import { readFileSync, writeFileSync, readdirSync } from 'node:fs';
import { createRequire } from 'node:module';
import { join, dirname } from 'node:path';
import { fileURLToPath } from 'node:url';

const here = dirname(fileURLToPath(import.meta.url));
const require = createRequire(process.env.NODE_PATH ? join(process.env.NODE_PATH, 'x.js') : import.meta.url);
const { Terminal } = require('@xterm/headless');
const version = require('@xterm/headless/package.json').version;

const FLAGS = [['isBold', 'b'], ['isDim', 'd'], ['isItalic', 'i'], ['isUnderline', 'u'],
  ['isBlink', 'k'], ['isInverse', 'r'], ['isInvisible', 'h'], ['isStrikethrough', 's']];

function color(mode, value) {
  if (mode === 0) return '';
  if (mode === 50331648) return 'r' + value.toString(16).padStart(6, '0');
  return 'p' + value;
}

// pen is the cell's attributes as the Go test spells them: fg/bg/flags, empty when default.
function pen(c) {
  const fg = c.isFgDefault() ? '' : color(c.getFgColorMode(), c.getFgColor());
  const bg = c.isBgDefault() ? '' : color(c.getBgColorMode(), c.getBgColor());
  const fl = FLAGS.filter(([m]) => c[m]()).map(([, k]) => k).join('');
  return fg || bg || fl ? `${fg}/${bg}/${fl}` : '';
}

// runs lists the row's non-default attribute runs as [col, len, pen], over the
// columns that hold a character (spacer cells of wide characters included).
function runs(line, cols) {
  const out = [];
  const cell = line.getCell(0);
  for (let x = 0; x < cols; x++) {
    line.getCell(x, cell);
    const p = pen(cell);
    const last = out[out.length - 1];
    if (last && last[2] === p && last[0] + last[1] === x) last[1]++;
    else if (p) out.push([x, 1, p]);
  }
  return out;
}

// frame is the grid xterm.js shows after the bytes written so far.
function frame(term, rows, cols) {
  const buf = term.buffer.active;
  const screen = [];
  for (let y = buf.viewportY; y < buf.viewportY + rows; y++) {
    const l = buf.getLine(y);
    screen.push({ text: l.translateToString(true), wrapped: l.isWrapped, attrs: runs(l, cols) });
  }
  const history = [];
  for (let y = 0; y < buf.viewportY; y++) history.push(buf.getLine(y).translateToString(true));
  return { alternate: buf.type === 'alternate', cursor: [buf.cursorY, buf.cursorX], history, screen };
}

for (const f of readdirSync(here).filter((n) => n.endsWith('.bin')).sort()) {
  const name = f.slice(0, -4);
  const metaPath = join(here, name + '.json');
  const { cols, rows, tier, marks: m } = JSON.parse(readFileSync(metaPath, 'utf8'));
  const marks = m ?? [];
  const data = new Uint8Array(readFileSync(join(here, f)));
  const term = new Terminal({ cols, rows, scrollback: 1000, allowProposedApi: true });
  const frames = [];
  let at = 0;
  for (const end of [...marks, data.length]) {
    await new Promise((done) => term.write(data.subarray(at, end), done));
    at = end;
    frames.push({ at, ...frame(term, rows, cols) });
  }
  term.dispose();
  // One screen row per line keeps the committed grids reviewable.
  const body = JSON.stringify({ cols, rows, tier, marks, xterm: version, frames })
    .replaceAll('{"text"', '\n{"text"').replaceAll('{"at"', '\n{"at"');
  writeFileSync(metaPath, body + '\n');
  console.log(`${name}: ${frames.length} frames`);
}
