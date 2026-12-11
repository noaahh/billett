// What a journey record means for the dashboard: what counts, what needs a
// decision, and how each column reads. The rules follow the README's "Data
// meaning": travel figures count confirmed journeys only, spend counts every
// ticket, and validity times never pass for travel times.

export const weekdayShort = ["Su", "Mo", "Tu", "We", "Th", "Fr", "Sa"];
export const monthNames = ["January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"];
export const monthInitials = ["J", "F", "M", "A", "M", "J", "J", "A", "S", "O", "N", "D"];

export const isConfirmed = (journey) => journey.occurrenceStatus === "confirmed";
export const isUnconfirmed = (journey) => journey.occurrenceStatus === "unconfirmed";
export const isExcluded = (journey) => journey.occurrenceStatus === "excluded";
export const isObserved = (journey) => journey.evidenceType === "observed";
export const isRouteActive = (journey) => journey.routeStatus === "queued" || journey.routeStatus === "matching";
export const hasRoute = (journey) => Boolean(journey.routeGeojson);
// A day pass or travelcard: valid across an area, with no stations and no
// route to find. It counts in spend like any ticket.
export const isNetwork = (journey) => journey.coverage === "network";
// A bicycle ticket or a reservation bought with another ticket for the same
// trip. It counts in spend; the trip counts once, with the other ticket.
export const isSupplement = (journey) => journey.coverage === "supplement";
// Journeys that are trips: every record but a supplement.
export const isTrip = (journey) => !isSupplement(journey);
// Recorded by EasyRide or typed in by the owner: the only times that count as
// time on the move.
export const reliableTime = (journey) => journey.timeSource === "recorded" || journey.timeSource === "user_supplied";

// Today in Zurich as YYYY-MM-DD, which compares directly with journeyDate.
export function todayISO() {
  return zurichParts(new Date()).date;
}

export function isFuture(journey) {
  return journey.journeyDate > todayISO();
}

// reviewKind names the one decision a journey waits for, or null:
//   confirm  a bought ticket whose travel date has passed
//   waiting  a ticket for a later date; it asks once the date has passed
//   timing   a confirmed trip whose connection billett had to guess
//   failed   a confirmed trip without a route
// Estimated routes are a result, not a problem, and stay out.
export function reviewKind(journey) {
  if (isExcluded(journey)) return null;
  if (isSupplement(journey)) return null;
  if (isUnconfirmed(journey)) return isFuture(journey) ? "waiting" : "confirm";
  if (isNetwork(journey) || isRouteActive(journey)) return null;
  if (journey.routeStatus === "error" || !hasRoute(journey)) return "failed";
  if (journey.routeStatus === "ambiguous" && !reliableTime(journey)) return "timing";
  return null;
}

export const needsReview = (journey) => ["confirm", "timing", "failed"].includes(reviewKind(journey));

// A route that failed or was never built, as the server's "failed" requeue
// scope sees it. A ticket without a fixed route has none to build.
export const routeNeedsRebuild = (journey) => !isNetwork(journey) && journey.routeStatus !== "not_applicable"
  && !isRouteActive(journey) && (journey.routeStatus === "error" || !hasRoute(journey));

export function failureReason(journey) {
  return journey.routeFailure || (journey.routeStatus === "error" ? "Route could not be reconstructed" : "Route not built yet");
}

// The connection the matcher picked, from the summary it stored, such as
// "IR 90 · 07:14–07:21".
export function connectionTimes(journey) {
  const match = /(\d{2}:\d{2})–(\d{2}:\d{2})\s*$/.exec(journey.routeSummary || "");
  return match ? { departure: match[1], arrival: match[2] } : null;
}

export function routeLines(journey) {
  if (journey.routeStatus === "estimated") return "";
  return (journey.routeSummary || "").replace(/\s*·?\s*\d{2}:\d{2}–\d{2}:\d{2}\s*$/, "");
}

const distanceCache = new Map();

export function distanceKm(journey) {
  if (!journey.routeGeojson) return 0;
  const cached = distanceCache.get(journey.id);
  if (cached && cached.updatedAt === journey.updatedAt) return cached.km;
  let total = 0;
  forEachRouteLine(journey.routeGeojson, (coordinates) => {
    total += lineDistanceKm(coordinates);
  });
  distanceCache.set(journey.id, { updatedAt: journey.updatedAt, km: total });
  return total;
}

export function durationMinutes(journey) {
  if (!isConfirmed(journey) || !reliableTime(journey)) return 0;
  const start = Date.parse(journey.validFrom);
  const end = Date.parse(journey.validTo);
  if (!Number.isFinite(start) || !Number.isFinite(end) || end <= start) return 0;
  return Math.round((end - start) / 60000);
}

export function forEachRouteLine(geojson, callback) {
  if (!geojson) return;
  const features = geojson.type === "FeatureCollection" ? geojson.features || [] : [geojson];
  for (const feature of features) {
    const geometry = feature.geometry || feature;
    if (geometry.type === "LineString") {
      callback(geometry.coordinates || [], feature.properties || {});
    } else if (geometry.type === "MultiLineString") {
      for (const line of geometry.coordinates || []) callback(line, feature.properties || {});
    }
  }
}

export function lineDistanceKm(coordinates) {
  let metres = 0;
  for (let index = 1; index < coordinates.length; index += 1) {
    metres += haversineMetres(coordinates[index - 1], coordinates[index]);
  }
  return metres / 1000;
}

function haversineMetres(left, right) {
  if (!left || !right || left.length < 2 || right.length < 2) return 0;
  const radius = 6371000;
  const latitude1 = left[1] * Math.PI / 180;
  const latitude2 = right[1] * Math.PI / 180;
  const latitudeDelta = (right[1] - left[1]) * Math.PI / 180;
  const longitudeDelta = (right[0] - left[0]) * Math.PI / 180;
  const value = Math.sin(latitudeDelta / 2) ** 2
    + Math.cos(latitude1) * Math.cos(latitude2) * Math.sin(longitudeDelta / 2) ** 2;
  return radius * 2 * Math.atan2(Math.sqrt(value), Math.sqrt(1 - value));
}

export function modeGroup(value = "") {
  const mode = String(value).trim().toUpperCase();
  if (mode === "B" || mode === "BUS" || mode.includes("BUS") || mode.startsWith("NF")) return "bus";
  if (mode === "T" || mode === "TRAM" || mode.includes("TRAM")) return "tram";
  if (!mode || mode === "WALK" || mode.includes("SHIP") || mode === "BAT" || mode.includes("FUN") || mode.includes("CABLE")) return "other";
  return "rail";
}

export function journeyModes(journey) {
  const modes = new Set();
  forEachRouteLine(journey.routeGeojson, (_coordinates, properties) => modes.add(modeGroup(properties?.mode)));
  return modes;
}

// The row's columns. Each returns text and a register: "" for ink, "pencil"
// for what does not count yet, "approx" for an estimate.

export function timeCell(journey) {
  if (reliableTime(journey)) return { text: `${clock(journey.validFrom)}–${clock(journey.validTo)}`, tone: isConfirmed(journey) ? "" : "pencil" };
  if (journey.timeSource === "timetable_estimate") return { text: `~${clock(journey.validFrom)}–${clock(journey.validTo)}`, tone: "approx" };
  const connection = connectionTimes(journey);
  if (journey.routeStatus === "ambiguous" && connection && isConfirmed(journey)) {
    return { text: `~${connection.departure}–${connection.arrival}`, tone: "approx" };
  }
  return { text: validityText(journey), tone: "pencil" };
}

export function validityText(journey) {
  const start = Date.parse(journey.validFrom);
  const end = Date.parse(journey.validTo);
  if (Number.isFinite(start) && Number.isFinite(end) && end - start >= 20 * 3600 * 1000) return "valid all day";
  return `valid ${clock(journey.validFrom)}–${clock(journey.validTo)}`;
}

export function distanceCell(journey) {
  if (isExcluded(journey)) return { text: "", tone: "" };
  if (isNetwork(journey)) return { text: "no fixed route", tone: "pencil" };
  if (isSupplement(journey)) return { text: "add-on", tone: "pencil" };
  if (isRouteActive(journey)) return { text: "finding route", tone: "pencil" };
  if (!hasRoute(journey)) return { text: "no route", tone: "pencil" };
  const km = formatDistance(distanceKm(journey));
  if (isUnconfirmed(journey)) return { text: `(${km})`, tone: "pencil" };
  if (journey.routeStatus === "estimated") return { text: `≈ ${km}`, tone: "approx" };
  return { text: km, tone: "" };
}

export function noteCell(journey) {
  switch (reviewKind(journey)) {
    case "confirm": return { text: "Confirm trip", tone: "" };
    case "waiting": return { text: `Asks after ${shortDate(journey.journeyDate)}`, tone: "pencil" };
    case "timing": return { text: "Check timing", tone: "" };
    case "failed": return { text: failureReason(journey), tone: "" };
  }
  if (isExcluded(journey)) return { text: "Did not travel", tone: "pencil" };
  return { text: "", tone: "" };
}

export function ticketName(journey) {
  if (isObserved(journey)) return { name: "EasyRide", detail: "" };
  return { name: journey.fareProduct || "Ticket", detail: shortReduction(journey) };
}

function shortReduction(journey) {
  const text = journey.fareReduction || journey.travelClass || "";
  return text.replace(/Klasse/g, "Kl.").replace(/,\s*/g, " ").replace(/-Abo\b/, "");
}

export function fareText(journey) {
  return [journey.fareProduct, journey.fareReduction || journey.travelClass, journey.fareDetail]
    .filter(Boolean).join(", ") || "Public transport ticket";
}

export function routeName(journey) {
  if (isNetwork(journey)) return journey.fareProduct || "Day pass";
  return `${journey.originName} → ${journey.destinationName}`;
}

// The stations a ticket names between origin and destination: "via A, B"
// in full, or "via A +2" for the table.
export function viaText(journey, compact = false) {
  const via = journey.via || [];
  if (via.length === 0) return "";
  if (compact && via.length > 1) return `via ${via[0]} +${via.length - 1}`;
  return `via ${via.join(", ")}`;
}

// Formatting.

export function formatCHF(cents, withCurrency = true) {
  const value = new Intl.NumberFormat("de-CH", { minimumFractionDigits: 2, maximumFractionDigits: 2 }).format(cents / 100);
  return withCurrency ? `CHF ${value}` : value;
}

export function formatDistance(kilometres) {
  if (!Number.isFinite(kilometres) || kilometres <= 0) return "0 km";
  const digits = kilometres < 100 ? 1 : 0;
  return `${new Intl.NumberFormat("de-CH", { minimumFractionDigits: digits, maximumFractionDigits: digits }).format(kilometres)} km`;
}

// Totals read better without decimals once they pass ten kilometres.
export function formatTotalDistance(kilometres) {
  if (!Number.isFinite(kilometres) || kilometres <= 0) return "0 km";
  const digits = kilometres < 10 ? 1 : 0;
  return `${new Intl.NumberFormat("de-CH", { maximumFractionDigits: digits }).format(kilometres)} km`;
}

export function formatHours(minutes) {
  if (minutes <= 0) return "0 h";
  if (minutes < 60) return `${minutes} min`;
  return `${Math.round(minutes / 60)} h`;
}

export function plural(count, one, many = `${one}s`) {
  return `${count} ${count === 1 ? one : many}`;
}

export function clock(value) {
  const parsed = new Date(value);
  if (!Number.isFinite(parsed.getTime())) return "--:--";
  return zurichParts(parsed).time;
}

// "30.11." or, outside the current year, "30.11.25".
export function shortDate(isoDate, withYear = false) {
  if (!isoDate) return "";
  const [year, month, day] = isoDate.split("-");
  return withYear ? `${day}.${month}.${year.slice(2)}` : `${day}.${month}.`;
}

export function weekday(isoDate) {
  const [year, month, day] = isoDate.split("-").map(Number);
  return weekdayShort[new Date(Date.UTC(year, month - 1, day)).getUTCDay()];
}

export function longDate(isoDate) {
  const [year, month, day] = isoDate.split("-").map(Number);
  const date = new Date(Date.UTC(year, month - 1, day));
  const name = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"][date.getUTCDay()];
  return `${name} ${day} ${monthNames[month - 1]} ${year}`;
}

// "21.11. 21:15" in Zurich time, with the year when it is not this year's.
export function dateTime(value) {
  const parsed = new Date(value);
  if (!Number.isFinite(parsed.getTime())) return "";
  const parts = zurichParts(parsed);
  return `${shortDate(parts.date, parts.date.slice(0, 4) !== todayISO().slice(0, 4))} ${parts.time}`;
}

export function zurichParts(instant) {
  const parts = new Intl.DateTimeFormat("en-CA", {
    timeZone: "Europe/Zurich", year: "numeric", month: "2-digit", day: "2-digit",
    hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23",
  }).formatToParts(instant);
  const fields = Object.fromEntries(parts.map((part) => [part.type, part.value]));
  return {
    date: `${fields.year}-${fields.month}-${fields.day}`,
    time: `${fields.hour}:${fields.minute}`,
    fields,
  };
}

// The value for an <input type="datetime-local"> in Zurich time.
export function localDateTimeValue(value) {
  const parsed = new Date(value);
  if (!Number.isFinite(parsed.getTime())) return "";
  const { date, time } = zurichParts(parsed);
  return `${date}T${time}`;
}

// A Zurich wall-clock time, "YYYY-MM-DDTHH:MM", as an RFC 3339 instant.
export function zurichRFC3339(value) {
  if (!/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/.test(value)) return "";
  const wallClockAsUTC = Date.parse(`${value}:00Z`);
  let instant = wallClockAsUTC;
  for (let attempt = 0; attempt < 2; attempt += 1) {
    const offset = zurichOffsetMinutes(new Date(instant));
    instant = wallClockAsUTC - offset * 60_000;
  }
  return new Date(instant).toISOString();
}

function zurichOffsetMinutes(instant) {
  const { fields } = zurichParts(instant);
  const represented = Date.UTC(
    Number(fields.year), Number(fields.month) - 1, Number(fields.day),
    Number(fields.hour), Number(fields.minute), Number(fields.second),
  );
  return Math.round((represented - instant.getTime()) / 60_000);
}

// Travel times typed for a journey's date. An arrival before the departure
// is taken as the next day.
export function travelWindow(journey, departure, arrival) {
  if (!/^\d{2}:\d{2}$/.test(departure) || !/^\d{2}:\d{2}$/.test(arrival)) return null;
  const from = zurichRFC3339(`${journey.journeyDate}T${departure}`);
  let to = zurichRFC3339(`${journey.journeyDate}T${arrival}`);
  if (!from || !to) return null;
  if (Date.parse(to) <= Date.parse(from)) to = new Date(Date.parse(to) + 24 * 3600 * 1000).toISOString();
  return { validFrom: from, validTo: to };
}
