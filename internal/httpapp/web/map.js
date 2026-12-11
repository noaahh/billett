// The Map view: corridors drawn in one colour, weighted by trips, dashed when
// estimated, beside a table of the same corridors. Only confirmed trips are
// drawn, matching the totals. Leaflet and the tiles load the first time the
// view opens, so Journeys never waits for them.
import { h, fill } from "./dom.js";
import * as J from "./journey.js";

const leafletAssets = {
  css: { href: "https://unpkg.com/leaflet@1.9.4/dist/leaflet.css", integrity: "sha256-p4NxAoJBhIIN+hmNHrzRCf9tD/miZyoHS5obTRR9BMY=" },
  js: { src: "https://unpkg.com/leaflet@1.9.4/dist/leaflet.js", integrity: "sha256-20nQCchB9co0qIjJZRGuk2/Z9VM+kNiyxNV1lvTlZBo=" },
};
const ink = "#17242b";
const faded = "#c2cbc8";
const pencil = "#9aa5aa";
const visibleCorridors = 10;

let leafletLoading = null;
let leafletFailed = false;
// The map element and its Leaflet map survive re-renders of the view.
const canvas = h("div.leaflet-host", { role: "img", "aria-label": "Map of travelled corridors" });
let leafletMap = null;
let routeLayer = null;
let lastFit = "";

function loadLeaflet() {
  if (window.L) return Promise.resolve(window.L);
  if (leafletLoading) return leafletLoading;
  leafletLoading = new Promise((resolve, reject) => {
    const style = h("link", { rel: "stylesheet", href: leafletAssets.css.href, integrity: leafletAssets.css.integrity, crossOrigin: "anonymous" });
    const script = h("script", { src: leafletAssets.js.src, integrity: leafletAssets.js.integrity, crossOrigin: "anonymous" });
    script.addEventListener("load", () => resolve(window.L));
    script.addEventListener("error", () => reject(new Error("Leaflet did not load")));
    document.head.append(style, script);
  });
  return leafletLoading;
}

function corridorKey(journey) {
  return [journey.originName, journey.destinationName].sort().join("\u0000");
}

export function corridors(journeys) {
  const entries = new Map();
  const newestFirst = [...journeys].sort((left, right) => right.journeyDate.localeCompare(left.journeyDate));
  for (const journey of newestFirst) {
    if (!J.isConfirmed(journey) || J.isNetwork(journey) || J.isSupplement(journey)) continue;
    const key = corridorKey(journey);
    let entry = entries.get(key);
    if (!entry) {
      entry = { key, label: `${journey.originName} ↔ ${journey.destinationName}`, trips: 0, km: 0, cents: 0, estimated: false, representative: null };
      entries.set(key, entry);
    }
    entry.trips += 1;
    entry.cents += journey.priceCents;
    if (!J.hasRoute(journey)) continue;
    entry.km += J.distanceKm(journey);
    if (journey.routeStatus === "estimated") entry.estimated = true;
    // Draw a matched route when the corridor has one; an estimate otherwise.
    const current = entry.representative;
    if (!current || (current.routeStatus === "estimated" && journey.routeStatus !== "estimated")) entry.representative = journey;
  }
  return [...entries.values()].sort((left, right) => right.trips - left.trips || right.km - left.km);
}

function modeSplit(journeys) {
  const totals = { rail: 0, bus: 0, tram: 0, other: 0 };
  for (const journey of journeys) {
    if (!J.isConfirmed(journey)) continue;
    J.forEachRouteLine(journey.routeGeojson, (coordinates, properties) => {
      totals[J.modeGroup(properties?.mode)] += J.lineDistanceKm(coordinates);
    });
  }
  const sum = Object.values(totals).reduce((total, value) => total + value, 0);
  if (sum === 0) return "";
  const parts = Object.entries(totals)
    .map(([mode, km]) => [mode, Math.round((km / sum) * 100)])
    .filter(([, percent]) => percent > 0)
    .sort((left, right) => right[1] - left[1])
    .map(([mode, percent], index) => `${index === 0 ? mode[0].toUpperCase() + mode.slice(1) : mode} ${percent} %${index === 0 ? " of the distance" : ""}`);
  return ` ${parts.join(", ")}.`;
}

export function renderMapView(app, host) {
  const { state } = app;
  const journeys = app.periodJourneys();
  const confirmed = journeys.filter(J.isConfirmed);
  const km = confirmed.reduce((sum, journey) => sum + J.distanceKm(journey), 0);
  const list = corridors(journeys);
  if (state.map.corridor && !list.some((entry) => entry.key === state.map.corridor)) state.map.corridor = null;
  const unconfirmed = journeys.filter(J.isUnconfirmed);
  const unrouted = confirmed.filter((journey) => !J.hasRoute(journey));
  const scope = (key, label) => h("button", {
    type: "button", class: state.period.scope === key ? "on" : "", "aria-pressed": String(state.period.scope === key), onclick: () => app.setScope(key),
  }, label);
  const chip = (on, label, onclick) => h("button.chip", { type: "button", class: on ? "on" : "", "aria-pressed": String(on), onclick }, label);
  const shown = state.map.showAll ? list : list.slice(0, visibleCorridors);

  const notDrawn = [];
  if (unconfirmed.length > 0 && !state.map.unconfirmed) notDrawn.push(J.plural(unconfirmed.length, "unconfirmed ticket"));
  if (unrouted.length > 0) notDrawn.push(`${J.plural(unrouted.length, "journey")} without a route`);

  fill(host,
    h("div.map-head",
      app.canStep(-1) ? h("button.step", { type: "button", "aria-label": "Previous period", onclick: () => app.stepPeriod(-1) }, "‹") : null,
      h("h1", app.periodLabel()),
      app.canStep(1) ? h("button.step", { type: "button", "aria-label": "Next period", onclick: () => app.stepPeriod(1) }, "›") : null,
      h("span.scope", { role: "group", "aria-label": "Period" }, scope("month", "Month"), scope("year", "Year"), scope("all", "All time")),
      h("p.summary", `${J.plural(confirmed.length, "journey")}, ${J.formatTotalDistance(km)}.${modeSplit(journeys)}`)),
    h("div.map-body",
      h("div.map-canvas",
        h("div.map-bar",
          chip(!state.map.unconfirmed, "Confirmed trips", () => { state.map.unconfirmed = false; app.render(); }),
          chip(state.map.unconfirmed, "Also unconfirmed tickets", () => { state.map.unconfirmed = true; app.render(); }),
          h("div.map-legend",
            h("span", h("i.legend-line"), "Line weight is trips"),
            h("span", h("i.legend-line.dashed"), "Estimated route"))),
        canvas,
        leafletFailed ? h("p.map-error", "The map needs Leaflet from unpkg.com, which did not load. The corridors table still works.") : null),
      h("aside.corr",
        h("h2", "Corridors, both directions together"),
        list.length === 0
          ? h("p", "No confirmed trips in this period.")
          : h("table.j",
            h("thead", h("tr", h("th", "Corridor"), h("th.num", "Trips"), h("th.num", "Distance"), h("th.num", "CHF"))),
            h("tbody",
              shown.map((entry) => h("tr", {
                class: state.map.corridor === entry.key ? "on" : "", tabIndex: 0, "aria-selected": String(state.map.corridor === entry.key),
                onclick: () => pick(app, entry.key),
                onkeydown: (event) => { if (event.key === "Enter") pick(app, entry.key); },
              },
              h("td.c-route", entry.label),
              h("td.num", String(entry.trips)),
              h("td.num", { class: entry.estimated ? "approx" : "" }, entry.km > 0 ? `${entry.estimated ? "≈ " : ""}${J.formatTotalDistance(entry.km)}` : "no route"),
              h("td.num", J.formatCHF(entry.cents, false)))),
              list.length > visibleCorridors
                ? h("tr.more", h("td", { colSpan: 4 }, h("button.link", {
                  type: "button", onclick: () => { state.map.showAll = !state.map.showAll; app.render(); },
                }, state.map.showAll ? "Show fewer" : `${list.length - visibleCorridors} more corridors`)))
                : null)),
        notDrawn.length > 0
          ? h("p", `Not drawn: ${notDrawn.join(" and ")}. `, h("a", { href: "#review", onclick: (event) => { event.preventDefault(); app.go("review"); } }, "Open Review"))
          : null)));

  loadLeaflet()
    .then((L) => drawMap(app, L, list, unconfirmed))
    .catch(() => {
      if (!leafletFailed) {
        leafletFailed = true;
        app.render();
      }
    });
}

function pick(app, key) {
  app.state.map.corridor = app.state.map.corridor === key ? null : key;
  app.render();
}

function drawMap(app, L, list, unconfirmed) {
  const { state } = app;
  if (!canvas.isConnected) return;
  if (!leafletMap) {
    leafletMap = L.map(canvas, { zoomControl: true, attributionControl: true }).setView([46.8, 8.25], 8);
    L.tileLayer("https://tile.openstreetmap.org/{z}/{x}/{y}.png", {
      maxZoom: 19,
      attribution: "&copy; OpenStreetMap contributors",
      className: "muted-tiles",
    }).addTo(leafletMap);
    routeLayer = L.featureGroup().addTo(leafletMap);
  }
  leafletMap.invalidateSize();
  routeLayer.clearLayers();
  const maxTrips = Math.max(1, ...list.map((entry) => entry.trips));
  let picked = null;
  if (state.map.unconfirmed) {
    for (const journey of unconfirmed) {
      if (!J.hasRoute(journey)) continue;
      L.geoJSON(journey.routeGeojson, { style: { color: pencil, weight: 2, dashArray: "3 5", opacity: 0.9 } })
        .bindTooltip(`${J.routeName(journey)}, unconfirmed`, { sticky: true })
        .addTo(routeLayer);
    }
  }
  for (const entry of [...list].reverse()) {
    if (!entry.representative) continue;
    const isPicked = state.map.corridor === entry.key;
    const weight = 2 + Math.round((Math.log2(entry.trips) / Math.max(1, Math.log2(maxTrips))) * 6);
    const layer = L.geoJSON(entry.representative.routeGeojson, {
      style: {
        color: state.map.corridor && !isPicked ? faded : ink,
        weight,
        opacity: 0.9,
        dashArray: entry.representative.routeStatus === "estimated" ? "6 5" : null,
        lineCap: "round",
        lineJoin: "round",
      },
    });
    layer.bindTooltip(`${entry.label}, ${J.plural(entry.trips, "trip")}`, { sticky: true });
    layer.on("click", () => pick(app, entry.key));
    layer.addTo(routeLayer);
    if (isPicked) picked = layer;
  }
  if (picked) picked.bringToFront();
  const fitKey = `${app.periodLabel()}|${state.map.corridor || ""}|${state.map.unconfirmed}`;
  if (fitKey === lastFit) return;
  lastFit = fitKey;
  const bounds = (picked || routeLayer).getBounds();
  if (bounds.isValid()) leafletMap.fitBounds(bounds, { padding: [30, 30], maxZoom: 13 });
}
