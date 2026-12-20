// raceTalk landing page: packages, compare table, minute packs, rates and calculator
// are all rendered from the public catalogue API, so prices are edited in one place.
(function () {
  const API = window.RT_API_BASE || "";
  const $ = s => document.querySelector(s);
  const t = (k, en) => window.RT_I18N.t(k, en);
  const money = minor => "৳" + (minor / 100).toLocaleString("en-IN", { maximumFractionDigits: 2 });
  const esc = s => String(s ?? "").replace(/[&<>"']/g, c => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));

  let cat = null, rates = null, cycle = "monthly", tab = "all";
  const CATS = [["all", "All", "p.all"], ["pbx", "Cloud PBX"], ["callcenter", "Call Center"], ["voiceblast", "VoiceBlast"],
                ["ai", "AI Agents"], ["suite", "Suite"], ["enterprise", "Enterprise"]];

  function priceBlock(p) {
    if (p.contact_sales) return `<div class="price">${t("p.custom", "Custom")}</div><div class="sub">${t("p.contact", "Talk to sales")}</div>`;
    if (p.is_trial) return `<div class="price">${t("p.free", "Free")}</div><div class="sub">${p.trial_days} days · ${money(p.trial_credit_minor)} credit</div>`;
    if (p.price_monthly_minor === 0) return `<div class="price">${money(0)}<small>${t("p.month", "/month")}</small></div><div class="sub">${t("p.payg", "Pay as you go")}</div>`;
    const yearly = cycle === "yearly" && p.price_yearly_minor > 0;
    const amt = yearly ? p.price_yearly_minor : p.price_monthly_minor;
    const per = yearly ? t("p.year", "/year") : t("p.month", "/month");
    const seat = p.per_seat ? " · " + t("p.seat", "per seat") : "";
    const sub = yearly ? `≈ ${money(Math.round(p.price_yearly_minor / 12))}${t("p.month", "/month")}${seat}` : seat.replace(" · ", "");
    return `<div class="price">${money(amt)}<small>${per}</small></div><div class="sub">${sub}</div>`;
  }

  function renderPlans() {
    const list = cat.packages.filter(p => tab === "all" || p.category === tab || (tab === "pbx" && p.is_trial));
    $("#plans").innerHTML = list.map(p => {
      const mode = p.billing_mode;
      const href = p.contact_sales ? "mailto:sales@racetalk.example?subject=" + encodeURIComponent("raceTalk " + p.name)
        : `/signup/?package=${encodeURIComponent(p.code)}&cycle=${cycle}`;
      const label = p.contact_sales ? t("p.contact", "Talk to sales") : p.is_trial ? t("p.trybtn", "Start free trial") : t("p.choose", "Choose this package");
      return `<div class="plan${p.popular ? " popular" : ""}">
        ${p.popular ? '<span class="badge">Popular</span>' : ""}
        <span class="mode">${t("mode." + mode, mode[0].toUpperCase() + mode.slice(1))}</span>
        <h3>${esc(p.name)}</h3>
        <div class="tag">${esc(p.tagline)}</div>
        ${priceBlock(p)}
        <ul>${(p.features || []).map(f => `<li>${esc(f)}</li>`).join("")}</ul>
        <a class="btn ${p.popular ? "btn-primary" : "btn-ghost"} btn-block" href="${href}">${label}</a>
      </div>`;
    }).join("") || `<p class="muted center">—</p>`;
  }

  function renderTabs() {
    $("#cats").innerHTML = CATS.filter(([c]) => c === "all" || cat.packages.some(p => p.category === c))
      .map(([c, en, k]) => `<button type="button" data-cat="${c}" class="${c === tab ? "on" : ""}">${k ? t(k, en) : en}</button>`).join("");
  }

  function renderCompare() {
    const ps = cat.packages.filter(p => !p.contact_sales);
    const yes = v => v === true ? "✓" : v === false || v == null ? "–" : esc(v);
    const lim = (p, k) => p.limits && p.limits[k] != null ? (p.limits[k] === -1 ? "∞" : p.limits[k]) : "–";
    const rows = [
      ["Billing", p => t("mode." + p.billing_mode, p.billing_mode)],
      ["Price / month", p => p.is_trial ? t("p.free", "Free") : money(p.price_monthly_minor) + (p.per_seat ? " /seat" : "")],
      ["Extensions", p => lim(p, "extensions")], ["Agents", p => lim(p, "agents")], ["Phone numbers", p => lim(p, "dids")],
      ["IVRs", p => lim(p, "ivrs")], ["Queues", p => lim(p, "queues")], ["Campaigns", p => lim(p, "campaigns")],
      ["AI agents", p => lim(p, "ai_agents")], ["Concurrent calls", p => lim(p, "concurrent_calls")],
      ["Included BD minutes", p => p.fair_use_minutes ? "Unlimited*" : (p.included_voice_minutes || 0).toLocaleString() + (p.per_seat ? " /seat" : "")],
      ["Included AI minutes", p => (p.included_ai_minutes || 0).toLocaleString()],
      ["Cloud PBX", p => yes(p.entitlements?.pbx)], ["Call Center", p => yes(p.entitlements?.callcenter)],
      ["VoiceBlast", p => yes(p.entitlements?.voiceblast)], ["AI Agents", p => yes(p.entitlements?.ai)],
      ["CRM integration", p => yes(p.entitlements?.crm)], ["API & webhooks", p => yes(p.entitlements?.api)],
      ["Recording (days)", p => p.entitlements?.recording_days ?? "–"], ["Mobile app", p => yes(p.entitlements?.mobile_app ?? true)],
    ];
    $("#compare").innerHTML = `<thead><tr><th></th>${ps.map(p => `<th>${esc(p.name)}</th>`).join("")}</tr></thead>
      <tbody>${rows.map(([n, f]) => `<tr><td>${n}</td>${ps.map(p => `<td>${f(p)}</td>`).join("")}</tr>`).join("")}</tbody>`;
  }

  function renderPacks() {
    $("#bundles").innerHTML = cat.minute_bundles.map(b => `<div class="pack">
      <span class="mode">${b.kind === "ai" ? "AI" : "Voice"}</span><b>${esc(b.name)}</b>
      <div class="muted small">${b.validity_days} ${t("m.valid", "days validity")} · ${money(Math.round(b.price_minor / b.minutes))} ${t("m.permin", "per minute")}</div>
      <div class="p">${money(b.price_minor)}</div></div>`).join("");
    $("#addons").innerHTML = cat.addons.map(a => `<div class="pack"><b>${esc(a.name)}</b>
      <div class="p">${money(a.price_minor)}<small class="muted">${a.recurring ? t("p.month", "/month") : ""}</small></div></div>`).join("");
  }

  function renderRates() {
    if (!rates) return;
    $("#rates").innerHTML = `<thead><tr><th>Destination</th><th>Prefix</th><th>${t("m.permin", "per minute")}</th><th>Billing</th></tr></thead><tbody>` +
      rates.rates.slice().sort((a, b) => a.per_min_minor - b.per_min_minor).map(r =>
        `<tr><td>${esc(r.description)}</td><td>+${esc(r.prefix)}</td><td>${money(r.per_min_minor)}</td><td>${r.increment_seconds}s</td></tr>`).join("") + "</tbody>";
  }

  function calc() {
    const p = cat.packages.find(x => x.code === $("#c-pkg").value);
    if (!p) return;
    const seats = p.per_seat ? +$("#c-seats").value : 1;
    const mins = +$("#c-min").value, cyc = $("#c-cycle").value;
    $("#c-seats-v").textContent = seats; $("#c-min-v").textContent = mins.toLocaleString();
    $("#c-seats").disabled = !p.per_seat;
    let base = (cyc === "yearly" && p.price_yearly_minor ? Math.round(p.price_yearly_minor / 12) : p.price_monthly_minor) * seats;
    const included = p.fair_use_minutes ? p.fair_use_minutes : (p.included_voice_minutes || 0) * seats;
    const bdRate = rates ? (rates.rates.find(r => r.prefix === "8801") || { per_min_minor: 45 }).per_min_minor : 45;
    const extra = Math.max(0, mins - included);
    const extraCost = extra * bdRate;
    const vat = Math.round((base + extraCost) * (cat.vat_percent || 15) / 100);
    $("#c-o-pkg").textContent = money(base);
    $("#c-o-inc").textContent = p.fair_use_minutes ? "Unlimited (fair use " + included.toLocaleString() + ")" : included.toLocaleString();
    $("#c-o-extra").textContent = extra.toLocaleString() + " × " + money(bdRate) + " = " + money(extraCost);
    $("#c-o-vat").textContent = money(vat);
    $("#c-o-total").textContent = money(base + extraCost + vat);
    $("#c-go").href = `/signup/?package=${encodeURIComponent(p.code)}&cycle=${cyc}&seats=${seats}`;
  }

  function renderAll() { renderTabs(); renderPlans(); renderCompare(); renderPacks(); renderRates(); }

  async function load() {
    try {
      const [c, r] = await Promise.all([fetch(API + "/public/v1/catalogue").then(x => x.json()), fetch(API + "/public/v1/rates").then(x => x.json()).catch(() => null)]);
      cat = c; rates = r;
      $("#c-pkg").innerHTML = cat.packages.filter(p => !p.is_trial && !p.contact_sales).map(p => `<option value="${p.code}">${esc(p.name)}</option>`).join("");
      $("#c-pkg").value = (cat.packages.find(p => p.popular && !p.is_trial) || {}).code || $("#c-pkg").value;
      renderAll(); calc();
    } catch (e) {
      $("#plans").innerHTML = `<p class="muted center">Prices could not be loaded. Please refresh.</p>`;
    }
  }

  document.addEventListener("click", e => {
    const c = e.target.closest("[data-cycle]");
    if (c) { cycle = c.dataset.cycle; document.querySelectorAll("[data-cycle]").forEach(b => b.classList.toggle("on", b === c)); renderPlans(); }
    const k = e.target.closest("[data-cat]");
    if (k) { tab = k.dataset.cat; renderTabs(); renderPlans(); }
  });
  ["#c-pkg", "#c-seats", "#c-min", "#c-cycle"].forEach(s => document.addEventListener("input", e => { if (e.target.matches(s)) calc(); }));
  document.addEventListener("rt:lang", () => { if (cat) { renderAll(); calc(); } });
  document.addEventListener("DOMContentLoaded", load);
})();
