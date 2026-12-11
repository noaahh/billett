// The detail panel beside the table. It opens with one sentence on what the
// record is, then the actions that fit it, then the facts. Editing happens in
// place; the panel replaces the old edit dialog.
import { h, kbd, svg } from "./dom.js";
import * as J from "./journey.js";

export function renderPanel(app) {
  const { state } = app;
  const journey = state.byId.get(state.panel.id);
  if (!journey) return null;
  return h("aside.panel", { "aria-label": "Journey detail" },
    h("header",
      h("div",
        h("h2", J.routeName(journey)),
        h("div.sub", J.longDate(journey.journeyDate))),
      h("button.close", { type: "button", "aria-label": "Close", title: "Close (Esc)", onclick: () => app.closePanel() }, "×")),
    state.panel.editing ? editForm(app, journey) : details(app, journey));
}

function lead(journey) {
  const kind = J.reviewKind(journey);
  if (J.isSupplement(journey)) {
    return "A bicycle ticket or reservation bought with another ticket for the same trip. It counts in spend; the trip counts once, with the other ticket.";
  }
  if (J.isNetwork(journey)) {
    return kind === "confirm" || kind === "waiting"
      ? "A pass you bought, valid without a fixed route. It counts in spend; confirm whether you used it."
      : "A pass valid without a fixed route. It counts in spend, but has no route, so it adds no distance and stays off the map.";
  }
  if (kind === "confirm") return "A ticket you bought. It counts in spend, but not in distance or time until you confirm you travelled.";
  if (kind === "waiting") return "A ticket for a later date. It counts in spend already; billett asks whether you travelled once the date has passed.";
  if (J.isExcluded(journey)) return "A ticket you did not use. It stays in spend, and is left out of travel totals and the map.";
  if (kind === "timing") return "The route is drawn, but the receipt has no departure time, so billett picked the connection. Keep it, or set the times you travelled.";
  if (J.isObserved(journey)) return "An EasyRide trip, recorded as you travelled. It counts in spend, distance and time.";
  if (J.reliableTime(journey)) return "A ticket you confirmed, with your times. It counts in spend, distance and time.";
  return "A ticket you confirmed. It counts in spend and distance; the receipt only gives its validity, so its time does not count.";
}

function actions(app, journey) {
  const kind = J.reviewKind(journey);
  const id = journey.id;
  const button = (label, key, onclick, style = "btn") => h(`button.${style.split(" ").join(".")}`, { type: "button", onclick }, label, key ? kbd(key) : null);
  const edit = button("Edit", "E", () => app.openPanel(id, true), "btn quiet");
  if (kind === "confirm" || kind === "waiting") {
    return [
      button("Confirm trip", "C", () => app.confirmFocused(id), "btn primary"),
      button("Did not travel", "X", () => app.exclude([id])),
      edit,
    ];
  }
  if (kind === "timing") {
    return [
      button("Looks right", "C", () => app.keepTiming(id), "btn primary"),
      button("Set times", "E", () => app.openPanel(id, true)),
    ];
  }
  if (J.isExcluded(journey)) return [button("Travelled after all", "C", () => app.confirm([id])), edit];
  if (J.isObserved(journey)) return [edit];
  return [edit, button("Did not travel", "X", () => app.exclude([id]), "btn quiet")];
}

function details(app, journey) {
  const sections = [
    h("p.lead", lead(journey)),
    h("div.actions", actions(app, journey)),
    whenSection(app, journey),
    ticketSection(journey),
    routeSection(app, journey),
  ];
  if (journey.notes) sections.push(h("section", h("h3", "Notes"), h("p.notes-text", journey.notes)));
  sections.push(h("section",
    h("h3", "Source"),
    h("dl.kv",
      h("dt", "Email"), h("dd", journey.emailSubject || "Unknown"),
      h("dt", "Evidence"), h("dd", J.isObserved(journey) ? "Observed ride (EasyRide)" : "Ticket purchase"))));
  sections.push(h("div.foot",
    h("span.pencil", `Imported ${J.dateTime(journey.createdAt)}`),
    h("button.btn.danger", { type: "button", onclick: () => app.remove(journey.id) }, "Delete journey")));
  return sections;
}

function whenSection(app, journey) {
  const kind = J.reviewKind(journey);
  if (kind === "confirm" || kind === "waiting") {
    return h("section",
      h("h3", "When"),
      h("p.hint-text", "The receipt only states the validity, not when you travelled. Add times to count the trip's duration, or leave them empty."),
      timeInputs(app, journey, "panel"));
  }
  const time = J.timeCell(journey);
  const meaning = {
    recorded: "recorded by EasyRide",
    user_supplied: "confirmed by you",
    timetable_estimate: "timetable estimate",
    validity_window: kind === "timing" ? "picked from the timetable" : "ticket validity, not counted as time",
  }[journey.timeSource] || "";
  return h("section",
    h("h3", "When"),
    h("dl.kv", h("dt", "Time"), h("dd", h("span", { class: time.tone }, time.text), meaning ? h("span.pencil", `, ${meaning}`) : null)));
}

// timeInputs are the optional travel times that confirming takes along. The
// draft survives re-renders while the route worker updates the table.
export function timeInputs(app, journey, place) {
  const { state } = app;
  const draft = state.drafts.get(journey.id) || {};
  const update = (field) => (event) => {
    state.drafts.set(journey.id, { ...state.drafts.get(journey.id), [field]: event.target.value });
  };
  const confirmOnEnter = (event) => {
    if (event.key === "Enter") {
      event.preventDefault();
      app.confirmFocused(journey.id);
    }
  };
  const input = (field, label) => h("input.field", {
    type: "time", value: draft[field] || "", "aria-label": label,
    dataset: { focusKey: `${place}-${field}-${journey.id}` },
    oninput: update(field), onkeydown: confirmOnEnter,
  });
  return h("div.times",
    place === "review" ? h("span", "When did you travel?") : null,
    input("departure", "Departure"), h("span.pencil", "to"), input("arrival", "Arrival"),
    h("span.pencil", "optional"));
}

function ticketSection(journey) {
  const rows = [h("dt", "Fare"), h("dd", J.fareText(journey))];
  if (J.viaText(journey)) rows.push(h("dt", "Route"), h("dd", `${journey.originName} → ${journey.destinationName}, ${J.viaText(journey)}`));
  rows.push(h("dt", "Price"), h("dd", [J.formatCHF(journey.priceCents), journey.paymentMethod].filter(Boolean).join(", ")));
  if (journey.timeSource === "validity_window") {
    rows.push(h("dt", "Valid"), h("dd", `${J.dateTime(journey.validFrom)} to ${J.dateTime(journey.validTo)}`));
  }
  const order = [journey.orderNumber, journey.referenceNumber ? `ref. ${journey.referenceNumber}` : ""].filter(Boolean).join(" · ");
  if (order) rows.push(h("dt", "Order"), h("dd", order));
  return h("section", h("h3", "Ticket"), h("dl.kv", rows));
}

function providerInWords(provider = "") {
  if (provider.includes("current timetable topology")) return "Estimated from today's timetable";
  if (provider.includes("local corridor history")) return "Reused from another trip on this corridor";
  if (provider.includes("geOps")) return "Timetable, traced with geOps";
  if (provider.includes("OpenStreetMap")) return "Timetable, refined on the transport network";
  if (provider.includes("stop sequence")) return "Timetable stops, joined in straight lines";
  return provider || "Unknown";
}

function confidenceWord(value) {
  if (value >= 0.85) return "High";
  if (value >= 0.6) return "Medium";
  return value > 0 ? "Low" : "Unknown";
}

function failureAdvice(reason) {
  if (/unavailable|unusable/i.test(reason)) return "The route service did not answer properly. This usually passes; a rebuild later tends to work. The journey still counts, without a distance.";
  if (/rate limit/i.test(reason)) return "The route service asked billett to slow down. Rebuild in a few minutes.";
  if (/Station not found/i.test(reason)) return "The timetable has no station by this name. Fix the station name with Edit; the route then rebuilds itself.";
  if (/invalid/i.test(reason)) return "Edit the journey's times; the route then rebuilds itself.";
  if (/not published/i.test(reason)) return "The timetable for this date is no longer published. A rebuild falls back to today's timetable.";
  if (/No connection/i.test(reason)) return "No connection fits the stations and times. Check them with Edit, or rebuild.";
  return "The route could not be reconstructed. The provider response below says why.";
}

function routeSection(app, journey) {
  if (J.isNetwork(journey)) {
    return h("section", h("h3", "Route"),
      h("p.route-state", "None: the pass is valid across its area, so billett looks no route up for it."));
  }
  if (J.isSupplement(journey)) {
    return h("section", h("h3", "Route"),
      h("p.route-state", "Drawn with the ticket it goes with, so this trip is not counted twice."));
  }
  const rebuild = h("button.btn", {
    type: "button", disabled: J.isRouteActive(journey), onclick: () => app.rebuild([journey.id]),
  }, "Rebuild route", kbd("R"));
  if (J.isRouteActive(journey)) {
    return h("section", h("h3", "Route"),
      h("p.route-state", "Finding a route. The row updates when it is done; nothing to do here."),
      h("div.section-actions", rebuild));
  }
  if (!J.hasRoute(journey)) {
    const reason = J.failureReason(journey);
    return h("section.failed", h("h3", "Route"),
      h("p.route-state.reason", reason),
      h("p.hint-text", failureAdvice(reason)),
      h("div.section-actions", rebuild, /Station|invalid|No connection/i.test(reason)
        ? h("button.btn.quiet", { type: "button", onclick: () => app.openPanel(journey.id, true) }, "Edit", kbd("E"))
        : null),
      journey.routeSummary ? rawDisclosure("Provider response", journey.routeSummary, true) : null);
  }
  const km = J.formatDistance(J.distanceKm(journey));
  const modes = [...J.journeyModes(journey)];
  const estimated = journey.routeStatus === "estimated";
  let counted = "Yes";
  if (J.isUnconfirmed(journey)) counted = "Not yet, the trip is unconfirmed";
  if (J.isExcluded(journey)) counted = "No, you did not travel";
  const rows = [
    h("dt", "Path"), h("dd", `${estimated ? "≈ " : ""}${km}${modes.length ? ` by ${modes.join(" and ")}` : ""}`),
  ];
  const lines = J.routeLines(journey);
  if (lines) rows.push(h("dt", "Lines"), h("dd", lines));
  rows.push(
    h("dt", "Counted"), h("dd", { class: counted === "Yes" ? "" : "pencil" }, counted),
    h("dt", "Source"), h("dd", providerInWords(journey.routeProvider)),
    h("dt", "Confidence"), h("dd", confidenceWord(journey.routeConfidence)),
  );
  const data = [
    `provider: ${journey.routeProvider || "unknown"}`,
    journey.routeDataVersion ? `data version: ${journey.routeDataVersion}` : "",
    `confidence: ${journey.routeConfidence ?? 0}`,
    journey.routeCacheHits ? `cached segments: ${journey.routeCacheHits}` : "",
    journey.routeSummary ? `summary: ${journey.routeSummary}` : "",
    journey.routeExternalNotice || "",
  ].filter(Boolean).join("\n");
  return h("section", h("h3", "Route"),
    sketch(journey),
    estimated ? h("p.hint-text", `The timetable for ${J.shortDate(journey.journeyDate, true)} is no longer published, so the route follows today's timetable between the same stations. It counts in distance and on the map, drawn dashed.`) : null,
    h("dl.kv", rows),
    h("div.section-actions", rebuild),
    rawDisclosure("Route data", data, false));
}

function rawDisclosure(label, text, open) {
  return h("details.raw", { open }, h("summary", label), h("pre", text));
}

// sketch draws the route small, projected into the panel, with the two ends
// marked. It is a picture of the shape, not a map.
function sketch(journey) {
  const lines = [];
  J.forEachRouteLine(journey.routeGeojson, (coordinates) => {
    if (coordinates.length > 1) lines.push(coordinates);
  });
  if (lines.length === 0) return null;
  const points = lines.flat();
  const latitude = points.reduce((sum, point) => sum + point[1], 0) / points.length;
  const scaleX = Math.cos(latitude * Math.PI / 180);
  const xs = points.map((point) => point[0] * scaleX);
  const ys = points.map((point) => point[1]);
  const [minX, maxX, minY, maxY] = [Math.min(...xs), Math.max(...xs), Math.min(...ys), Math.max(...ys)];
  const width = 336;
  const height = 120;
  const pad = 18;
  const scale = Math.min((width - 2 * pad) / Math.max(maxX - minX, 1e-6), (height - 2 * pad) / Math.max(maxY - minY, 1e-6));
  const offsetX = (width - (maxX - minX) * scale) / 2;
  const offsetY = (height - (maxY - minY) * scale) / 2;
  const project = (point) => [
    (offsetX + (point[0] * scaleX - minX) * scale).toFixed(1),
    (height - offsetY - (point[1] - minY) * scale).toFixed(1),
  ];
  const dashed = !J.isConfirmed(journey) || journey.routeStatus === "estimated";
  const first = project(lines[0][0]);
  const last = project(lines.at(-1).at(-1));
  return svg("svg", { class: "sketch", viewBox: `0 0 ${width} ${height}`, role: "img", "aria-label": `Route shape of ${J.routeName(journey)}` },
    lines.map((line) => svg("polyline", {
      points: line.map((point) => project(point).join(",")).join(" "),
      fill: "none", stroke: dashed ? "#8d989d" : "#17242b", "stroke-width": "2",
      "stroke-dasharray": dashed ? "5 4" : null, "stroke-linecap": "round", "stroke-linejoin": "round",
    })),
    [first, last].map(([x, y]) => svg("circle", { cx: x, cy: y, r: "3.5", fill: "#fff", stroke: "#47555c", "stroke-width": "1.5" })));
}

function editForm(app, journey) {
  const field = (label, input) => h("label.form-field", h("span", label), input);
  // What was typed survives the re-renders the route worker causes.
  const draft = app.state.panel.draft || {};
  const value = (name, fallback) => draft[name] ?? fallback;
  const form = h("form.edit",
    {
      oninput: (event) => {
        app.state.panel.draft = Object.fromEntries(new FormData(event.currentTarget));
      },
      onsubmit: async (event) => {
        event.preventDefault();
        const data = new FormData(event.currentTarget);
        const changes = {
          journeyDate: data.get("journeyDate"),
          validFrom: J.zurichRFC3339(data.get("validFrom")),
          validTo: J.zurichRFC3339(data.get("validTo")),
          occurrenceStatus: data.get("occurrenceStatus"),
          timeSource: data.get("timeSource"),
          notes: data.get("notes"),
        };
        if (!J.isNetwork(journey)) {
          changes.originName = data.get("originName");
          changes.destinationName = data.get("destinationName");
          changes.via = String(data.get("via") || "").split(",").map((station) => station.trim()).filter(Boolean);
        }
        await app.save(journey.id, changes);
      },
    },
    h("div.form-grid",
      field("Date", h("input", { name: "journeyDate", type: "date", required: true, value: value("journeyDate", journey.journeyDate), dataset: { focusKey: "edit-date" } })),
      field("Did you travel?", h("select", { name: "occurrenceStatus" },
        [["confirmed", "Yes, confirmed"], ["unconfirmed", "Not confirmed yet"], ["excluded", "Did not travel"]].map(([option, label]) =>
          h("option", { value: option, selected: value("occurrenceStatus", journey.occurrenceStatus) === option }, label)))),
      J.isNetwork(journey) ? null : [
        field("From", h("input", { name: "originName", required: true, value: value("originName", journey.originName), dataset: { focusKey: "edit-origin" } })),
        field("To", h("input", { name: "destinationName", required: true, value: value("destinationName", journey.destinationName), dataset: { focusKey: "edit-destination" } })),
        h("label.form-field.wide", h("span", "Via, separated by commas"),
          h("input", { name: "via", value: value("via", (journey.via || []).join(", ")), dataset: { focusKey: "edit-via" } })),
      ],
      field("Start", h("input", { name: "validFrom", type: "datetime-local", required: true, value: value("validFrom", J.localDateTimeValue(journey.validFrom)), dataset: { focusKey: "edit-from" } })),
      field("End", h("input", { name: "validTo", type: "datetime-local", required: true, value: value("validTo", J.localDateTimeValue(journey.validTo)), dataset: { focusKey: "edit-to" } })),
      field("The times are", h("select", { name: "timeSource" },
        [["recorded", "Recorded by the receipt"], ["user_supplied", "Confirmed by me"], ["validity_window", "Ticket validity only"], ["timetable_estimate", "A timetable estimate"]].map(([option, label]) =>
          h("option", { value: option, selected: value("timeSource", journey.timeSource) === option }, label)))),
      h("label.form-field.wide", h("span", "Notes"), h("textarea", { name: "notes", maxLength: 2000, dataset: { focusKey: "edit-notes" } }, value("notes", journey.notes || "")))),
    h("p.hint-text", "Changing the stations, date or times rebuilds the route. Ticket validity alone never counts as travel time."),
    h("div.actions",
      h("button.btn.primary", { type: "submit" }, "Save changes"),
      h("button.btn.quiet", { type: "button", onclick: () => { app.state.panel = { id: journey.id, editing: false }; app.render(); } }, "Cancel", kbd("Esc"))));
  // Focus the first field once, when the form opens.
  window.requestAnimationFrame(() => {
    if (!form.contains(document.activeElement)) form.querySelector(J.reviewKind(journey) === "failed" ? "[name=originName]" : "input")?.focus({ preventScroll: true });
  });
  return form;
}
