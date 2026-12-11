// The status line at the bottom of the page: Gmail and the last import.
import { h, fill } from "./dom.js";
import * as J from "./journey.js";

const docsUrl = "https://github.com/noaahh/billett/blob/main/docs/gmail.md";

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

export function renderStatusBar(app, host) {
  const gmail = gmailStatus(app);
  const imported = lastImport(app);
  fill(host,
    h("span.sb-item", { class: gmail.tone }, h("span", { title: gmail.title || null }, gmail.text),
      gmail.action ? [" · ", h("button.link", { type: "button", onclick: gmail.action.run }, gmail.action.label)] : null),
    h("span.sb-item", { class: imported.tone }, imported.text),
    h("span.sb-right", "Stored locally in SQLite · ", h("a", { href: docsUrl, target: "_blank", rel: "noreferrer" }, "Setup docs")));
}
