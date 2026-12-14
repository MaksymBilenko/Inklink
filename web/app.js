"use strict";
const $ = (id) => document.getElementById(id);
const text = (id, value) => {
  $(id).textContent = value;
};
const message = (id, value) => {
  text(id, value);
  $(id).hidden = !value;
};
const formats = {
  "application/pdf": "PDF",
  "image/urf": "Apple Raster",
  "image/pwg-raster": "PWG Raster",
  "image/jpeg": "JPEG",
  "image/png": "PNG",
};
const canPrint = (p) =>
  p.formats?.some((f) => f === "application/pdf" || f === "image/urf");
const sharing = (p) => p.enabled && !p.error && canPrint(p);

const expanded = new Set();
const words = (s) =>
  s?.replace(/[-_]/g, " ").replace(/^./, (c) => c.toUpperCase());
const join = (list) => list.filter(Boolean).join(" · ");
const dpi = (s) =>
  s
    ?.replace(/^(\d+)x\1dpi$/, "$1 dpi")
    .replace(/(\d+)x(\d+)dpi/, "$1 × $2 dpi");

function paperName(size, full = false) {
  // PWG names contain both the common name and physical dimensions.
  const match = size.match(/^[a-z]+_([^_]+)_([\d.]+)x([\d.]+)(mm|in)(?:_|$)/i);
  if (!match) {
    // Some printers send only x/y dimensions in media-col-ready.
    const known = {
      "210 × 297 mm": "A4",
      "148 × 210 mm": "A5",
      "297 × 420 mm": "A3",
      "215.9 × 279.4 mm": "Letter",
      "215.9 × 355.6 mm": "Legal",
    };
    return Object.hasOwn(known, size) ? `${known[size]} · ${size}` : size;
  }
  const [, key, width, height, unit] = match;
  const name = /^[abc]\d+$|^dl$/i.test(key) ? key.toUpperCase() : words(key);
  return full ? `${name} · ${width} × ${height} ${unit}` : name;
}

function element(tag, value) {
  const el = document.createElement(tag);
  el.textContent = value;
  return el;
}

function addSupply(container, supply) {
  const { name, percent, color, waste } = supply;
  const row = element("div", "");
  row.className = "supply";
  row.append(element("span", name));
  if (percent == null) {
    row.append(element("small", "Level not reported"));
  } else {
    const bar = document.createElement("progress");
    bar.setAttribute(
      "aria-label",
      waste ? `${name} full` : `${name} remaining`,
    );
    bar.max = 100;
    bar.value = percent;
    bar.dataset.color = color || "";
    const label = element("b", `${percent}%${waste ? " full" : ""}`);
    if (waste ? percent >= 90 : percent <= 10) label.className = "warn";
    row.append(bar, label);
  }
  container.append(row);
}

function showDetails(el, p) {
  const d = p.details;
  if (!d || p.error) return;
  el.hidden = false;
  const notices = (d.reasons || []).map(words);
  if (d.accepting === false) notices.unshift("Not accepting jobs");
  if (p.state === "Stopped" && d.message) notices.push(d.message);
  if (notices.length) {
    const note = el.querySelector(".advisory");
    note.hidden = false;
    note.textContent = join(notices);
  }

  const paper = el.querySelector(".paper");
  if (!d.mediaReady?.length)
    paper.append(element("p", "Not reported by printer"));
  for (const media of d.mediaReady || []) {
    const tray = d.trays?.find((t) => t.name === media.source);
    const count =
      tray?.level == null
        ? ""
        : tray.level === 0
          ? "Empty"
          : `${tray.level} sheets`;
    paper.append(element("strong", paperName(media.size, true)));
    const description = join([words(media.source), words(media.type), count]);
    if (description) paper.append(element("small", description));
  }
  const supplies = el.querySelector(".supplies");
  if (!d.supplies?.length)
    supplies.append(element("p", "Not reported by printer"));
  for (const item of d.supplies || []) addSupply(supplies, item);

  const details = el.querySelector("details");
  details.open = expanded.has(p.id);
  details.ontoggle = () => {
    if (details.open) expanded.add(p.id);
    else expanded.delete(p.id);
  };
  const list = details.querySelector("dl");
  const spec = (label, value) => {
    if (value != null && value !== "")
      list.append(element("dt", label), element("dd", value));
  };
  spec("Model", p.model);
  spec("Printer message", d.message);
  spec("Queued jobs", d.queued);
  spec(
    "Print speed",
    join([d.ppm && `${d.ppm} ppm`, d.colorPpm && `${d.colorPpm} ppm color`]),
  );
  spec("Resolution", d.resolutions?.map(dpi).join(", "));
  spec("Default resolution", dpi(d.defaultResolution));
  if (d.mediaDefault) spec("Default paper", paperName(d.mediaDefault, true));
  for (const tray of d.trays || []) {
    spec(
      words(tray.name) + " tray",
      join([
        tray.level != null && `${tray.level} sheets left`,
        tray.capacity != null && `${tray.capacity} sheet capacity`,
      ]),
    );
  }
  spec(
    "Supported sizes",
    d.mediaSupported?.map((size) => paperName(size)).join(", "),
  );
  spec("Media types", d.mediaTypes?.map(words).join(", "));
  const time = el.querySelector("time");
  time.dateTime = p.checked;
  time.textContent =
    "Checked " +
    new Date(p.checked).toLocaleTimeString([], {
      hour: "2-digit",
      minute: "2-digit",
    });
}

function card(p) {
  const el = $("card").content.firstElementChild.cloneNode(true);
  const find = (sel) => el.querySelector(sel);
  find("h2").textContent = p.name;
  find("code").textContent = p.uri;
  const badge = find(".status");
  const checking = p.checked.startsWith("0001-");
  badge.textContent = checking
    ? "Checking…"
    : p.error
      ? "Offline"
      : !canPrint(p)
        ? "Incompatible"
        : !p.enabled
          ? "Not shared"
          : `${p.state} · Shared`;
  badge.classList.add(
    p.error || p.state === "Stopped" || (!checking && !canPrint(p))
      ? "warn"
      : sharing(p)
        ? "ok"
        : "idle",
  );
  const features = [
    p.color ? "Color" : "Monochrome",
    p.duplex ? "Two-sided" : "One-sided",
    ...(p.formats || []).map((f) => formats[f]),
  ];
  const note = !canPrint(p)
    ? "Requires a driver or a format this bridge cannot convert."
    : p.convert
      ? " · Apple Raster → PWG conversion"
      : p.formats.includes("image/urf")
        ? ""
        : " · PDF forwarding only; iPhone compatibility varies.";
  find(".features").textContent =
    p.error ||
    (checking
      ? "Reading printer capabilities…"
      : canPrint(p)
        ? features.join(" · ") + note
        : note);
  showDetails(find(".readings"), p);
  const toggle = find(".toggle");
  toggle.textContent = p.enabled ? "Stop sharing" : "Share printer";
  toggle.hidden = !canPrint(p) && !p.error;
  toggle.onclick = () =>
    command({ action: p.enabled ? "disable" : "enable", id: p.id });
  const remove = find(".remove");
  remove.hidden = p.source !== "manual";
  remove.onclick = () => {
    if (confirm(`Remove ${p.uri} from your printer list?`))
      command({ action: "remove", id: p.id });
  };
  return el;
}

function activity(item) {
  const row = document.createElement("div");
  row.className = "event";
  const desc = document.createElement("div");
  desc.textContent = item.name;
  const result = document.createElement("span");
  result.textContent = item.result;
  result.className = item.ok ? "ok" : "warn";
  desc.append(result);
  const time = document.createElement("time");
  time.dateTime = item.time;
  time.textContent = new Date(item.time).toLocaleTimeString([], {
    hour: "2-digit",
    minute: "2-digit",
  });
  row.append(desc, time);
  return row;
}

let lastView,
  sequence = 0;
async function refresh() {
  const current = ++sequence;
  try {
    const response = await fetch("/api/status", {
      signal: AbortSignal.timeout(4500),
    });
    if (!response.ok) throw Error();
    const data = await response.json();
    if (current !== sequence) return;
    text("connection", "Bridge online");
    $("connection").className = "online";
    const view = JSON.stringify(data);
    if (view === lastView) return;
    lastView = view;
    const printers = data.printers;
    const total = printers.length;
    text(
      "summary",
      total
        ? `${printers.filter(sharing).length} of ${total} shared · ${data.auto ? "Auto-sharing on" : "Manual sharing"}`
        : "Connect your network printers to AirPrint.",
    );
    $("empty").hidden = !!total;
    if (!data.mdns)
      text(
        "hint",
        "Discovery is disabled on loopback. Select a LAN interface to enable Bonjour.",
      );
    $("printers").replaceChildren(...printers.map(card));
    const recent = $("recent");
    recent.replaceChildren(...(data.recent || []).map(activity));
    if (!recent.childElementCount) {
      const p = document.createElement("p");
      p.textContent =
        "No print activity yet. Jobs sent through this bridge will appear here.";
      recent.append(p);
    }
    text(
      "network",
      `${data.interface} · ${data.address} · Bonjour ${data.mdns ? "on" : "off"}`,
    );
    text(
      "policy",
      data.persistent
        ? "Preferences saved locally"
        : "Preferences reset on restart",
    );
  } catch {
    if (current === sequence) {
      text("connection", "Bridge unreachable");
      $("connection").className = "warn";
    }
  }
}

async function command(payload) {
  const adding = payload.action === "add";
  const error = adding ? "formError" : "error";
  message(error, "");
  try {
    const response = await fetch("/api/printers", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(payload),
    });
    if (!response.ok) throw Error(await response.text());
    if (adding) $("dialog").close();
    await refresh();
    setTimeout(refresh, 1200);
  } catch (e) {
    message(error, e.message);
  }
}
$("manual").onclick = $("add").onclick = () => {
  $("form").reset();
  message("formError", "");
  $("dialog").showModal();
  $("address").focus();
};
$("cancel").onclick = () => $("dialog").close();
$("form").onsubmit = (e) => {
  e.preventDefault();
  command({ action: "add", uri: $("address").value });
};
$("scan").onclick = async () => {
  const button = $("scan");
  button.disabled = true;
  button.querySelector("span").textContent = "Scanning";
  await command({ action: "scan" });
  setTimeout(() => {
    button.disabled = false;
    button.querySelector("span").textContent = "Rescan";
    refresh();
  }, 2400);
};
refresh();
setInterval(() => {
  if (!document.hidden) refresh();
}, 5000);
