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
  const ADMIN_NAV = [["Global Admin", [["admin", "📊", "Overview"], ["admin-tenants", "🏢", "Customers"], ["admin-signups", "📝", "Signups"], ["admin-kam", "🤝", "KAM & sales"]]],
    ["Platform", [["admin-cluster", "🖧", "Call distribution"], ["admin-ai", "🤖", "AI runtime"], ["admin-storage", "🗄", "Storage buckets"], ["admin-clickhouse", "📈", "ClickHouse & reports"], ["admin-push", "📲", "Mobile push"]]]];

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
      { intro: "The new package starts now. Unused time on your current package is credited, and the difference is charged to your wallet." });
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
    main().innerHTML = `<h1>Customers</h1><p class="lead">Every customer with its type (prepaid, postpaid, unlimited) and key account manager.</p><div class="tbl"><table class="t"><thead><tr><th>Company</th><th>Package</th><th>Customer type</th><th>KAM</th><th>Status</th><th class="num">Balance</th><th>Created</th><th></th></tr></thead><tbody>
      ${tenants.map(t => `<tr><td><b>${esc(t.name)}</b><div class="small muted mono">${esc(t.slug)}</div></td><td>${esc(t.package || "–")}</td><td>${esc(t.billing_mode)}</td>
        <td>${esc(t.kam || "–")}<div class="small muted">${esc(t.acquisition_channel || "")}</div></td><td>${pill(t.status, STATUS)}</td>
        <td class="num">${money(t.balance_minor)}</td><td>${d(t.created_at)}</td><td><div class="acts"><button class="btn btn-ghost btn-sm" data-open="${t.id}">Open</button><button class="btn btn-ghost btn-sm" data-kam="${t.id}" data-cur="${t.kam_id || ""}">KAM</button>
        ${t.status === "suspended" || t.status === "restricted" ? `<button class="btn btn-ghost btn-sm" data-ts="active" data-id="${t.id}">Activate</button>` : `<button class="btn btn-ghost btn-sm" data-ts="suspended" data-id="${t.id}">Suspend</button>`}</div></td></tr>`).join("")}</tbody></table></div>`;
    main().querySelectorAll("[data-ts]").forEach(b => b.onclick = () => modal(b.dataset.ts === "active" ? "Activate tenant" : "Suspend tenant", [{ name: "reason", label: "Reason (kept in the audit log)", required: true }],
      v => POST(`/admin/v1/tenants/${b.dataset.id}/status`, { status: b.dataset.ts, reason: v.reason }).then(() => { toast("Status changed"); route(); })));
    main().querySelectorAll("[data-kam]").forEach(b => b.onclick = async () => {
      const { kams } = await GET("/admin/v1/kams");
      modal("Assign KAM", [{ name: "kam_id", label: "Key account manager", type: "select", value: b.dataset.cur, options: kams.filter(k => k.active).map(k => [k.id, k.name + " (" + k.team.replace("_", " ") + ")"]) },
        { name: "acquisition_channel", label: "Acquisition channel", type: "select", value: "", options: [["", "Keep as is"], ["website", "Website"], ["sales", "Sales"], ["partner", "Partner"], ["migration", "Migration"]] }],
        v => POST(`/admin/v1/tenants/${b.dataset.kam}/kam`, v).then(() => { toast("KAM assigned"); route(); }));
    });
    main().querySelectorAll("[data-open]").forEach(b => b.onclick = async () => { tenantOverride = b.dataset.open; sessionStorage.setItem("rt_tenant", tenantOverride); await loadMe(); location.hash = "#/dashboard"; });
  };
  pages["admin-signups"] = async () => {
    const [{ signups }, cap] = await Promise.all([GET("/admin/v1/signups"), GET("/admin/v1/signup/captcha")]);
    const CAP = { off: "Off (no check)", builtin: "Built-in check (no account needed)", turnstile: "Cloudflare Turnstile", hcaptcha: "hCaptcha", recaptcha: "Google reCAPTCHA v2" };
    const cc = cap.config;
    main().innerHTML = `<h1>Signups</h1>
      <div class="card"><div class="bar"><div><h2 style="margin:0">Signup protection</h2>
        <p class="small muted" style="margin:4px 0 0">Stops bots before they can create accounts or trigger OTP SMS.</p></div>
        <button class="btn btn-ghost btn-sm" id="capedit">Change</button></div>
        <p style="margin:10px 0 0"><b>${esc(CAP[cc.provider] || cc.provider)}</b>${cc.provider === "builtin" ? ` · difficulty ${cc.pow_bits} bits` : ""}${cc.site_key ? ` · site key <span class="mono">${esc(cc.site_key)}</span>` : ""}
          ${["turnstile", "hcaptcha", "recaptcha"].includes(cc.provider) ? (cap.secret_set ? ` · ${pill("secret set", { "secret set": "ok" })}` : ` · ${pill("secret missing", { "secret missing": "bad" })}`) : ""}</p>
        <p class="small muted" style="margin:6px 0 0">Last 24 hours: ${cap.last_24h.passed} passed, ${cap.last_24h.blocked} blocked.</p>
        ${cc.provider === "off" ? `<p class="small" style="color:var(--bad);margin:6px 0 0">The check is off. Turn it on before opening signup to the public.</p>` : ""}</div>
      <div class="tbl"><table class="t"><thead><tr><th>Company</th><th>Email</th><th>Package</th><th class="num">Risk</th><th>Status</th><th>Created</th><th></th></tr></thead><tbody>
      ${signups.map(s => `<tr><td><b>${esc(s.company)}</b><div class="small muted mono">${esc(s.slug)}</div></td><td>${esc(s.email)}</td><td>${esc(s.package)}</td><td class="num">${s.risk}</td>
        <td>${pill(s.status, STATUS)}${s.failure_reason ? `<div class="small" style="color:var(--bad)">${esc(s.failure_reason)}</div>` : ""}</td><td>${dt(s.created_at)}</td>
        <td><div class="acts">${s.status === "kyc_pending" ? `<button class="btn btn-primary btn-sm" data-ap="${s.id}">Approve</button>` : ""}${s.status === "provisioning_failed" ? `<button class="btn btn-ghost btn-sm" data-rt="${s.id}">Retry</button>` : ""}</div></td></tr>`).join("") || `<tr><td colspan="7" class="empty">No signups waiting.</td></tr>`}</tbody></table></div>`;
    main().querySelectorAll("[data-ap]").forEach(b => b.onclick = () => act(() => POST(`/admin/v1/signups/${b.dataset.ap}/approve`), "Approved; provisioning started").then(route));
    main().querySelectorAll("[data-rt]").forEach(b => b.onclick = () => act(() => POST(`/admin/v1/signups/${b.dataset.rt}/retry`), "Provisioning restarted").then(route));
    main().querySelector("#capedit").onclick = () => modal("Signup protection", [
      { name: "provider", label: "Check", type: "select", value: cc.provider, options: Object.entries(CAP) },
      { name: "pow_bits", label: "Built-in difficulty (bits)", type: "number", value: cc.pow_bits || 18, hint: "18 takes about half a second on a phone. Each extra bit doubles the time." },
      { name: "site_key", label: "Site key (Turnstile, hCaptcha, reCAPTCHA)", value: cc.site_key || "" },
      { name: "secret", label: "Secret key", type: "password", value: "", hint: cap.secret_set ? "Leave empty to keep the saved secret." : "From the provider's dashboard. Stored encrypted; never shown again." },
      { name: "min_score", label: "Minimum score (reCAPTCHA v3 only, 0 to 1)", type: "number", value: cc.min_score || 0 }],
      v => {
        const b = { provider: v.provider, site_key: v.site_key, pow_bits: +v.pow_bits || 18, min_score: +v.min_score || 0 };
        if (v.secret) b.secret = v.secret;
        return PUT("/admin/v1/signup/captcha", b).then(() => { toast("Saved"); route(); });
      }, { intro: "The built-in check needs no account. Cloudflare Turnstile, hCaptcha and Google reCAPTCHA need a site key and a secret key from their dashboard, with your website's domain added there." });
  };

  pages["admin-push"] = async () => {
    const p = await GET("/admin/v1/push/config"), c = p.config;
    const [log] = await Promise.all([GET("/admin/v1/push/log")]);
    const st = (ready, err) => ready ? pill("ready", { ready: "ok" }) : err ? `${pill("error", { error: "bad" })} <span class="small" style="color:var(--bad)">${esc(err)}</span>` : pill("not set up", { "not set up": "warn" });
    main().innerHTML = `<div class="bar"><div><h1>Mobile push</h1><p class="lead" style="margin:0">Wakes the raceTalk app for an incoming call when it is closed, so the phone rings like a normal call (Android and iPhone).</p></div>
      <div class="acts"><button class="btn btn-ghost" id="ptest">Send test</button><button class="btn btn-primary" id="pedit">Settings</button></div></div>
      <div class="kpis">
        <div class="kpi"><div class="l">Android apps with push</div><div class="v">${p.devices.android}</div></div>
        <div class="kpi"><div class="l">iPhone apps with push</div><div class="v">${p.devices.ios}</div></div>
        <div class="kpi"><div class="l">Wake-ups, last 24 h</div><div class="v">${p.last_24h.sent}</div><div class="s">${p.last_24h.failed} failed</div></div>
        <div class="kpi"><div class="l">Ring wait</div><div class="v">${c.wait_seconds} s</div><div class="s">time the call waits for the app</div></div></div>
      <div class="card"><h2>Services</h2><table class="t">
        <tr><td style="width:240px">Android: Firebase Cloud Messaging</td><td>${st(p.fcm_ready, p.errors.fcm)}${c.fcm_project_id ? ` <span class="small muted">project ${esc(c.fcm_project_id)}</span>` : ""}</td></tr>
        <tr><td>iPhone: Apple PushKit (VoIP)</td><td>${st(p.apns_ready, p.errors.apns)}${c.apns_bundle_id ? ` <span class="small muted">${esc(c.apns_bundle_id)} · ${c.apns_production ? "production" : "sandbox"}</span>` : ""}</td></tr></table></div>
      <div class="card"><h2>Recent wake-ups</h2>${log.items.length ? `<div class="tbl"><table class="t"><thead><tr><th>Time</th><th>Customer</th><th>Phone</th><th>Service</th><th>Result</th></tr></thead><tbody>
        ${log.items.map(x => `<tr><td>${dt(x.at)}</td><td>${esc(x.tenant)}</td><td class="mono">${esc(x.user)}</td><td>${x.kind === "fcm" ? "Android" : "iPhone"}</td>
          <td>${pill(x.status, { sent: "ok", answered: "ok", declined: "", failed: "bad" })}${x.error ? `<div class="small" style="color:var(--bad)">${esc(x.error)}</div>` : ""}</td></tr>`).join("")}</tbody></table></div>`
        : `<div class="empty">No wake-ups yet. They appear here when a call rings an app that is closed.</div>`}</div>`;
    main().querySelector("#pedit").onclick = () => modal("Mobile push settings", [
      { name: "fcm_project_id", label: "Firebase project id", value: c.fcm_project_id || "", placeholder: "racetalk-app" },
      { name: "fcm", label: "Firebase service account (JSON)", type: "textarea", rows: 4, value: "", hint: "Firebase console > Project settings > Service accounts > Generate new private key. Leave empty to keep the saved one." },
      { name: "apns_team_id", label: "Apple Team ID", value: c.apns_team_id || "" },
      { name: "apns_key_id", label: "APNs Key ID", value: c.apns_key_id || "" },
      { name: "apns_bundle_id", label: "iOS bundle id", value: c.apns_bundle_id || "", placeholder: "com.example.racetalk" },
      { name: "apns", label: "APNs auth key (.p8 file contents)", type: "textarea", rows: 4, value: "", hint: "Apple Developer > Keys > + (Apple Push Notifications service). Leave empty to keep the saved one." },
      { name: "apns_production", type: "checkbox", value: c.apns_production, text: "Production (App Store and TestFlight builds). Off = development builds." },
      { name: "wait_seconds", label: "Ring wait (seconds)", type: "number", value: c.wait_seconds || 8, hint: "How long a call waits for a closed app to start before it rings the other phones. 3 to 20." }],
      v => {
        const keys = {}; if (v.fcm) keys["push.fcm"] = v.fcm; if (v.apns) keys["push.apns"] = v.apns;
        return PUT("/admin/v1/push/config", { config: { fcm_project_id: v.fcm_project_id, apns_team_id: v.apns_team_id, apns_key_id: v.apns_key_id,
          apns_bundle_id: v.apns_bundle_id, apns_production: v.apns_production, wait_seconds: +v.wait_seconds || 8 }, keys }).then(() => { toast("Saved"); route(); });
      }, { intro: "Keys are stored encrypted and never shown again. A push carries only the caller's number and the call id, never SIP passwords." });
    main().querySelector("#ptest").onclick = () => modal("Send a test wake-up", [
      { name: "tenant", label: "Customer account name", required: true, placeholder: "acme" },
      { name: "extension", label: "Extension", required: true, placeholder: "101" }],
      v => POST("/admin/v1/push/test", v).then(r => setTimeout(() => info("Test result", r.results.length ? `<table class="t">${r.results.map(x => `<tr><td>${x.kind === "fcm" ? "Android" : "iPhone"}</td><td>${pill(x.status, { sent: "ok", failed: "bad" })} ${esc(x.error)}</td></tr>`).join("")}</table>` : `<p>No app to wake: this extension has no app with push, or the app is open right now.</p>`), 50)), { ok: "Send" });
  };

  // ---------- Global Admin: platform pages
  const POOL_NAME = { pbx: "CloudPBX", callcenter: "Call Center", voiceblast: "VoiceBlast", ai: "AI voice agent" };
  const ALG_NAME = { round_robin: "Round-robin", least_loaded: "Least loaded", weighted: "Weighted", priority_failover: "Priority / failover" };
  const poolOpts = Object.entries(POOL_NAME);
  let refreshTimer = null;
  function autoRefresh(page, ms) {
    clearTimeout(refreshTimer);
    refreshTimer = setTimeout(() => { if ((location.hash.replace(/^#\/?/, "") || "") === page && !dlg.open) route(); }, ms);
  }
  function spark(series, max) {
    if (!series || series.length < 2) return `<span class="small muted">collecting…</span>`;
    const w = 120, h = 26, m = Math.max(max || 1, 1);
    const pts = series.map((p, i) => `${(i / (series.length - 1) * w).toFixed(1)},${(h - (p.channels / m) * h).toFixed(1)}`).join(" ");
    return `<svg width="${w}" height="${h}" viewBox="0 0 ${w} ${h}" aria-label="channels, last hour"><polyline fill="none" stroke="var(--brand)" stroke-width="1.5" points="${pts}"/></svg>`;
  }
  async function download(path, name) {
    const text = await api("GET", path);
    const a = document.createElement("a");
    a.href = URL.createObjectURL(new Blob([text], { type: "text/csv" })); a.download = name; a.click();
  }

  pages["admin-cluster"] = async () => {
    const [m, p] = await Promise.all([GET("/admin/v1/cluster/monitor"), GET("/admin/v1/cluster/policies")]);
    const pol = Object.fromEntries(p.policies.map(x => [x.pool, x]));
    main().innerHTML = `<div class="bar"><div><h1>Call distribution</h1><p class="lead" style="margin:0">Four separate Asterisk pools. Every healthy node in a pool is active; the policy decides the order nodes are tried for each new call, and the next node is the failover target. Live data refreshes every 5 seconds.</p></div>
      <div class="acts"><button class="btn btn-ghost" id="sim">Simulate</button><button class="btn btn-primary" id="add">Add node</button></div></div>
      <div class="kpis">${m.pools.map(x => `<div class="kpi"><div class="l">${esc(POOL_NAME[x.pool])}</div><div class="v">${x.eligible}/${x.nodes}</div>
        <div class="l">nodes taking calls · ${esc(ALG_NAME[x.algorithm] || x.algorithm)}</div>
        <div class="meter"><i style="width:${x.capacity ? Math.min(100, Math.round(100 * x.channels / x.capacity)) : 0}%"></i></div>
        <div class="l">${x.channels} / ${x.capacity} channels</div></div>`).join("")}</div>
      <div class="card"><h2>Distribution policy per pool</h2><div class="tbl"><table class="t"><thead><tr><th>Pool</th><th>Algorithm</th><th>Sticky tenant</th><th class="num">Full at</th><th class="num">Resume at</th><th class="num">Tries</th><th>Failover on</th><th>Overflow pool</th><th></th></tr></thead><tbody>
        ${p.policies.map(x => `<tr><td><b>${esc(POOL_NAME[x.pool])}</b></td><td>${esc(ALG_NAME[x.algorithm])}</td><td>${x.sticky_tenant ? "Yes" : "No"}</td><td class="num">${x.high_water_pct}%</td><td class="num">${x.resume_pct}%</td>
          <td class="num">${x.max_attempts}</td><td class="mono">${esc(x.failover_codes)}</td><td>${x.fallback_pool ? esc(POOL_NAME[x.fallback_pool]) : "None (separate)"}</td>
          <td><button class="btn btn-ghost btn-sm" data-pol="${x.pool}">Edit</button></td></tr>`).join("")}</tbody></table></div></div>
      <div class="card"><h2>Media nodes</h2>${m.nodes.length ? `<div class="tbl"><table class="t"><thead><tr><th>Node</th><th>Pool</th><th>Health</th><th>Load</th><th>Last hour</th><th class="num">Weight</th><th class="num">Priority</th><th>State</th><th class="num">Routed</th><th></th></tr></thead><tbody>
        ${m.nodes.map(n => `<tr><td><b>${esc(n.name)}</b><div class="small muted mono">${esc(n.sip_uri)}</div><div class="small muted">${esc(n.site)}${n.asterisk_version ? " · Asterisk " + esc(n.asterisk_version) : ""}</div></td>
          <td>${n.pools.map(x => esc(POOL_NAME[x])).join(", ")}</td>
          <td>${n.state === "disabled" ? pill("not monitored", {}) : n.healthy ? pill("healthy", { healthy: "ok" }) : pill("down", { down: "bad" })}<div class="small muted">${esc(n.health_reason)}</div><div class="small muted">checked ${dt(n.last_check_at)}</div></td>
          <td style="min-width:130px">${n.active_channels} / ${n.max_channels}${n.full ? ` ${pill("full", { full: "warn" })}` : ""}<div class="meter"><i style="width:${Math.min(100, Math.round(n.load_pct))}%"></i></div></td>
          <td>${spark(m.series[n.id], n.max_channels)}</td><td class="num">${n.weight}</td><td class="num">${n.priority}</td><td>${pill(n.state, { active: "ok", draining: "warn", disabled: "bad" })}</td><td class="num">${(n.routed_total || 0).toLocaleString()}</td>
          <td><div class="acts"><button class="btn btn-ghost btn-sm" data-edit="${n.id}">Edit</button><button class="btn btn-ghost btn-sm" data-chk="${n.id}">Check</button>
            ${n.state === "active" ? `<button class="btn btn-ghost btn-sm" data-st="draining" data-id="${n.id}">Drain</button>` : `<button class="btn btn-ghost btn-sm" data-st="active" data-id="${n.id}">Activate</button>`}
            ${n.state !== "disabled" ? `<button class="btn btn-ghost btn-sm" data-st="disabled" data-id="${n.id}">Disable</button>` : `<button class="btn btn-ghost btn-sm" data-del="${n.id}">Delete</button>`}</div></td></tr>`).join("")}</tbody></table></div>`
        : `<div class="empty">No media nodes yet. Add each Asterisk server with its private SIP address and ARI login, and choose its pool.</div>`}</div>`;
    const nodeForm = n => [
      { name: "name", label: "Name", value: n.name || "", required: true, placeholder: "ast-pbx-01" },
      { name: "pool", label: "Pool", type: "select", value: (n.pools || ["pbx"])[0], options: poolOpts },
      { name: "sip_uri", label: "SIP address (private VLAN)", value: n.sip_uri || "", required: true, placeholder: "sip:10.20.0.21:5060" },
      { name: "ari_url", label: "ARI URL", value: n.ari_url || "", placeholder: "http://10.20.0.21:8088", hint: "Used for health, live channel count and for originating VoiceBlast / click-to-call. Without ARI the node is checked with SIP OPTIONS only." },
      { name: "ari_user", label: "ARI user", value: n.ari_user || "" },
      { name: "ari_password", label: "ARI password", type: "password", value: "", hint: n.ari_secret_set ? "Saved. Leave empty to keep it." : "Stored encrypted." },
      { name: "weight", label: "Weight (1-1000)", type: "number", value: n.weight || 100 },
      { name: "priority", label: "Priority (1 = first choice)", type: "number", value: n.priority || 1 },
      { name: "max_channels", label: "Max channels", type: "number", value: n.max_channels || 500 },
      { name: "site", label: "Site", value: n.site || "dc1" }];
    const nodeBody = v => { const b = { name: v.name, pools: [v.pool], sip_uri: v.sip_uri, ari_url: v.ari_url, ari_user: v.ari_user, weight: +v.weight, priority: +v.priority, max_channels: +v.max_channels, site: v.site };
      if (v.ari_password) b.ari_password = v.ari_password; return b; };
    main().querySelector("#add").onclick = () => modal("Add media node", nodeForm({}), v => POST("/admin/v1/cluster/nodes", nodeBody(v)).then(() => { toast("Node added; first health check within 5 seconds"); route(); }));
    main().querySelectorAll("[data-edit]").forEach(b => b.onclick = () => { const n = m.nodes.find(x => x.id === b.dataset.edit);
      modal("Edit " + n.name, nodeForm(n), v => PATCH("/admin/v1/cluster/nodes/" + n.id, nodeBody(v)).then(() => { toast("Saved"); route(); })); });
    main().querySelectorAll("[data-chk]").forEach(b => b.onclick = () => act(() => POST(`/admin/v1/cluster/nodes/${b.dataset.chk}/check`)).then(r => { toast(r.ok ? `Healthy · ${r.channels} channels · ${r.latency_ms} ms` : r.reason, !r.ok); route(); }));
    main().querySelectorAll("[data-st]").forEach(b => b.onclick = () => act(() => POST(`/admin/v1/cluster/nodes/${b.dataset.id}/state`, { state: b.dataset.st }),
      { draining: "Draining: no new calls, current calls finish", active: "Node takes calls", disabled: "Node disabled" }[b.dataset.st]).then(route));
    main().querySelectorAll("[data-del]").forEach(b => b.onclick = () => act(() => DEL("/admin/v1/cluster/nodes/" + b.dataset.del), "Deleted").then(route));
    main().querySelectorAll("[data-pol]").forEach(b => b.onclick = () => { const x = pol[b.dataset.pol];
      modal("Policy: " + POOL_NAME[x.pool], [
        { name: "algorithm", label: "Algorithm", type: "select", value: x.algorithm, options: Object.entries(ALG_NAME) },
        { name: "sticky_tenant", type: "checkbox", value: x.sticky_tenant, text: "Keep each customer on the same node while it is healthy" },
        { name: "high_water_pct", label: "Node is full at (% of max channels)", type: "number", value: x.high_water_pct },
        { name: "resume_pct", label: "Full node takes calls again below (%)", type: "number", value: x.resume_pct },
        { name: "max_attempts", label: "Nodes to try per call", type: "number", value: x.max_attempts },
        { name: "failover_codes", label: "Try the next node on these SIP replies", value: x.failover_codes },
        { name: "fallback_pool", label: "Overflow pool when this pool has no free node", type: "select", value: x.fallback_pool || "", options: [["", "None (keep pools separate)"], ...poolOpts.filter(o => o[0] !== x.pool)] }],
        v => PUT("/admin/v1/cluster/policies/" + x.pool, { ...v, high_water_pct: +v.high_water_pct, resume_pct: +v.resume_pct, max_attempts: +v.max_attempts, fallback_pool: v.fallback_pool || null })
          .then(() => { toast("Policy saved; Kamailio uses it on the next call"); route(); }),
        { intro: "Round-robin: nodes take turns. Least loaded: lowest channel use first. Weighted: share by weight. Priority / failover: lowest priority number first (shared by weight); higher numbers are standby." });
    });
    main().querySelector("#sim").onclick = () => modal("Simulate distribution", [{ name: "pool", label: "Pool", type: "select", value: "pbx", options: poolOpts }, { name: "calls", label: "Calls", type: "number", value: 40 }],
      async v => { const r = await GET(`/admin/v1/cluster/simulate?pool=${v.pool}&calls=${+v.calls}&spread=1`);
        setTimeout(() => info("Next " + v.calls + " calls (" + (ALG_NAME[r.algorithm] || "") + ")", Object.keys(r.counts).length
          ? `<table class="t">${Object.entries(r.counts).map(([k, c]) => `<tr><td>${esc(k)}</td><td class="num">${c}</td></tr>`).join("")}</table><p class="small muted mono">${esc(r.sequence.join(" → "))}</p>`
          : `<p>No healthy node with free capacity in this pool.</p>`), 50); }, { ok: "Run" });
    autoRefresh("admin-cluster", 5000);
  };

  pages["admin-storage"] = async () => {
    const [c, a, t] = await Promise.all([GET("/admin/v1/storage/connections"), GET("/admin/v1/storage/assignments"), GET("/admin/v1/tenants")]);
    const PROV = { rustfs: "RustFS", minio: "MinIO", seaweedfs: "SeaweedFS (S3)", aws_s3: "AWS S3", gcs: "Google Cloud Storage", s3_compatible: "Other S3-compatible" };
    const PURP = { recordings: "Call recordings", voicemail: "Voicemail", logos: "Logos", images: "Images", files: "Other files", tts_cache: "TTS audio cache", exports: "Exports" };
    const ok = c.connections.filter(x => x.status === "ok");
    const def = Object.fromEntries(a.assignments.filter(x => !x.tenant_id).map(x => [x.purpose, x]));
    const size = b => b > 1e9 ? (b / 1e9).toFixed(1) + " GB" : b > 1e6 ? (b / 1e6).toFixed(1) + " MB" : Math.round(b / 1e3) + " KB";
    main().innerHTML = `<div class="bar"><div><h1>Storage buckets</h1><p class="lead" style="margin:0">Your own S3 buckets keep recordings, voicemail, logos, images and other files. Media nodes upload with short-lived links and never hold bucket keys.</p></div><button class="btn btn-primary" id="add">Connect bucket</button></div>
      <div class="card"><h2>Connections</h2>${c.connections.length ? `<div class="tbl"><table class="t"><thead><tr><th>Name</th><th>Provider</th><th>Endpoint / bucket</th><th>Status</th><th class="num">Files</th><th></th></tr></thead><tbody>
        ${c.connections.map(x => `<tr><td><b>${esc(x.name)}</b></td><td>${esc(PROV[x.provider])}</td><td class="mono">${x.use_ssl ? "https" : "http"}://${esc(x.endpoint)}<br>${esc(x.bucket)}${x.prefix ? "/" + esc(x.prefix) : ""}</td>
          <td>${pill(x.status, { ok: "ok", error: "bad", untested: "warn" })}${x.last_error ? `<div class="small" style="color:var(--bad)">${esc(x.last_error)}</div>` : ""}<div class="small muted">${dt(x.last_test_at)}</div></td>
          <td class="num">${x.objects.toLocaleString()}<div class="small muted">${size(x.bytes)}</div></td>
          <td><div class="acts"><button class="btn btn-ghost btn-sm" data-test="${x.id}">Test</button><button class="btn btn-ghost btn-sm" data-edit="${x.id}">Edit</button><button class="btn btn-ghost btn-sm" data-del="${x.id}">Remove</button></div></td></tr>`).join("")}</tbody></table></div>`
        : `<div class="empty">No bucket connected yet. Until one is assigned, recordings and voicemail stay on the media nodes.</div>`}</div>
      <div class="card"><h2>Where each kind of file goes</h2><div class="tbl"><table class="t"><thead><tr><th>Files</th><th>Bucket (platform default)</th></tr></thead><tbody>
        ${a.purposes.map(pu => `<tr><td><b>${esc(PURP[pu])}</b></td><td><select data-asg="${pu}" style="max-width:340px"><option value="">Not assigned</option>${ok.map(x => `<option value="${x.id}" ${def[pu] && def[pu].connection_id === x.id ? "selected" : ""}>${esc(x.name)}</option>`).join("")}</select></td></tr>`).join("")}
      </tbody></table></div>
      <h2 style="margin-top:18px">Per-customer buckets</h2>${a.assignments.filter(x => x.tenant_id).length ? `<table class="t">${a.assignments.filter(x => x.tenant_id).map(x => `<tr><td>${esc(x.tenant_name)}</td><td>${esc(PURP[x.purpose])}</td><td>${esc(x.connection)}</td>
        <td><button class="btn btn-ghost btn-sm" data-unset="${x.purpose}" data-t="${x.tenant_id}">Remove</button></td></tr>`).join("")}</table>` : `<p class="small muted">None. A customer can be given its own bucket (for example for data residency).</p>`}
      <button class="btn btn-ghost btn-sm" id="ovr">Add customer bucket</button></div>`;
    const form = x => [
      { name: "name", label: "Name", value: x.name || "", required: true, placeholder: "rustfs-dc1" },
      ...(x.id ? [] : [{ name: "provider", label: "Provider", type: "select", value: "rustfs", options: Object.entries(PROV) }]),
      { name: "endpoint", label: "Endpoint", value: x.endpoint ? (x.use_ssl ? "https://" : "http://") + x.endpoint : "", placeholder: "https://s3.dc1.example.com:9000", hint: "AWS S3 and Google Cloud Storage can stay empty. For GCS use HMAC keys (Cloud Storage > Settings > Interoperability)." },
      { name: "region", label: "Region", value: x.region || "", placeholder: "us-east-1 (AWS: ap-southeast-1)" },
      { name: "bucket", label: "Bucket", value: x.bucket || "", required: !x.id },
      { name: "prefix", label: "Folder prefix (optional)", value: x.prefix || "", placeholder: "racetalk" },
      { name: "access_key", label: "Access key", value: x.access_key || "", required: !x.id },
      { name: "secret_key", label: "Secret key", type: "password", value: "", required: !x.id, hint: x.id ? "Leave empty to keep the saved key." : "Stored encrypted; never shown again." },
      { name: "path_style", type: "checkbox", value: x.id ? x.path_style : true, text: "Path-style URLs (RustFS, MinIO and SeaweedFS need this)" }];
    const clean = v => { const b = {}; Object.entries(v).forEach(([k, val]) => { if (val !== "" || k === "prefix") b[k] = val; }); return b; };
    main().querySelector("#add").onclick = () => modal("Connect bucket", form({}), v => POST("/admin/v1/storage/connections", clean(v)).then(r => { toast(r.ok ? "Connected and tested" : "Saved, but the test failed: " + r.error, !r.ok); route(); }),
      { intro: "raceTalk writes, reads and deletes a small test file to check the keys and bucket." });
    main().querySelectorAll("[data-edit]").forEach(b => b.onclick = () => { const x = c.connections.find(y => y.id === b.dataset.edit);
      modal("Edit " + x.name, form(x), v => PATCH("/admin/v1/storage/connections/" + x.id, clean(v)).then(() => POST(`/admin/v1/storage/connections/${x.id}/test`)).then(r => { toast(r.ok ? "Saved and tested" : "Saved; test failed: " + r.error, !r.ok); route(); })); });
    main().querySelectorAll("[data-test]").forEach(b => b.onclick = () => act(() => POST(`/admin/v1/storage/connections/${b.dataset.test}/test`)).then(r => { toast(r.ok ? "Connection works" : r.error, !r.ok); route(); }));
    main().querySelectorAll("[data-del]").forEach(b => b.onclick = () => act(() => DEL("/admin/v1/storage/connections/" + b.dataset.del), "Removed").then(route));
    main().querySelectorAll("[data-asg]").forEach(s => s.onchange = () => act(() => PUT("/admin/v1/storage/assignments/" + s.dataset.asg, { connection_id: s.value }), "Saved; new files go there").then(route));
    main().querySelectorAll("[data-unset]").forEach(b => b.onclick = () => act(() => PUT("/admin/v1/storage/assignments/" + b.dataset.unset, { connection_id: "", tenant_id: b.dataset.t }), "Removed").then(route));
    main().querySelector("#ovr").onclick = () => modal("Customer bucket", [
      { name: "tenant_id", label: "Customer", type: "select", options: t.tenants.map(x => [x.id, x.name]) },
      { name: "purpose", label: "Files", type: "select", options: Object.entries(PURP) },
      { name: "connection_id", label: "Bucket", type: "select", options: ok.map(x => [x.id, x.name]) }],
      v => PUT("/admin/v1/storage/assignments/" + v.purpose, { connection_id: v.connection_id, tenant_id: v.tenant_id }).then(() => { toast("Saved"); route(); }));
  };

  pages["admin-clickhouse"] = async () => {
    const { connections } = await GET("/admin/v1/clickhouse/connections");
    const REPORTS = [["calls_per_day", "Calls per day (30 days)"], ["module_mix", "Calls by module"], ["top_tenants", "Top customers by minutes"], ["node_load", "Media node load (24 h)"], ["ai_quality", "AI agent sessions"]];
    main().innerHTML = `<div class="bar"><div><h1>ClickHouse & reports</h1><p class="lead" style="margin:0">Connect your existing ClickHouse cluster. raceTalk creates its tables there and streams CDRs, AI sessions and node metrics every 30 seconds; reports below read from it.</p></div><button class="btn btn-primary" id="add">Connect ClickHouse</button></div>
      <div class="card"><h2>Connections</h2>${connections.length ? connections.map(x => `<div class="card" style="margin-bottom:12px"><div class="bar" style="margin:0"><div><b>${esc(x.name)}</b> ${pill(x.status, { ok: "ok", error: "bad", untested: "warn" })} ${x.schema_ready ? pill("tables ready", { "tables ready": "ok" }) : pill("no tables", { "no tables": "warn" })} ${x.export_enabled ? pill("exporting", { exporting: "ok" }) : ""}
          <div class="small muted mono">${x.urls.map(esc).join(" · ")} · db ${esc(x.database)}${x.cluster ? " · cluster " + esc(x.cluster) : ""}${x.server_version ? " · v" + esc(x.server_version) : ""}</div>
          ${x.last_error ? `<div class="small" style="color:var(--bad)">${esc(x.last_error)}</div>` : ""}</div>
          <div class="acts"><button class="btn btn-ghost btn-sm" data-test="${x.id}">Test</button><button class="btn btn-ghost btn-sm" data-schema="${x.id}">Create tables</button><button class="btn btn-ghost btn-sm" data-ddl="${x.id}">Show SQL</button>
            <button class="btn btn-ghost btn-sm" data-exp="${x.id}" data-on="${x.export_enabled ? "" : "1"}">${x.export_enabled ? "Stop export" : "Start export"}</button><button class="btn btn-ghost btn-sm" data-del="${x.id}">Remove</button></div></div>
          ${x.cursors.length ? `<table class="t" style="margin-top:10px"><thead><tr><th>Stream</th><th>Exported up to</th><th class="num">Rows sent</th><th>Last run</th><th>Error</th></tr></thead><tbody>${x.cursors.map(cu => `<tr><td>${esc(cu.stream)}</td><td>${cu.last_at.startsWith("1970") ? "–" : dt(cu.last_at)}</td><td class="num">${cu.exported.toLocaleString()}</td><td>${dt(cu.last_run_at)}</td><td class="small" style="color:var(--bad)">${esc(cu.last_error)}</td></tr>`).join("")}</tbody></table>` : ""}</div>`).join("")
        : `<div class="empty">No ClickHouse connected. Reports use PostgreSQL until one is ready.</div>`}</div>
      <div class="card"><div class="bar"><h2 style="margin:0">Reports</h2><select id="rep" style="max-width:320px">${REPORTS.map(r => `<option value="${r[0]}">${r[1]}</option>`).join("")}</select></div><div id="repout" class="small muted">Loading…</div></div>`;
    const showReport = async () => {
      const r = await GET("/admin/v1/analytics/reports/" + main().querySelector("#rep").value).catch(e => ({ error: e.message }));
      const out = main().querySelector("#repout");
      if (r.error) { out.textContent = r.error; return; }
      const cols = r.rows.length ? Object.keys(r.rows[0]) : [];
      out.innerHTML = `<p>Source: <b>${esc(r.source)}</b></p>${r.rows.length ? `<div class="tbl"><table class="t"><thead><tr>${cols.map(k => `<th>${esc(k.replace(/_/g, " "))}</th>`).join("")}</tr></thead><tbody>
        ${r.rows.map(row => `<tr>${cols.map(k => `<td>${esc(k.endsWith("_minor") ? money(+row[k]) : row[k])}</td>`).join("")}</tr>`).join("")}</tbody></table></div>` : `<p class="muted">No data yet.</p>`}`;
    };
    main().querySelector("#rep").onchange = showReport; showReport();
    main().querySelector("#add").onclick = () => modal("Connect ClickHouse", [
      { name: "name", label: "Name", required: true, placeholder: "ch-dc1" },
      { name: "urls", label: "HTTP URLs, one per replica", type: "textarea", rows: 3, required: true, placeholder: "http://10.30.0.51:8123\nhttp://10.30.0.52:8123" },
      { name: "database", label: "Database", value: "racetalk" },
      { name: "cluster", label: "Cluster name (ON CLUSTER), empty for a single server", placeholder: "rt_cluster" },
      { name: "username", label: "User", value: "racetalk" },
      { name: "password", label: "Password", type: "password", hint: "Stored encrypted. Give this user rights on the database only." }],
      v => POST("/admin/v1/clickhouse/connections", { ...v, urls: v.urls.split(/\s+/).filter(Boolean) }).then(r => { toast(r.ok ? "Connected to ClickHouse " + r.version : "Saved; test failed: " + r.error, !r.ok); route(); }));
    main().querySelectorAll("[data-test]").forEach(b => b.onclick = () => act(() => POST(`/admin/v1/clickhouse/connections/${b.dataset.test}/test`)).then(r => { toast(r.ok ? "ClickHouse " + r.version : r.error, !r.ok); route(); }));
    main().querySelectorAll("[data-schema]").forEach(b => b.onclick = () => act(() => POST(`/admin/v1/clickhouse/connections/${b.dataset.schema}/schema`), "Tables created").then(route));
    main().querySelectorAll("[data-ddl]").forEach(b => b.onclick = async () => { const r = await GET(`/admin/v1/clickhouse/connections/${b.dataset.ddl}/ddl`); info("SQL raceTalk runs", `<pre class="mono" style="white-space:pre-wrap;max-height:50vh;overflow:auto">${esc(r.statements.join(";\n\n"))};</pre>`); });
    main().querySelectorAll("[data-exp]").forEach(b => b.onclick = () => act(() => PATCH("/admin/v1/clickhouse/connections/" + b.dataset.exp, { export_enabled: !!b.dataset.on }), b.dataset.on ? "Export started" : "Export stopped").then(route));
    main().querySelectorAll("[data-del]").forEach(b => b.onclick = () => act(() => DEL("/admin/v1/clickhouse/connections/" + b.dataset.del), "Removed").then(route));
  };

  pages["admin-ai"] = async () => {
    const [r, ss] = await Promise.all([GET("/admin/v1/ai/runtime"), GET("/admin/v1/ai/sessions")]);
    const s = r.settings, st = r.stats, set = r.keys_set;
    const keyHint = k => set[k] ? "Saved. Leave empty to keep it." : "Stored encrypted.";
    main().innerHTML = `<div class="bar"><div><h1>AI runtime</h1><p class="lead" style="margin:0">AI Media Gateway (call audio, VAD, barge-in) → AI Voice Agent Runtime (speech-to-text, LLM with the customer's knowledge base and tools, text-to-speech).</p></div>
        <div class="acts"><button class="btn btn-ghost" id="test">Test speech</button><button class="btn btn-primary" id="edit">Settings</button></div></div>
      <div class="kpis"><div class="kpi"><div class="l">Live AI calls</div><div class="v">${st.active}</div></div><div class="kpi"><div class="l">AI calls today</div><div class="v">${st.today}</div><div class="l">${st.transferred_today} handed to people</div></div>
        <div class="kpi"><div class="l">Barge-ins today</div><div class="v">${st.barge_ins_today}</div></div>
        <div class="kpi"><div class="l">Avg per turn (7 days)</div><div class="v" style="font-size:18px">STT ${st.avg_stt_ms} · LLM ${st.avg_llm_ms} · TTS ${st.avg_tts_ms} ms</div></div></div>
      <div class="card"><h2>Providers</h2><table class="t"><tr><td>Speech-to-text</td><td><b>${esc(s.stt.provider)}</b> ${s.stt.url ? `<span class="mono">${esc(s.stt.url)}</span>` : ""}</td></tr>
        <tr><td>Text-to-speech</td><td><b>${esc(s.tts.provider)}</b> ${s.tts.url ? `<span class="mono">${esc(s.tts.url)}</span>` : ""}</td></tr>
        <tr><td>LLM</td><td><b>${esc(s.llm.provider)}</b> ${s.llm.provider === "anthropic" ? esc(s.llm.model) + " · effort " + esc(s.llm.effort) : "(rules + knowledge base, no LLM)"}</td></tr>
        <tr><td>Voice activity</td><td>speech ends after ${s.vad.end_silence_ms} ms silence · barge-in after ${s.vad.barge_in_ms} ms · max utterance ${s.vad.max_utterance_ms / 1000} s</td></tr></table>
        ${s.stt.provider === "script" || s.tts.provider === "tone" ? `<p class="small" style="color:var(--warn)">Offline test providers are active: callers hear beeps, not speech. Choose Google or your own speech server before going live.</p>` : ""}</div>
      <div class="card"><h2>AI calls</h2>${ss.sessions.length ? `<div class="tbl"><table class="t"><thead><tr><th>Started</th><th>Customer</th><th>Agent</th><th>Status</th><th class="num">Turns</th><th class="num">Barge-ins</th><th>Gateway</th><th>Ended</th></tr></thead><tbody>
        ${ss.sessions.map(x => `<tr><td>${dt(x.created_at)}</td><td>${esc(x.tenant)}</td><td>${esc(x.agent)}</td><td>${pill(x.status, { active: "ok", transferred: "warn", failed: "bad" })}<div class="small muted">${esc(x.end_reason)}</div></td>
          <td class="num">${Math.floor(x.turns / 2)}</td><td class="num">${x.barge_ins}</td><td class="mono">${esc(x.gateway)}</td><td>${dt(x.ended_at)}</td></tr>`).join("")}</tbody></table></div>` : `<div class="empty">No AI calls yet.</div>`}</div>`;
    main().querySelector("#edit").onclick = () => modal("AI runtime settings", [
      { name: "stt_provider", label: "Speech-to-text", type: "select", value: s.stt.provider, options: [["google", "Google Cloud Speech (bn-BD, en-US)"], ["http", "Own speech server (HTTP)"], ["script", "Offline test (scripted)"]] },
      { name: "stt_url", label: "Speech server URL (own server only)", value: s.stt.url, placeholder: "http://10.40.0.60:9000/transcribe" },
      { name: "stt_key", label: "Speech-to-text API key", type: "password", hint: keyHint("ai.stt.key") },
      { name: "tts_provider", label: "Text-to-speech", type: "select", value: s.tts.provider, options: [["google", "Google Cloud TTS (bn-IN, en-US)"], ["http", "Own TTS server (HTTP)"], ["tone", "Offline test (beeps)"]] },
      { name: "tts_url", label: "TTS server URL (own server only)", value: s.tts.url },
      { name: "tts_key", label: "Text-to-speech API key", type: "password", hint: keyHint("ai.tts.key") },
      { name: "llm_provider", label: "LLM", type: "select", value: s.llm.provider, options: [["anthropic", "Claude (Anthropic)"], ["rules", "Rules + knowledge base only"]] },
      { name: "llm_model", label: "Model", value: s.llm.model },
      { name: "llm_effort", label: "Effort", type: "select", value: s.llm.effort || "low", options: [["low", "Low (fastest, best for live calls)"], ["medium", "Medium"], ["high", "High"]] },
      { name: "llm_key", label: "Anthropic API key", type: "password", hint: keyHint("ai.llm.key") + " Empty uses the server's ANTHROPIC_API_KEY." },
      { name: "end_silence_ms", label: "Silence that ends the caller's sentence (ms)", type: "number", value: s.vad.end_silence_ms },
      { name: "barge_in_ms", label: "Caller speech that interrupts the agent (ms)", type: "number", value: s.vad.barge_in_ms }],
      v => { const n = JSON.parse(JSON.stringify(s));
        n.stt.provider = v.stt_provider; n.stt.url = v.stt_url; n.tts.provider = v.tts_provider; n.tts.url = v.tts_url;
        n.llm.provider = v.llm_provider; n.llm.model = v.llm_model; n.llm.effort = v.llm_effort; n.vad.end_silence_ms = +v.end_silence_ms; n.vad.barge_in_ms = +v.barge_in_ms;
        const keys = {}; if (v.stt_key) keys["ai.stt.key"] = v.stt_key; if (v.tts_key) keys["ai.tts.key"] = v.tts_key; if (v.llm_key) keys["ai.llm.key"] = v.llm_key;
        return PUT("/admin/v1/ai/runtime", { settings: n, keys }).then(() => { toast("Saved; runtimes pick it up within 15 seconds"); route(); }); });
    main().querySelector("#test").onclick = () => act(() => POST("/admin/v1/ai/runtime/test")).then(r => info("Speech test (" + r.providers.stt + " / " + r.providers.tts + ")",
      `<table class="t">${r.results.map(x => `<tr><td>${esc(x.language)}</td><td>${x.error ? `<span style="color:var(--bad)">${esc(x.error)}</span>` : `TTS ${x.tts_ms} ms, ${(x.audio_seconds || 0).toFixed(1)} s audio${x.heard !== undefined ? ` · heard “${esc(x.heard)}” (${x.stt_ms} ms)` : ""}`}</td></tr>`).join("")}</table>`));
    autoRefresh("admin-ai", 10000);
  };

  pages["admin-kam"] = async () => {
    const q = new URLSearchParams(location.hash.split("?")[1] || "");
    const today = new Date().toISOString().slice(0, 10), first = today.slice(0, 8) + "01";
    const from = q.get("from") || first, to = q.get("to") || today;
    const [k, r] = await Promise.all([GET("/admin/v1/kams"), GET(`/admin/v1/reports/kam-sales?from=${from}&to=${to}`)]);
    const TEAM = { sales: "Sales", digital_marketing: "Digital Marketing", partner: "Partner", enterprise: "Enterprise" };
    const tot = r.rows.reduce((a, x) => ({ c: a.c + x.customers, n: a.n + x.new_customers, col: a.col + x.collected_minor, m: a.m + x.minutes }), { c: 0, n: 0, col: 0, m: 0 });
    main().innerHTML = `<div class="bar"><div><h1>KAM & sales</h1><p class="lead" style="margin:0">Website signups go to the default web KAM automatically; assign customers from the Customers page.</p></div><button class="btn btn-primary" id="add">Add KAM</button></div>
      <div class="card"><div class="bar"><h2 style="margin:0">KAM-wise sales</h2><div class="acts"><input type="date" id="f" value="${from}" style="width:auto"><input type="date" id="t" value="${to}" style="width:auto"><button class="btn btn-ghost btn-sm" id="go">Show</button><button class="btn btn-ghost btn-sm" id="csv">Download CSV</button></div></div>
        <div class="kpis"><div class="kpi"><div class="l">Customers</div><div class="v">${tot.c}</div><div class="l">${tot.n} new in period</div></div><div class="kpi"><div class="l">Collected</div><div class="v">${money(tot.col)}</div></div><div class="kpi"><div class="l">Minutes</div><div class="v">${tot.m.toLocaleString()}</div></div></div>
        <div class="tbl"><table class="t"><thead><tr><th>KAM</th><th class="num">Customers</th><th class="num">New</th><th class="num">Prepaid / Postpaid / Unlimited</th><th class="num">Invoiced</th><th class="num">Collected</th><th class="num">Outstanding</th><th class="num">Minutes</th><th class="num">Usage</th><th></th></tr></thead><tbody>
        ${r.rows.map(x => `<tr><td><b>${esc(x.kam)}</b><div class="small muted">${esc(TEAM[x.team] || "")}</div></td><td class="num">${x.customers}</td><td class="num">${x.new_customers}</td><td class="num">${x.prepaid} / ${x.postpaid} / ${x.unlimited}</td>
          <td class="num">${money(x.invoiced_minor)}</td><td class="num">${money(x.collected_minor)}</td><td class="num">${money(x.outstanding_minor)}</td><td class="num">${x.minutes.toLocaleString()}</td><td class="num">${money(x.usage_minor)}</td>
          <td>${x.kam_id ? `<button class="btn btn-ghost btn-sm" data-cust="${x.kam_id}" data-n="${esc(x.kam)}">Customers</button>` : ""}</td></tr>`).join("") || `<tr><td colspan="10" class="empty">No customers yet.</td></tr>`}</tbody></table></div></div>
      <div class="card"><h2>Key account managers</h2><table class="t"><thead><tr><th>Name</th><th>Team</th><th>Contact</th><th class="num">Customers</th><th></th></tr></thead><tbody>
        ${k.kams.map(x => `<tr><td><b>${esc(x.name)}</b> ${x.is_default_web ? pill("website signups", { "website signups": "ok" }) : ""} ${x.active ? "" : pill("inactive", { inactive: "bad" })}</td><td>${esc(TEAM[x.team])}</td><td class="small">${esc(x.email)} ${esc(x.phone)}</td><td class="num">${x.customers}</td>
          <td><button class="btn btn-ghost btn-sm" data-edit="${x.id}">Edit</button></td></tr>`).join("")}</tbody></table></div>`;
    const go = () => { location.hash = `#/admin-kam?from=${main().querySelector("#f").value}&to=${main().querySelector("#t").value}`; };
    main().querySelector("#go").onclick = go;
    main().querySelector("#csv").onclick = () => act(() => download(`/admin/v1/reports/kam-sales?from=${from}&to=${to}&format=csv`, `kam-sales-${from}-${to}.csv`));
    const form = x => [{ name: "name", label: "Name", value: x.name || "", required: true }, { name: "team", label: "Team", type: "select", value: x.team || "sales", options: Object.entries(TEAM) },
      { name: "email", label: "Email", value: x.email || "" }, { name: "phone", label: "Phone", value: x.phone || "" },
      ...(x.id ? [{ name: "is_default_web", type: "checkbox", value: x.is_default_web, text: "Receives all website self-signups" }, { name: "active", type: "checkbox", value: x.active, text: "Active" }] : [])];
    main().querySelector("#add").onclick = () => modal("Add KAM", form({}), v => POST("/admin/v1/kams", v).then(() => { toast("KAM added"); route(); }));
    main().querySelectorAll("[data-edit]").forEach(b => b.onclick = () => { const x = k.kams.find(y => y.id === b.dataset.edit); modal("Edit KAM", form(x), v => PATCH("/admin/v1/kams/" + x.id, v).then(() => { toast("Saved"); route(); })); });
    main().querySelectorAll("[data-cust]").forEach(b => b.onclick = async () => { const c = await GET(`/admin/v1/reports/kam-sales/${b.dataset.cust}/customers?from=${from}&to=${to}`);
      info(b.dataset.n + " · customers", c.customers.length ? `<table class="t"><thead><tr><th>Customer</th><th>Type</th><th>Status</th><th class="num">Collected</th><th class="num">Minutes</th></tr></thead><tbody>${c.customers.map(x => `<tr><td>${esc(x.name)}<div class="small muted">${esc(x.channel)} · ${d(x.created_at)}</div></td><td>${esc(x.billing_mode)}</td><td>${pill(x.status, STATUS)}</td><td class="num">${money(x.collected_minor)}</td><td class="num">${x.minutes}</td></tr>`).join("")}</tbody></table>` : "<p>No customers.</p>"); });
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
