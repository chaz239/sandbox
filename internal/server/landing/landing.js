'use strict';

(() => {
  const $ = (id) => document.getElementById(id);

  function toast(msg) {
    const t = $('toast');
    t.textContent = msg;
    t.classList.add('show');
    clearTimeout(toast.timer);
    toast.timer = setTimeout(() => t.classList.remove('show'), 1500);
  }

  // ---- Copy ----
  $('copy').addEventListener('click', async () => {
    const code = [...$('snippet').querySelectorAll('span.l')].map((l) => l.textContent).join('\n') + '\n';
    try {
      await navigator.clipboard.writeText(code);
      $('copy').textContent = 'Copied';
      setTimeout(() => { $('copy').textContent = 'Copy'; }, 1400);
    } catch (_) {
      toast('Copy failed — select the code manually');
    }
  });

  // ---- Live benchmarks ----
  function setMetric(id, value, unit) {
    const v = $(id);
    v.textContent = value;
    if (unit) {
      const s = document.createElement('small');
      s.textContent = unit;
      v.appendChild(s);
    }
  }

  function latency(id, l) {
    if (!l || !l.samples) {
      setMetric(id, '–');
      $(id + '-n').textContent = 'no recent calls';
      return;
    }
    setMetric(id, String(l.p50_ms), 'ms');
    $(id + '-n').textContent = 'p50 of last ' + l.samples + ' · best ' + l.min_ms + ' ms';
  }

  async function loadStats() {
    try {
      const res = await fetch('/public/stats', { cache: 'no-store', credentials: 'omit' });
      if (!res.ok) return;
      const s = await res.json();
      latency('b-create', s.create);
      latency('b-fork', s.fork);
      if (s.kvm) {
        setMetric('b-kvm', String(s.kvm_isolated_pct), '%');
        $('b-kvm-n').textContent = 'every sandbox is a KVM guest';
      } else {
        setMetric('b-kvm', '–');
        $('b-kvm-n').textContent = '/dev/kvm not detected';
      }
      setMetric('b-running', String(s.running));
      $('b-host').textContent = s.cpu ? 'Host CPU: ' + s.cpu : '';
    } catch (_) { /* keep the last values */ }
  }
  loadStats();
  setInterval(() => { if (!document.hidden) loadStats(); }, 10000);

  // ---- Plan CTAs ----
  const PLAN_TITLES = {
    developer: 'Request a beta API key',
    pro: 'Request Pro access',
    enterprise: 'Talk to Skyet sales',
  };
  const PLAN_BUTTONS = { developer: 'Request key', pro: 'Request Pro', enterprise: 'Contact sales' };
  function selectPlan(plan) {
    if (!PLAN_TITLES[plan]) plan = 'developer';
    $('plan').value = plan;
    $('beta-title').textContent = PLAN_TITLES[plan];
    $('join').textContent = PLAN_BUTTONS[plan];
  }
  document.querySelectorAll('a[href="#beta"]').forEach((a) => {
    a.addEventListener('click', () => {
      selectPlan(a.dataset.plan || 'developer');
      setTimeout(() => $('email').focus({ preventScroll: true }), 350);
    });
  });

  // ---- Waitlist ----
  $('waitlist').addEventListener('submit', async (ev) => {
    ev.preventDefault();
    const msg = $('msg');
    const email = $('email').value.trim();
    msg.className = 'msg';
    if (!/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(email)) {
      msg.classList.add('err');
      msg.textContent = 'Enter a valid email address.';
      return;
    }
    $('join').disabled = true;
    try {
      const res = await fetch('/waitlist', {
        method: 'POST', credentials: 'omit',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ email, plan: $('plan').value }),
      });
      if (res.ok) {
        msg.classList.add('ok');
        msg.textContent = $('plan').value === 'developer'
          ? "You're on the list — we'll email your beta key."
          : "Thanks — we'll be in touch about " + ($('plan').value === 'pro' ? 'Pro access.' : 'Enterprise.');
        $('email').value = '';
      } else {
        let err = 'Something went wrong. Try again.';
        try { err = (await res.json()).error || err; } catch (_) { /* non-JSON */ }
        msg.classList.add('err');
        msg.textContent = err.charAt(0).toUpperCase() + err.slice(1) + (err.endsWith('.') ? '' : '.');
      }
    } catch (_) {
      msg.classList.add('err');
      msg.textContent = 'Network error. Try again.';
    } finally {
      $('join').disabled = false;
    }
  });
})();
