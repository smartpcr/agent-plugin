// dsh-upload (DH-D-UICORE-8): wraps the plain upload form. With the module a
// file picked, dropped on the element its for attribute names, or pasted there
// is posted at once, one XMLHttpRequest per file in first-in-first-out order,
// with a <progress> row, cancel, and retry from the first byte. Each stored
// file's chip joins the list its chips attribute selects. While the queue is
// not empty the element carries busy and raises dsh:upload-busy on a change.
// max-bytes refuses a larger file before it is sent; the host enforces limits.
// A gallery file dropped there (application/x-dsh-attachment) is staged by
// reference instead, through session.attach, as a job of the same queue.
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
  // its bytes. It is a job of the same queue as an upload, so the element is
  // busy (and Send held) until the host has listed it on the draft, and its
  // end raises the dsh:upload-busy that makes the composer read the revision.
  reference(data) {
    let a;
    try {
      a = JSON.parse(data);
    } catch {
      return;
    }
    if (!a || typeof a.ref !== 'string' || !a.ref) {
      return;
    }
    const job = this.row(a.name || a.ref, 1);
    job.ref = { ref: a.ref, name: a.name || a.ref };
    this.enqueue(job);
  }

  add(file) {
    const job = this.row(file.name, file.size || 1);
    job.file = file;
    const max = Number(this.getAttribute('max-bytes')) || 0;
    if (max && file.size > max) {
      this.fail(job, this.label('too-large', 'Too large'));
      return;
    }
    this.enqueue(job);
  }

  // row is a job's queue row: its name, a progress bar of max units, its
  // cancel or retry button and its error note.
  row(label, max) {
    const row = document.createElement('li');
    const name = document.createElement('span');
    name.textContent = label;
    const bar = document.createElement('progress');
    bar.max = max;
    bar.value = 0;
    const act = document.createElement('button');
    act.type = 'button';
    const note = document.createElement('span');
    note.className = 'upload-error';
    row.append(name, bar, act, note);
    this.list.append(row);
    return { row, bar, act, note };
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
    const token = this.form.querySelector('input[name="_token"]');
    let body;
    let action = this.form.action;
    if (job.ref) {
      body = new URLSearchParams();
      if (token) {
        body.append('_token', token.value);
      }
      body.append('ref', job.ref.ref);
      body.append('name', job.ref.name);
      action = action.replace(/\/uploads$/, '/attachments');
    } else {
      body = new FormData();
      if (token) {
        body.append('_token', token.value);
      }
      body.append('file', job.file, job.file.name);
    }
    const x = new XMLHttpRequest();
    job.xhr = x;
    x.open('POST', action);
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

  // chips lists each stored file once, as the draft does: a ref already listed
  // keeps its place and name, its item replaced by a copy so that the composer
  // sees it staged again and can put back a chip taken out of the text.
  chips(list) {
    const ul = document.querySelector(this.getAttribute('chips'));
    if (!ul) {
      return;
    }
    for (const a of list) {
      const old = Array.from(ul.children).find((li) => li.dataset.ref === a.ref);
      if (old) {
        old.replaceWith(old.cloneNode(true));
        continue;
      }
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
