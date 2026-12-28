// The voice-input island <dsh-voice> (C207, x-cua-browser-voice.md §6.1). A
// click asks for the microphone and records with a level meter, Cancel and
// Stop; Escape, hiding the page or removing the element discards, and so does
// a microphone that ends by itself, which the control then says. Stop
// resamples the capture to the canonical recording (16 kHz mono 16-bit WAV)
// and posts it as the part "audio" to the action with the draft revision
// captured when recording began. The text goes to the composer only while the
// composer form named by "for" still carries that revision and the text it
// held then (an edit not yet saved counts as a change), and only through
// a dsh:insert-text event, which the composer island takes at its caret as one
// undo step (P-35); with no island to take it, the text is appended to the
// stored draft through composer.draft at that revision and the composer is
// redrawn through composer.view. A moved draft (a 409) keeps the text here
// with Insert and Discard; without the island, Insert keeps text typed on the
// page and not yet stored. A discard also drops a microphone still being opened
// and a transcription still in flight: neither starts nor inserts after it.
// One recording is handled at a time: Record is off from Stop until its text is
// in the draft, discarded or failed, and while a text is offered, so a later
// recording never drops an earlier one's text.
// It never writes into the textarea and never sends.
const RATE = 16000;
const DEVICE = 'dsh.voice:device';

export default class Voice extends HTMLElement {
  connectedCallback() {
    if (this.record) return;
    this.record = this.button('record', () => this.start());
    this.bar = document.createElement('span');
    this.bar.className = 'voice-bar';
    this.bar.hidden = true;
    this.level = document.createElement('meter');
    this.level.max = 1;
    this.bar.append(this.level, this.button('cancel', () => this.stop(false)), this.button('stop', () => this.stop(true)));
    this.offer = document.createElement('span');
    this.offer.className = 'voice-offer';
    this.offer.hidden = true;
    this.note = document.createElement('span');
    this.note.className = 'voice-note';
    this.note.setAttribute('role', 'status');
    this.append(this.record, this.bar, this.offer, this.note);
    this.gen = this.gen || 0;
    this.busy = null;
    this.onKey = (e) => { if (e.key === 'Escape' && (this.stream || this.opening || this.dataset.state)) this.stop(false); };
    this.onHide = () => { if (document.visibilityState === 'hidden') this.stop(false); };
    document.addEventListener('keydown', this.onKey);
    document.addEventListener('visibilitychange', this.onHide);
    this.dataset.ready = 'yes';
  }

  disconnectedCallback() {
    this.stop(false);
    document.removeEventListener('keydown', this.onKey);
    document.removeEventListener('visibilitychange', this.onHide);
    this.replaceChildren();
    this.record = null;
  }

  button(name, act) {
    const b = document.createElement('button');
    b.type = 'button';
    b.className = 'voice-' + name;
    b.textContent = this.getAttribute('label-' + name) || name;
    b.addEventListener('click', act);
    return b;
  }

  form() { return document.getElementById(this.getAttribute('for') || 'composer-form'); }

  // hold keeps Record off until free is given what it returned. A discard frees
  // it earlier, after which the older operation's free changes nothing.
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
    this.draft = form.elements.text ? form.elements.text.value : '';
    const gen = this.gen;
    this.note.textContent = '';
    const id = device();
    this.opening = true;
    let stream;
    try {
      stream = await navigator.mediaDevices.getUserMedia({ audio: id ? { deviceId: id } : true });
    } catch (e) {
      if (gen === this.gen && this.isConnected) this.note.textContent = (this.getAttribute('label-denied') || '') + ' ' + ((e && e.message) || '');
      return;
    } finally {
      this.opening = false;
    }
    // Discarded while the microphone was being opened: release it unused.
    if (gen !== this.gen || !this.isConnected) { stream.getTracks().forEach((t) => t.stop()); return; }
    this.stream = stream;
    try {
      this.capture(stream);
    } catch (e) {
      this.release();
      this.note.textContent = (this.getAttribute('label-failed') || '') + ' ' + ((e && e.message) || '');
    }
  }

  // capture records stream, at most max-seconds of it: the block that reaches
  // the limit is cut there, so an automatic stop is never over it.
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
    // The browser ended the track (the page's own stop gives no event): what
    // was heard is incomplete. An earlier recording's track changes nothing.
    const lost = () => {
      if (this.stream !== stream) return;
      this.stop(false);
      this.note.textContent = this.getAttribute('label-lost') || '';
    };
    track.addEventListener('ended', lost);
    if (track.readyState === 'ended') lost();
  }

  // stop releases the microphone; with keep the capture is posted, otherwise
  // it is dropped along with any microphone being opened and any transcription
  // in flight (the generation they captured is no longer current).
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

  // release lets the microphone and the audio context go, however far capture
  // got with them, and shows the control idle.
  release() {
    this.stream.getTracks().forEach((t) => t.stop());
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
    if (!form || (max && body.byteLength > max)) {
      this.note.textContent = this.getAttribute('label-failed') || '';
      return;
    }
    const data = new FormData();
    const token = form.querySelector('input[name="_token"]');
    if (token) data.append('_token', token.value);
    data.append('audio', new Blob([body], { type: 'audio/wav' }), 'speech.wav');
    this.dataset.state = 'transcribing';
    let res, html;
    try {
      res = await fetch(this.getAttribute('action') + '?revision=' + encodeURIComponent(rev),
        { method: 'POST', body: data, credentials: 'same-origin', headers: { Accept: 'text/html' } });
      html = await res.text();
    } catch (_) {
      res = null;
    }
    if (gen !== this.gen || !this.isConnected) return;
    delete this.dataset.state;
    const doc = html ? new DOMParser().parseFromString(html, 'text/html') : null;
    const out = doc && doc.querySelector('#speech-transcript');
    if (!res || !res.ok || !out) {
      const why = doc ? doc.body.textContent.trim() : '';
      this.note.textContent = why || this.getAttribute('label-failed') || '';
      return;
    }
    await this.place(out.textContent, out.dataset.revision, draft);
  }

  // place gives text to the composer when the form still carries the revision
  // and the text it was recorded over, and offers it otherwise.
  async place(text, rev, draft) {
    const form = this.form();
    const same = form && rev === form.dataset.rev && (!form.elements.text || form.elements.text.value === draft);
    const got = text && same ? await deliver(form, text, rev) : 'stale';
    if (got === 'saved') this.saved();
    else if (got !== 'done' && this.isConnected) this.keep(text, got);
  }

  // saved says the draft holds the text though the page does not show it. The
  // text is not offered, for Insert would append it again. The form keeps the
  // revision it was drawn at, so nothing saved from it overwrites the text: a
  // later append is refused (409) and offered over the draft as stored.
  saved() {
    this.note.textContent = this.getAttribute('label-saved') || '';
  }

  // keep offers text with Insert, over the draft as it now is, and Discard.
  keep(text, why) {
    this.note.textContent = this.getAttribute(why === 'stale' ? 'label-changed' : 'label-failed') || '';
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
      if (got === 'saved') this.saved();
      else if (this.isConnected) this.note.textContent = this.getAttribute(got === 'stale' ? 'label-changed' : 'label-failed') || '';
    });
    this.offer.replaceChildren(kept, ins, this.button('discard', done));
    this.offer.hidden = false;
    this.gate();
  }
}

// deliver gives text to the composer of form: 'done' once the composer island
// took the dsh:insert-text event (it calls preventDefault) or, with none to
// take it, once composer.draft stored the draft's text with text appended at
// rev and the composer was redrawn; 'saved' when the draft was stored but not
// redrawn; 'stale' for a draft moved past rev (409); 'failed' otherwise. A null rev appends to the stored draft at its revision,
// or, when the form holds text it was not drawn with, to that text at the form's
// revision, so neither it nor a draft saved elsewhere is overwritten. The field
// is read-only meanwhile: text typed then would be lost to the redraw.
async function deliver(form, text, rev) {
  const ev = new CustomEvent('dsh:insert-text', { detail: { text }, bubbles: true, cancelable: true });
  if (!form.dispatchEvent(ev)) return 'done';
  const f = form.elements;
  let draft = { text: f.text ? f.text.value : '', rev: rev === null ? form.dataset.rev : rev, requestId: f.requestId ? f.requestId.value : '' };
  if (f.text) f.text.readOnly = true;
  let got = 'failed';
  try {
    if (rev === null && (!f.text || f.text.value === f.text.defaultValue)) draft = await stored(form);
    const body = new URLSearchParams({ _token: f._token.value, text: draft.text + text, rev: draft.rev, requestId: draft.requestId });
    const r = await fetch(form.dataset.draft, { method: 'PUT', body, credentials: 'same-origin', headers: { Accept: 'application/json' } });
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

// device is the microphone used last, remembering id when given; where the page
// may not store (or the store is full) nothing is remembered.
function device(id) {
  try {
    if (id) localStorage.setItem(DEVICE, id);
    return localStorage.getItem(DEVICE);
  } catch (_) {
    return null;
  }
}

// view reads form's composer as composer.view draws it now.
async function view(form) {
  const r = await fetch(form.dataset.view, { credentials: 'same-origin', cache: 'no-store', headers: { Accept: 'text/html' } });
  if (!r.ok) throw new Error('composer view: ' + r.status);
  const tpl = document.createElement('template');
  tpl.innerHTML = await r.text();
  return tpl.content;
}

// stored is the draft composer.view draws: its text, revision and request id.
async function stored(form) {
  const g = (await view(form)).querySelector('form.composer-form');
  if (!g) throw new Error('composer view: no form');
  return { text: g.elements.text.value, rev: g.elements.rev.value, requestId: g.elements.requestId.value };
}

// redraw puts composer.view's answer in place of form's composer.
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
  const str = (at, s) => { for (let i = 0; i < s.length; i++) v.setUint8(at + i, s.charCodeAt(i)); };
  str(0, 'RIFF'); v.setUint32(4, 36 + n * 2, true); str(8, 'WAVE');
  str(12, 'fmt '); v.setUint32(16, 16, true); v.setUint16(20, 1, true); v.setUint16(22, 1, true);
  v.setUint32(24, RATE, true); v.setUint32(28, RATE * 2, true); v.setUint16(32, 2, true); v.setUint16(34, 16, true);
  str(36, 'data'); v.setUint32(40, n * 2, true);
  for (let i = 0; i < n; i++) {
    const s = Math.max(-1, Math.min(1, all[Math.min(total - 1, Math.floor(i * rate / RATE))] || 0));
    v.setInt16(44 + i * 2, s < 0 ? s * 0x8000 : s * 0x7fff, true);
  }
  return buf;
}
