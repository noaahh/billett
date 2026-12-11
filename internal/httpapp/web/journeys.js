// The Journeys view: the period as the title, one sentence of figures, the
// spend strip, and the table. Rows carry no buttons; a row opens the detail
// panel, and the last column speaks only when the row needs a decision.
import { h, kbd, fill } from "./dom.js";
import * as J from "./journey.js";
import { renderPanel } from "./panel.js";

const viewFilters = [
  { key: "all", label: "All", test: () => true },
  { key: "review", label: "Needs a look", test: J.needsReview },
  { key: "excluded", label: "Did not travel", test: J.isExcluded },
  // Only offered when the period has estimated routes; Review links here.
  { key: "estimated", label: "Estimated routes", test: (journey) => journey.routeStatus === "estimated" && !J.isExcluded(journey), optional: true },
];

export function renderJourneysView(app, host) {
  const { state } = app;
  const journeys = filteredJourneys(app);
  const panel = renderPanel(app);
  fill(host,
    periodHeader(app),
    state.selection.size > 0 ? selectionBar(app, journeys.map((journey) => journey.id)) : toolbar(app),
    h("div.body", { class: panel ? "with-panel" : "" },
      h("div.table-area", journeys.length > 0 ? journeyTable(app, journeys) : emptyState(app)),
      panel),
  );
}

export function visibleJourneyRows(app) {
  return filteredJourneys(app).map((journey) => journey.id);
}

function filteredJourneys(app) {
  const { filters } = app.state;
  const filter = viewFilters.find((candidate) => candidate.key === filters.view) || viewFilters[0];
  const query = filters.query.trim().toLocaleLowerCase("de-CH");
  const list = app.periodJourneys().filter((journey) => {
    if (!filter.test(journey)) return false;
    if (filters.mode !== "all" && !J.journeyModes(journey).has(filters.mode)) return false;
    if (query && !searchText(journey).includes(query)) return false;
    return true;
  });
  const direction = filters.sortDir === "asc" ? 1 : -1;
  return list.sort((left, right) => (compare(left, right, filters.sortKey) || compareText(left.id, right.id)) * direction);
}

function compare(left, right, key) {
  if (key === "route") return compareText(J.routeName(left), J.routeName(right));
  if (key === "distance") return J.distanceKm(left) - J.distanceKm(right);
  if (key === "cost") return left.priceCents - right.priceCents;
  return compareText(`${left.journeyDate} ${left.validFrom}`, `${right.journeyDate} ${right.validFrom}`);
}

function compareText(left, right) {
  return String(left).localeCompare(String(right), "de-CH", { numeric: true, sensitivity: "base" });
}

function searchText(journey) {
  return [
    journey.originName, journey.destinationName, ...(journey.via || []), journey.journeyDate, J.shortDate(journey.journeyDate, true),
    journey.fareProduct, journey.fareReduction, journey.travelClass, journey.notes, journey.routeFailure,
    J.isObserved(journey) ? "easyride" : "",
  ].filter(Boolean).join(" ").toLocaleLowerCase("de-CH");
}

// Period header.

function periodHeader(app) {
  const { state } = app;
  const period = state.period;
  const scope = (key, label) => h("button", {
    type: "button", class: period.scope === key ? "on" : "", "aria-pressed": String(period.scope === key),
    onclick: () => app.setScope(key),
  }, label);
  const step = (direction, label, symbol) => h("button.step", {
    type: "button", "aria-label": label, disabled: !app.canStep(direction), onclick: () => app.stepPeriod(direction),
  }, symbol);
  const stepping = period.scope !== "all";
  return h("div.period",
    h("div.period-main",
      h("h1",
        stepping ? step(-1, period.scope === "year" ? "Previous year" : "Previous month", "‹") : null,
        h("span.title", app.periodLabel()),
        stepping ? step(1, period.scope === "year" ? "Next year" : "Next month", "›") : null,
        h("span.scope", { role: "group", "aria-label": "Period" }, scope("month", "Month"), scope("year", "Year"), scope("all", "All time"))),
      h("p.summary", summarySentence(app.periodJourneys(), app.periodLabel()))),
    spendStrip(app));
}

// The sentence states the data rules the old tiles hid: travel counts
// confirmed trips, spend counts every ticket, including the ones not
// confirmed yet and the ones not travelled.
export function summarySentence(journeys, label) {
  if (journeys.length === 0) return [`No journeys in ${label === "All time" ? "your log yet" : label}.`];
  const confirmed = journeys.filter((journey) => J.isConfirmed(journey) && J.isTrip(journey));
  const km = confirmed.reduce((sum, journey) => sum + J.distanceKm(journey), 0);
  const minutes = confirmed.reduce((sum, journey) => sum + J.durationMinutes(journey), 0);
  const spend = journeys.reduce((sum, journey) => sum + journey.priceCents, 0);
  const open = journeys.filter((journey) => J.isUnconfirmed(journey) && J.isTrip(journey)).length;
  const notTravelled = journeys.filter(J.isExcluded).length;
  const fig = (text) => h("span.fig", text);
  const parts = [
    fig(J.plural(confirmed.length, "journey")), ", ", fig(J.formatTotalDistance(km)),
    " and ", fig(J.formatHours(minutes)), " on the move. ",
    fig(J.formatCHF(spend)), ` spent on ${J.plural(journeys.length, "ticket")}`,
  ];
  const clauses = [];
  if (open > 0) clauses.push(`${open} of them not yet confirmed`);
  if (notTravelled > 0) clauses.push(`${notTravelled} not travelled`);
  if (clauses.length > 0) parts.push(`, ${clauses.join(" and ")}`);
  parts.push(".");
  return parts;
}

function spendStrip(app) {
  const { state } = app;
  const period = state.period;
  const today = J.todayISO();
  let bars;
  let caption;
  if (period.scope === "all") {
    const years = [...new Set(state.journeys.map((journey) => journey.journeyDate.slice(0, 4)))].sort().slice(-12);
    const totals = years.map((year) => state.journeys.filter((journey) => journey.journeyDate.startsWith(year)).reduce((sum, journey) => sum + journey.priceCents, 0));
    bars = years.map((year, index) => ({
      value: totals[index], label: `'${year.slice(2)}`, on: true, future: false,
      title: `${year}, ${J.formatCHF(totals[index])}`,
      pick: () => app.setPeriod({ scope: "year", year: Number(year), month: period.month || 1 }),
    }));
    caption = "Spend per year";
  } else {
    const year = String(period.year);
    bars = J.monthInitials.map((initial, index) => {
      const key = `${year}-${String(index + 1).padStart(2, "0")}`;
      const value = state.journeys.filter((journey) => journey.journeyDate.startsWith(key)).reduce((sum, journey) => sum + journey.priceCents, 0);
      return {
        value, label: initial, title: `${J.monthNames[index]} ${year}, ${J.formatCHF(value)}`,
        on: period.scope === "year" || period.month === index + 1,
        future: key > today.slice(0, 7),
        pick: () => app.setPeriod({ scope: "month", year: period.year, month: index + 1 }),
      };
    });
    caption = `Spend per month, ${year}`;
  }
  const maximum = Math.max(1, ...bars.map((bar) => bar.value));
  return h("div.strip-wrap",
    h("div.strip", { role: "group", "aria-label": caption, style: { "--columns": String(bars.length) } },
      bars.map((bar) => h("button.bar-col", {
        type: "button", title: bar.title, "aria-label": bar.title, "aria-pressed": String(bar.on && period.scope === "month"),
        class: [bar.on ? "on" : "", bar.future ? "future" : ""].join(" "), onclick: bar.pick,
      },
      h("i.bar", { style: { "--h": `${bar.future && bar.value === 0 ? 8 : Math.max(bar.value > 0 ? 3 : 1, Math.round((bar.value / maximum) * 40))}px` } }),
      h("span.lbl", bar.label)))),
    h("div.strip-caption", caption));
}

// Toolbar and selection bar.

function toolbar(app) {
  const { state } = app;
  const period = app.periodJourneys();
  const filterButton = (filter) => {
    const count = period.filter(filter.test).length;
    if (filter.optional && count === 0 && state.filters.view !== filter.key) return null;
    return h("button", {
      type: "button", class: state.filters.view === filter.key ? "on" : "", "aria-pressed": String(state.filters.view === filter.key),
      onclick: () => {
        state.filters.view = filter.key;
        state.focusId = null;
        app.render();
      },
    }, filter.label, h("span.n", String(count)));
  };
  return h("div.tools",
    h("label.search",
      h("span.visually-hidden", "Find a journey"),
      h("input#search", {
        type: "search", placeholder: "Search stations, tickets, dates", value: state.filters.query, autocomplete: "off",
        dataset: { focusKey: "search" },
        oninput: (event) => {
          state.filters.query = event.target.value;
          app.render();
        },
      }),
      kbd("/")),
    h("div.views", { role: "group", "aria-label": "Show" }, viewFilters.map(filterButton)),
    h("div.right",
      h("select.select", {
        "aria-label": "Transport mode",
        onchange: (event) => {
          state.filters.mode = event.target.value;
          app.render();
        },
      }, [["all", "All modes"], ["rail", "Rail"], ["bus", "Bus"], ["tram", "Tram"], ["other", "Other"]].map(([value, label]) =>
        h("option", { value, selected: state.filters.mode === value }, label))),
      exportMenu(app)));
}

function exportMenu(app) {
  const { state } = app;
  return h("div.export",
    h("button.btn.quiet", {
      type: "button", "aria-expanded": String(state.exportOpen), "aria-haspopup": "true",
      onclick: () => {
        state.exportOpen = !state.exportOpen;
        app.render();
      },
    }, "Export"),
    state.exportOpen
      ? h("div.menu", { role: "menu" },
        h("p.menu-note", "The whole log, every period"),
        [["json", "JSON"], ["csv", "CSV"], ["geojson", "GeoJSON"]].map(([format, label]) =>
          h("a", {
            role: "menuitem", href: `/api/export?format=${format}`, download: "",
            onclick: () => {
              state.exportOpen = false;
              window.setTimeout(app.render);
            },
          }, label)))
      : null);
}

// selectionBar replaces the toolbar while rows are selected. Each verb
// counts only the rows it applies to.
export function selectionBar(app, rows) {
  const { state } = app;
  const selected = [...state.selection].map((id) => state.byId.get(id)).filter(Boolean);
  const spend = selected.reduce((sum, journey) => sum + journey.priceCents, 0);
  const toConfirm = selected.filter((journey) => !J.isConfirmed(journey));
  const toExclude = selected.filter((journey) => !J.isExcluded(journey));
  const toRebuild = selected.filter(J.routeNeedsRebuild);
  const alreadyConfirmed = selected.length - toConfirm.length;
  const ids = (list) => list.map((journey) => journey.id);
  return h("div.selbar", { role: "toolbar", "aria-label": "Selected journeys" },
    h("button.box.on", { type: "button", "aria-label": "Clear selection", onclick: () => app.clearSelection() }),
    h("span.what", `${selected.length} selected`, h("span", J.formatCHF(spend))),
    h("button.btn.primary", { type: "button", disabled: toConfirm.length === 0, onclick: () => app.confirm(ids(toConfirm)) },
      toConfirm.length === 0 ? "Confirm trips" : `Confirm ${J.plural(toConfirm.length, "trip")}`, kbd("C")),
    h("button.btn", { type: "button", disabled: toExclude.length === 0, onclick: () => app.exclude(ids(toExclude)) },
      toExclude.length === selected.length ? "Did not travel" : `Did not travel, ${toExclude.length}`, kbd("X")),
    toRebuild.length > 0
      ? h("button.btn", { type: "button", onclick: () => app.rebuild(ids(toRebuild)) }, `Rebuild ${J.plural(toRebuild.length, "route")}`)
      : null,
    h("button.btn.quiet", { type: "button", onclick: () => app.clearSelection() }, "Clear", kbd("Esc")),
    alreadyConfirmed > 0 && toConfirm.length > 0
      ? h("span.sel-note", `${alreadyConfirmed} of the ${selected.length} ${alreadyConfirmed === 1 ? "is" : "are"} already confirmed`)
      : null,
    rows.length > selected.length
      ? h("button.btn.quiet.sel-all", { type: "button", onclick: () => { rows.forEach((id) => state.selection.add(id)); app.render(); } }, `Select all ${rows.length}`)
      : null);
}

// Table.

function journeyTable(app, journeys) {
  const { state } = app;
  const rows = journeys.map((journey) => journey.id);
  const byDate = state.filters.sortKey === "date";
  const withYear = state.period.scope === "all";
  const header = (key, label, className = "") => {
    const sorted = state.filters.sortKey === key;
    const arrow = sorted ? (state.filters.sortDir === "desc" ? " ↓" : " ↑") : "";
    return h("th", { class: [className, sorted ? "sorted" : ""].join(" "), "aria-sort": sorted ? (state.filters.sortDir === "desc" ? "descending" : "ascending") : "none" },
      h("button.sort", {
        type: "button",
        onclick: () => {
          state.filters.sortDir = sorted ? (state.filters.sortDir === "desc" ? "asc" : "desc") : (key === "route" ? "asc" : "desc");
          state.filters.sortKey = key;
          app.render();
        },
      }, label + arrow));
  };
  let previousDate = null;
  const body = journeys.map((journey) => {
    const firstOfDay = !byDate || journey.journeyDate !== previousDate;
    previousDate = journey.journeyDate;
    return journeyRow(app, journey, { firstOfDay, withYear, rows });
  });
  return h("table.j.log",
    h("thead", h("tr",
      h("th.mark", h("span.visually-hidden", "Needs a look")),
      h("th.chk", h("span.visually-hidden", "Select")),
      header("date", "Date", "date-h"),
      h("th.time-h", "Time"),
      header("route", "Route"),
      h("th.ticket", "Ticket"),
      header("distance", "Distance", "num"),
      header("cost", "CHF", "num"),
      h("th.note", h("span.visually-hidden", "Needs")))),
    h("tbody", body));
}

function journeyRow(app, journey, { firstOfDay, withYear, rows }) {
  const { state } = app;
  const time = J.timeCell(journey);
  const distance = J.distanceCell(journey);
  const note = J.noteCell(journey);
  const ticket = J.ticketName(journey);
  const flagged = J.needsReview(journey);
  const selected = state.selection.has(journey.id);
  const classes = [
    firstOfDay ? "first" : "",
    J.isUnconfirmed(journey) ? "unconf" : "",
    J.isExcluded(journey) ? "excl" : "",
    state.panel.id === journey.id ? "picked" : "",
    state.focusId === journey.id ? "focus" : "",
    selected ? "checked" : "",
    flagged ? "flag" : "",
  ].filter(Boolean).join(" ");
  return h("tr", {
    class: classes, tabIndex: 0, dataset: { row: journey.id }, "aria-selected": String(selected),
    "aria-label": `${J.routeName(journey)}, ${J.longDate(journey.journeyDate)}`,
    onclick: (event) => {
      if (event.target.closest("button, a, input")) return;
      if (event.shiftKey) {
        app.toggleSelect(journey.id, true, rows);
        return;
      }
      app.openPanel(journey.id);
    },
    onkeydown: (event) => {
      if (event.key === "Enter" && event.target === event.currentTarget) {
        event.stopPropagation();
        app.openPanel(journey.id);
      }
    },
  },
  h("td.mark", flagged ? h("i", { title: "Needs a look" }) : null),
  h("td.chk", h("button.box", {
    type: "button", class: selected ? "on" : "", "aria-pressed": String(selected), "aria-label": `Select ${J.routeName(journey)}`,
    onclick: (event) => app.toggleSelect(journey.id, event.shiftKey, rows),
  })),
  h("td.date", { class: firstOfDay ? "" : "repeat" },
    h("span.dow", J.weekday(journey.journeyDate)), J.shortDate(journey.journeyDate, withYear)),
  h("td.time", { class: time.tone }, time.text),
  h("td.route", h("span", J.routeName(journey)),
    J.viaText(journey) ? h("span.via.pencil", { title: J.viaText(journey) }, ` ${J.viaText(journey, true)}`) : null),
  h("td.ticket", ticket.name, ticket.detail ? h("span.red", ` ${ticket.detail}`) : null),
  h("td.dist.num", { class: distance.tone }, distance.text),
  h("td.cost.num", J.formatCHF(journey.priceCents, false)),
  h("td.note", { class: note.tone }, note.text));
}

function emptyState(app) {
  const { state } = app;
  const filtered = state.filters.query || state.filters.view !== "all" || state.filters.mode !== "all";
  if (state.journeys.length === 0) {
    return h("div.empty",
      h("h2", "No journeys yet"),
      h("p", "Import SBB receipt emails with the Import button or by dropping .eml files on the page, or connect Gmail to have them arrive on their own."));
  }
  if (filtered) {
    return h("div.empty",
      h("h2", "No journeys match"),
      h("p", `Nothing in ${app.periodLabel()} matches these filters.`),
      h("button.btn", {
        type: "button",
        onclick: () => {
          Object.assign(state.filters, { query: "", view: "all", mode: "all" });
          app.render();
        },
      }, "Clear filters"));
  }
  return h("div.empty", h("h2", `No journeys in ${app.periodLabel()}`), h("p", "Step to another period, or pick a month in the spend strip."));
}
