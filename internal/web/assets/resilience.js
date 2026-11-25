(() => {
  'use strict';

  // One POST at a time. The buttons are disabled after the browser has built
  // the form data (a disabled submitter would drop its name/value), and are
  // released when the page comes back from the history cache or the request
  // never finished.
  let submitting = null;
  let release = () => {};

  document.addEventListener('submit', (event) => {
    const form = event.target;
    if (!(form instanceof HTMLFormElement) || event.defaultPrevented) return;
    if (form.method.toLowerCase() !== 'post') return;
    if (submitting) {
      event.preventDefault();
      return;
    }
    submitting = form;
    form.setAttribute('aria-busy', 'true');
    const locked = [];
    const timer = setTimeout(() => {
      form.querySelectorAll('button:not([disabled])').forEach((button) => {
        button.disabled = true;
        locked.push(button);
      });
    }, 0);
    const patience = Number(form.dataset.patience) || 30000;
    const reset = setTimeout(() => release(), patience);
    release = () => {
      clearTimeout(timer);
      clearTimeout(reset);
      locked.forEach((button) => { button.disabled = false; });
      form.removeAttribute('aria-busy');
      submitting = null;
      release = () => {};
    };
  });

  window.addEventListener('pageshow', (event) => {
    if (event.persisted) release();
  });

  // A validation message may sit far from the button that was pressed.
  const notice = document.querySelector('[data-focus-on-load]');
  if (notice) {
    notice.focus({ preventScroll: true });
    notice.scrollIntoView({ block: 'center' });
  }

  // htmx drops failed responses silently; say so and offer a way out.
  const banner = document.getElementById('connection-alert');
  if (!banner) return;
  const text = banner.querySelector('p');
  let dismissed = false;

  const show = (message) => {
    if (dismissed) return;
    text.textContent = message;
    banner.hidden = false;
  };
  const hide = () => {
    banner.hidden = true;
    dismissed = false;
  };

  banner.querySelector('[data-reload]').addEventListener('click', () => location.reload());
  banner.querySelector('[data-dismiss]').addEventListener('click', () => {
    banner.hidden = true;
    dismissed = true;
  });

  const offline = 'Sem resposta do Tecnomail. Confira se o programa continua aberto nesta estação e tente de novo.';
  document.addEventListener('htmx:sendError', () => show(offline));
  document.addEventListener('htmx:timeout', () => show('O Tecnomail demorou para responder. Tente de novo em instantes.'));
  document.addEventListener('htmx:responseError', (event) => {
    const status = event.detail.xhr ? event.detail.xhr.status : 0;
    if (status === 401 || status === 403) show('A sessão expirou. Recarregue a página para continuar.');
    else if (status === 429) show('Muitas tentativas seguidas. Aguarde alguns segundos.');
    else show('Não foi possível atualizar esta tela. Recarregue a página e tente de novo.');
  });
  document.addEventListener('htmx:afterRequest', (event) => {
    if (event.detail.successful) hide();
  });
})();
