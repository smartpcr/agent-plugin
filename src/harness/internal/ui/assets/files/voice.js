// The voice-input island <dsh-voice> (C207): it records, posts the recording
// and gives the text to the composer form named by "for". Package voiceinput
// (x/voiceinput) documents its rules. It never writes into the textarea and
// never sends.
const RATE = 16000;
const DEVICE = 'dsh.voice:device';

export default class Voice extends HTMLElement {
  connectedCallback() {
    if (this.record) return;
    this.record = this.button('record', () => this.start());
    this.bar = this.span('bar');
    this.level = document.createElement('meter');
    this.level.max = 1;
    this.bar.append(this.level, this.button('cancel', () => this.stop(false)), this.button('stop', () => this.stop(true)));
    this.offer = this.span('offer');
    this.note = this.span('note');
    this.note.hidden = false;
    this.note.setAttribute('role', 'status');
    this.append(this.record, this.bar, this.offer, this.note);
    this.gen = this.gen || 0;
    this.busy = null;
    this.on = {
      keydown: (e) => { if (e.key === 'Escape' && (this.stream || this.opening || this.dataset.state)) this.stop(false); },
      visibilitychange: () => { if (document.visibilityState === 'hidden') this.stop(false); },
    };
    for (const k in this.on) document.addEventListener(k, this.on[k]);
    this.dataset.ready = 'yes';
  }

  disconnectedCallback() {
    this.stop(false);
    for (const k in this.on) document.removeEventListener(k, this.on[k]);
    this.replaceChildren();
    this.record = null;
  }

  span(name) {
    const e = document.createElement('span');
    e.className = 'voice-' + name;
    e.hidden = true;
    return e;
  }

  // live reports whether no discard came after gen and the element is in the page.
  live(gen) { return gen === this.gen && this.isConnected; }

  label(name) { return this.getAttribute('label-' + name) || ''; }

  // say shows the label name, with the message of e when it has one.
  say(name, e) { this.note.textContent = this.label(name) + (e && e.message ? ' ' + e.message : ''); }

  button(name, act) {
    const b = document.createElement('button');
    b.type = 'button';
    b.className = 'voice-' + name;
    b.textContent = this.label(name) || name;
    b.addEventListener('click', act);
    return b;
  }

  form() { return document.getElementById(this.getAttribute('for') || 'composer-form'); }

  // hold keeps Record off until free is given what it returned; a discard frees
  // it earlier.
  hold() {
    this.busy = {};
    this.gate();
    return this.busy;
  }

  free(op) {
    if (this.busy !== op) return;
    this.busy = null;
    this.gate();
  }

  gate() { if (this.record) this.record.disabled = !!this.busy || !this.offer.hidden; }

  async start() {
    const form = this.form();
    if (this.stream || this.opening || this.busy || !this.offer.hidden || !form) return;
    this.rev = form.dataset.rev;
    this.draft = typed(form);
    const gen = this.gen;
    this.note.textContent = '';
    const id = device();
    this.opening = true;
    let stream;
    try {
      stream = await navigator.mediaDevices.getUserMedia({ audio: id ? { deviceId: id } : true });
    } catch (e) {
      if (this.live(gen)) this.say('denied', e);
      return;
    } finally {
      this.opening = false;
    }
    // Discarded while the microphone was being opened: release it unused.
    if (!this.live(gen)) { mute(stream); return; }
    this.stream = stream;
    try {
      this.capture(stream);
    } catch (e) {
      this.release();
      this.say('failed', e);
    }
  }

  // capture records stream, cut at max-seconds.
  capture(stream) {
    const track = stream.getAudioTracks()[0];
    device(track && track.getSettings().deviceId);
    this.ctx = new AudioContext();
    const src = this.ctx.createMediaStreamSource(stream);
    const node = this.ctx.createScriptProcessor(4096, 1, 1);
    const limit = Number(this.getAttribute('max-seconds') || 120) * this.ctx.sampleRate;
    this.chunks = [];
    this.samples = 0;
    node.onaudioprocess = (e) => {
      if (!this.chunks) return;
      const d = e.inputBuffer.getChannelData(0).subarray(0, limit - this.samples);
      this.chunks.push(new Float32Array(d));
      this.samples += d.length;
      let peak = 0;
      for (const v of d) peak = Math.max(peak, Math.abs(v));
      this.level.value = peak;
      if (this.samples >= limit) this.stop(true);
    };
    src.connect(node);
    node.connect(this.ctx.destination);
    this.record.hidden = true;
    this.bar.hidden = false;
    this.dataset.state = 'recording';
    if (!track) return;
    // The browser ended the track: what was heard is incomplete.
    const lost = () => {
      if (this.stream !== stream) return;
      this.stop(false);
      this.say('lost');
    };
    track.addEventListener('ended', lost);
    if (track.readyState === 'ended') lost();
  }

  // stop releases the microphone and posts the capture; without keep it drops
  // that, a microphone being opened and a transcription in flight (gen moves).
  stop(keep) {
    this.gen++;
    if (!keep && this.dataset.state === 'transcribing') {
      delete this.dataset.state;
      this.free(this.busy);
    }
    if (!this.stream) return;
    const rate = this.ctx.sampleRate;
    const chunks = this.chunks;
    this.release();
    if (!keep) return;
    const body = wav(chunks, rate);
    const op = this.hold();
    this.post(body, this.rev, this.draft).finally(() => this.free(op));
  }

  // release lets the microphone go and shows the control idle.
  release() {
    mute(this.stream);
    this.stream = null;
    if (this.ctx) this.ctx.close();
    this.ctx = null;
    this.chunks = null;
    this.bar.hidden = true;
    this.record.hidden = false;
    delete this.dataset.state;
  }

  async post(body, rev, draft) {
    const gen = this.gen;
    const form = this.form();
    const max = Number(this.getAttribute('max-bytes') || 0);
    if (!form || (max && body.byteLength > max)) return this.say('failed');
    const data = new FormData();
    const token = form.querySelector('input[name="_token"]');
    if (token) data.append('_token', token.value);
    data.append('audio', new Blob([body], { type: 'audio/wav' }), 'speech.wav');
    this.dataset.state = 'transcribing';
    let res, html;
    try {
      res = await fetch(this.getAttribute('action') + '?revision=' + encodeURIComponent(rev),
        { method: 'POST', body: data, headers: { Accept: 'text/html' } });
      html = await res.text();
    } catch (_) {
      res = null;
    }
    if (!this.live(gen)) return;
    delete this.dataset.state;
    const doc = html ? new DOMParser().parseFromString(html, 'text/html') : null;
    const out = doc && doc.querySelector('#speech-transcript');
    if (!res || !res.ok || !out) {
      this.note.textContent = (doc && doc.body.textContent.trim()) || this.label('failed');
      return;
    }
    await this.place(out.textContent, out.dataset.revision, draft);
  }

  // place delivers text to a form still as it was recorded over, or offers it.
  async place(text, rev, draft) {
    const form = this.form();
    const same = form && rev === form.dataset.rev && typed(form) === draft;
    const got = text && same ? await deliver(form, text, rev) : 'stale';
    // A saved text is not offered: Insert would append it again.
    if (got === 'saved') this.say('saved');
    else if (got !== 'done' && this.isConnected) this.keep(text, got);
  }

  keep(text, why) {
    const refused = (got) => this.say(got === 'stale' ? 'changed' : 'failed');
    refused(why);
    const kept = document.createElement('q');
    kept.textContent = text;
    const done = () => { this.offer.replaceChildren(); this.offer.hidden = true; this.note.textContent = ''; this.gate(); };
    const ins = this.button('insert', async () => {
      if (this.busy) return;
      const op = this.hold();
      const f = this.form();
      const got = f ? await deliver(f, text, null) : 'failed';
      this.free(op);
      if (got === 'done' || got === 'saved') done();
      if (got === 'done') return;
      if (got === 'saved') this.say('saved');
      else if (this.isConnected) refused(got);
    });
    this.offer.replaceChildren(kept, ins, this.button('discard', done));
    this.offer.hidden = false;
    this.gate();
  }
}

// typed is the text form's field holds now.
const typed = (form) => (form.elements.text ? form.elements.text.value : '');

const mute = (stream) => stream.getTracks().forEach((t) => t.stop());

// deliver gives text to the composer of form: 'done' once the island took the
// event or the draft was stored and redrawn, 'saved' when stored but not
// redrawn, 'stale' after a 409. A null rev appends to the stored draft, or to
// the form's text when that was edited.
async function deliver(form, text, rev) {
  const ev = new CustomEvent('dsh:insert-text', { detail: { text }, bubbles: true, cancelable: true });
  if (!form.dispatchEvent(ev)) return 'done';
  const f = form.elements;
  let draft = { text: typed(form), rev: rev === null ? form.dataset.rev : rev, requestId: f.requestId ? f.requestId.value : '' };
  // Text typed meanwhile would be lost to the redraw.
  if (f.text) f.text.readOnly = true;
  let got = 'failed';
  try {
    if (rev === null && (!f.text || f.text.value === f.text.defaultValue)) draft = await stored(form);
    const body = new URLSearchParams({ _token: f._token.value, text: draft.text + text, rev: draft.rev, requestId: draft.requestId });
    const r = await fetch(form.dataset.draft, { method: 'PUT', body, headers: { Accept: 'application/json' } });
    if (r.status === 409) return 'stale';
    if (!r.ok) return got;
    got = 'saved';
    await redraw(form);
    return 'done';
  } catch (_) {
    return got;
  } finally {
    if (f.text) f.text.readOnly = false;
  }
}

// device is the microphone used last, remembering id when given and storable.
function device(id) {
  try {
    if (id) localStorage.setItem(DEVICE, id);
    return localStorage.getItem(DEVICE);
  } catch (_) {
    return null;
  }
}

async function view(form) {
  const r = await fetch(form.dataset.view, { cache: 'no-store', headers: { Accept: 'text/html' } });
  if (!r.ok) throw new Error('composer view: ' + r.status);
  const tpl = document.createElement('template');
  tpl.innerHTML = await r.text();
  return tpl.content;
}

// stored is the draft composer.view draws.
async function stored(form) {
  const g = (await view(form)).querySelector('form.composer-form');
  if (!g) throw new Error('composer view: no form');
  return { text: g.elements.text.value, rev: g.elements.rev.value, requestId: g.elements.requestId.value };
}

async function redraw(form) {
  const old = form.closest('dsh-composer') || form.closest('.composer');
  const next = (await view(form)).firstElementChild;
  if (!old || !next || !old.isConnected) return;
  old.replaceWith(next);
  if (window.htmx) window.htmx.process(next);
}

// wav is chunks at rate resampled to the canonical recording.
function wav(chunks, rate) {
  const total = chunks.reduce((n, c) => n + c.length, 0);
  const all = new Float32Array(total);
  let o = 0;
  for (const c of chunks) { all.set(c, o); o += c.length; }
  const n = Math.floor(total * RATE / rate);
  const buf = new ArrayBuffer(44 + n * 2);
  const v = new DataView(buf);
  // "RIFF", size, "WAVE", "fmt ", 16, PCM and mono, rate, bytes a second,
  // 2-byte frames of 16 bits, "data", size.
  [0x46464952, 36 + n * 2, 0x45564157, 0x20746d66, 16, 0x10001, RATE, RATE * 2, 0x100002, 0x61746164, n * 2]
    .forEach((x, i) => v.setUint32(i * 4, x, true));
  for (let i = 0; i < n; i++) {
    const s = Math.max(-1, Math.min(1, all[Math.min(total - 1, Math.floor(i * rate / RATE))] || 0));
    v.setInt16(44 + i * 2, s < 0 ? s * 0x8000 : s * 0x7fff, true);
  }
  return buf;
}
