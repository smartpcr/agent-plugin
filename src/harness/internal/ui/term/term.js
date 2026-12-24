// <dsh-terminal>, the terminal side tab's framed island (DH-D-UISIDE-7,
// ui-sidebar-workspace.md §6.2 "Terminal"). It runs in its own frame, whose
// policy alone admits xterm's inline styles. Its initialization (data-init,
// from the frame loader) carries the socket path of A19's terminal.attach and
// the translated labels. The socket sends the screen snapshot first, then the
// output; this island sends input (byte 0, then the bytes typed) and its size
// (byte 1, then columns and rows as big-endian uint16). The latest attachment
// owns input; the socket (opened with ctl=1) frames its messages: byte 0 then
// output, or byte 1 then {owner, cols, rows, control}, sent first and at each
// change. control is set for a terminal an agent opened: while it is "agent",
// everyone follows the host's grid, and the first thing typed takes the
// terminal over ("person"). So what xterm reports of the pointer and the focus,
// which nobody typed, goes out as byte 2.
// An owner fits the pane and sends its size; a viewer is read-only, follows the
// host's grid and offers "Take control", which attaches again. An unexpected close shows
// "disconnected" and reattaches with growing delays, in the role it had: a
// viewer reattaches with view=1, so it never takes input from the owner; only
// "Take control" claims it. The next snapshot redraws the screen. Keys pressed while disconnected are dropped. The host answers
// the program's terminal queries itself, so this island's xterm does not:
// mute swallows every query whose answer xterm would type as input.
import { Terminal } from '__XTERM__';
import { FitAddon } from '__FIT__';

const delays = [250, 500, 1000, 2000, 4000, 8000];
const encoder = new TextEncoder();
const decoder = new TextDecoder();
// The host's size limit (proc.MaxSide).
const maxSize = 32767;
// Window reports (CSI Ps t) that xterm answers.
const windowReports = new Set([11, 13, 14, 15, 16, 18, 19, 20, 21]);

// What xterm sends for a pointer or a focus change: the focus report, the SGR
// and X10 mouse reports, or, for the wheel over a full-screen program, arrow
// keys, which only the event under way tells from typed ones.
const pointing = /^\x1b\[(?:[IO]|<[\d;]+[Mm]|M[\s\S]{3})$/;
const pointers = new Set(['wheel', 'mousedown', 'mouseup', 'mousemove', 'focus', 'blur', 'focusin', 'focusout']);

export function reported(data, event) {
  return pointing.test(data) || (!!event && pointers.has(event.type));
}

// mute registers handlers that consume the queries xterm would otherwise
// answer through onData: status and cursor reports, device attributes, mode
// and setting requests, the version, window reports and color queries.
export function mute(term) {
  const p = term.parser;
  const quiet = () => true;
  for (const id of [
    { final: 'n' }, { prefix: '?', final: 'n' },
    { final: 'c' }, { prefix: '>', final: 'c' }, { prefix: '=', final: 'c' },
    { intermediates: '$', final: 'p' }, { prefix: '?', intermediates: '$', final: 'p' },
    { prefix: '>', final: 'q' },
  ]) {
    p.registerCsiHandler(id, quiet);
  }
  p.registerCsiHandler({ final: 't' }, (params) => windowReports.has(params[0]));
  p.registerDcsHandler({ intermediates: '$', final: 'q' }, quiet);
  for (const n of [4, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19]) {
    p.registerOscHandler(n, (data) => data.split(';').includes('?'));
  }
}

export default class DshTerminal extends HTMLElement {
  connectedCallback() {
    if (this.term) {
      return;
    }
    let init = {};
    try {
      init = JSON.parse(this.dataset.init || '{}') || {};
    } catch {
      init = {};
    }
    const data = init.data || {};
    this.socketPath = data.socket || '';
    this.labels = data.labels || {};
    this.tries = 0;
    document.documentElement.style.height = '100%';
    document.body.style.cssText = 'margin:0;height:100%';
    this.style.cssText = 'display:flex;flex-direction:column;height:100%';
    this.replaceChildren();
    const bar = document.createElement('div');
    bar.className = 'term-bar';
    this.status = document.createElement('span');
    this.status.className = 'term-status';
    this.status.setAttribute('role', 'status');
    this.control = document.createElement('button');
    this.control.type = 'button';
    this.control.className = 'term-control';
    this.control.textContent = this.labels.control || 'Take control';
    this.control.hidden = true;
    this.control.addEventListener('click', () => this.connect(false));
    bar.append(this.status, this.control);
    this.screen = document.createElement('div');
    this.screen.className = 'term-screen';
    this.screen.style.cssText = 'flex:1;min-height:0';
    this.append(bar, this.screen);
    this.term = new Terminal({ scrollback: 1000 });
    this.fit = new FitAddon();
    this.term.loadAddon(this.fit);
    mute(this.term);
    this.term.open(this.screen);
    this.term.onData((s) => this.owner && this.send(reported(s, window.event) ? 2 : 0, encoder.encode(s)));
    this.term.onResize(() => this.owner && this.by !== 'agent' && this.sendSize());
    this.sizer = new ResizeObserver(() => this.refit());
    this.sizer.observe(this.screen);
    this.connect(false);
  }

  disconnectedCallback() {
    clearTimeout(this.retry);
    if (this.sizer) {
      this.sizer.disconnect();
    }
    this.drop();
  }

  drop() {
    const ws = this.ws;
    this.ws = null;
    if (ws) {
      ws.onclose = null;
      ws.close();
    }
  }

  send(kind, bytes) {
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN) {
      return;
    }
    const p = new Uint8Array(bytes.length + 1);
    p[0] = kind;
    p.set(bytes, 1);
    this.ws.send(p);
  }

  refit() {
    if (!this.owner || this.by === 'agent' || this.screen.clientWidth === 0 || this.screen.clientHeight === 0) {
      return false; // a viewer, the agent's, or hidden: keep the host's size
    }
    try {
      this.fit.fit();
    } catch {
      // not laid out yet
    }
    return true;
  }

  sendSize() {
    const b = new Uint8Array(4);
    const v = new DataView(b.buffer);
    v.setUint16(0, Math.max(1, Math.min(this.term.cols, maxSize)));
    v.setUint16(2, Math.max(1, Math.min(this.term.rows, maxSize)));
    this.send(1, b);
  }

  show(state) {
    this.dataset.state = state;
    const label = state === 'connected' ? (this.owner ? (this.labels[this.by] || '') : (this.labels.viewer || 'viewer')) : (this.labels[state] || state);
    this.status.textContent = label;
  }

  // govern applies the host's word on who owns input and the size.
  govern(ctl) {
    this.owner = !!ctl.owner;
    this.by = ctl.control || '';
    this.dataset.owner = String(this.owner);
    this.dataset.control = this.by;
    this.term.options.disableStdin = !this.owner;
    this.control.hidden = this.owner;
    this.show(this.dataset.state || 'connected');
    if (this.owner && this.refit()) {
      if (this.term.cols !== ctl.cols || this.term.rows !== ctl.rows) {
        this.sendSize();
      }
    } else if (ctl.cols > 0 && ctl.rows > 0 && (this.term.cols !== ctl.cols || this.term.rows !== ctl.rows)) {
      this.term.resize(ctl.cols, ctl.rows);
    }
  }

  // connect attaches; view attaches as a viewer, which leaves a live owner in
  // control.
  connect(view) {
    clearTimeout(this.retry);
    this.drop();
    this.viewing = view;
    if (!this.socketPath) {
      this.show('ended');
      return;
    }
    const u = new URL(this.socketPath, location.href);
    u.protocol = u.protocol === 'https:' ? 'wss:' : 'ws:';
    u.searchParams.set('ctl', '1');
    if (view) {
      u.searchParams.set('view', '1');
    }
    const ws = new WebSocket(u);
    ws.binaryType = 'arraybuffer';
    this.ws = ws;
    ws.onopen = () => {
      this.tries = 0;
      // The snapshot that follows is the whole screen.
      this.term.reset();
      this.show('connected');
    };
    ws.onmessage = (e) => {
      const b = new Uint8Array(e.data);
      if (b[0] === 1) {
        this.govern(JSON.parse(decoder.decode(b.subarray(1))));
      } else {
        this.term.write(b.subarray(1));
      }
    };
    ws.onclose = (e) => {
      if (this.ws !== ws) {
        return;
      }
      this.ws = null;
      if (e.code === 1000) {
        this.show('ended');
        return;
      }
      this.show('disconnected');
      // Reattach in the role last held; before any control frame, as asked.
      const view = this.owner === undefined ? this.viewing : !this.owner;
      this.retry = setTimeout(() => this.connect(view), delays[Math.min(this.tries++, delays.length - 1)]);
    };
  }
}
