// dsh-upload (DH-D-UICORE-8): wraps the plain upload form. With the module a
// file picked, dropped on the element its for attribute names, or pasted there
// is posted at once, one XMLHttpRequest per file in first-in-first-out order,
// with a <progress> row, cancel, and retry from the first byte. Each stored
// file's chip joins the list its chips attribute selects. While the queue is
// not empty the element carries busy and raises dsh:upload-busy on a change.
// max-bytes refuses a larger file before it is sent; the host enforces limits.
// A gallery file dropped there (application/x-dsh-attachment) is staged by
// reference instead, through session.attach.
const refType = 'application/x-dsh-attachment';

export default class extends HTMLElement {
  connectedCallback() {
    if (this.wired) {
      return;
    }
    const form = this.querySelector('form');
    const input = form && form.querySelector('input[type="file"]');
    if (!input) {
      return;
    }
    this.wired = true;
    this.form = form;
    this.queue = [];
    this.list = document.createElement('ul');
    this.list.className = 'upload-queue';
    this.list.setAttribute('aria-live', 'polite');
    this.append(this.list);
    const add = (files) => {
      for (const f of files || []) {
        this.add(f);
      }
    };
    input.addEventListener('change', () => {
      add(input.files);
      input.value = '';
    });
    form.addEventListener('submit', (e) => {
      e.preventDefault();
      add(input.files);
      input.value = '';
    });
    const target = document.getElementById(this.getAttribute('for')) || this;
    const kind = (e) => e.dataTransfer ? Array.from(e.dataTransfer.types) : [];
    target.addEventListener('dragover', (e) => {
      const t = kind(e);
      if (t.includes('Files') || t.includes(refType)) {
        e.preventDefault();
      }
    });
    target.addEventListener('drop', (e) => {
      if (e.dataTransfer && e.dataTransfer.files.length) {
        e.preventDefault();
        add(e.dataTransfer.files);
        return;
      }
      if (kind(e).includes(refType)) {
        e.preventDefault();
        this.reference(e.dataTransfer.getData(refType));
      }
    });
    target.addEventListener('paste', (e) => {
      if (e.clipboardData && e.clipboardData.files.length) {
        e.preventDefault();
        add(e.clipboardData.files);
      }
    });
  }

  label(name, fallback) {
    return this.getAttribute('label-' + name) || fallback;
  }

  // reference stages a file this session already stores, dragged from a
  // gallery (dsh-filedrag), through session.attach (the upload action's
  // sibling, /sessions/{sid}/attachments): its ref and name are posted, never
  // its bytes, and the chip joins the list as an upload's does.
  reference(data) {
    let a;
    try {
      a = JSON.parse(data);
    } catch {
      return;
    }
    if (!a || !a.ref) {
      return;
    }
    const row = document.createElement('li');
    const note = document.createElement('span');
    note.className = 'upload-error';
    const name = document.createElement('span');
    name.textContent = a.name || a.ref;
    row.append(name, note);
    this.list.append(row);
    const body = new URLSearchParams();
    const token = this.form.querySelector('input[name="_token"]');
    if (token) {
      body.append('_token', token.value);
    }
    body.append('ref', a.ref);
    body.append('name', a.name || a.ref);
    fetch(this.form.action.replace(/\/uploads$/, '/attachments'), {
      method: 'POST',
      credentials: 'same-origin',
      headers: { Accept: 'application/json' },
      body,
    }).then((r) => {
      if (!r.ok) {
        throw new Error(String(r.status));
      }
      return r.json();
    }).then((out) => {
      this.chips(out.attachments || []);
      row.remove();
    }, (err) => {
      note.textContent = this.label('failed', 'Upload failed') + ' (' + err.message + ')';
    });
  }

  add(file) {
    const row = document.createElement('li');
    const name = document.createElement('span');
    name.textContent = file.name;
    const bar = document.createElement('progress');
    bar.max = file.size || 1;
    bar.value = 0;
    const act = document.createElement('button');
    act.type = 'button';
    const note = document.createElement('span');
    note.className = 'upload-error';
    row.append(name, bar, act, note);
    this.list.append(row);
    const job = { file, row, bar, act, note };
    const max = Number(this.getAttribute('max-bytes')) || 0;
    if (max && file.size > max) {
      this.fail(job, this.label('too-large', 'Too large'));
      return;
    }
    this.enqueue(job);
  }

  enqueue(job) {
    job.note.textContent = '';
    job.bar.value = 0;
    job.act.textContent = this.label('cancel', 'Cancel');
    job.act.onclick = () => this.cancel(job);
    this.queue.push(job);
    this.changed();
    if (this.queue.length === 1) {
      this.send(job);
    }
  }

  send(job) {
    const body = new FormData();
    const token = this.form.querySelector('input[name="_token"]');
    if (token) {
      body.append('_token', token.value);
    }
    body.append('file', job.file, job.file.name);
    const x = new XMLHttpRequest();
    job.xhr = x;
    x.open('POST', this.form.action);
    x.setRequestHeader('Accept', 'application/json');
    x.upload.onprogress = (e) => {
      job.bar.value = e.loaded;
    };
    x.onload = () => {
      if (x.status !== 200) {
        this.done(job, this.label('failed', 'Upload failed') + ' (' + x.status + ')');
        return;
      }
      let out = [];
      try {
        out = JSON.parse(x.responseText).attachments || [];
      } catch {
        this.done(job, this.label('failed', 'Upload failed'));
        return;
      }
      this.chips(out);
      job.row.remove();
      this.done(job);
    };
    x.onerror = () => this.done(job, this.label('failed', 'Upload failed'));
    x.onabort = () => this.done(job, this.label('cancelled', 'Cancelled'));
    x.send(body);
  }

  cancel(job) {
    if (this.queue[0] === job && job.xhr) {
      job.xhr.abort();
      return;
    }
    this.queue = this.queue.filter((j) => j !== job);
    this.fail(job, this.label('cancelled', 'Cancelled'));
    this.changed();
  }

  done(job, err) {
    job.xhr = null;
    this.queue = this.queue.filter((j) => j !== job);
    if (err) {
      this.fail(job, err);
    }
    this.changed();
    if (this.queue.length) {
      this.send(this.queue[0]);
    }
  }

  fail(job, text) {
    job.note.textContent = text;
    job.act.textContent = this.label('retry', 'Retry');
    job.act.onclick = () => this.enqueue(job);
  }

  chips(list) {
    const ul = document.querySelector(this.getAttribute('chips'));
    if (!ul) {
      return;
    }
    for (const a of list) {
      const li = document.createElement('li');
      li.dataset.ref = a.ref;
      li.textContent = a.name || a.ref;
      ul.append(li);
    }
    ul.hidden = false;
  }

  changed() {
    const busy = this.queue.length > 0;
    if (busy !== this.hasAttribute('busy')) {
      this.toggleAttribute('busy', busy);
      this.dispatchEvent(new CustomEvent('dsh:upload-busy', { bubbles: true, detail: { busy } }));
    }
  }
}
