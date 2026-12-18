// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only
//
// The placeholder of the web client (work item #688): it proves the route. Served from the mail host beside /jmap/,
// it signs the mailbox owner in through the browser sign-in (#687, POST /jmap/auth/login, which sets the session
// cookie), reads the JMAP session with that cookie and shows it. Everything is written with textContent, never as
// HTML. It reports when the session's URLs name another origin than this page's, the one misconfiguration that
// breaks the client (MK_MAIL_JMAP_URL not the mail host's https origin).
const $ = (id) => document.getElementById(id);
const sections = ['loading', 'signin', 'session', 'failure'];
let csrfToken = '';

function show(id) {
  for (const name of sections) $(name).hidden = name !== id;
}

async function detail(response) {
  try {
    const body = await response.json();
    if (body && typeof body.detail === 'string') return body.detail;
  } catch {
    // not JSON: fall through to the status
  }
  return `The server answered ${response.status}.`;
}

function fail(message) {
  $('failure-text').textContent = message;
  show('failure');
}

function get(path) {
  return fetch(path, { credentials: 'same-origin', cache: 'no-store', headers: { Accept: 'application/json' } });
}

function fill(list, items) {
  list.replaceChildren(...items.map((text) => {
    const li = document.createElement('li');
    li.textContent = text;
    return li;
  }));
}

async function showSession(auth) {
  csrfToken = auth.csrfToken;
  $('who').textContent = auth.username;
  $('ends').textContent = new Date(auth.expiresAt).toLocaleString();

  const sessionUrl = new URL(auth.sessionUrl, location.href);
  const warnings = [];
  if (sessionUrl.origin !== location.origin) {
    warnings.push(`The JMAP session is announced at ${sessionUrl.origin}, not at this page's origin ${location.origin}. Set MK_MAIL_JMAP_URL to ${location.origin}.`);
  }
  const response = await get(sessionUrl.pathname);
  if (!response.ok) {
    fail(`The JMAP session could not be read: ${await detail(response)}`);
    return;
  }
  const session = await response.json();
  $('username').textContent = session.username ?? '';
  $('api').textContent = session.apiUrl ?? '';
  const api = new URL(session.apiUrl ?? '/', location.href);
  if (api.origin !== location.origin) {
    warnings.push(`The JMAP API is at ${api.origin}, not on this page's origin. The client needs both on one origin.`);
  }
  fill($('accounts'), Object.entries(session.accounts ?? {}).map(([id, account]) => `${account.name} (${id})${account.isPersonal ? ', personal' : ''}`));
  fill($('capabilities'), Object.keys(session.capabilities ?? {}));
  $('state').textContent = session.state ?? '';
  $('raw').textContent = JSON.stringify(session, null, 2);
  fill($('warnings'), warnings);
  $('warnings').hidden = warnings.length === 0;
  $('route-ok').hidden = warnings.length !== 0;
  show('session');
}

async function load() {
  const response = await get('/jmap/auth/session');
  if (response.status === 401) {
    show('signin');
    $('address').focus();
    return;
  }
  if (!response.ok) {
    fail(await detail(response));
    return;
  }
  await showSession(await response.json());
}

$('signin-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  const button = $('signin-button');
  button.disabled = true;
  $('signin-error').textContent = '';
  try {
    const response = await fetch('/jmap/auth/login', {
      method: 'POST',
      credentials: 'same-origin',
      cache: 'no-store',
      headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
      body: JSON.stringify({ username: $('address').value.trim(), password: $('password').value }),
    });
    $('password').value = '';
    if (!response.ok) {
      $('signin-error').textContent = await detail(response);
      return;
    }
    await showSession(await response.json());
  } catch {
    $('signin-error').textContent = 'The mail server could not be reached.';
  } finally {
    button.disabled = false;
  }
});

$('signout').addEventListener('click', async () => {
  const response = await fetch('/jmap/auth/logout', {
    method: 'POST',
    credentials: 'same-origin',
    cache: 'no-store',
    headers: { 'X-Mailkern-CSRF': csrfToken },
  });
  if (response.status !== 204) {
    fail(`Signing out did not work: ${await detail(response)}`);
    return;
  }
  csrfToken = '';
  show('signin');
  $('address').focus();
});

$('retry').addEventListener('click', () => {
  show('loading');
  load().catch(() => fail('The mail server could not be reached.'));
});

load().catch(() => fail('The mail server could not be reached.'));
