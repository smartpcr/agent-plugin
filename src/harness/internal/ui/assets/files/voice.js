// The voice-input island <dsh-voice> (C207, x-cua-browser-voice.md §6.1). A
// click asks for the microphone and records with a level meter, Cancel and
// Stop; Escape, hiding the page or removing the element discards. Stop
// resamples the capture to the canonical recording (16 kHz mono 16-bit WAV)
// and posts it as the part "audio" to the action with the draft revision
// captured when recording began. The text is inserted at the caret, as one
// undo step, only while the composer form named by "for" still carries that
// revision; otherwise it is offered with Insert and Discard. It never sends.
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
    this.onKey = (e) => { if (e.key === 'Escape' && this.stream) this.stop(false); };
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

  async start() {
    const form = this.form();
    if (this.stream || this.opening || !form) return;
    this.rev = form.dataset.rev;
    // The caret when dictation began: an insertion over the same revision is
    // over the same text, so it goes there whatever took the focus since.
    const ta = form.elements.text;
    this.caret = ta && ta.selectionStart != null ? [ta.selectionStart, ta.selectionEnd] : null;
    this.note.textContent = '';
    this.offer.hidden = true;
    const id = localStorage.getItem(DEVICE);
    this.opening = true;
    let stream;
    try {
      stream = await navigator.mediaDevices.getUserMedia({ audio: id ? { deviceId: id } : true });
    } catch (e) {
      this.note.textContent = (this.getAttribute('label-denied') || '') + ' ' + ((e && e.message) || '');
      return;
    } finally {
      this.opening = false;
    }
    if (!this.isConnected) { stream.getTracks().forEach((t) => t.stop()); return; }
    this.stream = stream;
    const track = stream.getAudioTracks()[0];
    const dev = track && track.getSettings().deviceId;
    if (dev) localStorage.setItem(DEVICE, dev);
    this.ctx = new AudioContext();
    const src = this.ctx.createMediaStreamSource(stream);
    const node = this.ctx.createScriptProcessor(4096, 1, 1);
    const limit = Number(this.getAttribute('max-seconds') || 120) * this.ctx.sampleRate;
    this.chunks = [];
    this.samples = 0;
    node.onaudioprocess = (e) => {
      if (!this.chunks) return;
      const d = e.inputBuffer.getChannelData(0);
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
  }

  // stop releases the microphone; with keep the capture is posted, otherwise
  // it is dropped.
  stop(keep) {
    if (!this.stream) return;
    this.stream.getTracks().forEach((t) => t.stop());
    this.stream = null;
    const rate = this.ctx.sampleRate;
    this.ctx.close();
    this.ctx = null;
    const chunks = this.chunks;
    this.chunks = null;
    this.bar.hidden = true;
    this.record.hidden = false;
    delete this.dataset.state;
    if (keep) this.post(wav(chunks, rate), this.rev, this.caret);
  }

  async post(body, rev, caret) {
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
    delete this.dataset.state;
    if (!this.isConnected) return;
    const doc = html ? new DOMParser().parseFromString(html, 'text/html') : null;
    const out = doc && doc.querySelector('#speech-transcript');
    if (!res || !res.ok || !out) {
      const why = doc ? doc.body.textContent.trim() : '';
      this.note.textContent = why || this.getAttribute('label-failed') || '';
      return;
    }
    this.place(out.textContent, out.dataset.revision, caret);
  }

  // place inserts text at caret when the form still carries the revision it
  // was recorded over, and offers it otherwise.
  place(text, rev, caret) {
    const form = this.form();
    if (text && form && rev === form.dataset.rev && insert(form, text, caret)) return;
    this.note.textContent = this.getAttribute('label-changed') || '';
    const kept = document.createElement('q');
    kept.textContent = text;
    const done = () => { this.offer.replaceChildren(); this.offer.hidden = true; this.note.textContent = ''; };
    const ins = this.button('insert', () => { const f = this.form(); if (f && insert(f, text)) done(); });
    this.offer.replaceChildren(kept, ins, this.button('discard', done));
    this.offer.hidden = false;
  }
}

// insert puts text at the caret of form's draft (caret, a [start, end] of the
// same text, or the current one): a composer that handles dsh:insert-text
// takes it; otherwise the textarea gets it as one native edit.
function insert(form, text, caret) {
  const ev = new CustomEvent('dsh:insert-text', { detail: { text }, bubbles: true, cancelable: true });
  if (!form.dispatchEvent(ev)) return true;
  const t = form.elements.text;
  if (!t) return false;
  t.focus();
  if (caret) t.setSelectionRange(caret[0], caret[1]);
  if (t.offsetParent === null || !document.execCommand('insertText', false, text)) {
    t.setRangeText(text, t.selectionStart, t.selectionEnd, 'end');
    t.dispatchEvent(new Event('input', { bubbles: true }));
  }
  return true;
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
