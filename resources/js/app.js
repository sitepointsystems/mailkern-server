// Mailkern admin UI: kebab menus, in-app modals, inline form validation, toasts, copy buttons and the
// small-screen navigation. No browser dialogs anywhere: every confirmation is an in-app modal (an
// architecture test refuses the browser's own dialog functions in templates and scripts).
(function () {
  'use strict';

  const qsa = (selector, root) => Array.from((root || document).querySelectorAll(selector));

  // --- Kebab menus ---------------------------------------------------------------------------------
  // The button sits in the row; its menu (aria-controls) sits in #kebab-layer at the end of <body>, so no
  // card or table with an overflow rule can clip it. The open menu is placed at a fixed position from
  // the button: below and right-aligned, flipped above when it would leave the bottom of the window,
  // shifted left or right to stay inside it. One menu is open at a time. Escape, a click outside,
  // scrolling and resizing close it; Escape and Tab give the focus back to the button. Arrow keys,
  // Home and End move through the items.
  const EDGE = 8;
  const GAP = 4;
  let open = null; // { button, menu }

  // The account menu (work item #719) uses the same code; its theme choices are menuitemradio items. The tenant
  // switcher's panel (#742) too: its search field ([data-menu-field]) comes first and takes the focus as it
  // opens; entries the search hides are skipped.
  const items = (menu) => qsa('[data-menu-field], [role="menuitem"], [role="menuitemradio"]', menu).filter((el) => !el.hidden);

  function place(button, menu) {
    const r = button.getBoundingClientRect();
    const width = document.documentElement.clientWidth;
    const height = document.documentElement.clientHeight;
    const m = menu.getBoundingClientRect();
    let top = r.bottom + GAP;
    let placement = 'below';
    if (top + m.height > height - EDGE && r.top - GAP - m.height >= EDGE) {
      top = r.top - GAP - m.height;
      placement = 'above';
    }
    top = Math.max(EDGE, Math.min(top, height - EDGE - m.height));
    let left = r.right - m.width;
    if (left < EDGE) left = r.left;
    left = Math.max(EDGE, Math.min(left, width - EDGE - m.width));
    menu.style.top = `${Math.round(top)}px`;
    menu.style.left = `${Math.round(left)}px`;
    menu.setAttribute('data-placement', placement);
  }

  function closeMenu(returnFocus) {
    if (!open) return;
    const { button, menu } = open;
    open = null;
    menu.hidden = true;
    button.setAttribute('aria-expanded', 'false');
    if (returnFocus) button.focus();
  }

  function openMenu(button) {
    const menu = document.getElementById(button.getAttribute('aria-controls'));
    if (!menu) return;
    closeMenu(false);
    menu.style.visibility = 'hidden';
    menu.hidden = false;
    place(button, menu);
    menu.style.visibility = '';
    button.setAttribute('aria-expanded', 'true');
    const at = button.getBoundingClientRect();
    open = { button, menu, x: at.left, y: at.top };
    const first = items(menu)[0];
    if (first) first.focus({ preventScroll: true });
  }

  // Kept for the modal opener: closes whatever menu is open, without moving the focus.
  function closeMenus() {
    closeMenu(false);
  }

  document.addEventListener('click', (event) => {
    const toggle = event.target.closest('[data-kebab-toggle], [data-menu-toggle]');
    if (toggle) {
      if (open && open.button === toggle) closeMenu(true); else openMenu(toggle);
      return;
    }
    if (open && !open.menu.contains(event.target)) closeMenu(false);
  });

  document.addEventListener('keydown', (event) => {
    if (!open) return;
    const list = items(open.menu);
    const index = list.indexOf(document.activeElement);
    const move = (to) => { event.preventDefault(); if (list.length) list[(to + list.length) % list.length].focus({ preventScroll: true }); };
    // In the search field, Home and End move the caret as they always do.
    if ((event.key === 'Home' || event.key === 'End') && document.activeElement && document.activeElement.hasAttribute('data-menu-field')) return;
    switch (event.key) {
      case 'Escape': event.preventDefault(); event.stopImmediatePropagation(); closeMenu(true); break;
      case 'Tab': event.preventDefault(); closeMenu(true); break;
      case 'ArrowDown': move(index + 1); break;
      case 'ArrowUp': move(index < 0 ? -1 : index - 1); break;
      case 'Home': move(0); break;
      case 'End': move(-1); break;
      default:
    }
  }, true);

  // Scrolling the page or a wide table moves the button away from its fixed menu, so the menu closes. A
  // scroll that leaves the button where it was (a touch browser nudging the tapped row into view as the
  // menu opens, or the menu's own scrolling) keeps it open.
  window.addEventListener('scroll', (event) => {
    if (!open || (event.target instanceof Node && open.menu.contains(event.target))) return;
    const now = open.button.getBoundingClientRect();
    if (Math.abs(now.left - open.x) > 1 || Math.abs(now.top - open.y) > 1) closeMenu(false);
  }, true);
  window.addEventListener('resize', () => closeMenu(false));

  // The tenant switcher's search narrows the recent tenants as it is typed in, without a page load; Enter
  // still searches all tenants (the form goes to /tenants?q=).
  document.addEventListener('input', (event) => {
    const field = event.target.closest && event.target.closest('[data-tenant-filter]');
    if (!field) return;
    const panel = field.closest('[data-tenant-panel]');
    const words = field.value.trim().toLowerCase();
    let shown = 0;
    qsa('[data-tenant-link]', panel).forEach((link) => {
      link.hidden = words !== '' && !link.textContent.toLowerCase().includes(words) && !link.getAttribute('data-tenant-link').toLowerCase().includes(words);
      if (!link.hidden) shown += 1;
    });
    const empty = panel.querySelector('[data-tenant-empty]');
    if (empty && qsa('[data-tenant-link]', panel).length) empty.hidden = shown > 0;
  });

  // --- Modals: [data-modal-url] loads a fragment from the server into #modal-root. ------------------
  const root = () => document.getElementById('modal-root');
  const FAILED = '<div class="card-body"><p class="alert-error">This could not be loaded. Reload the page and try again.</p><div class="mt-4 flex justify-end"><button type="button" class="btn-secondary" data-modal-close>Close</button></div></div>';

  // Where the focus goes back to when a modal closes (QA report 17): the control that opened it, or for a modal
  // opened from a row menu, that menu's ⋮ button.
  let returnTo = null;

  // A secret or a password shown once (an API key's secret, a signing secret, an app password, an initial
  // password) is not closed by Escape or a click outside without asking: the first such attempt says so in the
  // modal itself, with a "Close anyway" button; the modal's own close buttons close it at once.
  const shownOnce = (modal) => modal.hasAttribute('data-secret-modal') || modal.querySelector('[data-secret-modal], [data-initial-password]') !== null;
  function askBeforeClosing() {
    const modal = qsa('[data-modal]').find((m) => !m.hidden && shownOnce(m));
    if (!modal) return false;
    let warning = modal.querySelector('[data-close-warning]');
    if (!warning) {
      warning = document.createElement('div');
      warning.className = 'alert-warn mt-4 flex flex-wrap items-center justify-between gap-2';
      warning.setAttribute('role', 'alert');
      warning.setAttribute('data-close-warning', '');
      warning.innerHTML = '<span>This is shown only once. Copy it before you close: it cannot be shown again.</span>'
        + '<span class="flex gap-2"><button type="button" class="btn-secondary btn-sm" data-keep-open>Keep it open</button>'
        + '<button type="button" class="btn-danger btn-sm" data-close-anyway>Close anyway</button></span>';
      (modal.querySelector('.card-body') || modal.querySelector('.modal-panel') || modal).appendChild(warning);
      warning.querySelector('[data-close-anyway]').addEventListener('click', () => closeModal(true));
      warning.querySelector('[data-keep-open]').addEventListener('click', () => {
        warning.remove();
        const first = modal.querySelector('[data-copy], button');
        if (first) first.focus();
      });
    }
    warning.querySelector('[data-close-anyway]').focus();
    return true;
  }

  // The modal that is open, if any: one in #modal-root, or one the page opened as it loaded.
  const openModalElement = () => qsa('[data-modal]').find((m) => !m.hidden && m.isConnected) || null;

  function closeModal(force) {
    if (force !== true && askBeforeClosing()) return;
    let refresh = false;
    qsa('[data-modal]').forEach((modal) => {
      if (modal.parentElement && modal.parentElement.id === 'modal-root') {
        // A modal whose content changed the list (Add member) brings the new row in as it closes.
        if (modal.querySelector('[data-refresh-list]')) refresh = true;
        modal.remove();
      } else {
        modal.hidden = true;
      }
    });
    document.body.classList.remove('modal-open');
    if (refresh) refreshList();
    const back = returnTo;
    returnTo = null;
    if (back && back.isConnected) back.focus({ preventScroll: true });
  }

  // Tab and Shift+Tab stay inside an open modal (QA report 17): from the last control to the first and back.
  document.addEventListener('keydown', (event) => {
    if (event.key !== 'Tab') return;
    const modal = openModalElement();
    if (!modal) return;
    const focusable = qsa('a[href], button:not([disabled]), input:not([type="hidden"]):not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])', modal)
      .filter((el) => el.offsetParent !== null || el === document.activeElement);
    if (!focusable.length) { event.preventDefault(); return; }
    const first = focusable[0];
    const last = focusable[focusable.length - 1];
    if (!modal.contains(document.activeElement)) { event.preventDefault(); first.focus(); return; }
    if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last.focus(); }
    else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first.focus(); }
  });

  // Swaps the list region and the row menus for fresh ones from the same address, in place: the page
  // keeps its scroll position and nothing above the list moves.
  async function refreshList() {
    const region = document.querySelector('[data-list-region]');
    if (!region) return;
    const response = await fetch(window.location.href, { headers: { 'Accept': 'text/html' }, credentials: 'same-origin' });
    if (!response.ok) return;
    const fresh = new DOMParser().parseFromString(await response.text(), 'text/html');
    const freshRegion = fresh.querySelector('[data-list-region]');
    if (freshRegion) region.replaceWith(document.adoptNode(freshRegion));
    const layer = document.getElementById('kebab-layer');
    const freshLayer = fresh.getElementById('kebab-layer');
    if (layer && freshLayer) layer.replaceChildren(...Array.from(freshLayer.childNodes).map((n) => document.adoptNode(n)));
  }

  function wireModal(modal) {
    qsa('[data-modal-close]', modal).forEach((el) => el.addEventListener('click', () => closeModal(true)));
    const backdrop = modal.querySelector('.modal-backdrop');
    if (backdrop) backdrop.addEventListener('click', () => closeModal(false));
    qsa('[data-type-to-confirm]', modal).forEach((form) => {
      const input = form.querySelector('[data-confirm-match]');
      const submit = form.querySelector('[data-confirm-submit]');
      const sync = () => { submit.disabled = input.value.trim() !== input.getAttribute('data-confirm-match'); };
      input.addEventListener('input', sync);
      sync();
    });
    qsa('form[data-validate]', modal).forEach(wireValidation);
    wirePasswordHints(modal);
    // The sign-in address in an invitation: the address this page was reached on, always the full one.
    qsa('[data-origin]', modal).forEach((el) => { el.textContent = window.location.origin; });
    const focusable = modal.querySelector('input:not([type="hidden"]), button');
    if (focusable) focusable.focus();
  }

  // --- Every POST form acts once (work item #707): the first submit marks the form busy and disables its
  // buttons; any further submit of that form is dropped. The server spends the form's one-time token as well,
  // so a repeat that gets through anyway is not done twice. Registered before the modal sender below, and
  // after each form's own validation listener (which may stop an invalid form first).
  document.addEventListener('submit', (event) => {
    const form = event.target;
    if (!(form instanceof HTMLFormElement) || (form.getAttribute('method') || '').toLowerCase() !== 'post') return;
    if (form.hasAttribute('data-busy')) {
      event.preventDefault();
      return;
    }
    if (event.defaultPrevented) return;
    form.setAttribute('data-busy', '');
    form.setAttribute('aria-busy', 'true');
    // Disabled after the browser has read the form, so the pressed button's own name and value still go with it.
    setTimeout(() => { qsa('button', form).forEach((b) => { b.disabled = true; }); }, 0);
  });

  // Forms inside a modal (data-modal-form) are sent with fetch: the answer replaces the modal's content
  // (the form again with its errors, or the outcome), so the page behind does not reload or move. A
  // redirect (an expired session, for one) is followed by the whole page.
  document.addEventListener('submit', async (event) => {
    const form = event.target.closest('form[data-modal-form]');
    if (!form || event.defaultPrevented) return;
    event.preventDefault();
    const modal = form.closest('[data-modal]');
    const panel = form.closest('.modal-panel');
    qsa('button', form).forEach((b) => { b.disabled = true; });
    let html = FAILED;
    try {
      const response = await fetch(form.action, {
        method: 'POST',
        body: new URLSearchParams(new FormData(form)),
        headers: { 'Accept': 'text/html', 'X-Mailkern-Modal': '1' },
        credentials: 'same-origin',
      });
      if (response.redirected) {
        window.location.assign(response.url);
        return;
      }
      if (response.status < 500) html = await response.text();
    } catch (error) {
      html = FAILED;
    }
    panel.innerHTML = html;
    wireModal(modal);
  });

  async function openModal(url, opener) {
    const back = open && opener && open.menu.contains(opener) ? open.button : opener;
    closeMenus(null);
    const response = await fetch(url, { headers: { 'Accept': 'text/html' }, credentials: 'same-origin' });
    const html = await response.text();
    const modal = document.createElement('div');
    modal.className = 'modal';
    modal.setAttribute('data-modal', '');
    modal.setAttribute('role', 'dialog');
    modal.setAttribute('aria-modal', 'true');
    modal.innerHTML = '<div class="modal-backdrop"></div><div class="modal-panel relative z-50"></div>';
    modal.querySelector('.modal-panel').innerHTML = response.ok ? html : FAILED;
    closeModal(true);
    returnTo = back || null;
    root().appendChild(modal);
    document.body.classList.add('modal-open');
    wireModal(modal);
  }

  document.addEventListener('click', (event) => {
    const opener = event.target.closest('[data-modal-url]');
    if (!opener) return;
    event.preventDefault();
    openModal(opener.getAttribute('data-modal-url'), opener);
  });

  document.addEventListener('keydown', (event) => {
    if (event.key === 'Escape') {
      closeMenus(null);
      if (openModalElement()) closeModal(false);
    }
  });

  // --- Inline validation: the browser's checks shown under each field, before the server's. ---------
  function showError(input, message) {
    const field = input.closest('[data-field], .field');
    const target = field ? field.querySelector('[data-error-for]') : null;
    if (!target) return;
    target.textContent = message;
    target.hidden = message === '';
    if (message) input.setAttribute('aria-invalid', 'true'); else input.removeAttribute('aria-invalid');
  }

  // Wired once per form: the page's forms at load, a modal's forms when the modal gets them. The form's own
  // submit listener runs before the modal sender above, so an invalid form is never sent.
  function wireValidation(form) {
    if (form.hasAttribute('data-validate-wired')) return;
    form.setAttribute('data-validate-wired', '');
    qsa('input, select, textarea', form).forEach((input) => {
      input.addEventListener('blur', () => { if (input.value !== '' || input.required) showError(input, input.validationMessage); });
      input.addEventListener('input', () => { if (input.getAttribute('aria-invalid') === 'true') showError(input, input.validationMessage); });
    });
    form.addEventListener('submit', (event) => {
      let first = null;
      qsa('input, select, textarea', form).forEach((input) => {
        if (!input.checkValidity()) {
          showError(input, input.validationMessage);
          first = first || input;
        }
      });
      if (first) {
        event.preventDefault();
        first.focus();
      }
    });
  }
  qsa('form[data-validate]').forEach(wireValidation);

  // --- Password hint (work item #707): advice beside a new password while typing, in the words of the
  // server's rule (src/Users/PasswordRule.php), which decides on submit. The words a password may not be come
  // from the form's own address, e-mail and name fields and from its data-password-words (the tenant's name,
  // the mailbox's address, the person's name).
  const SEQUENCES = ['abcdefghijklmnopqrstuvwxyz', '1234567890', 'qwertyuiop', 'asdfghjkl', 'zxcvbnm', 'qwertzuiop', 'yxcvbnm',
    'azertyuiop', 'qsdfghjklm', 'wxcvbn', 'qwertyuiopasdfghjklzxcvbnm', 'qwertzuiopasdfghjklyxcvbnm'];
  const fold = (text) => String(text || '').toLowerCase().replace(/[^\p{L}\p{N}]+/gu, '');
  const isWord = (plain, word) => {
    const w = fold(word);
    return w !== '' && plain !== '' && plain.length % w.length === 0 && w.repeat(plain.length / w.length) === plain;
  };
  function passwordProblem(password, address, words) {
    const chars = Array.from(password.toLowerCase());
    if (chars.length < 12) return `At least 12 characters: ${12 - chars.length} more.`;
    for (let unit = 1; unit <= 3 && unit < chars.length; unit++) {
      if (chars.every((c, i) => i < unit || c === chars[i - unit])) return 'The password cannot be one character or a short pattern repeated.';
    }
    const plain = fold(password);
    if (plain !== '' && SEQUENCES.some((row) => {
      const loop = row.repeat(Math.floor(plain.length / row.length) + 2);
      return loop.includes(plain) || Array.from(loop).reverse().join('').includes(plain);
    })) return 'The password cannot be a plain sequence such as abcdef, 123456 or qwerty.';
    if (address && (isWord(plain, address) || isWord(plain, address.split('@')[0]))) return 'The password cannot be the e-mail address or its part before the @.';
    if (words.some((w) => isWord(plain, w))) return 'The password cannot be the name or the tenant\'s name, not even typed more than once.';
    return null;
  }
  const wirePasswordHints = (root) => qsa('input[data-password-strength]', root).forEach((input) => {
    const form = input.form;
    const hint = form ? form.querySelector(`#h-${input.name}`) : null;
    if (!form || !hint || input.hasAttribute('data-hint-wired')) return;
    input.setAttribute('data-hint-wired', '');
    let fixed = [];
    try { fixed = JSON.parse(form.getAttribute('data-password-words') || '[]'); } catch (error) { fixed = []; }
    const field = (name) => { const el = form.querySelector(`[name="${name}"]`); return el && el !== input ? el.value : ''; };
    const update = () => {
      if (input.value === '') { hint.hidden = true; return; }
      const address = field('address') || field('email');
      const words = [...fixed, field('name')].filter((w) => typeof w === 'string' && w !== '');
      const addresses = words.filter((w) => w.includes('@'));
      let problem = passwordProblem(input.value, address, words.filter((w) => !w.includes('@')));
      if (!problem && addresses.some((a) => isWord(fold(input.value), a) || isWord(fold(input.value), a.split('@')[0]))) {
        problem = 'The password cannot be the e-mail address or its part before the @.';
      }
      hint.textContent = problem || 'Looks good. It is checked again when you save.';
      hint.classList.toggle('text-red-700', !!problem);
      hint.hidden = false;
    };
    input.addEventListener('input', update);
  });
  wirePasswordHints(document);

  // --- Toasts: success fades after a few seconds; errors stay until closed. -------------------------
  qsa('[data-toast]').forEach((toast) => {
    const close = () => { toast.setAttribute('data-leaving', ''); setTimeout(() => toast.remove(), 300); };
    const button = toast.querySelector('[data-toast-close]');
    if (button) button.addEventListener('click', close);
    if (toast.getAttribute('data-toast') === 'ok') setTimeout(close, 5000);
  });

  // --- Copy buttons (the one-time API key secret, an initial password and its invitation). One listener for
  // the whole page, so buttons in a modal's content that arrived later work too. White space is folded, so
  // text broken over lines in the page is copied as one line.
  document.addEventListener('click', async (event) => {
    const button = event.target.closest('[data-copy]');
    if (!button) return;
    const source = document.querySelector(button.getAttribute('data-copy'));
    if (!source) return;
    await navigator.clipboard.writeText(source.textContent.replace(/\s+/g, ' ').trim());
    button.textContent = 'Copied';
  });
  // --- A page that follows something under way (an import of mail, M8.5 slice I4) reloads itself every
  // data-auto-refresh seconds, but not while it is hidden, a modal or a menu is open, or a field has the focus.
  qsa('[data-auto-refresh]').slice(0, 1).forEach((el) => {
    const seconds = Math.max(5, parseInt(el.getAttribute('data-auto-refresh'), 10) || 10);
    setInterval(() => {
      if (document.visibilityState !== 'visible' || openModalElement() || open) return;
      const active = document.activeElement;
      if (active && active.matches('input, select, textarea')) return;
      // By GET, never reload(): that would send a form again when the page is the answer to a POST.
      window.location.replace(window.location.pathname + window.location.search);
    }, seconds * 1000);
  });
  // --- A chosen file's text goes into a text box (the suppression import): the form posts text, never a file.
  qsa('[data-file-into]').forEach((input) => {
    input.addEventListener('change', async () => {
      const target = document.querySelector(input.getAttribute('data-file-into'));
      const file = input.files && input.files[0];
      if (!target || !file) return;
      target.value = await file.text();
      target.dispatchEvent(new Event('input', { bubbles: true }));
    });
  });
  // --- Profile picture (work item #737): a preview of the chosen file before it is saved, and the type and size
  // told at once. The server decides: it reads the type from the bytes and re-encodes the picture. A file refused
  // here is taken out of the field, so the field's `required` stops the form.
  qsa('input[data-picture-input]').forEach((input) => {
    const preview = document.querySelector('[data-picture-preview]');
    const error = document.getElementById('e-picture');
    const original = preview ? preview.innerHTML : '';
    const tell = (text) => {
      if (!error) return;
      error.textContent = text;
      error.hidden = text === '';
      input.toggleAttribute('aria-invalid', text !== '');
    };
    input.addEventListener('change', () => {
      const file = input.files && input.files[0];
      tell('');
      if (preview) preview.innerHTML = original;
      if (!file) return;
      if (!['image/png', 'image/jpeg', 'image/webp'].includes(file.type)) {
        input.value = '';
        tell('Only PNG, JPEG and WebP pictures can be used.');
        return;
      }
      if (file.size > Number(input.getAttribute('data-max-bytes'))) {
        input.value = '';
        tell('The picture is larger than 2 MB. Choose a smaller one.');
        return;
      }
      if (!preview) return;
      const reader = new FileReader();
      reader.addEventListener('load', () => {
        const img = document.createElement('img');
        img.className = 'avatar-img';
        img.alt = '';
        img.src = String(reader.result);
        img.setAttribute('data-picture-chosen', '');
        preview.replaceChildren(img);
      });
      reader.readAsDataURL(file);
    });
  });

  qsa('[data-modal]').forEach((modal) => {
    document.body.classList.add('modal-open');
    wireModal(modal);
  });

  // --- Small screens: the sidebar opens as a sheet. ---------------------------------------------------
  // The Menu button's aria-expanded follows the sheet however it closes (the × button, the backdrop, Escape:
  // QA report 18), and the focus goes back to the button when it closes.
  const navToggle = document.querySelector('[data-nav-toggle]');
  const nav = document.getElementById('main-nav');
  function setNav(open, returnFocus) {
    document.body.classList.toggle('nav-open', open);
    if (navToggle) navToggle.setAttribute('aria-expanded', open ? 'true' : 'false');
    qsa('.nav-backdrop').forEach((el) => { el.hidden = !open; });
    if (open && nav) {
      const first = nav.querySelector('a, button, input');
      if (first) first.focus({ preventScroll: true });
    } else if (returnFocus && navToggle) {
      navToggle.focus();
    }
  }
  if (navToggle) navToggle.addEventListener('click', () => setNav(!document.body.classList.contains('nav-open'), false));
  qsa('[data-nav-close]').forEach((el) => el.addEventListener('click', () => setNav(false, true)));
  document.addEventListener('keydown', (event) => {
    if (event.key === 'Escape' && document.body.classList.contains('nav-open') && !document.querySelector('#modal-root [data-modal]')) {
      event.preventDefault();
      setNav(false, true);
    }
  });
  window.addEventListener('resize', () => { if (window.matchMedia('(min-width: 768px)').matches && document.body.classList.contains('nav-open')) setNav(false, false); });

  // --- The sidebar folded away on a wide screen (work item #740) --------------------------------------
  // The header's button hides and shows the sidebar; the choice is kept for a year in the mk_nav cookie, a
  // display preference the server reads to draw the next page folded from its first paint. aria-expanded and
  // the button's name follow the state; the focus stays on the button.
  const collapse = document.querySelector('[data-nav-collapse]');
  if (collapse) {
    collapse.addEventListener('click', () => {
      const root = document.documentElement;
      const folded = !root.hasAttribute('data-nav-collapsed');
      root.toggleAttribute('data-nav-collapsed', folded);
      const name = folded ? 'Show the menu' : 'Hide the menu';
      collapse.setAttribute('aria-expanded', folded ? 'false' : 'true');
      collapse.setAttribute('aria-label', name);
      collapse.setAttribute('title', name);
      const secure = window.location.protocol === 'https:' ? '; Secure' : '';
      document.cookie = folded ? `mk_nav=collapsed; Path=/; Max-Age=31536000; SameSite=Lax${secure}` : `mk_nav=; Path=/; Max-Age=0; SameSite=Lax${secure}`;
    });
  }
})();
