// The dashboard's state, data loading and actions. Views render from `app`
// and call its actions; nothing else talks to the API.
import { h, keepFocus, fill } from "./dom.js";
import * as J from "./journey.js";
import { renderJourneysView, visibleJourneyRows } from "./journeys.js";
import { renderReviewView, reviewRows } from "./review.js";
import { renderMapView } from "./map.js";
import { renderStatusBar } from "./statusbar.js";
import { initImport, renderImportButton } from "./importsheet.js";

const views = ["journeys", "review", "map"];

const state = {
  journeys: [],
  byId: new Map(),
  loaded: false,
  fingerprint: "",
  view: "journeys",
  period: null,
  filters: { view: "all", query: "", mode: "all", sortKey: "date", sortDir: "desc" },
  selection: new Set(),
  anchorId: null,
  focusId: null,
  panel: { id: null, editing: false },
  drafts: new Map(),
  // rebuilding keeps failed routes in Review, under their old reason, while
  // they are being rebuilt from there.
  review: { scope: "all", focusId: null, receipts: new Map(), rebuild: null, rebuilding: new Map() },
  map: { corridor: null, unconfirmed: false },
  health: null,
  ingestions: null,
  undo: [],
  routeWork: { batch: null, finished: null },
  exportOpen: false,
};

export const app = { state, J };

// API.

async function api(method, url, body) {
  const options = { method, headers: {} };
  if (body !== undefined) {
    options.headers["Content-Type"] = "application/json";
    options.body = JSON.stringify(body);
  }
  const response = await fetch(url, options);
  const text = await response.text();
  let result = {};
  try {
    result = text ? JSON.parse(text) : {};
  } catch (_error) {
    result = {};
  }
  if (!response.ok) throw new Error(result.error || `${method} ${url} answered ${response.status}`);
  return result;
}
app.api = api;

function setJourneys(journeys) {
  state.journeys = journeys;
  state.byId = new Map(journeys.map((journey) => [journey.id, journey]));
  for (const id of [...state.selection]) if (!state.byId.has(id)) state.selection.delete(id);
  if (state.panel.id && !state.byId.has(state.panel.id)) state.panel = { id: null, editing: false };
  trackRouteWork();
}

function upsert(journey) {
  const index = state.journeys.findIndex((candidate) => candidate.id === journey.id);
  const next = [...state.journeys];
  if (index >= 0) next[index] = journey;
  else next.unshift(journey);
  setJourneys(next);
}
app.upsert = upsert;

// Only fields the dashboard shows: the route worker's progress messages
// change every second and must not re-render the table.
function fingerprint(journeys) {
  return journeys.map((journey) => [
    journey.id, journey.routeStatus, journey.occurrenceStatus, journey.timeSource, journey.journeyDate,
    journey.validFrom, journey.validTo, journey.originName, journey.destinationName, (journey.via || []).join(","), journey.notes,
    journey.routeSummary, journey.routeProvider, journey.routeGeojson ? 1 : 0,
  ].join("|")).join("\n");
}

let refreshTimer = null;
let loading = false;

async function loadJourneys() {
  if (loading) return;
  loading = true;
  try {
    const result = await api("GET", "/api/journeys");
    const next = fingerprint(result.journeys);
    if (next !== state.fingerprint || !state.loaded) {
      state.fingerprint = next;
      setJourneys(result.journeys);
      if (!state.loaded) {
        state.loaded = true;
        state.period = defaultPeriod();
      }
      render();
    }
  } catch (error) {
    toast(error.message, { tone: "error" });
  } finally {
    loading = false;
    document.body.classList.remove("is-loading");
    scheduleRefresh();
  }
}
app.loadJourneys = loadJourneys;

// While routes are being found the table follows every second; otherwise a
// minute is enough to pick up what Gmail polling imported.
function scheduleRefresh() {
  window.clearTimeout(refreshTimer);
  const active = state.journeys.some(J.isRouteActive);
  refreshTimer = window.setTimeout(loadJourneys, active ? 1000 : 60000);
}

async function loadStatus() {
  try {
    const response = await fetch("/api/health");
    // A 503 still carries the polling state, which says why.
    state.health = await response.json();
  } catch (_error) {
    state.health = null;
  }
  try {
    state.ingestions = await api("GET", "/api/ingestions");
  } catch (_error) {
    state.ingestions = null;
  }
  renderChrome();
}
app.loadStatus = loadStatus;

// Background route work, for the status bar: the journeys queued since the
// queue was last empty, and how that batch ended.
function trackRouteWork() {
  const work = state.routeWork;
  const active = state.journeys.filter(J.isRouteActive);
  if (active.length > 0) {
    if (!work.batch) work.batch = { ids: new Set() };
    for (const journey of active) work.batch.ids.add(journey.id);
    work.finished = null;
    return;
  }
  if (!work.batch) return;
  const ids = [...work.batch.ids].filter((id) => state.byId.has(id));
  work.batch = null;
  const failed = ids.filter((id) => state.byId.get(id).routeStatus === "error").length;
  work.finished = { total: ids.length, found: ids.length - failed, failed, at: Date.now() };
  window.setTimeout(() => {
    if (work.finished && Date.now() - work.finished.at >= 6000) {
      work.finished = null;
      renderChrome();
    }
  }, 6100);
}

// Periods.

function monthKey(year, month) {
  return `${year}-${String(month).padStart(2, "0")}`;
}

function defaultPeriod() {
  const today = J.todayISO();
  const latest = state.journeys.map((journey) => journey.journeyDate).filter((date) => date && date <= today).sort().pop() || today;
  return { scope: "month", year: Number(latest.slice(0, 4)), month: Number(latest.slice(5, 7)) };
}

export function inPeriod(journey, period = state.period) {
  if (!period || period.scope === "all") return true;
  if (period.scope === "year") return journey.journeyDate?.startsWith(`${period.year}-`);
  return journey.journeyDate?.startsWith(`${monthKey(period.year, period.month)}-`);
}
app.inPeriod = inPeriod;

app.periodJourneys = () => state.journeys.filter((journey) => inPeriod(journey));

app.periodLabel = (period = state.period) => {
  if (!period || period.scope === "all") return "All time";
  if (period.scope === "year") return String(period.year);
  return `${J.monthNames[period.month - 1]} ${period.year}`;
};

function periodBounds() {
  const dates = state.journeys.map((journey) => journey.journeyDate).filter(Boolean).sort();
  const today = J.todayISO();
  const first = dates[0] || today;
  const last = dates.at(-1) > today ? dates.at(-1) : today;
  return { first: first.slice(0, 7), last: last.slice(0, 7) };
}

app.canStep = (direction) => {
  const period = state.period;
  if (!period || period.scope === "all") return false;
  const bounds = periodBounds();
  if (period.scope === "year") {
    const year = period.year + direction;
    return direction < 0 ? String(year) >= bounds.first.slice(0, 4) : String(year) <= bounds.last.slice(0, 4);
  }
  const date = new Date(Date.UTC(period.year, period.month - 1 + direction, 1));
  const key = monthKey(date.getUTCFullYear(), date.getUTCMonth() + 1);
  return direction < 0 ? key >= bounds.first : key <= bounds.last;
};

app.stepPeriod = (direction) => {
  if (!app.canStep(direction)) return;
  const period = state.period;
  if (period.scope === "year") {
    state.period = { ...period, year: period.year + direction };
  } else {
    const date = new Date(Date.UTC(period.year, period.month - 1 + direction, 1));
    state.period = { scope: "month", year: date.getUTCFullYear(), month: date.getUTCMonth() + 1 };
  }
  periodChanged();
};

app.setScope = (scope) => {
  const current = state.period || defaultPeriod();
  const fallback = defaultPeriod();
  if (scope === "all") state.period = { ...current, scope: "all" };
  else if (scope === "year") state.period = { scope: "year", year: current.year || fallback.year, month: current.month || fallback.month };
  else state.period = { scope: "month", year: current.year || fallback.year, month: current.month || fallback.month };
  periodChanged();
};

app.setPeriod = (period) => {
  state.period = period;
  periodChanged();
};

function periodChanged() {
  state.selection.clear();
  state.focusId = null;
  state.map.corridor = null;
  render();
}

// Navigation and rendering.

app.go = (view) => {
  if (!views.includes(view)) view = "journeys";
  if (view === state.view) return;
  if (state.view === "review") {
    state.review.receipts.clear();
    state.review.rebuild = null;
    state.review.rebuilding.clear();
  }
  state.view = view;
  state.selection.clear();
  state.exportOpen = false;
  // The panel belongs to the view it was opened in.
  state.panel = { id: null, editing: false };
  const hash = view === "journeys" ? "" : `#${view}`;
  if (window.location.hash !== hash) window.history.pushState(null, "", hash || window.location.pathname);
  render();
  window.scrollTo({ top: 0 });
};

window.addEventListener("popstate", () => app.go(window.location.hash.slice(1) || "journeys"));

const viewHost = document.querySelector("#view");
const navHost = document.querySelector("#nav");

function render() {
  if (!state.loaded) return;
  keepFocus(() => {
    renderNav();
    if (state.view === "review") renderReviewView(app, viewHost);
    else if (state.view === "map") renderMapView(app, viewHost);
    else renderJourneysView(app, viewHost);
  });
  renderChrome();
}
app.render = render;

function renderChrome() {
  renderStatusBar(app, document.querySelector("#statusbar"));
  renderImportButton(app);
}
app.renderChrome = renderChrome;

app.reviewCount = () => state.journeys.filter(J.needsReview).length;

function renderNav() {
  const count = app.reviewCount();
  const link = (view, label, extra) => h("a", {
    href: view === "journeys" ? "./" : `#${view}`,
    class: state.view === view ? "on" : "",
    "aria-current": state.view === view ? "page" : null,
    onclick: (event) => {
      event.preventDefault();
      app.go(view);
    },
  }, label, extra);
  fill(navHost,
    link("journeys", "Journeys"),
    link("review", "Review", count > 0 ? h("span.count", { "aria-label": `${count} to review` }, String(count)) : null),
    link("map", "Map"),
  );
}

// Toasts. One at a time, above the status bar, with Undo where the action
// can be reversed.

let toastTimer = null;

function toast(message, { undo = null, tone = "info" } = {}) {
  const host = document.querySelector("#toast");
  window.clearTimeout(toastTimer);
  const children = [h("span", message)];
  if (undo) {
    children.push(h("button.link", { type: "button", onclick: () => app.undo(undo) }, "Undo"));
  }
  fill(host, h("div.toast", { class: tone === "error" ? "error" : "" }, ...children));
  host.hidden = false;
  toastTimer = window.setTimeout(() => {
    host.hidden = true;
  }, tone === "error" ? 9000 : 6000);
}
app.toast = toast;

// Decisions. Each is a bulk PATCH that keeps the previous values, so Undo is
// one more PATCH instead of a confirmation dialog.

async function patch(updates) {
  const result = await api("PATCH", "/api/journeys", { journeys: updates });
  for (const journey of result.journeys) upsert(journey);
  state.fingerprint = fingerprint(state.journeys);
  return result.journeys;
}

function remember(label, previous, receiptText) {
  const entry = { label, previous, ids: previous.map((item) => item.id) };
  state.undo.push(entry);
  if (state.undo.length > 20) state.undo.shift();
  if (state.view === "review") {
    for (const id of entry.ids) state.review.receipts.set(id, { text: receiptText(state.byId.get(id)), entry });
  }
  return entry;
}

function targets(ids) {
  return ids.map((id) => state.byId.get(id)).filter(Boolean);
}

// confirm marks bought tickets as travelled. With times, a single trip gets
// them as "confirmed by me", which is what the time source means.
app.confirm = async (ids, times = null) => {
  const journeys = targets(ids).filter((journey) => !J.isConfirmed(journey));
  if (journeys.length === 0) return;
  const updates = journeys.map((journey) => {
    const update = { id: journey.id, occurrenceStatus: "confirmed" };
    if (times && journeys.length === 1) Object.assign(update, times, { timeSource: "user_supplied" });
    return update;
  });
  const previous = journeys.map((journey) => ({
    id: journey.id, occurrenceStatus: journey.occurrenceStatus,
    ...(times && journeys.length === 1 ? { validFrom: journey.validFrom, validTo: journey.validTo, timeSource: journey.timeSource } : {}),
  }));
  try {
    const updated = await patch(updates);
    const km = updated.reduce((sum, journey) => sum + J.distanceKm(journey), 0);
    const one = updated.length === 1 ? updated[0] : null;
    const timed = one && times ? `, ${J.clock(one.validFrom)}–${J.clock(one.validTo)}` : "";
    const message = one
      ? `Confirmed ${J.routeName(one)}${timed}.`
      : `Confirmed ${updated.length} trips.${km > 0 ? ` Travel totals now include ${J.formatDistance(km)}.` : ""}`;
    const entry = remember(message, previous, (journey) => `Confirmed ${J.routeName(journey)}${times && one ? timed : ""}`);
    afterDecision(ids);
    toast(message, { undo: entry });
  } catch (error) {
    toast(error.message, { tone: "error" });
  }
};

app.exclude = async (ids) => {
  const journeys = targets(ids).filter((journey) => !J.isExcluded(journey));
  if (journeys.length === 0) return;
  const previous = journeys.map((journey) => ({ id: journey.id, occurrenceStatus: journey.occurrenceStatus }));
  try {
    const updated = await patch(journeys.map((journey) => ({ id: journey.id, occurrenceStatus: "excluded" })));
    const message = updated.length === 1
      ? `Marked ${J.routeName(updated[0])} as did not travel. Spend is unchanged.`
      : `Marked ${updated.length} tickets as did not travel. Spend is unchanged.`;
    const entry = remember(message, previous, (journey) => `Did not travel ${J.routeName(journey)}`);
    afterDecision(ids);
    toast(message, { undo: entry });
  } catch (error) {
    toast(error.message, { tone: "error" });
  }
};

// keepTiming accepts the connection billett guessed for a trip whose receipt
// had no departure time: its times become the trip's, confirmed by the owner.
app.keepTiming = async (id) => {
  const journey = state.byId.get(id);
  const connection = journey && J.connectionTimes(journey);
  const span = connection && J.travelWindow(journey, connection.departure, connection.arrival);
  if (!span) {
    app.openPanel(id, true);
    return;
  }
  const previous = [{ id, validFrom: journey.validFrom, validTo: journey.validTo, timeSource: journey.timeSource }];
  try {
    await patch([{ id, ...span, timeSource: "user_supplied" }]);
    const message = `Kept ${connection.departure}–${connection.arrival} for ${J.routeName(journey)}.`;
    const entry = remember(message, previous, () => `Kept ${connection.departure}–${connection.arrival} for ${J.routeName(journey)}`);
    afterDecision([id]);
    toast(message, { undo: entry });
  } catch (error) {
    toast(error.message, { tone: "error" });
  }
};

app.undo = async (entry = state.undo.at(-1)) => {
  if (!entry) return;
  try {
    await patch(entry.previous);
    state.undo = state.undo.filter((candidate) => candidate !== entry);
    for (const id of entry.ids) state.review.receipts.delete(id);
    render();
    toast("Undone.");
  } catch (error) {
    toast(error.message, { tone: "error" });
  }
};

function afterDecision(ids) {
  // An action on the selection ends it, also for the rows it skipped (the
  // already confirmed ones), so the bar does not linger with nothing to do.
  if (ids.some((id) => state.selection.has(id))) state.selection.clear();
  for (const id of ids) state.drafts.delete(id);
  if (state.view === "review") {
    const rows = reviewRows(app).filter((id) => !state.review.receipts.has(id));
    state.review.focusId = rows[0] || null;
  }
  render();
}

app.save = async (id, changes) => {
  try {
    const result = await api("PATCH", `/api/journeys/${encodeURIComponent(id)}`, changes);
    upsert(result.journey);
    state.fingerprint = fingerprint(state.journeys);
    state.panel = { id, editing: false };
    render();
    toast(J.isRouteActive(result.journey) ? "Journey updated. Its route is being rebuilt." : "Journey updated.");
    scheduleRefresh();
    return true;
  } catch (error) {
    toast(error.message, { tone: "error" });
    return false;
  }
};

app.remove = async (id) => {
  const journey = state.byId.get(id);
  if (!journey || !window.confirm(`Delete ${J.routeName(journey)}? This cannot be undone.`)) return;
  try {
    const response = await fetch(`/api/journeys/${encodeURIComponent(id)}`, {
      method: "DELETE",
      headers: { "X-Billett-Confirm-Delete": "delete" },
    });
    if (!response.ok) throw new Error((await response.json()).error || "Could not delete the journey");
    setJourneys(state.journeys.filter((candidate) => candidate.id !== id));
    state.fingerprint = fingerprint(state.journeys);
    state.panel = { id: null, editing: false };
    render();
    toast("Journey deleted.");
  } catch (error) {
    toast(error.message, { tone: "error" });
  }
};

app.rebuild = async (ids) => {
  const journeys = targets(ids).filter((journey) => !J.isRouteActive(journey));
  if (journeys.length === 0) return;
  markRebuilding(journeys);
  try {
    for (const journey of journeys) {
      const result = await api("POST", `/api/journeys/${encodeURIComponent(journey.id)}/match-route`);
      upsert(result.journey);
    }
    state.fingerprint = fingerprint(state.journeys);
    for (const journey of journeys) state.selection.delete(journey.id);
    render();
    toast(`Queued ${J.plural(journeys.length, "route")}. Progress shows in the status bar.`);
    scheduleRefresh();
  } catch (error) {
    toast(error.message, { tone: "error" });
  }
};

function markRebuilding(journeys) {
  if (state.view !== "review") return;
  for (const journey of journeys) {
    if (J.reviewKind(journey) === "failed") state.review.rebuilding.set(journey.id, J.failureReason(journey));
  }
}

// rebuildAllFailed asks the server to queue every failed route. It leaves
// routes already waiting alone, so pressing twice queues nothing twice.
app.rebuildAllFailed = async () => {
  const failedIds = state.journeys.filter(J.routeNeedsRebuild).map((journey) => journey.id);
  markRebuilding(state.journeys);
  try {
    const result = await api("POST", "/api/routes/requeue?scope=failed");
    const ids = new Set([...failedIds, ...state.journeys.filter(J.isRouteActive).map((journey) => journey.id)]);
    state.review.rebuild = { queued: result.queued || 0, active: result.active || 0, ids };
    await loadJourneys();
    render();
  } catch (error) {
    toast(error.message, { tone: "error" });
  }
};

app.connectGmail = async () => {
  try {
    // A same-origin POST starts the consent; the server answers with
    // Google's consent URL instead of redirecting a fetch cross-origin.
    const result = await api("POST", "/api/gmail/connect");
    window.location.assign(result.consentUrl);
  } catch (error) {
    toast(error.message, { tone: "error" });
  }
};

app.checkGmailNow = async () => {
  try {
    await api("POST", "/api/gmail/poll");
    toast("Checking Gmail for new receipts.");
    window.setTimeout(() => {
      loadStatus();
      loadJourneys();
    }, 4000);
  } catch (error) {
    toast(error.message, { tone: "error" });
  }
};

// Panel and selection.

app.openPanel = (id, editing = false) => {
  if (!state.byId.has(id)) return;
  state.panel = { id, editing };
  if (state.view === "review") state.review.focusId = id;
  else state.focusId = id;
  render();
};

app.closePanel = () => {
  state.panel = { id: null, editing: false };
  render();
};

app.toggleSelect = (id, range = false, rows = []) => {
  if (range && state.anchorId && rows.includes(state.anchorId)) {
    const from = rows.indexOf(state.anchorId);
    const to = rows.indexOf(id);
    const [start, end] = from < to ? [from, to] : [to, from];
    for (const rowId of rows.slice(start, end + 1)) state.selection.add(rowId);
  } else if (state.selection.has(id)) {
    state.selection.delete(id);
  } else {
    state.selection.add(id);
  }
  state.anchorId = id;
  render();
};

app.clearSelection = () => {
  state.selection.clear();
  render();
};

// Keyboard. The same keys work in Journeys and Review: J and K move, Enter
// opens, C confirms, X marks "did not travel", E edits, R rebuilds the route,
// Space selects, U undoes, Escape steps back.

function currentRows() {
  if (state.view === "review") return reviewRows(app).filter((id) => !state.review.receipts.has(id));
  if (state.view === "journeys") return visibleJourneyRows(app);
  return [];
}

function focusedId() {
  return state.view === "review" ? state.review.focusId : state.focusId;
}

function setFocus(id) {
  if (state.view === "review") state.review.focusId = id;
  else state.focusId = id;
  if (state.panel.id && !state.panel.editing) state.panel.id = id;
  render();
  document.querySelector(`[data-row="${CSS.escape(id)}"]`)?.scrollIntoView({ block: "nearest" });
}

app.confirmFocused = (id = focusedId()) => {
  const journey = state.byId.get(id);
  if (!journey) return;
  if (J.reviewKind(journey) === "timing") {
    app.keepTiming(id);
    return;
  }
  const draft = state.drafts.get(id) || {};
  if (draft.departure || draft.arrival) {
    const span = J.travelWindow(journey, draft.departure || "", draft.arrival || "");
    if (!span) {
      toast("Add both times, or leave both empty.", { tone: "error" });
      return;
    }
    app.confirm([id], span);
    return;
  }
  app.confirm([id]);
};

document.addEventListener("keydown", (event) => {
  if (event.metaKey || event.ctrlKey || event.altKey || !state.loaded) return;
  const target = event.target;
  const typing = target instanceof Element && target.closest("input, textarea, select, [contenteditable]");
  if (event.key === "Escape") {
    if (typing && target.matches("input[type=search]") && target.value) return;
    if (state.exportOpen) {
      state.exportOpen = false;
      render();
    } else if (state.panel.editing) {
      state.panel = { id: state.panel.id, editing: false };
      render();
    } else if (state.selection.size > 0) {
      app.clearSelection();
    } else if (state.panel.id) {
      app.closePanel();
    } else if (typing) {
      target.blur();
    }
    return;
  }
  if (typing || document.querySelector("dialog[open]")) return;
  if (event.key === "/" && state.view === "journeys") {
    event.preventDefault();
    document.querySelector("#search")?.focus();
    return;
  }
  const rows = currentRows();
  const id = focusedId();
  const selected = [...state.selection];
  switch (event.key.toLowerCase()) {
    case "j":
    case "k": {
      if (rows.length === 0) return;
      const index = rows.indexOf(id);
      const step = event.key.toLowerCase() === "j" ? 1 : -1;
      const next = index < 0 ? (step > 0 ? 0 : rows.length - 1) : Math.min(rows.length - 1, Math.max(0, index + step));
      setFocus(rows[next]);
      break;
    }
    case "enter":
      if (id) app.openPanel(id);
      break;
    case " ":
      if (!id) return;
      event.preventDefault();
      app.toggleSelect(id);
      break;
    case "c":
      if (selected.length > 0) app.confirm(selected);
      else app.confirmFocused();
      break;
    case "x":
      if (selected.length > 0) app.exclude(selected);
      else if (id) app.exclude([id]);
      break;
    case "e":
      if (id) app.openPanel(id, true);
      break;
    case "r":
      if (selected.length > 0) app.rebuild(targets(selected).filter(J.routeNeedsRebuild).map((journey) => journey.id));
      else if (id) app.rebuild([id]);
      break;
    case "u":
      app.undo();
      break;
    default:
      return;
  }
});

// The consent callback lands back here with the outcome in the query.
function showGmailConsentOutcome() {
  const params = new URLSearchParams(window.location.search);
  const outcome = params.get("gmail");
  if (!outcome) return;
  window.history.replaceState(null, "", window.location.pathname + window.location.hash);
  if (outcome === "connected") {
    toast("Gmail connected. Checking for receipts now.");
    // The first pass with the new grant runs right away; show its result.
    window.setTimeout(loadStatus, 5000);
  } else {
    toast(`Gmail was not connected: ${params.get("reason") || "unknown error"}`, { tone: "error" });
  }
}

state.view = views.includes(window.location.hash.slice(1)) ? window.location.hash.slice(1) : "journeys";
initImport(app);
showGmailConsentOutcome();
loadStatus();
window.setInterval(loadStatus, 30000);
loadJourneys();
