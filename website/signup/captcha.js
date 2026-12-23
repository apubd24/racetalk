// raceTalk signup robot check. The provider comes from Global Admin (GET /public/v1/captcha):
// builtin (proof of work, invisible), Cloudflare Turnstile, hCaptcha or Google reCAPTCHA v2.
window.RTCaptcha = (function () {
  const API = window.RT_API_BASE || "";
  const SCRIPTS = {
    turnstile: ["https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit", () => window.turnstile],
    hcaptcha: ["https://js.hcaptcha.com/1/api.js?render=explicit", () => window.hcaptcha],
    recaptcha: ["https://www.google.com/recaptcha/api.js?render=explicit", () => window.grecaptcha],
  };
  let cfg = { provider: "off" }, widget = null, lib = null, token = "", el = null;

  function load(src) {
    return new Promise((ok, fail) => {
      const s = document.createElement("script");
      s.src = src; s.async = true; s.onload = ok; s.onerror = () => fail(new Error("The robot check could not load. Check your connection and reload the page."));
      document.head.appendChild(s);
    });
  }
  async function ready(get) {
    for (let i = 0; i < 50; i++) { const l = get(); if (l && l.render) return l; await new Promise(r => setTimeout(r, 100)); }
    throw new Error("The robot check could not start.");
  }

  async function init(container) {
    el = container;
    try { cfg = await fetch(API + "/public/v1/captcha", { cache: "no-store" }).then(r => r.json()); } catch { cfg = { provider: "off" }; }
    const s = SCRIPTS[cfg.provider];
    if (!s) return;
    el.classList.remove("hidden");
    await load(s[0]);
    lib = await ready(s[1]);
    widget = lib.render(el, { sitekey: cfg.site_key, callback: t => { token = t; }, "expired-callback": () => { token = ""; } });
  }

  function solve(challenge, bits) {
    return new Promise(ok => {
      const w = new Worker("/signup/pow-worker.js");
      w.onmessage = e => { w.terminate(); ok(challenge + ":" + e.data.counter); };
      w.postMessage({ challenge, bits });
    });
  }

  // Returns the token to send with the signup form ("" when the check is off).
  async function get() {
    if (cfg.provider === "builtin") {
      const c = await fetch(API + "/public/v1/captcha", { cache: "no-store" }).then(r => r.json());
      if (c.provider !== "builtin") { cfg = c; return ""; }
      return solve(c.challenge, c.bits);
    }
    if (SCRIPTS[cfg.provider]) {
      if (!token) throw new Error(window.RT_I18N ? window.RT_I18N.t("s.captcha", "Please tick “I am not a robot” first.") : "Please complete the robot check first.");
      return token;
    }
    return "";
  }

  // Hosted widgets give single-use tokens: reset after each attempt.
  function reset() {
    if (lib && widget !== null) { try { lib.reset(widget); } catch {} }
    token = "";
  }
  return { init, get, reset, provider: () => cfg.provider };
})();
