// The Review view: everything that waits for a decision, one decision per
// row, ordered by what each decision unlocks. Tickets to confirm change the
// totals, timing checks refine them, failed routes are mostly the machine's.
import { h, kbd, fill } from "./dom.js";
import * as J from "./journey.js";
import { renderPanel, timeInputs } from "./panel.js";
import { selectionBar } from "./journeys.js";

function scoped(app, journey) {
  return app.state.review.scope === "all" || app.inPeriod(journey);
}

function byDateDesc(left, right) {
  return `${right.journeyDate} ${right.validFrom}`.localeCompare(`${left.journeyDate} ${left.validFrom}`) || left.id.localeCompare(right.id);
}

// The section a decided row folds into: a ticket decision, or a kept timing.
function receiptSection(receipt, id) {
  const previous = receipt.entry.previous.find((item) => item.id === id);
  return previous && "occurrenceStatus" in previous ? "tickets" : "timing";
}

function sections(app) {
  const { state } = app;
  const all = state.journeys.filter((journey) => scoped(app, journey));
  const receipts = (section) => [...state.review.receipts.entries()]
    .filter(([id, receipt]) => receiptSection(receipt, id) === section && state.byId.has(id))
    .map(([id]) => state.byId.get(id));
  const confirm = all.filter((journey) => J.reviewKind(journey) === "confirm");
  const waiting = all.filter((journey) => J.reviewKind(journey) === "waiting").sort(byDateDesc).reverse();
  const tickets = [...confirm, ...receipts("tickets")].sort(byDateDesc);
  const timing = [...all.filter((journey) => J.reviewKind(journey) === "timing"), ...receipts("timing")].sort(byDateDesc);
  const failed = all.filter((journey) => J.reviewKind(journey) === "failed"
    || (J.isRouteActive(journey) && state.review.rebuilding.has(journey.id)));
  const groups = new Map();
  for (const journey of failed.sort(byDateDesc)) {
    const reason = J.isRouteActive(journey) ? (state.review.rebuilding.get(journey.id) || "Being rebuilt") : J.failureReason(journey);
    if (!groups.has(reason)) groups.set(reason, []);
    groups.get(reason).push(journey);
  }
  const estimated = all.filter((journey) => journey.routeStatus === "estimated" && !J.isExcluded(journey));
  return { tickets, waiting, confirm, timing, groups, failed, estimated };
}

// reviewRows lists the rows J and K walk through, top to bottom.
export function reviewRows(app) {
  const { tickets, waiting, timing, groups } = sections(app);
  return [...tickets, ...waiting, ...timing, ...[...groups.values()].flat()].map((journey) => journey.id);
}

export function renderReviewView(app, host) {
  const { state } = app;
  const parts = sections(app);
  const open = parts.confirm.length + parts.timing.filter((journey) => !state.review.receipts.has(journey.id)).length
    + parts.failed.filter((journey) => !J.isRouteActive(journey)).length;
  const rows = reviewRows(app).filter((id) => !state.review.receipts.has(id));
  if (!state.review.focusId || !rows.includes(state.review.focusId)) state.review.focusId = rows[0] || null;
  const panel = renderPanel(app);
  const scopeButton = (key, label) => h("button", {
    type: "button", class: state.review.scope === key ? "on" : "", "aria-pressed": String(state.review.scope === key),
    onclick: () => {
      state.review.scope = key;
      app.render();
    },
  }, label);

  const main = [];
  if (parts.tickets.length + parts.waiting.length > 0) main.push(ticketSection(app, parts));
  if (parts.timing.length > 0) main.push(timingSection(app, parts.timing));
  if (parts.groups.size > 0 || state.review.rebuild) main.push(failedSection(app, parts));
  if (main.length === 0) {
    main.push(h("div.empty", h("h2", "Nothing needs a decision"),
      h("p", "New tickets land here once their travel date has passed, along with trips whose timing or route needs a look.")));
  }
  if (parts.estimated.length > 0) {
    main.push(h("p.quiet-line",
      `Not in this list: ${J.plural(parts.estimated.length, "route")} estimated from the current timetable, for dates whose timetable is no longer published. They count in distance and show as ≈ in the table. `,
      h("a", {
        href: "./",
        onclick: (event) => {
          event.preventDefault();
          state.filters.view = "estimated";
          if (state.review.scope === "all") app.state.period = { ...app.state.period, scope: "all" };
          app.go("journeys");
        },
      }, "Show them in Journeys")));
  }
  main.push(h("div.rv-foot", { "aria-label": "Keyboard shortcuts" },
    [["J K", "move"], ["Enter", "open"], ["C", "confirm"], ["X", "did not travel"], ["E", "edit"], ["R", "rebuild route"], ["Space", "select"], ["U", "undo"]]
      .map(([keys, label]) => h("span", keys.split(" ").map(kbd), ` ${label}`))));

  fill(host,
    h("div.rv-head",
      h("div",
        h("h1", "Review"),
        h("p.summary", open === 0
          ? "Nothing waits for a decision."
          : `${J.plural(open, "journey")} ${open === 1 ? "needs" : "need"} a decision. Spend already includes these tickets. Distance and time wait until a trip is confirmed.`)),
      h("div.scope", { role: "group", "aria-label": "Period" }, scopeButton("all", "All periods"), scopeButton("period", app.periodLabel()))),
    state.selection.size > 0 ? selectionBar(app, rows) : null,
    h("div.body.rv-body", { class: panel ? "with-panel" : "" }, h("div.rv-main", main), panel));
}

function sectionHeader(title, count, why, action) {
  return h("header", h("h2", title, h("span.n", String(count))), h("span.why", why), action ? h("div.act", action) : null);
}

function rowClasses(app, journey, extra = "") {
  const { state } = app;
  return [extra, state.review.focusId === journey.id ? "focus" : "", state.selection.has(journey.id) ? "checked" : "",
    state.panel.id === journey.id ? "picked" : ""].filter(Boolean).join(" ");
}

function rowHandlers(app, journey, rows) {
  return {
    tabIndex: 0,
    dataset: { row: journey.id },
    onclick: (event) => {
      if (event.target.closest("button, a, input, summary, details")) return;
      if (event.shiftKey) {
        app.toggleSelect(journey.id, true, rows);
        return;
      }
      app.state.review.focusId = journey.id;
      app.render();
    },
  };
}

function dateCell(journey) {
  return h("td.date", h("span.dow", J.weekday(journey.journeyDate)), J.shortDate(journey.journeyDate, journey.journeyDate.slice(0, 4) !== J.todayISO().slice(0, 4)));
}

function ticketCell(journey) {
  const ticket = J.ticketName(journey);
  return h("td.ticket", ticket.name, ticket.detail ? h("span.red", ` ${ticket.detail}`) : null);
}

function receiptRow(app, journey) {
  const receipt = app.state.review.receipts.get(journey.id);
  return h("tr.done", { dataset: { row: journey.id } },
    h("td.lead"), dateCell(journey),
    h("td.route", { colSpan: 4 }, receipt.text),
    h("td.keys", h("button.link.undo", { type: "button", onclick: () => app.undo(receipt.entry) }, "Undo"), kbd("U")));
}

// Hints give the one fact that usually settles a ticket, from data billett
// already has.
function ticketHint(app, journey) {
  const all = app.state.journeys;
  if (J.reviewKind(journey) === "waiting") {
    const tomorrow = new Date(Date.parse(`${J.todayISO()}T12:00:00Z`) + 86400000).toISOString().slice(0, 10);
    return `Travel date is ${journey.journeyDate === tomorrow ? "tomorrow" : J.shortDate(journey.journeyDate)}, asks after that`;
  }
  if (journey.orderNumber) {
    const siblings = all.filter((other) => other.id !== journey.id && other.orderNumber === journey.orderNumber);
    const reverse = J.isNetwork(journey) ? null : siblings.find((other) => !J.isNetwork(other)
      && other.originName === journey.destinationName && other.destinationName === journey.originName);
    if (reverse) {
      const outward = `${journey.validFrom}${journey.id}` < `${reverse.validFrom}${reverse.id}`;
      return outward ? "Bought together with the return" : "Bought together with the outward trip";
    }
    if (siblings.length > 0) return `Bought together with ${J.plural(siblings.length, "other ticket")}`;
  }
  const sameDay = all.find((other) => J.isObserved(other) && other.journeyDate === journey.journeyDate);
  if (sameDay) return `EasyRide ${J.routeName(sameDay)} that day`;
  if (J.isNetwork(journey)) return "A pass without a fixed route, so it is never mapped";
  const corridor = [journey.originName, journey.destinationName].sort().join("|");
  const before = all.filter((other) => other.id !== journey.id && J.isConfirmed(other)
    && [other.originName, other.destinationName].sort().join("|") === corridor).length;
  return before === 0 ? "First time on this route" : `Travelled ${J.plural(before, "time")} on this route before`;
}

function ticketSection(app, parts) {
  const { state } = app;
  const rows = reviewRows(app);
  const body = [];
  for (const journey of [...parts.tickets, ...parts.waiting]) {
    if (state.review.receipts.has(journey.id)) {
      body.push(receiptRow(app, journey));
      continue;
    }
    const waiting = J.reviewKind(journey) === "waiting";
    const focused = state.review.focusId === journey.id;
    body.push(h("tr", { class: rowClasses(app, journey, waiting ? "waiting" : ""), ...rowHandlers(app, journey, rows) },
      h("td.lead"), dateCell(journey),
      h("td.route", J.routeName(journey)),
      ticketCell(journey),
      h("td.cost.num", J.formatCHF(journey.priceCents, false)),
      h("td.hint", ticketHint(app, journey)),
      h("td.keys", focused ? null : h("span.key-hint", "C X E"))));
    if (focused) body.push(ticketExpansion(app, journey));
  }
  const selectable = parts.confirm.map((journey) => journey.id);
  return h("section.rv-sec",
    sectionHeader("Tickets to confirm", parts.confirm.length, "Bought, but did you travel?",
      selectable.length > 1
        ? h("button.btn.quiet", { type: "button", onclick: () => { selectable.forEach((id) => state.selection.add(id)); app.render(); } }, "Select all")
        : null),
    reviewTable(body));
}

function ticketExpansion(app, journey) {
  const planned = J.hasRoute(journey)
    ? [`${J.formatDistance(J.distanceKm(journey))}`, J.routeLines(journey)].filter(Boolean).join(", ")
    : (J.isRouteActive(journey) ? "finding route" : "no route yet");
  return h("tr.expand", h("td.lead"), h("td", { colSpan: 6 },
    h("div.xp",
      h("div",
        h("dl.facts",
          h("div", h("dt", "Valid"), h("dd", `${J.dateTime(journey.validFrom)} to ${J.dateTime(journey.validTo)}`)),
          h("div", h("dt", "Imported"), h("dd", J.dateTime(journey.createdAt))),
          h("div", h("dt", "Planned route"), h("dd", planned))),
        timeInputs(app, journey, "review")),
      h("div.acts",
        h("button.btn.primary", { type: "button", onclick: () => app.confirmFocused(journey.id) }, "Confirm trip", kbd("C")),
        h("button.btn", { type: "button", onclick: () => app.exclude([journey.id]) }, "Did not travel", kbd("X")),
        h("button.btn.quiet", { type: "button", onclick: () => app.openPanel(journey.id, true) }, "Edit", kbd("E"))))));
}

function timingHint(journey) {
  const noon = J.zurichRFC3339(`${journey.journeyDate}T12:00`);
  const inside = Date.parse(journey.validFrom) <= Date.parse(noon) && Date.parse(noon) <= Date.parse(journey.validTo);
  return `No departure time on the receipt. billett picked the connection closest to ${inside ? "noon" : "the start of validity"}.`;
}

function timingSection(app, journeys) {
  const { state } = app;
  const rows = reviewRows(app);
  const open = journeys.filter((journey) => !state.review.receipts.has(journey.id));
  const body = journeys.map((journey) => {
    if (state.review.receipts.has(journey.id)) return receiptRow(app, journey);
    const time = J.timeCell(journey);
    return h("tr", { class: rowClasses(app, journey), ...rowHandlers(app, journey, rows) },
      h("td.lead"), dateCell(journey),
      h("td.route", J.routeName(journey)),
      h("td.time", { class: time.tone }, time.text),
      h("td.cost.num", J.formatCHF(journey.priceCents, false)),
      h("td.hint", timingHint(journey)),
      h("td.keys",
        h("button.btn", { type: "button", onclick: () => app.keepTiming(journey.id) }, "Looks right", kbd("C")),
        h("button.btn.quiet", { type: "button", onclick: () => app.openPanel(journey.id, true) }, "Set times", kbd("E"))));
  });
  return h("section.rv-sec",
    sectionHeader("Check timing", open.length, "The route is drawn, but the connection was a guess."),
    reviewTable(body));
}

const groupAdvice = [
  [/unavailable|unusable/i, "usually passes on retry", "rebuild"],
  [/rate limit/i, "wait a few minutes, then rebuild", "rebuild"],
  [/Station not found/i, "fix the station name, then it rebuilds itself", "edit"],
  [/invalid/i, "fix the times, then it rebuilds itself", "edit"],
  [/not published/i, "a rebuild falls back to today's timetable", "rebuild"],
  [/No connection/i, "check the stations and times", "edit"],
];

function failedSection(app, parts) {
  const { state } = app;
  const rows = reviewRows(app);
  const rebuild = state.review.rebuild;
  const running = rebuild && [...rebuild.ids].some((id) => state.byId.get(id) && J.isRouteActive(state.byId.get(id)));
  let result = null;
  if (rebuild && running) {
    result = rebuild.queued > 0
      ? `Queued ${J.plural(rebuild.queued, "route")}. Progress shows in the status bar; rows update when each one finishes. Pressing the button again queues nothing twice.`
      : `Nothing new to queue. ${rebuild.active > 0 ? `All ${rebuild.active} are already being rebuilt.` : ""}`;
  } else if (rebuild) {
    const outcome = [...rebuild.ids].map((id) => state.byId.get(id)).filter(Boolean);
    const matched = outcome.filter((journey) => journey.routeStatus === "matched" || journey.routeStatus === "ambiguous").length;
    const estimated = outcome.filter((journey) => journey.routeStatus === "estimated").length;
    const failing = outcome.filter((journey) => journey.routeStatus === "error");
    const done = matched + estimated;
    const pieces = [];
    if (done > 0) {
      const how = [matched > 0 ? `${matched} matched` : "", estimated > 0 ? `${estimated} estimated from today's timetable` : ""].filter(Boolean).join(", ");
      pieces.push(`${done} rebuilt: ${how}.`);
    }
    if (failing.length > 0) {
      const reasons = [...new Set(failing.map(J.failureReason))].join("; ");
      pieces.push(`${failing.length} still failing: ${reasons}.`);
    }
    result = pieces.join(" ") || "Nothing was queued.";
  }
  const groupsBody = [];
  for (const [reason, journeys] of parts.groups) {
    const active = journeys.every(J.isRouteActive);
    const [, advice, action] = groupAdvice.find(([pattern]) => pattern.test(reason)) || [null, "", "rebuild"];
    const ids = journeys.map((journey) => journey.id);
    let button = null;
    if (active) {
      button = h("span.pencil", "Queued");
    } else if (action === "edit") {
      button = h("button.btn", { type: "button", onclick: () => app.openPanel(ids[0], true) }, /Station/i.test(reason) ? "Edit station" : "Edit", kbd("E"));
    } else {
      button = h("button.btn", { type: "button", onclick: () => { app.rebuild(ids); } },
        journeys.length > 1 ? `Rebuild ${journeys.length}` : "Rebuild");
    }
    groupsBody.push(h("tr.group-row",
      h("td.lead"),
      h("td", { colSpan: 5 }, h("span.reason", reason), h("span.pencil", ` · ${J.plural(journeys.length, "journey")}${advice ? ` · ${advice}` : ""}`)),
      h("td.gact", button)));
    for (const journey of journeys) {
      groupsBody.push(h("tr", { class: rowClasses(app, journey), ...rowHandlers(app, journey, rows) },
        h("td.lead"), dateCell(journey),
        h("td.route", J.routeName(journey)),
        ticketCell(journey),
        h("td.cost.num", J.formatCHF(journey.priceCents, false)),
        h("td.hint", { colSpan: 2 }, J.isRouteActive(journey)
          ? h("span.pencil", "finding route")
          : journey.routeSummary ? h("details.raw", h("summary", "Provider response"), h("pre", journey.routeSummary)) : null)));
    }
  }
  const showButton = !running && parts.failed.some((journey) => !J.isRouteActive(journey));
  return h("section.rv-sec",
    sectionHeader("Routes that failed", parts.failed.filter((journey) => !J.isRouteActive(journey)).length, "The trip counts, but has no distance yet.",
      showButton ? h("button.btn", { type: "button", onclick: () => app.rebuildAllFailed() }, "Rebuild all failed routes") : null),
    result ? h("p.result", { role: "status" }, result) : null,
    groupsBody.length > 0 ? reviewTable(groupsBody) : null);
}

function reviewTable(body) {
  return h("table.j.rv",
    h("colgroup", h("col.c-lead"), h("col.c-date"), h("col.c-route"), h("col.c-ticket"), h("col.c-cost"), h("col.c-hint"), h("col.c-keys")),
    h("tbody", body));
}
