// raceTalk customer portal and Super Admin console.
// Plain JS single-page app (hash routes), no build step. Talks to /api/v1 and /admin/v1.
(function () {
  "use strict";
  const API = window.RT_API_BASE || "";
  const app = document.getElementById("app");
  const dlg = document.getElementById("dlg");
  const esc = s => String(s ?? "").replace(/[&<>"']/g, c => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
  const money = m => (m < 0 ? "-" : "") + "৳" + (Math.abs(m || 0) / 100).toLocaleString("en-IN", { maximumFractionDigits: 2 });
  const dt = s => s ? new Date(s).toLocaleString("en-GB", { dateStyle: "medium", timeStyle: "short" }) : "–";
  const d = s => s ? new Date(s).toLocaleDateString("en-GB", { dateStyle: "medium" }) : "–";
  const mins = s => Math.floor((s || 0) / 60).toLocaleString();
  const pill = (s, map) => `<span class="pill ${map[s] || ""}">${esc(s)}</span>`;
  const STATUS = { active: "ok", published: "ok", running: "ok", paid: "ok", answered: "ok", done: "ok", connected: "ok", completed: "ok",
                   draft: "", paused: "warn", trial: "warn", past_due: "warn", open: "warn", restricted: "warn", kyc_pending: "warn", provisioning: "warn",
                   suspended: "bad", failed: "bad", cancelled: "bad", provisioning_failed: "bad", archived: "bad", overdue: "bad" };

  // ---------- auth + API
  const auth = {
    get access() { return sessionStorage.getItem("rt_at"); },
    get refresh() { return localStorage.getItem("rt_rt"); },
    save(r) { sessionStorage.setItem("rt_at", r.access_token); if (r.refresh_token) localStorage.setItem("rt_rt", r.refresh_token); },
    clear() { sessionStorage.removeItem("rt_at"); localStorage.removeItem("rt_rt"); },
  };
  let me = null, tenantOverride = null;

  async function api(method, path, body, retry = true) {
    const h = {};
    if (body !== undefined && !(body instanceof FormData) && typeof body !== "string") h["Content-Type"] = "application/json";
    if (typeof body === "string") h["Content-Type"] = "text/csv";
    if (auth.access) h.Authorization = "Bearer " + auth.access;
    let url = API + path;
    if (tenantOverride && path.startsWith("/api/")) url += (url.includes("?") ? "&" : "?") + "tenant_id=" + encodeURIComponent(tenantOverride);
    const r = await fetch(url, { method, headers: h, body: body === undefined ? undefined : (body instanceof FormData || typeof body === "string") ? body : JSON.stringify(body) });
    if (r.status === 401 && retry && auth.refresh) {
      const ok = await fetch(API + "/public/v1/auth/refresh", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ refresh_token: auth.refresh }) });
      if (ok.ok) { auth.save(await ok.json()); return api(method, path, body, false); }
      auth.clear(); location.hash = "#/login"; throw new Error("Please sign in again");
    }
    const ct = r.headers.get("content-type") || "";
    const j = ct.includes("json") ? await r.json().catch(() => ({})) : await r.text();
    if (!r.ok) { const e = new Error((j && j.error && j.error.message) || "Request failed (" + r.status + ")"); e.status = r.status; e.code = j && j.error && j.error.code; throw e; }
    return j;
  }
  const GET = p => api("GET", p), POST = (p, b) => api("POST", p, b ?? {}), PUT = (p, b) => api("PUT", p, b), PATCH = (p, b) => api("PATCH", p, b), DEL = p => api("DELETE", p);

  function toast(msg, bad) {
    const t = document.createElement("div"); t.className = "toast"; if (bad) t.style.background = "var(--bad)";
    t.textContent = msg; document.body.appendChild(t); setTimeout(() => t.remove(), 3800);
  }
  // Runs an action and shows the result. On failure it shows the error and never resolves,
  // so follow-up steps chained with .then() (like re-rendering) are skipped.
  async function act(fn, okMsg) { try { const r = await fn(); if (okMsg) toast(okMsg); return r; } catch (e) { toast(e.message, true); return new Promise(() => {}); } }

  // Modal helper: fields = [{name,label,type,options,value,hint,required}]
  function modal(title, fields, onSubmit, opts = {}) {
    dlg.innerHTML = `<form method="dialog"><h3>${esc(title)}</h3>${opts.intro ? `<p class="muted small">${opts.intro}</p>` : ""}
      ${fields.map(f => {
        const id = "m-" + f.name, req = f.required ? "required" : "";
        let input;
        if (f.type === "select") input = `<select id="${id}" name="${f.name}">${f.options.map(o => `<option value="${esc(o[0])}" ${o[0] === f.value ? "selected" : ""}>${esc(o[1])}</option>`).join("")}</select>`;
        else if (f.type === "multi") input = `<div class="choice">${f.options.map(o => `<label style="font-weight:500"><input type="checkbox" name="${f.name}" value="${esc(o[0])}" ${f.value && f.value.includes(o[0]) ? "checked" : ""} style="display:inline;width:auto;margin-right:6px">${esc(o[1])}</label>`).join("")}</div>`;
        else if (f.type === "textarea") input = `<textarea id="${id}" name="${f.name}" rows="${f.rows || 5}" ${req}>${esc(f.value || "")}</textarea>`;
        else if (f.type === "checkbox") input = `<label style="display:flex;gap:8px;font-weight:500"><input type="checkbox" id="${id}" name="${f.name}" ${f.value ? "checked" : ""}> ${esc(f.text || "")}</label>`;
        else input = `<input id="${id}" name="${f.name}" type="${f.type || "text"}" value="${esc(f.value ?? "")}" ${req} ${f.placeholder ? `placeholder="${esc(f.placeholder)}"` : ""}>`;
        return `${f.type === "checkbox" ? "" : `<label for="${id}">${esc(f.label)}</label>`}${input}${f.hint ? `<div class="hint">${esc(f.hint)}</div>` : ""}`;
      }).join("")}
      <div class="err" id="m-err"></div>
      <div class="foot"><button type="button" class="btn btn-ghost" value="cancel" id="m-cancel">Cancel</button><button class="btn btn-primary" id="m-ok">${esc(opts.ok || "Save")}</button></div></form>`;
    dlg.showModal();
    dlg.querySelector("#m-cancel").onclick = () => dlg.close();
    dlg.querySelector("form").onsubmit = async e => {
      e.preventDefault();
      const fd = new FormData(e.target), v = {};
      fields.forEach(f => { v[f.name] = f.type === "multi" ? fd.getAll(f.name) : f.type === "checkbox" ? fd.has(f.name) : (fd.get(f.name) ?? "").toString().trim(); });
      const btn = dlg.querySelector("#m-ok"); btn.disabled = true;
      try { await onSubmit(v); dlg.close(); } catch (x) { dlg.querySelector("#m-err").textContent = x.message; } finally { btn.disabled = false; }
    };
  }
  function info(title, html) {
    dlg.innerHTML = `<div class="body"><h3>${esc(title)}</h3>${html}<div class="foot"><button class="btn btn-primary" id="i-ok">Close</button></div></div>`;
    dlg.showModal(); dlg.querySelector("#i-ok").onclick = () => dlg.close();
  }
  function qrSVG(text) { const q = qrcode(0, "M"); q.addData(text); q.make(); return q.createSvgTag({ cellSize: 5, margin: 2 }); }

  // ---------- layout
  const NAV = [
    ["", [["dashboard", "🏠", "Dashboard"]]],
    ["Phone system", [["extensions", "☎", "Extensions"], ["numbers", "🔢", "Numbers & IVR"], ["calls", "📞", "Call logs"]]],
    ["Call center", [["agents", "🎧", "Agents & queues"]]],
    ["Campaigns", [["campaigns", "📣", "VoiceBlast"]]],
    ["AI", [["ai", "🤖", "AI agents"]]],
    ["Account", [["billing", "💳", "Billing & minutes"], ["users", "👥", "Users"], ["developers", "🧩", "API & integrations"]]],
  ];
  const ADMIN_NAV = [["Super Admin", [["admin", "📊", "Overview"], ["admin-tenants", "🏢", "Tenants"], ["admin-signups", "📝", "Signups"]]]];

  function shell(route, inner) {
    const isAdmin = me && (me.role === "super_admin" || me.role === "platform_support");
    const groups = isAdmin && !tenantOverride ? ADMIN_NAV : NAV.concat(isAdmin ? ADMIN_NAV : []);
    app.innerHTML = `<div class="shell"><aside class="side">
      <a class="logo" href="#/">race<b>Talk</b></a>
      <div class="tenant">${esc(me.tenant ? me.tenant.name : "Platform")}${tenantOverride ? ` · <a href="#" id="exit-tenant" style="display:inline;padding:0">exit</a>` : ""}<br>${esc(me.name)} · ${esc(me.role.replace("_", " "))}</div>
      ${groups.map(([g, items]) => `${g ? `<div class="grp">${g}</div>` : ""}${items.map(([r, i, l]) => `<a href="#/${r}" class="${route === r ? "on" : ""}"><span>${i}</span>${l}</a>`).join("")}`).join("")}
      <div class="grp"></div><a href="#" id="logout"><span>↩</span>Sign out</a>
    </aside><main class="main" id="main">${inner || '<p class="muted">Loading…</p>'}</main></div>`;
    document.getElementById("logout").onclick = e => { e.preventDefault(); auth.clear(); me = null; location.hash = "#/login"; };
    const ex = document.getElementById("exit-tenant");
    if (ex) ex.onclick = e => { e.preventDefault(); tenantOverride = null; sessionStorage.removeItem("rt_tenant"); loadMe().then(() => location.hash = "#/admin-tenants"); };
  }
  const main = () => document.getElementById("main");

  // ---------- pages
  const pages = {};

  pages.login = async () => {
    const pre = new URLSearchParams(location.search).get("login") || "";
    app.innerHTML = `<div class="login"><form class="panel" id="lf">
      <a class="logo" href="/">race<b>Talk</b></a><h2 style="margin-top:14px">Sign in</h2>
      <label for="l-login">Username or email</label><input id="l-login" value="${esc(pre)}" autocomplete="username" required>
      <label for="l-pw">Password</label><input id="l-pw" type="password" autocomplete="current-password" required>
      <div class="err" id="l-err"></div>
      <button class="btn btn-primary btn-block" style="margin-top:14px">Sign in</button>
      <p class="muted small center" style="margin-top:16px">New to raceTalk? <a href="/signup/">Create an account</a></p></form></div>`;
    document.getElementById(pre ? "l-pw" : "l-login").focus();
    document.getElementById("lf").onsubmit = async e => {
      e.preventDefault();
      try {
        const r = await api("POST", "/public/v1/auth/login", { login: document.getElementById("l-login").value.trim(), password: document.getElementById("l-pw").value }, false);
        auth.save(r); await loadMe();
        location.hash = (me.role === "super_admin" || me.role === "platform_support") && !me.tenant ? "#/admin" : "#/dashboard";
      } catch (x) { document.getElementById("l-err").textContent = x.message; }
    };
  };

  pages.dashboard = async () => {
    const [ds, bs] = await Promise.all([GET("/api/v1/dashboard"), GET("/api/v1/billing/summary")]);
    const c = ds.counts || {}, l = ds.last_30_days || {};
    const voice = (bs.minutes || []).filter(m => m.kind === "voice");
    const left = voice.reduce((a, m) => a + m.seconds_left, 0), total = voice.reduce((a, m) => a + m.seconds_total, 0);
    const todo = (ds.onboarding || []);
    main().innerHTML = `<h1>Welcome, ${esc(me.name.split(" ")[0])}</h1>
      <p class="lead">${esc(bs.package_name)} · ${pill(bs.subscription_status, STATUS)} · ${esc(bs.billing_mode)}${bs.trial_ends_at ? " · trial ends " + d(bs.trial_ends_at) : ""}</p>
      <div class="kpis">
        <div class="kpi"><div class="l">${bs.billing_mode === "postpaid" ? "Usage this period" : "Wallet balance"}</div><div class="v">${money(bs.billing_mode === "postpaid" ? bs.usage_this_period_minor : bs.balance_minor)}</div>
          ${bs.billing_mode === "postpaid" ? `<div class="l">Credit limit ${money(bs.credit_limit_minor)}</div>` : `<a href="#/billing" class="small">Top up →</a>`}</div>
        <div class="kpi"><div class="l">Voice minutes left</div><div class="v">${bs.billing_mode === "unlimited" ? "∞" : mins(left)}</div>
          ${total ? `<div class="meter"><i style="width:${Math.round(100 * left / total)}%"></i></div>` : ""}</div>
        <div class="kpi"><div class="l">Calls (30 days)</div><div class="v">${(l.calls || 0).toLocaleString()}</div><div class="l">${(l.answered || 0).toLocaleString()} answered</div></div>
        <div class="kpi"><div class="l">Minutes (30 days)</div><div class="v">${(l.minutes || 0).toLocaleString()}</div><div class="l">${money(l.spend_minor)} spend</div></div>
      </div>
      <div class="cols">
        <div class="card"><h2>Get started</h2><ul class="checklist">${todo.map(t => `<li class="${t.done ? "done" : ""}"><input type="checkbox" data-ob="${esc(t.code)}" ${t.done ? "checked disabled" : ""} style="width:auto"><span>${esc(t.title)}</span></li>`).join("")}</ul></div>
        <div class="card"><h2>Your system</h2>
          <div class="row"><span>Extensions</span><b><a href="#/extensions">${c.extensions || 0}</a></b></div>
          <div class="row"><span>Agents / queues</span><b><a href="#/agents">${c.agents || 0} / ${c.queues || 0}</a></b></div>
          <div class="row"><span>Numbers / IVRs</span><b><a href="#/numbers">${c.numbers || 0} / ${c.ivrs || 0}</a></b></div>
          <div class="row"><span>Campaigns</span><b><a href="#/campaigns">${c.campaigns || 0}</a></b></div>
          <div class="row"><span>AI agents</span><b><a href="#/ai">${c.ai_agents || 0}</a></b></div></div>
      </div>`;
    main().querySelectorAll("[data-ob]").forEach(cb => cb.onchange = () => act(() => POST(`/api/v1/onboarding/${cb.dataset.ob}/done`), "Marked done").then(() => route()));
  };

  pages.extensions = async () => {
    const { extensions } = await GET("/api/v1/extensions");
    main().innerHTML = `<div class="bar"><div><h1>Extensions</h1><p class="lead" style="margin:0">Phones for your team: desk phone, browser or the raceTalk app.</p></div>
      <button class="btn btn-primary" id="add">Add extension</button></div>
      <div class="tbl"><table class="t"><thead><tr><th>Ext</th><th>Name</th><th>SIP user</th><th>Status</th><th>Voicemail</th><th>DND</th><th>Recording</th><th></th></tr></thead><tbody>
      ${extensions.map(x => `<tr><td><b>${esc(x.number)}</b></td><td>${esc(x.name)}</td><td class="mono">${esc(x.sip_username)}</td>
        <td>${x.online ? pill("online", { online: "ok" }) : pill("offline", {})}</td>
        ${["voicemail", "dnd", "recording"].map(k => `<td><input type="checkbox" data-tog="${k}" data-id="${x.id}" ${x[k] ? "checked" : ""} style="width:auto"></td>`).join("")}
        <td><div class="acts"><button class="btn btn-ghost btn-sm" data-qr="${x.id}">App QR</button><button class="btn btn-ghost btn-sm" data-cred="${x.id}">SIP details</button>
          <button class="btn btn-ghost btn-sm" data-rot="${x.id}">New password</button><button class="btn btn-ghost btn-sm" data-del="${x.id}" data-n="${esc(x.number)}">Delete</button></div></td></tr>`).join("")}
      </tbody></table></div>`;
    document.getElementById("add").onclick = () => modal("Add extension", [{ name: "number", label: "Extension number", placeholder: "103", required: true }, { name: "name", label: "Name", required: true }],
      v => POST("/api/v1/extensions", v).then(() => { toast("Extension created"); route(); }));
    main().querySelectorAll("[data-tog]").forEach(cb => cb.onchange = () => PATCH("/api/v1/extensions/" + cb.dataset.id, { [cb.dataset.tog]: cb.checked }).then(() => toast("Saved"), e => { cb.checked = !cb.checked; toast(e.message, true); }));
    main().querySelectorAll("[data-qr]").forEach(b => b.onclick = async () => {
      const r = await act(() => POST(`/api/v1/extensions/${b.dataset.qr}/qr`));
      info("Set up the raceTalk app", `<p class="muted small">Open the raceTalk app on Android or iOS, tap “Scan QR” and point it here. The code works once and expires ${dt(r.expires_at)}.</p><div class="qr">${qrSVG(r.qr_payload)}</div>`);
    });
    main().querySelectorAll("[data-cred]").forEach(b => b.onclick = async () => {
      const r = await act(() => POST(`/api/v1/extensions/${b.dataset.cred}/credentials`));
      info("SIP details for ext " + r.extension, `<p class="muted small">Use these in a desk phone or SIP app. Keep them private; this view is logged.</p>
        ${[["Username", r.username], ["Password", r.password], ["Domain / server", r.domain], ["WebRTC (WSS)", r.wss_url], ["Realm", r.realm]].map(([k, v]) => `<div class="row"><span>${k}</span><span class="mono">${esc(v)}</span></div>`).join("")}`);
    });
    main().querySelectorAll("[data-rot]").forEach(b => b.onclick = () => { if (confirmBox("Make a new SIP password? Phones using the old one will stop working until updated.")) act(() => POST(`/api/v1/extensions/${b.dataset.rot}/rotate-secret`), "New password set. Open “SIP details” to see it."); });
    main().querySelectorAll("[data-del]").forEach(b => b.onclick = () => { if (confirmBox("Delete extension " + b.dataset.n + "?")) act(() => DEL("/api/v1/extensions/" + b.dataset.del), "Deleted").then(route); });
  };
  // A small in-page confirm (no browser dialog): first click arms the button, second confirms.
  const armed = new Set();
  function confirmBox(msg) { if (armed.has(msg)) { armed.delete(msg); return true; } armed.add(msg); toast(msg + " Click again to confirm."); setTimeout(() => armed.delete(msg), 5000); return false; }

  pages.numbers = async () => {
    const [{ numbers }, { flows }, { queues }, { extensions }, ai] = await Promise.all([GET("/api/v1/numbers"), GET("/api/v1/flows"), GET("/api/v1/queues"), GET("/api/v1/extensions"), GET("/api/v1/ai/agents")]);
    const targets = [].concat(flows.map(f => ["flow:" + f.id, "IVR: " + f.name]), queues.map(q => ["queue:" + q.id, "Queue: " + q.name]),
      extensions.map(x => ["extension:" + x.id, "Extension " + x.number]), ai.agents.map(a => ["ai_agent:" + a.id, "AI: " + a.name]));
    const label = n => (targets.find(t => t[0] === n.target_type + ":" + n.target_id) || [0, "–"])[1];
    main().innerHTML = `<h1>Numbers & IVR</h1><p class="lead">Where each phone number rings, and what callers hear.</p>
      <div class="tbl"><table class="t"><thead><tr><th>Number</th><th>Type</th><th>Status</th><th>Rings to</th><th></th></tr></thead><tbody>
      ${numbers.map(n => `<tr><td><b>${esc(n.number)}</b></td><td>${esc(n.kind)}</td><td>${pill(n.status, { assigned: "ok" })}</td><td>${esc(label(n))}</td>
        <td><button class="btn btn-ghost btn-sm" data-route="${n.id}" data-cur="${esc(n.target_type + ":" + n.target_id)}">Change</button></td></tr>`).join("")}</tbody></table></div>
      <div class="bar" style="margin-top:28px"><h2 style="margin:0">IVR menus</h2><button class="btn btn-primary" id="add-ivr">New IVR</button></div>
      <div class="grid g3">${flows.filter(f => f.kind === "ivr").map(f => {
        const m = (f.definition.nodes || {}).menu || Object.values(f.definition.nodes || {}).find(n => n.type === "menu") || {};
        return `<div class="card"><h3>${esc(f.name)}</h3><p class="small">${esc((m.prompt || {}).en || "")}</p>
          <ul>${Object.entries(m.options || {}).map(([k, v]) => `<li>Press ${esc(k)} → ${esc(v)}</li>`).join("")}</ul>
          <div class="acts" style="margin-top:12px"><button class="btn btn-ghost btn-sm" data-edit="${f.id}">Edit menu</button></div></div>`;
      }).join("")}</div>`;
    main().querySelectorAll("[data-route]").forEach(b => b.onclick = () => modal("Route number", [{ name: "t", label: "Send calls to", type: "select", options: targets, value: b.dataset.cur }], v => {
      const [tt, id] = v.t.split(":"); return PUT(`/api/v1/numbers/${b.dataset.route}/route`, { target_type: tt, target_id: id }).then(() => { toast("Number routed"); route(); });
    }));
    const optText = o => Object.entries(o || {}).map(([k, v]) => k + " = " + v).join("\n");
    const parseOpts = s => Object.fromEntries(s.split("\n").map(l => l.split("=").map(x => x.trim())).filter(p => p.length === 2 && p[0]));
    const optHint = "One per line: key = target. Targets: queue:Sales, extension:101, voicemail:101, ai:Receptionist, external:017XXXXXXXX, hangup";
    main().querySelectorAll("[data-edit]").forEach(b => b.onclick = () => {
      const f = flows.find(x => x.id === b.dataset.edit), def = JSON.parse(JSON.stringify(f.definition));
      const key = Object.keys(def.nodes).find(k => def.nodes[k].type === "menu"), m = def.nodes[key];
      modal("Edit " + f.name, [{ name: "bn", label: "Greeting (Bangla)", type: "textarea", rows: 3, value: (m.prompt || {}).bn }, { name: "en", label: "Greeting (English)", type: "textarea", rows: 3, value: (m.prompt || {}).en },
        { name: "opts", label: "Key presses", type: "textarea", rows: 5, value: optText(m.options), hint: optHint }], v => {
        m.prompt = { bn: v.bn, en: v.en }; m.options = parseOpts(v.opts);
        return PUT("/api/v1/flows/" + f.id, { definition: def, published: true }).then(() => { toast("IVR saved and published"); route(); });
      });
    });
    document.getElementById("add-ivr").onclick = () => modal("New IVR", [{ name: "name", label: "Name", required: true }, { name: "en", label: "Greeting (English)", type: "textarea", rows: 3, required: true },
      { name: "bn", label: "Greeting (Bangla)", type: "textarea", rows: 3 }, { name: "opts", label: "Key presses", type: "textarea", rows: 4, value: "1 = queue:Sales\n0 = extension:101", hint: optHint }], v =>
      POST("/api/v1/flows", { kind: "ivr", name: v.name, published: true, definition: { start: "menu", nodes: { menu: { type: "menu", prompt: { en: v.en, bn: v.bn || v.en }, options: parseOpts(v.opts), timeout_seconds: 6, max_tries: 2, no_input: "hangup" } } } })
        .then(() => { toast("IVR created"); route(); }));
  };

  pages.calls = async () => {
    const { cdrs } = await GET("/api/v1/cdrs");
    main().innerHTML = `<h1>Call logs</h1><p class="lead">The last 200 calls, with cost and bundle minutes used.</p>
      <div class="tbl"><table class="t"><thead><tr><th>Time</th><th>Module</th><th>Direction</th><th>From</th><th>To</th><th class="num">Talk time</th><th>Result</th><th class="num">From bundle</th><th class="num">Cost</th></tr></thead><tbody>
      ${cdrs.length ? cdrs.map(c => `<tr><td>${dt(c.started_at)}</td><td>${esc(c.module)}</td><td>${esc(c.direction)}</td><td>${esc(c.src)}</td><td>${esc(c.dst)}</td>
        <td class="num">${Math.floor(c.billsec / 60)}:${String(c.billsec % 60).padStart(2, "0")}</td><td>${pill(c.disposition, STATUS)}</td><td class="num">${mins(c.bundle_seconds)} min</td><td class="num">${money(c.cost_minor)}</td></tr>`).join("")
        : `<tr><td colspan="9" class="empty">No calls yet. Make a test call from 101 to 102.</td></tr>`}</tbody></table></div>`;
  };

  pages.agents = async () => {
    const [{ agents }, { queues }, { extensions }] = await Promise.all([GET("/api/v1/agents"), GET("/api/v1/queues"), GET("/api/v1/extensions")]);
    main().innerHTML = `<div class="bar"><div><h1>Agents & queues</h1><p class="lead" style="margin:0">Who answers queue calls, and in what order.</p></div>
      <div class="acts"><button class="btn btn-ghost" id="add-q">New queue</button><button class="btn btn-primary" id="add-a">Add agent</button></div></div>
      <div class="tbl"><table class="t"><thead><tr><th>Agent</th><th>Extension</th><th>State</th><th>Signed-in user</th><th></th></tr></thead><tbody>
      ${agents.map(a => `<tr><td><b>${esc(a.name)}</b></td><td>${esc(a.extension || "–")}</td><td>${pill(a.state, { available: "ok", busy: "warn", on_break: "warn" })}</td><td>${esc(a.email || "Not invited")}</td>
        <td><div class="acts">${["available", "on_break", "logged_out"].map(s => `<button class="btn btn-ghost btn-sm" data-st="${s}" data-id="${a.id}">${s.replace("_", " ")}</button>`).join("")}
        ${a.user_id ? "" : `<button class="btn btn-ghost btn-sm" data-inv="${a.id}" data-n="${esc(a.name)}">Invite</button>`}</div></td></tr>`).join("")}</tbody></table></div>
      <h2 style="margin-top:28px">Queues</h2><div class="grid g3">${queues.map(q => `<div class="card"><h3>${esc(q.name)}</h3><p class="small">Strategy: ${esc(q.strategy.replace("_", " "))}</p>
        <ul>${q.members.map(m => `<li>${esc(m)}</li>`).join("")}</ul><div style="margin-top:12px"><button class="btn btn-ghost btn-sm" data-mem="${q.id}">Edit members</button></div></div>`).join("")}</div>`;
    const strategies = [["round_robin", "Round robin"], ["longest_idle", "Longest idle"], ["ring_all", "Ring all"], ["fewest_calls", "Fewest calls"]];
    document.getElementById("add-a").onclick = () => modal("Add agent", [{ name: "name", label: "Name", required: true },
      { name: "extension_id", label: "Phone (extension)", type: "select", options: [["", "None"]].concat(extensions.map(x => [x.id, x.number + " · " + x.name])) }],
      v => POST("/api/v1/agents", { name: v.name, extension_id: v.extension_id || null }).then(() => { toast("Agent added"); route(); }));
    document.getElementById("add-q").onclick = () => modal("New queue", [{ name: "name", label: "Name", required: true }, { name: "strategy", label: "Strategy", type: "select", options: strategies },
      { name: "agent_ids", label: "Members", type: "multi", options: agents.map(a => [a.id, a.name]) }], v => POST("/api/v1/queues", v).then(() => { toast("Queue created"); route(); }));
    main().querySelectorAll("[data-mem]").forEach(b => b.onclick = () => {
      const q = queues.find(x => x.id === b.dataset.mem);
      modal("Members of " + q.name, [{ name: "agent_ids", label: "Agents", type: "multi", options: agents.map(a => [a.id, a.name]), value: agents.filter(a => q.members.includes(a.name)).map(a => a.id) }],
        v => PUT(`/api/v1/queues/${q.id}/members`, v).then(() => { toast("Saved"); route(); }));
    });
    main().querySelectorAll("[data-st]").forEach(b => b.onclick = () => act(() => POST(`/api/v1/agents/${b.dataset.id}/state`, { state: b.dataset.st }), "State changed").then(route));
    main().querySelectorAll("[data-inv]").forEach(b => b.onclick = () => modal("Invite " + b.dataset.n, [{ name: "email", label: "Email", type: "email", required: true }],
      v => POST("/api/v1/users/invite", { name: b.dataset.n, email: v.email, role: "agent", agent_id: b.dataset.inv }).then(() => { toast("Invitation sent"); route(); }), { intro: "They get an email to set a password, then sign in to the portal or app as this agent." }));
  };

  pages.campaigns = async () => {
    const [{ campaigns }, { lists }] = await Promise.all([GET("/api/v1/campaigns"), GET("/api/v1/contact-lists")]);
    main().innerHTML = `<div class="bar"><div><h1>VoiceBlast</h1><p class="lead" style="margin:0">Voice broadcasts, press-1 and survey campaigns.</p></div>
      <div class="acts"><button class="btn btn-ghost" id="add-l">New contact list</button><button class="btn btn-primary" id="add-c">New campaign</button></div></div>
      <div class="tbl"><table class="t"><thead><tr><th>Campaign</th><th>Type</th><th>Status</th><th class="num">Contacts</th><th class="num">Answered</th><th class="num">Failed</th><th class="num">Pending</th><th></th></tr></thead><tbody>
      ${campaigns.map(c => `<tr><td><b>${esc(c.name)}</b><div class="small muted">${esc(((c.message || {}).tts || {}).en || "")}</div></td><td>${esc(c.type)}</td><td>${pill(c.status, STATUS)}</td>
        <td class="num">${c.stats.contacts}</td><td class="num">${c.stats.answered}</td><td class="num">${c.stats.failed}</td><td class="num">${c.stats.pending}</td>
        <td><div class="acts"><button class="btn btn-ghost btn-sm" data-a="test" data-id="${c.id}">Test call</button>
        ${c.status === "running" ? `<button class="btn btn-ghost btn-sm" data-a="pause" data-id="${c.id}">Pause</button>` : ["draft", "paused", "scheduled"].includes(c.status) ? `<button class="btn btn-primary btn-sm" data-a="start" data-id="${c.id}">Start</button>` : ""}
        ${["completed", "cancelled"].includes(c.status) ? "" : `<button class="btn btn-ghost btn-sm" data-a="cancel" data-id="${c.id}">Cancel</button>`}</div></td></tr>`).join("")}</tbody></table></div>
      <h2 style="margin-top:28px">Contact lists</h2><div class="tbl"><table class="t"><thead><tr><th>List</th><th class="num">Contacts</th><th></th></tr></thead><tbody>
      ${lists.map(l => `<tr><td>${esc(l.name)}</td><td class="num">${l.contacts}</td><td><div class="acts"><button class="btn btn-ghost btn-sm" data-up="${l.id}">Upload CSV</button><button class="btn btn-ghost btn-sm" data-dnc="1">Add to DNC</button></div></td></tr>`).join("")}</tbody></table></div>
      <p class="muted small" style="margin-top:14px">Calls only run inside allowed calling hours (Bangladesh time), skip numbers on your do-not-call list, and stop when the budget is reached. New accounts can only call verified numbers until approved.</p>`;
    document.getElementById("add-l").onclick = () => modal("New contact list", [{ name: "name", label: "Name", required: true }], v => POST("/api/v1/contact-lists", v).then(() => { toast("List created"); route(); }));
    document.getElementById("add-c").onclick = () => modal("New campaign", [{ name: "name", label: "Name", required: true },
      { name: "type", label: "Type", type: "select", options: [["broadcast", "Voice broadcast"], ["press1", "Press 1 to connect"], ["survey", "IVR survey"], ["reminder", "Reminder"]] },
      { name: "list_id", label: "Contact list", type: "select", options: lists.map(l => [l.id, l.name + " (" + l.contacts + ")"]) },
      { name: "en", label: "Message (English, read by text-to-speech)", type: "textarea", rows: 3, required: true }, { name: "bn", label: "Message (Bangla)", type: "textarea", rows: 3 },
      { name: "budget", label: "Budget cap (৳, optional)", type: "number" }, { name: "cps", label: "Calls per second", type: "number", value: 2 }],
      v => POST("/api/v1/campaigns", { name: v.name, type: v.type, list_id: v.list_id, message: { tts: { en: v.en, bn: v.bn || v.en } }, cps: +v.cps || 1, max_concurrent: 10, max_retries: 1,
        budget_minor: v.budget ? Math.round(+v.budget * 100) : null }).then(() => { toast("Campaign created as draft"); route(); }));
    main().querySelectorAll("[data-a]").forEach(b => b.onclick = () => act(() => POST(`/api/v1/campaigns/${b.dataset.id}/${b.dataset.a}`), b.dataset.a === "test" ? "Test call placed to your verified number" : "Done").then(route));
    main().querySelectorAll("[data-up]").forEach(b => b.onclick = () => modal("Upload contacts", [{ name: "csv", label: "CSV (phone,name per line)", type: "textarea", rows: 8, placeholder: "phone,name\n01711000000,Rahim" }],
      v => api("POST", `/api/v1/contact-lists/${b.dataset.up}/contacts`, v.csv).then(r => { toast(`Added ${r.added ?? ""} contacts${r.skipped ? ", skipped " + r.skipped : ""}`); route(); })));
    main().querySelectorAll("[data-dnc]").forEach(b => b.onclick = () => modal("Do-not-call numbers", [{ name: "phones", label: "One number per line", type: "textarea", rows: 6 }],
      v => POST("/api/v1/dnc", { phones: v.phones.split(/\s+/).filter(Boolean) }).then(() => toast("Added to do-not-call list"))));
  };

  pages.ai = async () => {
    const [{ agents }, { queues }] = await Promise.all([GET("/api/v1/ai/agents"), GET("/api/v1/queues")]);
    const sel = sessionStorage.getItem("rt_ai") && agents.find(a => a.id === sessionStorage.getItem("rt_ai")) || agents[0];
    main().innerHTML = `<div class="bar"><div><h1>AI agents</h1><p class="lead" style="margin:0">Voice agents that answer in Bangla and English and hand over to your team.</p></div>
      <button class="btn btn-primary" id="add-ai">New AI agent</button></div>
      <div class="tabs" style="justify-content:flex-start">${agents.map(a => `<button class="${a === sel ? "on" : ""}" data-sel="${a.id}">${esc(a.name)} ${pill(a.status, STATUS)}</button>`).join("")}</div>
      ${sel ? `<div class="cols"><div class="card"><h2>${esc(sel.name)}</h2>
        <div class="row"><span>Template</span><b>${esc(sel.template)}</b></div><div class="row"><span>Languages</span><b>${esc(sel.languages.join(", "))}</b></div>
        <div class="row"><span>Tools</span><b>${esc(sel.tools.join(", ") || "none")}</b></div>
        <label>Instructions</label><textarea id="ai-prompt" rows="7">${esc(sel.system_prompt)}</textarea>
        <div class="acts" style="margin-top:12px"><button class="btn btn-ghost" id="ai-save">Save</button><button class="btn btn-primary" id="ai-pub">Publish</button><button class="btn btn-ghost" id="ai-kb">Add knowledge</button></div>
        <h2 style="margin-top:20px">Knowledge</h2><div id="kb" class="small muted">Loading…</div></div>
        <div class="card"><h2>Try it</h2><p class="small">Type what a caller would say. ${sel.status !== "published" ? "This agent is a draft: callers do not reach it yet." : ""}</p>
        <div class="chat" id="chat"></div><form id="say" style="display:flex;gap:8px;margin-top:10px"><input id="say-in" placeholder="What are your office hours?"><button class="btn btn-primary">Send</button></form></div></div>`
      : `<div class="card empty">No AI agents yet.</div>`}`;
    main().querySelectorAll("[data-sel]").forEach(b => b.onclick = () => { sessionStorage.setItem("rt_ai", b.dataset.sel); route(); });
    document.getElementById("add-ai").onclick = () => modal("New AI agent", [{ name: "name", label: "Name", required: true },
      { name: "template", label: "Template", type: "select", options: [["receptionist", "Receptionist"], ["faq", "FAQ / support"], ["appointment", "Appointments"], ["collections", "Payment reminder"], ["custom", "Custom"]] },
      { name: "system_prompt", label: "Instructions", type: "textarea", rows: 5, required: true },
      { name: "handoff_queue_id", label: "Hand over to queue", type: "select", options: [["", "None"]].concat(queues.map(q => [q.id, q.name])) }],
      v => POST("/api/v1/ai/agents", { ...v, handoff_queue_id: v.handoff_queue_id || null, tools: v.handoff_queue_id ? ["transfer_to_queue", "take_message", "end_call"] : ["take_message", "end_call"] }).then(() => { toast("AI agent created"); route(); }));
    if (!sel) return;
    GET(`/api/v1/ai/agents/${sel.id}/knowledge`).then(r => { document.getElementById("kb").innerHTML = (r.documents || r.knowledge || []).map(k => `<div class="row"><span>${esc(k.title)}</span><span>${k.chars} chars</span></div>`).join("") || "No documents yet."; }).catch(() => {});
    document.getElementById("ai-save").onclick = () => act(() => PATCH("/api/v1/ai/agents/" + sel.id, { system_prompt: document.getElementById("ai-prompt").value }), "Saved").then(route);
    document.getElementById("ai-pub").onclick = () => act(() => POST(`/api/v1/ai/agents/${sel.id}/publish`), "Published: callers can now reach this agent").then(route);
    document.getElementById("ai-kb").onclick = () => modal("Add knowledge", [{ name: "title", label: "Title", required: true }, { name: "content", label: "Content (FAQ, prices, policies…)", type: "textarea", rows: 8, required: true }],
      v => POST(`/api/v1/ai/agents/${sel.id}/knowledge`, v).then(() => { toast("Knowledge added"); route(); }));
    const hist = [], chat = document.getElementById("chat");
    const push = (role, text, action) => { hist.push({ role, text }); chat.insertAdjacentHTML("beforeend", `<div class="msg ${role}">${esc(text)}${action && action !== "none" ? `<span class="act">→ ${esc(action)}</span>` : ""}</div>`); chat.scrollTop = chat.scrollHeight; };
    POST(`/api/v1/ai/agents/${sel.id}/simulate`, { message: "", history: [] }).then(r => push("agent", r.text)).catch(() => {});
    document.getElementById("say").onsubmit = async e => {
      e.preventDefault(); const i = document.getElementById("say-in"), m = i.value.trim(); if (!m) return; i.value = "";
      const h = hist.slice(); push("caller", m);
      try { const r = await POST(`/api/v1/ai/agents/${sel.id}/simulate`, { message: m, history: h }); push("agent", r.text, r.action && r.action.kind); } catch (x) { toast(x.message, true); }
    };
  };

  pages.billing = async () => {
    const [bs, { invoices }, { entries }, cat] = await Promise.all([GET("/api/v1/billing/summary"), GET("/api/v1/billing/invoices"), GET("/api/v1/billing/ledger"), fetch(API + "/public/v1/catalogue").then(r => r.json())]);
    const methods = bs.payment_methods || [];
    const gwOpts = methods.map(m => [m, { sslcommerz: "Card / Nagad / Bank", bkash: "bKash", mock: "Test payment" }[m] || m]);
    main().innerHTML = `<h1>Billing & minutes</h1><p class="lead">${esc(bs.package_name)} · ${esc(bs.billing_mode)} · ${esc(bs.billing_cycle)} · renews ${d(bs.current_period_end)}</p>
      <div class="kpis">
        <div class="kpi"><div class="l">Wallet balance</div><div class="v">${money(bs.balance_minor)}</div></div>
        <div class="kpi"><div class="l">Usage this period</div><div class="v">${money(bs.usage_this_period_minor)}</div></div>
        <div class="kpi"><div class="l">Open invoices</div><div class="v">${money(bs.open_invoices_minor)}</div></div>
        ${bs.billing_mode === "postpaid" ? `<div class="kpi"><div class="l">Credit limit</div><div class="v">${money(bs.credit_limit_minor)}</div></div>` : ""}
      </div>
      <div class="acts" style="margin-bottom:22px"><button class="btn btn-primary" id="topup">Top up wallet</button><button class="btn btn-ghost" id="chg">Change package</button></div>
      <div class="cols"><div class="card"><h2>Minute balances</h2>${(bs.minutes || []).length ? bs.minutes.map(m => `<div style="margin-bottom:12px"><div class="row" style="border:0;padding:0"><span>${esc(m.kind)} · ${esc(m.scope || "")} · <span class="muted small">${esc(m.source)}</span></span><b>${mins(m.seconds_left)} / ${mins(m.seconds_total)} min</b></div>
        <div class="meter"><i style="width:${m.seconds_total ? Math.round(100 * m.seconds_left / m.seconds_total) : 0}%"></i></div><div class="small muted">Expires ${d(m.expires_at)}</div></div>`).join("") : `<p class="muted">No minute balances.</p>`}</div>
      <div class="card"><h2>Buy minute packs</h2>${(bs.available_bundles || cat.minute_bundles).map(b => `<div class="row"><span>${esc(b.name)} <span class="muted small">· ${b.validity_days} days</span></span>
        <span class="acts"><b>${money(b.price_minor)}</b><button class="btn btn-ghost btn-sm" data-bw="${esc(b.code)}">From wallet</button><button class="btn btn-ghost btn-sm" data-bp="${esc(b.code)}">Pay now</button></span></div>`).join("")}</div></div>
      <h2 style="margin-top:28px">Invoices</h2><div class="tbl"><table class="t"><thead><tr><th>Number</th><th>Type</th><th>Date</th><th>Status</th><th class="num">Total</th><th></th></tr></thead><tbody>
      ${invoices.map(i => `<tr><td>${esc(i.number)}</td><td>${esc(i.kind)}</td><td>${d(i.created_at)}</td><td>${pill(i.status, STATUS)}</td><td class="num">${money(i.total_minor)}</td>
        <td><div class="acts"><button class="btn btn-ghost btn-sm" data-inv="${i.id}">View</button>${i.status === "open" || i.status === "overdue" ? `<button class="btn btn-primary btn-sm" data-pay="${i.id}">Pay</button>` : ""}</div></td></tr>`).join("") || `<tr><td colspan="6" class="empty">No invoices yet.</td></tr>`}</tbody></table></div>
      <h2 style="margin-top:28px">Wallet history</h2><div class="tbl"><table class="t"><thead><tr><th>Date</th><th>Description</th><th>Type</th><th class="num">Amount</th><th class="num">Balance</th></tr></thead><tbody>
      ${entries.map(e => `<tr><td>${dt(e.created_at)}</td><td>${esc(e.description)}</td><td>${esc(e.kind)}</td><td class="num">${money(e.amount_minor)}</td><td class="num">${money(e.balance_after)}</td></tr>`).join("")}</tbody></table></div>`;
    const go = r => { if (r.redirect_url) location.href = r.redirect_url; else { toast("Done"); route(); } };
    document.getElementById("topup").onclick = () => modal("Top up wallet", [{ name: "amount", label: "Amount (৳)", type: "number", value: 1000, required: true, hint: "Between ৳100 and ৳1,000,000" }, { name: "gateway", label: "Pay with", type: "select", options: gwOpts }],
      v => POST("/api/v1/billing/topup", { amount_minor: Math.round(+v.amount * 100), gateway: v.gateway }).then(go), { ok: "Continue to payment" });
    main().querySelectorAll("[data-bw]").forEach(b => b.onclick = () => act(() => POST(`/api/v1/billing/bundles/${b.dataset.bw}/buy`, { pay_with: "wallet" }), "Minutes added").then(route));
    main().querySelectorAll("[data-bp]").forEach(b => b.onclick = () => modal("Buy minute pack", [{ name: "gateway", label: "Pay with", type: "select", options: gwOpts }],
      v => POST(`/api/v1/billing/bundles/${b.dataset.bp}/buy`, { pay_with: "gateway", gateway: v.gateway }).then(go), { ok: "Continue to payment" }));
    main().querySelectorAll("[data-pay]").forEach(b => b.onclick = () => modal("Pay invoice", [{ name: "gateway", label: "Pay with", type: "select", options: gwOpts }],
      v => POST(`/api/v1/billing/invoices/${b.dataset.pay}/pay`, { gateway: v.gateway }).then(go), { ok: "Continue to payment" }));
    main().querySelectorAll("[data-inv]").forEach(b => b.onclick = async () => {
      const html = await api("GET", `/api/v1/billing/invoices/${b.dataset.inv}?format=html`);
      const w = window.open("", "_blank"); if (w) { w.document.write(typeof html === "string" ? html : JSON.stringify(html)); w.document.close(); }
    });
    const pkgs = cat.packages.filter(p => !p.is_trial && !p.contact_sales);
    document.getElementById("chg").onclick = () => modal("Change package", [{ name: "package_code", label: "Package", type: "select", options: pkgs.map(p => [p.code, p.name + " · " + money(p.price_monthly_minor) + "/month" + (p.per_seat ? " per seat" : "")]), value: bs.package },
      { name: "billing_cycle", label: "Billing", type: "select", options: [["monthly", "Monthly"], ["yearly", "Yearly"]], value: bs.billing_cycle }, { name: "seats", label: "Seats (per-seat packages)", type: "number", value: 1 }],
      v => POST("/api/v1/billing/change-package", { ...v, seats: +v.seats || 1 }).then(r => { toast(r.message || "Package changed"); route(); }),
      { intro: "Upgrades start now and you pay the difference for the rest of this period from your wallet. Downgrades start at your next renewal." });
  };

  pages.users = async () => {
    const [{ users }, { agents }] = await Promise.all([GET("/api/v1/users"), GET("/api/v1/agents")]);
    main().innerHTML = `<div class="bar"><div><h1>Users</h1><p class="lead" style="margin:0">People who can sign in to the portal and app.</p></div><button class="btn btn-primary" id="inv">Invite user</button></div>
      <div class="tbl"><table class="t"><thead><tr><th>Name</th><th>Username</th><th>Email</th><th>Role</th></tr></thead><tbody>
      ${users.map(u => `<tr><td>${esc(u.name)}</td><td class="mono">${esc(u.username)}</td><td>${esc(u.email || "–")}</td><td>${esc(u.role.replace("_", " "))}</td></tr>`).join("")}</tbody></table></div>`;
    document.getElementById("inv").onclick = () => modal("Invite user", [{ name: "name", label: "Name", required: true }, { name: "email", label: "Email", type: "email", required: true },
      { name: "role", label: "Role", type: "select", options: [["agent", "Agent"], ["supervisor", "Supervisor"], ["pbx_user", "Phone user"], ["billing", "Billing"], ["developer", "Developer"], ["tenant_admin", "Admin"]] },
      { name: "agent_id", label: "Link to agent (for agents)", type: "select", options: [["", "None"]].concat(agents.filter(a => !a.user_id).map(a => [a.id, a.name])) }],
      v => POST("/api/v1/users/invite", { ...v, agent_id: v.agent_id || null }).then(() => { toast("Invitation sent"); route(); }));
  };

  pages.developers = async () => {
    const [{ api_keys }, hooks, { integrations }] = await Promise.all([GET("/api/v1/api-keys"), GET("/api/v1/webhooks"), GET("/api/v1/integrations")]);
    const scopes = ["extensions:read", "extensions:write", "calls:read", "calls:write", "campaigns:read", "campaigns:write", "billing:read", "otp:write"];
    main().innerHTML = `<h1>API & integrations</h1><p class="lead">Connect raceTalk to your CRM and your own software.</p>
      <div class="bar"><h2 style="margin:0">CRM</h2></div><div class="grid g4">${integrations.map(i => `<div class="card"><h3>${esc(i.name)}</h3><p>${pill(i.status.replace("_", " "), { connected: "ok" })}</p>
        <div style="margin-top:12px">${i.status === "connected" ? `<button class="btn btn-ghost btn-sm" data-disc="${i.code}">Disconnect</button>` : `<button class="btn btn-ghost btn-sm" data-con="${i.code}" data-auth="${i.auth}" data-n="${esc(i.name)}">Connect</button>`}</div></div>`).join("")}</div>
      <div class="bar" style="margin-top:28px"><h2 style="margin:0">API keys</h2><button class="btn btn-primary" id="key">New API key</button></div>
      <div class="tbl"><table class="t"><thead><tr><th>Name</th><th>Prefix</th><th>Scopes</th><th>Last used</th><th></th></tr></thead><tbody>
      ${api_keys.map(k => `<tr><td>${esc(k.name)}</td><td class="mono">rtk_${esc(k.prefix)}…</td><td class="small">${esc(k.scopes.join(", "))}</td><td>${dt(k.last_used_at)}</td><td><button class="btn btn-ghost btn-sm" data-rk="${k.id}">Revoke</button></td></tr>`).join("") || `<tr><td colspan="5" class="empty">No API keys.</td></tr>`}</tbody></table></div>
      <div class="bar" style="margin-top:28px"><h2 style="margin:0">Webhooks</h2><button class="btn btn-primary" id="hook">New webhook</button></div>
      <div class="tbl"><table class="t"><thead><tr><th>URL</th><th>Events</th><th></th></tr></thead><tbody>
      ${hooks.webhooks.map(h => `<tr><td class="mono">${esc(h.url)}</td><td class="small">${esc(h.events.join(", "))}</td><td><button class="btn btn-ghost btn-sm" data-dh="${h.id}">Delete</button></td></tr>`).join("") || `<tr><td colspan="3" class="empty">No webhooks.</td></tr>`}</tbody></table></div>
      <p class="muted small" style="margin-top:12px">Each webhook is signed: header <span class="mono">X-RaceTalk-Signature: t=&lt;unix&gt;,v1=HMAC-SHA256(secret, "t.body")</span>.</p>`;
    document.getElementById("key").onclick = () => modal("New API key", [{ name: "name", label: "Name", required: true }, { name: "scopes", label: "Permissions", type: "multi", options: scopes.map(s => [s, s]), value: ["calls:write", "calls:read"] }],
      v => POST("/api/v1/api-keys", v).then(r => { info("Your API key", `<p class="muted small">Copy it now: it is shown only once.</p><p class="mono notice">${esc(r.key || r.api_key || r.token)}</p>`); route(); }));
    document.getElementById("hook").onclick = () => modal("New webhook", [{ name: "url", label: "HTTPS URL", type: "url", required: true }, { name: "events", label: "Events", type: "multi", options: hooks.events.map(e => [e, e]), value: ["call.ended"] }],
      v => POST("/api/v1/webhooks", v).then(r => { info("Webhook created", `<p class="muted small">Signing secret (shown once):</p><p class="mono notice">${esc(r.secret || "")}</p>`); route(); }));
    main().querySelectorAll("[data-rk]").forEach(b => b.onclick = () => { if (confirmBox("Revoke this API key?")) act(() => DEL("/api/v1/api-keys/" + b.dataset.rk), "Revoked").then(route); });
    main().querySelectorAll("[data-dh]").forEach(b => b.onclick = () => { if (confirmBox("Delete this webhook?")) act(() => DEL("/api/v1/webhooks/" + b.dataset.dh), "Deleted").then(route); });
    main().querySelectorAll("[data-disc]").forEach(b => b.onclick = () => act(() => DEL("/api/v1/integrations/" + b.dataset.disc), "Disconnected").then(route));
    main().querySelectorAll("[data-con]").forEach(b => b.onclick = () => modal("Connect " + b.dataset.n, [{ name: "base_url", label: "Instance URL", placeholder: "https://yourcompany.example.com" }, { name: "token", label: b.dataset.auth === "webhook" ? "Webhook URL or secret" : "API token", required: true }],
      v => POST("/api/v1/integrations/" + b.dataset.con, v).then(() => { toast("Connected"); route(); }), { intro: "The token is stored encrypted and used only to look up callers and log calls." }));
  };

  // ---------- Super Admin
  pages.admin = async () => {
    const [s, f] = await Promise.all([GET("/admin/v1/stats"), GET("/admin/v1/funnel")]);
    const steps = [["started", "Started"], ["mobile_verified", "Mobile verified"], ["email_verified", "Email verified"], ["paid_or_trial", "Paid or trial"], ["active", "Active"], ["first_call", "First call"]];
    main().innerHTML = `<h1>Platform overview</h1><p class="lead">All tenants, signups and revenue.</p>
      <div class="kpis"><div class="kpi"><div class="l">Tenants</div><div class="v">${s.tenants}</div><div class="l">${s.active_tenants} active · ${s.trials} trials</div></div>
        <div class="kpi"><div class="l">Signups (24h)</div><div class="v">${s.signups_24h}</div></div><div class="kpi"><div class="l">Calls (24h)</div><div class="v">${(s.calls_24h || 0).toLocaleString()}</div></div>
        <div class="kpi"><div class="l">Revenue (30 days)</div><div class="v">${money(s.revenue_30d_minor)}</div></div></div>
      <div class="card"><h2>Signup funnel (30 days)</h2>${steps.map(([k, l]) => `<div style="margin-bottom:10px"><div class="row" style="border:0;padding:0"><span>${l}</span><b>${f[k] || 0}</b></div>
        <div class="meter"><i style="width:${f.started ? Math.round(100 * (f[k] || 0) / f.started) : 0}%"></i></div></div>`).join("")}</div>`;
  };
  pages["admin-tenants"] = async () => {
    const { tenants } = await GET("/admin/v1/tenants");
    main().innerHTML = `<h1>Tenants</h1><div class="tbl"><table class="t"><thead><tr><th>Company</th><th>Package</th><th>Billing</th><th>Status</th><th class="num">Balance</th><th>Created</th><th></th></tr></thead><tbody>
      ${tenants.map(t => `<tr><td><b>${esc(t.name)}</b><div class="small muted mono">${esc(t.slug)}</div></td><td>${esc(t.package || "–")}</td><td>${esc(t.billing_mode)}</td><td>${pill(t.status, STATUS)}</td>
        <td class="num">${money(t.balance_minor)}</td><td>${d(t.created_at)}</td><td><div class="acts"><button class="btn btn-ghost btn-sm" data-open="${t.id}">Open</button>
        ${t.status === "suspended" || t.status === "restricted" ? `<button class="btn btn-ghost btn-sm" data-ts="active" data-id="${t.id}">Activate</button>` : `<button class="btn btn-ghost btn-sm" data-ts="suspended" data-id="${t.id}">Suspend</button>`}</div></td></tr>`).join("")}</tbody></table></div>`;
    main().querySelectorAll("[data-ts]").forEach(b => b.onclick = () => modal(b.dataset.ts === "active" ? "Activate tenant" : "Suspend tenant", [{ name: "reason", label: "Reason (kept in the audit log)", required: true }],
      v => POST(`/admin/v1/tenants/${b.dataset.id}/status`, { status: b.dataset.ts, reason: v.reason }).then(() => { toast("Status changed"); route(); })));
    main().querySelectorAll("[data-open]").forEach(b => b.onclick = async () => { tenantOverride = b.dataset.open; sessionStorage.setItem("rt_tenant", tenantOverride); await loadMe(); location.hash = "#/dashboard"; });
  };
  pages["admin-signups"] = async () => {
    const { signups } = await GET("/admin/v1/signups");
    main().innerHTML = `<h1>Signups</h1><div class="tbl"><table class="t"><thead><tr><th>Company</th><th>Email</th><th>Package</th><th class="num">Risk</th><th>Status</th><th>Created</th><th></th></tr></thead><tbody>
      ${signups.map(s => `<tr><td><b>${esc(s.company)}</b><div class="small muted mono">${esc(s.slug)}</div></td><td>${esc(s.email)}</td><td>${esc(s.package)}</td><td class="num">${s.risk}</td>
        <td>${pill(s.status, STATUS)}${s.failure_reason ? `<div class="small" style="color:var(--bad)">${esc(s.failure_reason)}</div>` : ""}</td><td>${dt(s.created_at)}</td>
        <td><div class="acts">${s.status === "kyc_pending" ? `<button class="btn btn-primary btn-sm" data-ap="${s.id}">Approve</button>` : ""}${s.status === "provisioning_failed" ? `<button class="btn btn-ghost btn-sm" data-rt="${s.id}">Retry</button>` : ""}</div></td></tr>`).join("")}</tbody></table></div>`;
    main().querySelectorAll("[data-ap]").forEach(b => b.onclick = () => act(() => POST(`/admin/v1/signups/${b.dataset.ap}/approve`), "Approved; provisioning started").then(route));
    main().querySelectorAll("[data-rt]").forEach(b => b.onclick = () => act(() => POST(`/admin/v1/signups/${b.dataset.rt}/retry`), "Provisioning restarted").then(route));
  };

  // ---------- router
  async function loadMe() {
    me = await GET("/api/v1/me").catch(e => { if (e.status === 403 || e.status === 400) return null; throw e; });
    if (!me) { // platform users without a tenant: build "me" from the token claims
      const c = JSON.parse(atob(auth.access.split(".")[1].replace(/-/g, "+").replace(/_/g, "/")));
      me = { name: c.name || "Admin", role: c.role, tenant: null };
    }
  }
  async function route() {
    const r = (location.hash.replace(/^#\/?/, "").split("?")[0]) || "dashboard";
    if (r === "login" || !auth.access && !auth.refresh) return pages.login();
    try {
      if (!me) await loadMe();
      const isAdmin = me.role === "super_admin" || me.role === "platform_support";
      let page = r;
      if (isAdmin && !tenantOverride && !page.startsWith("admin")) page = "admin";
      if (!isAdmin && page.startsWith("admin")) page = "dashboard";
      shell(page);
      await (pages[page] || pages.dashboard)();
    } catch (e) {
      if (e.status === 401) return pages.login();
      const m = main(); if (m) m.innerHTML = `<div class="card"><h2>Something went wrong</h2><p>${esc(e.message)}</p></div>`;
    }
  }
  tenantOverride = sessionStorage.getItem("rt_tenant");
  window.addEventListener("hashchange", route);
  route();
})();
