// dsh-notify (C157, DH-D-WEBAPP-4): the "this browser" notification choice.
// The click is the gesture a browser needs before it asks for permission; once
// granted the choice is the dsh-notify cookie, and a test notification shows it
// works. Without the module, or without the Notification API, the choice is
// read-only text.
export default class extends HTMLElement {
  connectedCallback() {
    if (this.wired || !('Notification' in window)) {
      return;
    }
    this.wired = true;
    const toggle = this.querySelector('[data-notify-toggle]');
    const test = this.querySelector('[data-notify-test]');
    const state = this.querySelector('[data-notify]');
    const isOn = () => state && state.dataset.notify === 'on';
    const send = () => {
      if (Notification.permission === 'granted') {
        new Notification(test ? test.dataset.title : 'dsh');
      }
    };
    const reload = () => {
      const card = this.closest('#this-browser');
      if (card && window.htmx && card.dataset.src) {
        window.htmx.ajax('GET', card.dataset.src, { target: card, swap: 'outerHTML' });
      }
    };
    if (toggle) {
      toggle.hidden = false;
      toggle.addEventListener('click', async () => {
        if (isOn()) {
          document.cookie = 'dsh-notify=; max-age=0; samesite=strict';
          reload();
          return;
        }
        if ((await Notification.requestPermission()) !== 'granted') {
          return;
        }
        document.cookie = 'dsh-notify=on; max-age=31536000; samesite=strict';
        send();
        reload();
      });
    }
    if (test && isOn()) {
      test.hidden = false;
      test.addEventListener('click', send);
    }
  }
}
