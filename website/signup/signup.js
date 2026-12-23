// raceTalk self sign-up wizard.
// package → account → mobile OTP → email link → number → payment (or trial) → provisioning status.
// The signup id + access token live in localStorage so the email link (new tab) and the
// payment gateway return both land back on the right signup.
(function () {
  const API = window.RT_API_BASE || "";
  const $ = s => document.querySelector(s);
  const t = (k, en) => window.RT_I18N.t(k, en);
  const money = m => "৳" + (m / 100).toLocaleString("en-IN", { maximumFractionDigits: 2 });
  const esc = s => String(s ?? "").replace(/[&<>"']/g, c => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
  const STEPS = ["package", "account", "otp", "email", "number", "checkout", "status"];
  const qs = new URLSearchParams(location.search);
  const store = {
    get() { try { return JSON.parse(localStorage.getItem("rt_signup") || "null"); } catch { return null; } },
    set(v) { localStorage.setItem("rt_signup", JSON.stringify(v)); },
    clear() { localStorage.removeItem("rt_signup"); },
  };
  let cat = null, sel = { package: qs.get("package") || "", cycle: qs.get("cycle") || "monthly", seats: +(qs.get("seats") || 1) };
  let session = store.get(), poll = null, chosenDID = null;

  async function call(method, path, body) {
    const h = { "Content-Type": "application/json" };
    if (session && session.token) h["X-Signup-Token"] = session.token;
    const r = await fetch(API + path, { method, headers: h, body: body ? JSON.stringify(body) : undefined });
    let j = {};
    try { j = await r.json(); } catch {}
    if (!r.ok) { const e = new Error((j.error && j.error.message) || ("Request failed (" + r.status + ")")); e.status = r.status; e.code = j.error && j.error.code; throw e; }
    return j;
  }
  function err(step, e) { $("#err-" + step).textContent = e ? (e.message || String(e)) : ""; }
  function busy(btn, on) { if (btn) btn.disabled = on; }

  function show(step) {
    STEPS.forEach(s => document.querySelectorAll(`[data-step="${s}"]`).forEach(el => el.classList.toggle("hidden", s !== step)));
    const i = STEPS.indexOf(step);
    $("#bar").innerHTML = STEPS.map((_, k) => `<span class="${k <= i ? "on" : ""}"></span>`).join("");
    if (poll) { clearInterval(poll); poll = null; }
    if (step === "email") poll = setInterval(checkStatus, 3000);
    if (step === "status") { checkStatus(); poll = setInterval(checkStatus, 2000); }
    if (step === "number") searchNumbers();
    if (step === "checkout") quote();
    devInbox();
    window.scrollTo({ top: 0, behavior: "smooth" });
  }

  // Map the server's signup status to the wizard step.
  function stepFor(status) {
    return ({ pending_otp: "otp", otp_verified: "email", email_verified: "number", number_held: "checkout", payment_pending: "checkout" })[status] || "status";
  }

  // ---- 1. package
  function renderPackages() {
    const ps = cat.packages.filter(p => !p.contact_sales);
    if (!ps.some(p => p.code === sel.package)) sel.package = (ps.find(p => p.popular && !p.is_trial) || ps[0]).code;
    $("#pkgs").innerHTML = ps.map(p => {
      const price = p.is_trial ? t("p.free", "Free") : p.price_monthly_minor ? money(p.price_monthly_minor) + t("p.month", "/month") + (p.per_seat ? " · " + t("p.seat", "per seat") : "") : t("p.payg", "Pay as you go");
      return `<label><input type="radio" name="pkg" value="${p.code}" ${p.code === sel.package ? "checked" : ""}>
        <div class="n">${esc(p.name)}</div><div class="muted small">${price}</div><div class="muted small">${esc(p.tagline)}</div></label>`;
    }).join("");
    $("#cycle").value = sel.cycle; $("#seats").value = sel.seats;
    syncSeats();
  }
  function syncSeats() {
    const p = cat.packages.find(x => x.code === sel.package);
    $("#seats-wrap").classList.toggle("hidden", !(p && p.per_seat));
    $("#cycle").disabled = !!(p && (p.is_trial || !p.price_yearly_minor));
  }

  // ---- 2. account
  let slugTimer = null;
  $("#company").addEventListener("input", () => { if (!$("#slug").dataset.touched) { $("#slug").value = slugify($("#company").value); checkSlug(); } });
  $("#slug").addEventListener("input", () => { $("#slug").dataset.touched = "1"; $("#slug").value = slugify($("#slug").value, true); checkSlug(); });
  function slugify(s, keepEnd) { let v = s.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+/, "").slice(0, 30); return keepEnd ? v : v.replace(/-+$/, ""); }
  function checkSlug() {
    clearTimeout(slugTimer);
    const s = $("#slug").value;
    if (s.length < 3) { $("#slug-hint").textContent = ""; return; }
    slugTimer = setTimeout(async () => {
      try { const r = await call("GET", "/public/v1/slug-available?slug=" + encodeURIComponent(s));
        $("#slug-hint").textContent = r.available ? "✓ " + r.slug + " is available" : "✗ " + r.slug + " is taken";
      } catch {}
    }, 350);
  }
  $("#f-account").addEventListener("submit", async e => {
    e.preventDefault(); err("account");
    const btn = e.submitter; busy(btn, true);
    try {
      let captcha = "";
      try { captcha = await window.RTCaptcha.get(); } catch (x) { err("account", x); return; }
      const r = await call("POST", "/public/v1/signup", {
        captcha_token: captcha,
        package_code: sel.package, billing_cycle: sel.cycle, seats: sel.seats,
        company_name: $("#company").value, slug: $("#slug").value, contact_name: $("#contact").value,
        email: $("#email").value, mobile: $("#mobile").value, password: $("#password").value,
        language: $("#language").value, business_profile: { industry: $("#industry").value }, accept_terms: $("#terms").checked,
      });
      session = { id: r.id, token: r.token, masked: r.mobile_masked, slug: r.slug }; store.set(session);
      $("#password").value = "";
      $("#masked").textContent = r.mobile_masked;
      show("otp");
    } catch (x) { err("account", x); window.RTCaptcha.reset(); } finally { busy(btn, false); }
  });

  // ---- 3. otp
  $("#f-otp").addEventListener("submit", async e => {
    e.preventDefault(); err("otp"); const btn = e.submitter; busy(btn, true);
    try { await call("POST", `/public/v1/signup/${session.id}/otp/verify`, { code: $("#otp").value.trim() }); show("email"); }
    catch (x) { err("otp", x); } finally { busy(btn, false); }
  });
  $("#resend-otp").addEventListener("click", async () => {
    err("otp");
    try { await call("POST", `/public/v1/signup/${session.id}/otp/send`); err("otp", { message: "✓ New code sent" }); devInbox(); } catch (x) { err("otp", x); }
  });

  // ---- 4. email
  $("#resend-email").addEventListener("click", async () => {
    try { await call("POST", `/public/v1/signup/${session.id}/email/resend`); err("email", { message: "✓ Sent again" }); devInbox(); } catch (x) { err("email", x); }
  });

  // ---- 5. number
  async function searchNumbers() {
    err("number");
    try {
      const r = await call("GET", "/public/v1/numbers/search?pattern=" + encodeURIComponent($("#pattern").value.trim()));
      chosenDID = null;
      $("#numbers").innerHTML = (r.numbers || []).map((n, i) => `<label><input type="radio" name="did" value="${n.id}" ${i === 0 ? "checked" : ""}>
        <div class="n">${esc(n.number)}</div><div class="muted small">${esc(n.region)} · ${esc(n.kind)}${n.monthly_price_minor ? " · " + money(n.monthly_price_minor) + t("p.month", "/month") : ""}</div></label>`).join("")
        || `<p class="muted">No numbers match. Try other digits.</p>`;
    } catch (x) { err("number", x); }
  }
  $("#search").addEventListener("click", searchNumbers);
  $("#pattern").addEventListener("keydown", e => { if (e.key === "Enter") { e.preventDefault(); searchNumbers(); } });
  $("#hold").addEventListener("click", async e => {
    err("number");
    const c = document.querySelector('input[name="did"]:checked');
    if (!c) return err("number", { message: "Pick a number first" });
    busy(e.target, true);
    try { const r = await call("POST", `/public/v1/signup/${session.id}/number-hold`, { did_id: c.value }); session.number = r.number; store.set(session); show("checkout"); }
    catch (x) { err("number", x); searchNumbers(); } finally { busy(e.target, false); }
  });

  // ---- 6. checkout
  let isTrial = false;
  async function quote() {
    err("checkout");
    try {
      const r = await call("POST", `/public/v1/signup/${session.id}/checkout`, { dry_run: true });
      const q = r.quote; isTrial = q.trial;
      $("#quote").innerHTML = `<div class="notice">${t("s.step5", "Number")}: <b>${esc(session.number || "")}</b></div>` +
        (q.lines || []).map(l => `<div class="row"><span>${esc(l.description)}${l.quantity > 1 ? " × " + l.quantity : ""}</span><b>${money(l.unit_minor * l.quantity)}</b></div>`).join("") +
        `<div class="row"><span>${t("s.subtotal", "Subtotal")}</span><b>${money(q.subtotal_minor)}</b></div>
         <div class="row"><span>${t("s.vat", "VAT")}</span><b>${money(q.vat_minor)}</b></div>
         <div class="row" style="font-size:18px"><span>${t("s.total", "Total")}</span><b>${money(q.total_minor)}</b></div>`;
      $("#methods-wrap").classList.toggle("hidden", isTrial);
      $("#pay").textContent = isTrial ? t("s.starttrial", "Start my trial") : t("s.pay", "Pay now");
      const names = { sslcommerz: "Card / Nagad / Bank (SSLCommerz)", bkash: "bKash", mock: "Test payment (no real money)" };
      $("#methods").innerHTML = (r.methods || []).map((m, i) => `<label><input type="radio" name="gw" value="${m}" ${i === 0 ? "checked" : ""}><div class="n">${names[m] || m}</div></label>`).join("");
    } catch (x) {
      if (x.code === "hold_expired") { show("number"); err("number", x); return; }
      err("checkout", x);
    }
  }
  $("#pay").addEventListener("click", async e => {
    err("checkout"); busy(e.target, true);
    try {
      const gw = document.querySelector('input[name="gw"]:checked');
      const r = await call("POST", `/public/v1/signup/${session.id}/checkout`, { gateway: gw ? gw.value : "" });
      if (r.redirect_url) { location.href = r.redirect_url; return; }
      show("status");
    } catch (x) {
      if (x.code === "hold_expired") { show("number"); err("number", x); } else err("checkout", x);
    } finally { busy(e.target, false); }
  });

  // ---- 7. status (also used to resume)
  async function checkStatus() {
    if (!session) return;
    let s;
    try { s = await call("GET", `/public/v1/signup/${session.id}/status`); } catch (x) { if (x.status === 404) { store.clear(); location.href = "/signup/"; } return; }
    const want = stepFor(s.status);
    const visible = STEPS.find(st => !document.querySelector(`[data-step="${st}"]`).classList.contains("hidden"));
    if (want !== visible && !(visible === "checkout" && want === "checkout")) { show(want); return; }
    if (want !== "status") return;
    const icons = { done: "done", running: "running", failed: "failed" };
    $("#steps").innerHTML = (s.steps || []).map(x => `<li><span class="dot ${icons[x.status] || ""}"></span>${esc(x.name)}</li>`).join("");
    const msg = $("#status-msg");
    if (s.status === "payment_pending" || s.status === "paid" && !(s.steps || []).length) msg.textContent = t("s.wait", "Waiting for payment confirmation…");
    else if (s.status === "kyc_pending") msg.textContent = t("s.review", "Our team is reviewing your trial request. You'll get an SMS and email when it is approved.");
    else if (s.status === "provisioning_failed" || s.status === "failed") { msg.textContent = t("s.failed", "We could not finish setting up. Our team has been told, and any payment will be refunded."); clearInterval(poll); }
    else msg.textContent = "";
    if (s.status === "active") {
      clearInterval(poll);
      $("#status-title").textContent = t("s.done", "Your account is ready!");
      $("#username").textContent = s.username;
      $("#number-out").textContent = s.number ? "☎ " + s.number : "";
      $("#login").href = "/portal/?login=" + encodeURIComponent(s.username);
      $("#done").classList.remove("hidden");
      store.clear();
    }
  }

  // Local-only helper: shows the OTP and email link captured by the dev SMS/email driver.
  async function devInbox() {
    try {
      const r = await fetch(API + "/dev/v1/inbox");
      if (!r.ok) return;
      const j = await r.json();
      $("#devbox").classList.remove("hidden");
      $("#devmsgs").innerHTML = (j.messages || []).slice(0, 4).map(m => {
        const body = esc(m.body).replace(/(https?:\/\/\S+)/g, '<a href="$1" target="_blank">$1</a>');
        return `<div style="margin-top:6px"><b>${m.channel}</b> ${esc(m.subject || "")}: ${body}</div>`;
      }).join("");
    } catch {}
  }

  document.addEventListener("change", e => {
    if (e.target.name === "pkg") { sel.package = e.target.value; syncSeats(); }
    if (e.target.id === "cycle") sel.cycle = e.target.value;
    if (e.target.id === "seats") sel.seats = Math.max(1, +e.target.value || 1);
  });
  $("#go-account").addEventListener("click", () => { err("package"); show("account"); });
  document.querySelectorAll("[data-back]").forEach(b => b.addEventListener("click", () => show(b.dataset.back)));
  document.addEventListener("rt:lang", () => { if (cat) renderPackages(); });

  async function init() {
    window.RTCaptcha.init($("#captcha")).catch(x => err("account", x));
    if (qs.get("id") && session && session.id !== qs.get("id")) session = null;
    if (session) { $("#masked").textContent = session.masked || ""; await checkStatus(); return; }
    try { cat = await fetch(API + "/public/v1/catalogue").then(r => r.json()); renderPackages(); }
    catch { err("package", { message: "Could not load packages. Please refresh." }); }
    $("#language").value = window.RT_I18N.lang();
    show("package");
  }
  document.addEventListener("DOMContentLoaded", init);
})();
