// The status bar: one line, sticky to the bottom of the window, for what runs
// in the background. Gmail, the last import, and route work with a hairline
// along the top edge. Red only when Gmail polling fails. On a phone it shows
// the most important item and opens a sheet with the rest.
import { h, fill } from "./dom.js";
import * as J from "./journey.js";

const docsUrl = "https://github.com/noaahh/billett#connect-gmail";

export function gmailStatus(app) {
  const polling = app.state.health?.mailPolling;
  if (!app.state.health) return { text: "Status unavailable", tone: "pencil" };
  if (!polling || !polling.configured) return { text: "Gmail polling off", tone: "pencil" };
  const connect = polling.reconnectAvailable
    ? { label: polling.state === "never_connected" ? "Connect Gmail" : "Reconnect Gmail", run: app.connectGmail }
    : null;
  if (polling.state === "never_connected") return { text: "Gmail not connected", tone: "pencil", action: connect };
  const succeeded = polling.lastSuccessAt ? J.dateTime(polling.lastSuccessAt) : "";
  if (polling.state === "failing" || polling.healthy === false) {
    return {
      text: succeeded ? `Gmail not reached since ${succeeded}` : "Gmail not reached yet",
      tone: "warn", action: connect, title: polling.lastError || "",
    };
  }
  if (!succeeded) return { text: "Gmail connected, first check pending", tone: "", check: true };
  return { text: `Gmail checked ${J.dateTime(polling.lastSuccessAt).replace(`${J.shortDate(J.todayISO())} `, "")}`, tone: "", check: true };
}

// The last import, and how many messages arrived with it.
export function lastImport(app) {
  const items = app.state.ingestions?.ingestions || [];
  if (!app.state.ingestions) return { text: "Import log unavailable", tone: "pencil" };
  if (items.length === 0) return { text: "No imports yet", tone: "pencil" };
  const latest = Date.parse(items[0].lastAttemptAt);
  const batch = items.filter((item) => item.sourceKind === items[0].sourceKind && latest - Date.parse(item.lastAttemptAt) < 10 * 60 * 1000);
  return { text: `Last import ${J.dateTime(items[0].lastAttemptAt)}, ${J.plural(batch.length, "receipt")}`, tone: "" };
}

function routeWork(app) {
  const { routeWork: work, journeys } = app.state;
  if (work.batch) {
    const left = journeys.filter(J.isRouteActive).length;
    const total = Math.max(work.batch.ids.size, left);
    return {
      text: total > left ? `Finding routes, ${left} of ${total} left` : `Finding routes, ${left} left`,
      progress: total > 0 ? (total - left) / total : 0,
    };
  }
  if (work.finished) {
    const { found, failed } = work.finished;
    return {
      text: `${J.plural(found, "route")} found${failed > 0 ? `, ${failed} failed` : ""}`,
      link: failed > 0 ? { label: "see Review", run: () => app.go("review") } : null,
    };
  }
  return null;
}

export function renderStatusBar(app, host) {
  const { state } = app;
  const gmail = gmailStatus(app);
  const imported = lastImport(app);
  const work = routeWork(app);
  // On a phone only one item fits: a failing Gmail first, then route work,
  // then the last Gmail check.
  const primary = gmail.tone === "warn" ? "gmail" : work ? "work" : "gmail";
  const action = (item) => item.action
    ? [" · ", h("button.link", { type: "button", onclick: item.action.run }, item.action.label)]
    : null;
  const item = (key, content, tone = "") => h("span.sb-item", { class: [tone, key === primary ? "primary" : ""].join(" "), dataset: { item: key } }, content);
  const items = [
    item("gmail", [h("span", { title: gmail.title || null }, gmail.text), action(gmail)], gmail.tone),
    item("import", imported.text, imported.tone),
  ];
  if (work) {
    items.push(item("work", [work.text, work.link ? [", ", h("button.link", { type: "button", onclick: work.link.run }, work.link.label)] : null]));
  }
  fill(host,
    work?.progress !== undefined ? h("div.sb-progress", { role: "progressbar", "aria-label": "Route work", "aria-valuemin": "0", "aria-valuemax": "100", "aria-valuenow": String(Math.round(work.progress * 100)) },
      h("i", { style: { width: `${Math.max(4, Math.round(work.progress * 100))}%` } })) : null,
    ...items,
    h("span.sb-right", "Stored locally in SQLite · ", h("a", { href: docsUrl, target: "_blank", rel: "noreferrer" }, "Setup docs")),
    h("button.sb-more", {
      type: "button", "aria-expanded": String(Boolean(state.statusSheet)),
      onclick: () => {
        state.statusSheet = !state.statusSheet;
        app.renderChrome();
      },
    }, state.statusSheet ? "Close ▾" : "More ▴"),
    state.statusSheet ? statusSheet(app, gmail, imported, work) : null,
  );
  host.classList.toggle("warn", gmail.tone === "warn");
}

function statusSheet(app, gmail, imported, work) {
  const row = (label, side) => h("div.it", h("span", label), side);
  return h("div.sb-sheet", { role: "dialog", "aria-label": "Background status" },
    work ? row(work.text, null) : null,
    row(gmail.text, gmail.action
      ? h("button.btn.quiet", { type: "button", onclick: gmail.action.run }, gmail.action.label)
      : gmail.check ? h("button.btn.quiet", { type: "button", onclick: app.checkGmailNow }, "Check now") : null),
    row(imported.text, null),
    row(h("span.pencil", "Stored locally in SQLite"), h("a.btn.quiet", { href: docsUrl, target: "_blank", rel: "noreferrer" }, "Setup docs")));
}
