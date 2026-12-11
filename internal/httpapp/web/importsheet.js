// The import sheet under the Import button: drop or choose .eml receipts,
// check Gmail now, and see how the last imports went. Dropping files anywhere
// on the page opens it, already importing.
import { h, fill } from "./dom.js";
import * as J from "./journey.js";
import { gmailStatus } from "./statusbar.js";

const sheet = { open: false, busy: false, results: [] };

const sourceNames = { gmail: "Gmail", browser: "Upload", eml: "Command line", mbox: "Archive", demo: "Demo" };

export function initImport(app) {
  const button = document.querySelector("#import-button");
  button.addEventListener("click", () => {
    sheet.open = !sheet.open;
    renderImportButton(app);
  });
  document.addEventListener("click", (event) => {
    if (!sheet.open) return;
    if (event.target.closest("#import-sheet, #import-button")) return;
    if (!event.target.isConnected) return;
    sheet.open = false;
    renderImportButton(app);
  });
  document.addEventListener("keydown", (event) => {
    if (event.key === "Escape" && sheet.open) {
      sheet.open = false;
      renderImportButton(app);
    }
  });
  const hasFiles = (event) => [...(event.dataTransfer?.types || [])].includes("Files");
  document.addEventListener("dragover", (event) => {
    if (!hasFiles(event)) return;
    event.preventDefault();
    document.body.classList.add("dropping");
  });
  document.addEventListener("dragleave", (event) => {
    if (event.relatedTarget === null) document.body.classList.remove("dropping");
  });
  document.addEventListener("drop", (event) => {
    if (!hasFiles(event)) return;
    event.preventDefault();
    document.body.classList.remove("dropping");
    sheet.open = true;
    importFiles(app, [...event.dataTransfer.files]);
  });
}

async function importFiles(app, files) {
  if (files.length === 0 || sheet.busy) return;
  sheet.busy = true;
  sheet.results = [];
  renderImportButton(app);
  let receipts = 0;
  let journeys = 0;
  let duplicates = 0;
  let firstDate = null;
  for (const file of files) {
    const body = new FormData();
    body.set("email", file);
    try {
      const response = await fetch("/api/import", { method: "POST", body });
      const result = await response.json();
      if (!response.ok) throw new Error(result.error || "Import failed");
      if (result.created) {
        receipts += 1;
        journeys += result.createdCount || 0;
        firstDate ||= result.journey?.journeyDate;
        sheet.results.push({ name: file.name, text: J.plural(result.createdCount || 0, "journey") });
      } else {
        duplicates += 1;
        sheet.results.push({ name: file.name, text: "already in your log", tone: "pencil" });
      }
    } catch (error) {
      sheet.results.push({ name: file.name, text: error.message, tone: "warn" });
    }
    renderImportButton(app);
  }
  sheet.busy = false;
  if (firstDate) {
    app.state.period = { scope: "month", year: Number(firstDate.slice(0, 4)), month: Number(firstDate.slice(5, 7)) };
  }
  await Promise.all([app.loadJourneys(), app.loadStatus()]);
  app.render();
  const failed = files.length - receipts - duplicates;
  const parts = [];
  if (receipts > 0) parts.push(`Imported ${J.plural(receipts, "receipt")}, ${J.plural(journeys, "journey")}. Routes are being found.`);
  if (duplicates > 0) parts.push(`${J.plural(duplicates, "receipt")} already in your log.`);
  if (failed > 0) parts.push(`${failed} could not be imported; the sheet says why.`);
  app.toast(parts.join(" "), { tone: failed > 0 && receipts === 0 ? "error" : "info" });
}

function outcome(item) {
  if (item.status === "imported") return J.plural(item.createdCount || item.journeyCount || 0, "journey");
  if (item.status === "duplicate") return "duplicate skipped";
  if (item.status === "rejected") return "not a supported receipt";
  if (item.status === "failed") return "failed";
  return item.status;
}

export function renderImportButton(app) {
  const button = document.querySelector("#import-button");
  button.setAttribute("aria-expanded", String(sheet.open));
  button.classList.toggle("primary", sheet.open);
  const host = document.querySelector("#import-sheet");
  host.hidden = !sheet.open;
  if (!sheet.open) {
    fill(host);
    return;
  }
  const input = h("input", {
    type: "file", accept: ".eml,message/rfc822", multiple: true, hidden: true,
    onchange: (event) => importFiles(app, [...event.target.files]),
  });
  const gmail = gmailStatus(app);
  const recent = (app.state.ingestions?.ingestions || []).slice(0, 5);
  fill(host,
    h("div.drop", input,
      sheet.busy ? "Importing…" : ["Drop .eml receipts here, or ", h("button.link", { type: "button", onclick: () => input.click() }, "choose files")]),
    sheet.results.length > 0
      ? h("ul.results", sheet.results.map((result) => h("li", { class: result.tone || "" }, h("span.file", result.name), h("span", result.text))))
      : null,
    h("div.gm",
      h("span", { class: gmail.tone }, gmail.text),
      gmail.action
        ? h("button.btn.quiet", { type: "button", onclick: gmail.action.run }, gmail.action.label)
        : gmail.check ? h("button.btn.quiet", { type: "button", onclick: app.checkGmailNow }, "Check now") : null),
    recent.length > 0
      ? [h("h3", "Recent imports"), h("table", h("tbody", recent.map((item) => h("tr",
        h("td", J.dateTime(item.lastAttemptAt)),
        h("td", sourceNames[item.sourceKind] || item.sourceKind),
        h("td.w", { title: item.error || null }, outcome(item))))))]
      : h("p.pencil.none", "Nothing imported yet."));
}
