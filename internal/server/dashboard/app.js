'use strict';

(() => {
  const TOKEN_KEY = 'sandbox.dashboard.token';
  const PUBLIC_URL = 'https://skyet.dev';
  const SDK_URL = 'https://github.com/ayush6624/sandbox/releases/download/sdk-v2.10.0/sandbox-2.10.0.tgz';
  const $ = (id) => document.getElementById(id);

  let token = sessionStorage.getItem(TOKEN_KEY) || '';
  let quickstartKey = '';

  class HttpError extends Error {
    constructor(status, message) { super(message); this.status = status; }
  }

  async function api(method, path, body) {
    const headers = { Authorization: 'Bearer ' + token };
    if (body !== undefined) headers['Content-Type'] = 'application/json';
    const res = await fetch(path, {
      method, headers, cache: 'no-store', credentials: 'omit',
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    if (res.status === 204) return null;
    const text = await res.text();
    let data = null;
    try { data = text ? JSON.parse(text) : null; } catch (_) { /* non-JSON error body */ }
    if (!res.ok) {
      const msg = (data && (data.error || data.detail)) || text || res.statusText;
      throw new HttpError(res.status, msg);
    }
    return data;
  }

  function el(tag, opts = {}, ...children) {
    const n = document.createElement(tag);
    if (opts.cls) n.className = opts.cls;
    if (opts.text !== undefined) n.textContent = String(opts.text);
    if (opts.title) n.title = opts.title;
    for (const c of children) if (c) n.appendChild(c);
    return n;
  }

  function fill(tbody, rows, cols, emptyText) {
    tbody.replaceChildren();
    if (!rows.length) {
      const td = el('td', { cls: 'empty', text: emptyText });
      td.colSpan = cols;
      tbody.appendChild(el('tr', {}, td));
      return;
    }
    for (const r of rows) tbody.appendChild(r);
  }

  const fmtTime = (s) => {
    if (!s) return '–';
    const d = new Date(s);
    return isNaN(d) ? '–' : d.toLocaleString();
  };
  const fmtMs = (ms) => {
    if (ms == null) return '–';
    if (ms < 1000) return ms + ' ms';
    if (ms < 60000) return (ms / 1000).toFixed(2) + ' s';
    return (ms / 60000).toFixed(1) + ' min';
  };
  const shortId = (id) => (id || '').slice(0, 8);

  function toast(msg) {
    const t = $('toast');
    t.textContent = msg;
    t.classList.add('show');
    clearTimeout(toast.timer);
    toast.timer = setTimeout(() => t.classList.remove('show'), 1600);
  }

  async function copy(text, label) {
    try {
      await navigator.clipboard.writeText(text);
      toast((label || 'Copied') + ' to clipboard');
    } catch (_) {
      toast('Copy failed — select and copy manually');
    }
  }

  function showGate(message) {
    $('app').classList.add('hidden');
    $('refresh').classList.add('hidden');
    $('signout').classList.add('hidden');
    $('gate').classList.remove('hidden');
    $('login-error').textContent = message || '';
    $('token').focus();
  }

  function showApp() {
    $('gate').classList.add('hidden');
    $('app').classList.remove('hidden');
    $('refresh').classList.remove('hidden');
    $('signout').classList.remove('hidden');
  }

  function signOut(message) {
    token = '';
    sessionStorage.removeItem(TOKEN_KEY);
    quickstartKey = '';
    $('newkey').classList.add('hidden');
    $('newkey-value').textContent = '';
    renderSnippets();
    showGate(message);
  }

  // ---- API keys ----
  function renderKeys(keys) {
    const rows = keys.slice().reverse().map((k) => {
      const revoked = !!k.revoked_at;
      const status = el('span', {
        cls: 'pill ' + (revoked ? 'bad' : 'ok'),
        text: revoked ? 'revoked' : 'active',
        title: revoked ? 'Revoked ' + fmtTime(k.revoked_at) : '',
      });
      const actions = el('td', { cls: 'num' });
      if (!revoked) {
        const b = el('button', { cls: 'small danger', text: 'Revoke' });
        b.addEventListener('click', () => revokeKey(k, b));
        actions.appendChild(b);
      }
      return el('tr', {},
        el('td', { text: k.tenant_name }),
        el('td', { cls: 'mono', text: k.key_prefix + '…' }),
        el('td', { cls: 'muted', text: fmtTime(k.created_at) }),
        el('td', {}, status),
        actions);
    });
    fill($('keys'), rows, 5, 'No API keys yet.');
    const active = keys.filter((k) => !k.revoked_at);
    $('st-keys').textContent = active.length;
    $('st-tenants').textContent = new Set(active.map((k) => k.tenant_name)).size;
  }

  async function revokeKey(k, button) {
    if (!confirm('Revoke ' + k.key_prefix + '… for tenant "' + k.tenant_name + '"?\n\n' +
      'Requests using this key will fail immediately. Its sandboxes keep running.')) return;
    button.disabled = true;
    try {
      await api('DELETE', '/admin/keys/' + encodeURIComponent(k.id));
      toast('Key revoked');
      await refresh();
    } catch (e) {
      button.disabled = false;
      handleError(e, 'Revoke failed');
    }
  }

  async function createKey(ev) {
    ev.preventDefault();
    const name = $('tenant-name').value.trim();
    $('key-error').textContent = '';
    try {
      const k = await api('POST', '/admin/keys', { tenant_name: name });
      $('tenant-name').value = '';
      $('newkey-value').textContent = k.api_key;
      $('newkey').classList.remove('hidden');
      await refresh();
    } catch (e) {
      if (e.status === 401) return signOut('Session expired — sign in again.');
      $('key-error').textContent = e.message;
    }
  }

  // ---- Sandboxes ----
  function statusPill(s) {
    const cls = s === 'running' ? 'ok' : s === 'hibernated' ? 'warn' : '';
    return el('span', { cls: 'pill ' + cls, text: s || 'unknown' });
  }

  function renderSandboxes(list) {
    const rows = list.map((s) => {
      const idCell = el('td', { cls: 'mono', text: shortId(s.id), title: s.id });
      idCell.style.cursor = 'copy';
      idCell.addEventListener('click', () => copy(s.id, 'Sandbox id'));
      return el('tr', {},
        idCell,
        el('td', { text: s.name || '–', cls: s.name ? '' : 'muted' }),
        el('td', { text: s.tenant_id || 'admin', cls: s.tenant_id ? '' : 'muted' }),
        el('td', {}, statusPill(s.status)),
        el('td', { cls: 'mono', text: s.guest_ip || '–' }),
        el('td', { cls: 'num', text: s.vcpus || '–' }),
        el('td', { cls: 'num', text: s.mem_mib ? s.mem_mib + ' MiB' : '–' }),
        el('td', { cls: 'muted', text: fmtTime(s.created_at) }));
    });
    fill($('sandboxes'), rows, 8, 'No sandboxes.');
    $('st-running').textContent = list.filter((s) => s.status === 'running').length;
  }

  // ---- Usage ----
  function renderUsage(u) {
    const usage = u.usage || [];
    const rows = usage.map((r) => el('tr', {},
      el('td', { text: r.tenant_id }),
      el('td', { text: r.action }),
      el('td', { cls: 'num', text: r.count }),
      el('td', { cls: 'num', text: r.failed, title: 'Non-2xx responses' }),
      el('td', { cls: 'num', text: fmtMs(r.duration_ms) }),
      el('td', { cls: 'num', text: r.count ? fmtMs(Math.round(r.duration_ms / r.count)) : '–' })));
    fill($('usage'), rows, 6, 'No metered activity yet.');
    $('st-events').textContent = usage.reduce((n, r) => n + r.count, 0);

    const events = (u.recent || []).map((e) => {
      const ok = e.status >= 200 && e.status < 300;
      return el('tr', {},
        el('td', { cls: 'muted', text: fmtTime(e.created_at) }),
        el('td', { text: e.tenant_id }),
        el('td', { text: e.action }),
        el('td', { cls: 'mono', text: shortId(e.sandbox_id) || '–', title: e.sandbox_id }),
        el('td', { cls: 'num' }, el('span', { cls: 'pill ' + (ok ? 'ok' : 'bad'), text: e.status })),
        el('td', { cls: 'num', text: fmtMs(e.duration_ms) }));
    });
    fill($('events'), events, 6, 'No events yet.');
  }

  // ---- Waitlist ----
  let waitlistEmails = [];

  function renderWaitlist(list) {
    waitlistEmails = list.map((e) => e.email);
    const rows = list.map((e) => el('tr', {},
      el('td', { cls: 'mono', text: e.email }),
      el('td', { cls: 'muted', text: fmtTime(e.created_at) }),
      el('td', { cls: 'muted', text: e.source || '–' })));
    fill($('waitlist'), rows, 3, 'No beta requests yet.');
    $('wl-count').textContent = list.length + (list.length === 1 ? ' request' : ' requests');
  }

  // ---- Quickstart ----
  function snippets() {
    const key = quickstartKey || 'sk_live_your_key_here';
    return [
      ['Install', 'npm install ' + SDK_URL],
      ['Environment', 'export SANDBOX_API_URL=' + PUBLIC_URL + '\nexport SANDBOX_API_KEY=' + key],
      ['Create, run, delete', [
        "import { Sandbox } from 'sandbox'",
        '',
        'const sbx = await Sandbox.create()',
        "const res = await sbx.exec('node --version')",
        'console.log(res.stdout.trim(), res.exitCode)',
        'await sbx.delete()',
      ].join('\n')],
      ['Live fork', [
        "import { Sandbox } from 'sandbox'",
        '',
        'const parent = await Sandbox.create()',
        "await parent.exec('echo warm > /tmp/state')",
        '',
        'const child = await parent.fork({ name: \'experiment\' })',
        "console.log((await child.exec('cat /tmp/state')).stdout) // \"warm\"",
        '',
        'await child.delete()',
        'await parent.delete()',
      ].join('\n')],
      ['curl', [
        'curl -sS -X POST ' + PUBLIC_URL + '/sandboxes \\',
        '  -H "Authorization: Bearer $SANDBOX_API_KEY"',
      ].join('\n')],
    ];
  }

  function renderSnippets() {
    const box = $('snippets');
    box.replaceChildren();
    for (const [title, code] of snippets()) {
      const btn = el('button', { cls: 'small', text: 'Copy' });
      btn.addEventListener('click', () => copy(code, title));
      box.appendChild(el('div', { cls: 'snippet' },
        el('h3', { text: title }), el('pre', { text: code }), btn));
    }
    $('qs-key-note').textContent = quickstartKey
      ? 'Using the key you just created'
      : 'Using a placeholder key';
  }

  // ---- Loading ----
  function handleError(e, prefix) {
    if (e.status === 401) return signOut('Session expired or token invalid — sign in again.');
    toast(prefix + ': ' + e.message);
  }

  async function refresh() {
    try {
      const [keys, sandboxes, usage, waitlist] = await Promise.all([
        api('GET', '/admin/keys'),
        api('GET', '/admin/sandboxes'),
        api('GET', '/admin/usage'),
        api('GET', '/admin/waitlist'),
      ]);
      renderKeys(keys || []);
      renderSandboxes(sandboxes || []);
      renderUsage(usage || {});
      renderWaitlist(waitlist || []);
      $('updated').textContent = 'Updated ' + new Date().toLocaleTimeString();
      return true;
    } catch (e) {
      handleError(e, 'Refresh failed');
      return false;
    }
  }

  async function login(ev) {
    ev.preventDefault();
    token = $('token').value.trim();
    $('token').value = '';
    if (!token) return;
    try {
      await api('GET', '/admin/keys');
    } catch (e) {
      token = '';
      $('login-error').textContent = e.status === 401
        ? 'That token was rejected. Use the master API token.'
        : 'Sign-in failed: ' + e.message;
      return;
    }
    sessionStorage.setItem(TOKEN_KEY, token);
    showApp();
    await refresh();
  }

  $('host').textContent = window.location.origin;
  $('login').addEventListener('submit', login);
  $('create-key').addEventListener('submit', createKey);
  $('refresh').addEventListener('click', refresh);
  $('signout').addEventListener('click', () => signOut(''));
  $('newkey-copy').addEventListener('click', () => copy($('newkey-value').textContent, 'API key'));
  $('newkey-use').addEventListener('click', () => {
    quickstartKey = $('newkey-value').textContent;
    renderSnippets();
    toast('Quickstart updated');
  });
  $('wl-copy').addEventListener('click', () => {
    if (!waitlistEmails.length) return toast('No emails to copy');
    copy(waitlistEmails.join('\n'), waitlistEmails.length + ' emails');
  });
  $('newkey-dismiss').addEventListener('click', () => {
    $('newkey').classList.add('hidden');
    $('newkey-value').textContent = '';
  });
  renderSnippets();

  setInterval(() => { if (token && !document.hidden) refresh(); }, 15000);

  if (token) {
    showApp();
    refresh();
  } else {
    showGate('');
  }
})();
