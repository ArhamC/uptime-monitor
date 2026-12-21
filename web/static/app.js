// Dashboard: shows a login form until you're signed in, then polls the REST
// API every few seconds and redraws the site cards. Plain JavaScript, no
// build step. User-entered text is always inserted with textContent (never
// innerHTML) so a site name can't inject HTML.

const REFRESH_MS = 5000;
const HISTORY = 30;

const $ = (id) => document.getElementById(id);
const grid = $("sites");
const empty = $("empty");
const summary = $("summary");
const form = $("add-form");
const formError = $("form-error");
const template = $("site-template");

let refreshTimer = null;
let signingUp = false;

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

// ---------- views ----------

function showApp(user) {
  $("auth-view").hidden = true;
  $("app-view").hidden = false;
  $("top-right").hidden = false;
  $("who").textContent = user.email;
  refresh();
  clearInterval(refreshTimer);
  refreshTimer = setInterval(refresh, REFRESH_MS);
}

function showAuth() {
  clearInterval(refreshTimer);
  $("app-view").hidden = true;
  $("top-right").hidden = true;
  $("auth-view").hidden = false;
  $("settings").hidden = true;
  $("settings-toggle").classList.remove("active");
  grid.replaceChildren();
  $("auth-form").querySelector("input[name=email]").focus();
}

function setAuthMode(signUp) {
  signingUp = signUp;
  $("auth-title").textContent = signUp ? "Create an account" : "Log in";
  $("auth-submit").textContent = signUp ? "Sign up" : "Log in";
  $("switch-text").textContent = signUp ? "Already have an account?" : "No account yet?";
  $("auth-switch").textContent = signUp ? "Log in" : "Create one";
  $("auth-form").querySelector("input[name=password]").autocomplete =
    signUp ? "new-password" : "current-password";
  $("auth-error").textContent = "";
}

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

function renderCard(site) {
  const card = template.content.firstElementChild.cloneNode(true);
  card.classList.add(site.status);
  card.querySelector(".name").textContent = site.name;
  const link = card.querySelector(".url");
  link.textContent = site.url;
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
  if (site.last_check && !site.last_check.up) {
    detail.textContent = site.last_check.error;
  } else {
    detail.textContent = `Every ${site.interval_seconds}s`;
  }

  renderBars(card.querySelector(".bars"), site.history);

  card.querySelector(".delete").addEventListener("click", async () => {
    if (!confirm(`Stop monitoring ${site.name}?`)) return;
    try {
      await api("DELETE", `/api/sites/${site.id}`);
      refresh();
    } catch (err) {
      handleError(err, (msg) => alert(msg));
    }
  });
  return card;
}

function renderSummary(sites) {
  if (!sites.length) {
    summary.textContent = "No sites monitored";
    return;
  }
  const up = sites.filter(s => s.status === "up").length;
  const down = sites.filter(s => s.status === "down").length;
  summary.replaceChildren();
  const strong = document.createElement("strong");
  strong.textContent = down ? `${down} down` : "All systems operational";
  summary.append(strong, ` · ${up} of ${sites.length} up`);
}

// A 401 anywhere means the session ended: go back to the login form.
function handleError(err, show) {
  if (err instanceof AuthError) {
    showAuth();
  } else {
    show(err.message);
  }
}

async function refresh() {
  try {
    const sites = await api("GET", "/api/sites");
    grid.replaceChildren(...sites.map(renderCard));
    empty.hidden = sites.length > 0;
    renderSummary(sites);
  } catch (err) {
    handleError(err, () => { summary.textContent = "Can't reach the server"; });
  }
}

// ---------- events ----------

form.addEventListener("submit", async (event) => {
  event.preventDefault();
  formError.textContent = "";
  const data = new FormData(form);
  const button = form.querySelector("button");
  button.disabled = true;
  try {
    await api("POST", "/api/sites", {
      name: data.get("name"),
      url: data.get("url"),
      interval_seconds: Number(data.get("interval_seconds")),
    });
    form.reset();
    // The first check starts immediately; give it a moment, then redraw.
    setTimeout(refresh, 1500);
    refresh();
  } catch (err) {
    handleError(err, (msg) => { formError.textContent = msg; });
  } finally {
    button.disabled = false;
  }
});

$("auth-form").addEventListener("submit", async (event) => {
  event.preventDefault();
  const data = new FormData(event.target);
  const button = $("auth-submit");
  button.disabled = true;
  $("auth-error").textContent = "";
  try {
    const user = await api("POST", signingUp ? "/api/auth/register" : "/api/auth/login", {
      email: data.get("email"),
      password: data.get("password"),
    });
    event.target.reset();
    showApp(user);
  } catch (err) {
    $("auth-error").textContent = err.message;
  } finally {
    button.disabled = false;
  }
});

$("auth-switch").addEventListener("click", () => setAuthMode(!signingUp));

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

$("logout").addEventListener("click", async () => {
  await api("POST", "/api/auth/logout").catch(() => {});
  showAuth();
});

// On load: already logged in (session cookie still valid)? Go straight in.
api("GET", "/api/auth/me").then(showApp).catch(showAuth);
