// Dashboard: polls the REST API every few seconds and redraws the site cards.
// Plain JavaScript, no build step. User-entered text is always inserted with
// textContent (never innerHTML) so a site name can't inject HTML.

const REFRESH_MS = 5000;
const HISTORY = 30;

const grid = document.getElementById("sites");
const empty = document.getElementById("empty");
const summary = document.getElementById("summary");
const form = document.getElementById("add-form");
const formError = document.getElementById("form-error");
const template = document.getElementById("site-template");

async function api(method, path, body) {
  const res = await fetch(path, {
    method,
    headers: body ? { "Content-Type": "application/json" } : {},
    body: body ? JSON.stringify(body) : undefined,
  });
  if (!res.ok) {
    const data = await res.json().catch(() => ({}));
    throw new Error(data.error || `Request failed (${res.status})`);
  }
  return res.status === 204 ? null : res.json();
}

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
      alert(err.message);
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

async function refresh() {
  try {
    const sites = await api("GET", "/api/sites");
    grid.replaceChildren(...sites.map(renderCard));
    empty.hidden = sites.length > 0;
    renderSummary(sites);
  } catch (err) {
    summary.textContent = "Can't reach the server";
  }
}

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
    formError.textContent = err.message;
  } finally {
    button.disabled = false;
  }
});

refresh();
setInterval(refresh, REFRESH_MS);
