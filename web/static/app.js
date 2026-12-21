// Homepage and dashboard. Everyone sees the public status board, can search
// it and can check any website on the spot. Logging in (optional) adds your
// own sites and alert settings. Plain JavaScript, no build step. User-entered
// text is always inserted with textContent (never innerHTML) so it can't
// inject HTML.

const REFRESH_MS = 5000;
const HISTORY = 30;

const $ = (id) => document.getElementById(id);
const template = $("site-template");
const search = $("search");

let user = null;          // the logged-in user, or null
let signingUp = false;    // which mode the auth dialog is in
let lastCheckedURL = "";  // for "Monitor this site"
let pendingTrack = false; // "Sign up to monitor this site" was clicked

class AuthError extends Error {}

async function api(method, path, body) {
  const res = await fetch(path, {
    method,
    headers: body ? { "Content-Type": "application/json" } : {},
    body: body ? JSON.stringify(body) : undefined,
  });
  if (res.status === 401 && !path.startsWith("/api/auth/login")) {
    throw new AuthError("please log in");
  }
  if (!res.ok) {
    const data = await res.json().catch(() => ({}));
    throw new Error(data.error || `Request failed (${res.status})`);
  }
  return res.status === 204 ? null : res.json();
}

// ---------- logged in / logged out ----------

function setUser(u) {
  user = u;
  const loggedIn = Boolean(u);
  $("guest-nav").hidden = loggedIn;
  $("user-nav").hidden = !loggedIn;
  $("mine").hidden = !loggedIn;
  $("cta").hidden = loggedIn;
  $("check-track").textContent = loggedIn ? "Monitor this site" : "Sign up to monitor this site";
  $("who").textContent = loggedIn ? u.email : "";
  if (!loggedIn) {
    $("settings").hidden = true;
    $("settings-toggle").classList.remove("active");
    $("mine-grid").replaceChildren();
  }
  refresh();
}

// A 401 means the session ended: show the logged-out page.
function handleError(err, show) {
  if (err instanceof AuthError) {
    setUser(null);
    openAuth(false);
  } else {
    show(err.message);
  }
}

// ---------- auth dialog ----------

function openAuth(signUp) {
  signingUp = signUp;
  $("auth-title").textContent = signUp ? "Create an account" : "Log in";
  $("auth-submit").textContent = signUp ? "Sign up" : "Log in";
  $("switch-text").textContent = signUp ? "Already have an account?" : "No account yet?";
  $("auth-switch").textContent = signUp ? "Log in" : "Create one";
  $("auth-form").password.autocomplete = signUp ? "new-password" : "current-password";
  $("auth-error").textContent = "";
  if (!$("auth-dialog").open) $("auth-dialog").showModal();
  $("auth-form").email.focus();
}

$("login-open").addEventListener("click", () => openAuth(false));
$("signup-open").addEventListener("click", () => openAuth(true));
$("cta-signup").addEventListener("click", () => openAuth(true));
$("auth-switch").addEventListener("click", () => openAuth(!signingUp));
// Closed without logging in: forget about pre-filling the add form.
// (After a successful login the submit handler has already used it.)
$("auth-dialog").addEventListener("close", () => { pendingTrack = false; });

$("auth-form").addEventListener("submit", async (event) => {
  event.preventDefault();
  const form = event.target;
  const button = $("auth-submit");
  button.disabled = true;
  $("auth-error").textContent = "";
  try {
    const u = await api("POST", signingUp ? "/api/auth/register" : "/api/auth/login", {
      email: form.email.value,
      password: form.password.value,
    });
    form.reset();
    $("auth-dialog").close();
    setUser(u);
    if (pendingTrack) {
      pendingTrack = false;
      prefillAddForm();
    }
  } catch (err) {
    $("auth-error").textContent = err.message;
  } finally {
    button.disabled = false;
  }
});

$("logout").addEventListener("click", async () => {
  await api("POST", "/api/auth/logout").catch(() => {});
  setUser(null);
});

// ---------- site cards ----------

function timeAgo(iso) {
  const secs = Math.max(0, Math.round((Date.now() - new Date(iso)) / 1000));
  if (secs < 60) return `${secs}s ago`;
  if (secs < 3600) return `${Math.floor(secs / 60)}m ago`;
  return `${Math.floor(secs / 3600)}h ago`;
}

// 100 → "100", 0 → "0", 99.5 → "99.50": whole numbers don't need decimals.
function formatPercent(p) {
  return Number.isInteger(p) ? String(p) : p.toFixed(2);
}

function renderBars(container, history) {
  container.replaceChildren();
  const maxMs = Math.max(1, ...history.filter(c => c.up).map(c => c.response_ms));
  // Pad on the left so new checks always appear at the right edge.
  for (let i = history.length; i < HISTORY; i++) {
    const bar = document.createElement("div");
    bar.className = "bar placeholder";
    container.append(bar);
  }
  for (const check of history) {
    const bar = document.createElement("div");
    bar.className = check.up ? "bar" : "bar down";
    bar.style.height = `${Math.max(10, (check.response_ms / maxMs) * 100)}%`;
    const when = new Date(check.checked_at).toLocaleTimeString();
    bar.title = check.up
      ? `${when}: ${check.status_code} in ${check.response_ms} ms`
      : `${when}: ${check.error || "down"}`;
    container.append(bar);
  }
}

function renderCard(site, { removable }) {
  const card = template.content.firstElementChild.cloneNode(true);
  card.classList.add(site.status);
  card.dataset.search = `${site.name} ${site.url}`.toLowerCase();
  card.querySelector(".name").textContent = site.name;
  const link = card.querySelector(".url");
  link.textContent = site.url.replace(/^https?:\/\//, "");
  link.href = site.url;
  card.querySelector(".badge").textContent = site.status;

  const stats = site.stats_24h;
  card.querySelector(".uptime").textContent =
    stats.total_checks ? `${formatPercent(stats.uptime_percent)}%` : "—";
  card.querySelector(".avg").textContent =
    stats.avg_response_ms ? `${Math.round(stats.avg_response_ms)} ms` : "—";
  card.querySelector(".last").textContent =
    site.last_check ? timeAgo(site.last_check.checked_at) : "—";

  const detail = card.querySelector(".detail");
  detail.textContent = site.last_check && !site.last_check.up
    ? site.last_check.error
    : `Every ${site.interval_seconds}s`;

  renderBars(card.querySelector(".bars"), site.history);

  const del = card.querySelector(".delete");
  if (removable) {
    del.addEventListener("click", async () => {
      if (!confirm(`Stop monitoring ${site.name}?`)) return;
      try {
        await api("DELETE", `/api/sites/${site.id}`);
        refresh();
      } catch (err) {
        handleError(err, (msg) => alert(msg));
      }
    });
  } else {
    del.remove();
  }
  return card;
}

function summaryText(sites) {
  if (!sites.length) return "";
  const up = sites.filter(s => s.status === "up").length;
  const down = sites.filter(s => s.status === "down").length;
  return down ? `${down} down · ${up} of ${sites.length} up` : `All ${up} up`;
}

// ---------- search ----------

function looksLikeURL(text) {
  return /^(https?:\/\/)?[^\s/]+\.[^\s]{2,}/i.test(text.trim());
}

// Hide cards that don't match the search box, and explain what Enter does.
function applyFilter() {
  const q = search.value.trim().toLowerCase();
  let shown = 0;
  for (const card of document.querySelectorAll("#public-grid .card, #mine-grid .card")) {
    const match = !q || card.dataset.search.includes(q);
    card.hidden = !match;
    if (match && card.closest("#public-grid")) shown++;
  }
  $("public-empty").hidden = shown > 0 || !$("public-grid").children.length;

  const hint = $("search-hint");
  if (q && looksLikeURL(q)) {
    hint.textContent = `Press Enter to check ${q} right now.`;
  } else if (q && shown === 0) {
    hint.textContent = "No match. Type a full address like example.com to check any site.";
  } else {
    hint.textContent = "";
  }
}

search.addEventListener("input", applyFilter);

$("search-form").addEventListener("submit", async (event) => {
  event.preventDefault();
  const text = search.value.trim();
  if (!text) return;
  if (!looksLikeURL(text)) {
    $("search-hint").textContent = "To check a site, enter its address, like example.com.";
    return;
  }
  const button = event.target.querySelector("button");
  button.disabled = true;
  $("search-hint").textContent = `Checking ${text}…`;
  try {
    const r = await api("POST", "/api/check", { url: text });
    showCheckResult(r);
    $("search-hint").textContent = "";
  } catch (err) {
    $("search-hint").textContent = err.message;
  } finally {
    button.disabled = false;
  }
});

function showCheckResult(r) {
  lastCheckedURL = r.url;
  const box = $("check-result");
  box.hidden = false;
  box.classList.toggle("up", r.up);
  box.classList.toggle("down", !r.up);
  $("check-badge").textContent = r.up ? "up" : "down";
  $("check-url").textContent = r.url.replace(/^https?:\/\//, "");
  $("check-url").href = r.url;
  $("check-detail").textContent = r.up
    ? `Responded with ${r.status_code} in ${r.response_ms} ms.`
    : `Not reachable: ${r.error || "no response"}.`;
}

$("check-track").addEventListener("click", () => {
  if (!user) {
    pendingTrack = true; // finish this after they sign up
    openAuth(true);
    return;
  }
  prefillAddForm();
});

function prefillAddForm() {
  // Pre-fill the add form and take the user there.
  const form = $("add-form");
  form.url.value = lastCheckedURL;
  form.name.value = new URL(lastCheckedURL).hostname.replace(/^www\./, "");
  form.scrollIntoView({ behavior: "smooth", block: "center" });
  form.name.focus();
}

// ---------- refreshing ----------

async function refresh() {
  try {
    const sites = await api("GET", "/api/public/sites");
    $("public-grid").replaceChildren(...sites.map(s => renderCard(s, { removable: false })));
    $("public-summary").textContent = summaryText(sites);
  } catch (err) {
    $("public-summary").textContent = "Can't reach the server";
  }

  if (user) {
    try {
      const mine = await api("GET", "/api/sites");
      $("mine-grid").replaceChildren(...mine.map(s => renderCard(s, { removable: true })));
      $("mine-empty").hidden = mine.length > 0;
      $("mine-summary").textContent = summaryText(mine);
    } catch (err) {
      handleError(err, () => { $("mine-summary").textContent = "Can't reach the server"; });
    }
  }
  applyFilter();
}

// ---------- your sites ----------

$("add-form").addEventListener("submit", async (event) => {
  event.preventDefault();
  const form = event.target;
  $("form-error").textContent = "";
  const button = form.querySelector("button");
  button.disabled = true;
  try {
    await api("POST", "/api/sites", {
      name: form.name.value,
      url: form.url.value,
      interval_seconds: Number(form.interval_seconds.value),
    });
    form.reset();
    // The first check starts immediately; give it a moment, then redraw.
    setTimeout(refresh, 1500);
    refresh();
  } catch (err) {
    handleError(err, (msg) => { $("form-error").textContent = msg; });
  } finally {
    button.disabled = false;
  }
});

// ---------- alert settings ----------

const settingsForm = $("settings-form");

function settingsMessage(text, isError = false) {
  const msg = $("settings-msg");
  msg.textContent = text;
  msg.classList.toggle("error", isError);
}

async function loadSettings() {
  try {
    const s = await api("GET", "/api/settings");
    settingsForm.discord_webhook.value = s.discord_webhook;
    settingsForm.alert_email.value = s.alert_email;
    settingsForm.alert_email.disabled = !s.email_available;
    $("email-note").textContent = s.email_available
      ? "Leave blank to turn off email alerts"
      : "Email isn't set up on this server (no SMTP settings), so only Discord works";
  } catch (err) {
    handleError(err, (msg) => settingsMessage(msg, true));
  }
}

$("settings-toggle").addEventListener("click", () => {
  const panel = $("settings");
  panel.hidden = !panel.hidden;
  $("settings-toggle").classList.toggle("active", !panel.hidden);
  $("settings-toggle").setAttribute("aria-expanded", String(!panel.hidden));
  settingsMessage("");
  if (!panel.hidden) loadSettings();
});

async function saveSettings() {
  await api("PUT", "/api/settings", {
    discord_webhook: settingsForm.discord_webhook.value,
    alert_email: settingsForm.alert_email.disabled ? "" : settingsForm.alert_email.value,
  });
}

settingsForm.addEventListener("submit", async (event) => {
  event.preventDefault();
  try {
    await saveSettings();
    settingsMessage("Saved.");
  } catch (err) {
    handleError(err, (msg) => settingsMessage(msg, true));
  }
});

$("test-alert").addEventListener("click", async () => {
  const button = $("test-alert");
  button.disabled = true;
  settingsMessage("Sending…");
  try {
    await saveSettings(); // test what's in the form, not what was saved before
    await api("POST", "/api/settings/test");
    settingsMessage("Test alert sent. Check Discord or your inbox.");
  } catch (err) {
    handleError(err, (msg) => settingsMessage(msg, true));
  } finally {
    button.disabled = false;
  }
});

// ---------- start ----------

// Already logged in from an earlier visit? Then show your sites too.
api("GET", "/api/auth/me").then(setUser).catch(() => setUser(null));
setInterval(refresh, REFRESH_MS);
