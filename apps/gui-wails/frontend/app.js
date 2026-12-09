"use strict";
const $ = (id) => document.getElementById(id);
const go = () => window.go.main.App;
const MiB = (n) => (n / 1048576).toFixed(1) + " MiB";
const size = (n) => n >= 1073741824 ? (n / 1073741824).toFixed(2) + " GiB" : n >= 1048576 ? (n / 1048576).toFixed(1) + " MiB" : (n / 1024).toFixed(0) + " KiB";
const clock = (ns) => { const s = Math.floor(ns / 1e9); return [s / 3600, s / 60 % 60, s % 60].map((v) => String(Math.floor(v)).padStart(2, "0")).join(":"); };
const when = (t) => !t || t.startsWith("0001") ? "never" : new Date(t).toLocaleString();
const log = (s) => { const l = $("log"); l.textContent += s + "\n"; l.scrollTop = l.scrollHeight; };

let syncing = false, busy = false, linkOpen = false, rows = [], rec = null;

function setConn(text, cls) { const c = $("conn"); c.textContent = text; c.className = "pill " + (cls || ""); }
function setBusy(b) {
  busy = b;
  $("btnSync").disabled = b; $("btnList").disabled = b; $("btnOpen").disabled = b || linkOpen;
  $("btnCancel").disabled = !b; updateDl();
}

// Every core event arrives here as {type, data}; data has the JSON form of docs/EVENTS.md.
function onEvent({ type, data: d }) {
  switch (type) {
    case "scan_started": $("stage").textContent = "Looking for the camera over Bluetooth..."; setConn("Bluetooth", "busy"); break;
    case "camera_found": log("found " + d.camera.name); break;
    case "paired": $("stage").textContent = "Paired (" + d.state + ")."; break;
    case "battery": $("battery").textContent = "battery " + d.battery.percent + "%"; break;
    case "wifi_connecting": $("stage").textContent = "Joining the camera's Wi-Fi..."; setConn("Joining camera Wi-Fi", "busy"); break;
    case "wifi_connected": $("stage").textContent = "On the camera's Wi-Fi (no internet until restored)."; setConn("On camera Wi-Fi", "busy"); break;
    case "datalink_opening": $("stage").textContent = "Opening the datalink..."; break;
    case "connected": $("stage").textContent = "Connected."; break;
    case "list_started": $("stage").textContent = "Reading the media list..."; break;
    case "pull_planned": log(d.considered + " files considered of " + d.on_camera + " on the camera"); break;
    case "file_started": $("fileTxt").textContent = d.name + " (" + d.index + "/" + d.count + ")"; $("fileBar").value = 0; $("stage").textContent = "Downloading..."; break;
    case "file_progress":
      $("fileBar").value = d.size ? 100 * d.done / d.size : 0;
      $("fileTxt").textContent = d.name + " (" + d.index + "/" + d.count + ") " + size(d.done) + " / " + size(d.size) + " at " + MiB(d.bytes_per_sec) + "/s";
      $("allBar").value = d.all_total ? 100 * d.all_done / d.all_total : 0;
      $("allTxt").textContent = size(d.all_done) + " / " + size(d.all_total);
      break;
    case "file_done": log("saved " + d.name + " (" + size(d.bytes) + ")"); $("fileBar").value = 100; break;
    case "file_skipped": log("skipped " + d.name + " (" + d.reason + ")"); break;
    case "file_failed": log("FAILED " + d.name + ": " + d.error); break;
    case "wifi_restoring": $("stage").textContent = "Restoring Wi-Fi..."; setConn("Restoring Wi-Fi", "busy"); break;
    case "wifi_restored": setConn(d.error ? "Wi-Fi restore failed" : "Wi-Fi restored", d.error ? "" : "ok"); log(d.error ? "Wi-Fi: " + d.error : "Wi-Fi restored"); break;
    case "note": case "warning": log(d.message); break;
    case "failure": log("error: " + d.error + (d.hint ? " (" + d.hint + ")" : "")); break;
    case "camera_status": showStatus(d.status); break;
  }
}

function onOp(o) {
  if (o.op !== "sync") return;
  if (o.state === "start") {
    $("log").textContent = ""; $("result").textContent = ""; $("allBar").value = 0; $("fileBar").value = 0; $("allTxt").textContent = ""; $("fileTxt").textContent = "";
    setBusy(true); syncing = true;
    return;
  }
  syncing = false; setBusy(false);
  $("lastsync").textContent = when(o.last_sync);
  const r = $("result");
  if (o.error) { r.textContent = "Sync failed: " + o.error; r.className = "result bad"; $("stage").textContent = "Stopped."; }
  else { const s = o.summary; r.textContent = "Done: " + s.saved + " saved (" + size(s.saved_bytes) + "), " + s.skipped + " skipped. Wi-Fi restored."; r.className = "result ok"; $("stage").textContent = "Ready."; }
  if (o.error) setConn("Wi-Fi restored", "ok");
}

// Camera control
function showStatus(s) {
  linkOpen = true;
  $("btnClose").disabled = false; $("btnOpen").disabled = true;
  $("btnShutter").disabled = false; $("mode").disabled = s.recording;
  // the camera pushes the timer twice a second; the demo camera leaves it at 0, so the UI counts on its own
  if (!rec || !s.recording) rec = s.recording ? { base: s.record_time_ns, at: Date.now() } : null;
  else if (s.record_time_ns > 0) rec = { base: s.record_time_ns, at: Date.now() };
  tick(); setConn("Bluetooth control", "ok");
  $("rec").className = "big" + (s.recording ? " rec" : "");
  $("btnShutter").classList.toggle("recording", s.recording);
  $("btnShutter").textContent = s.mode === "photo" ? "Photo" : s.recording ? "Stop" : "REC";
  $("ctlState").textContent = s.mode + (s.mode_params ? " (" + s.mode_params + ")" : "") + " · " + s.state;
  $("mode").value = s.mode;
  $("ctlExtra").textContent = "battery " + s.battery_percent + "% · " + s.storage_free_mb + " MB free";
  $("battery").textContent = "battery " + s.battery_percent + "%";
}
function tick() { $("rec").textContent = rec ? clock(rec.base * 1 + (Date.now() - rec.at) * 1e6) : "--:--:--"; }
setInterval(tick, 250);
function linkClosed() {
  linkOpen = false; rec = null; if (!busy) setConn("Idle");
  $("btnClose").disabled = true; $("btnOpen").disabled = busy; $("btnShutter").disabled = true; $("mode").disabled = true;
  $("rec").textContent = "--:--:--"; $("rec").className = "big"; $("ctlState").textContent = "link closed"; $("ctlExtra").textContent = "";
  $("btnShutter").classList.remove("recording"); $("btnShutter").textContent = "Shutter";
}
const fail = (e) => { $("ctlTxt").textContent = String(e); };
async function openLink() {
  $("ctlTxt").textContent = "Connecting over Bluetooth..."; $("btnOpen").disabled = true;
  try { const s = await go().OpenControl(); $("ctlTxt").textContent = "Link open."; $("btnShutter").disabled = false; showStatus(s); }
  catch (e) { fail(e); $("btnOpen").disabled = false; }
}

// Files
function updateDl() { $("btnDl").disabled = busy || !document.querySelector("#rows input:checked"); }
function renderRows() {
  $("rows").innerHTML = "";
  for (const f of rows) {
    const tr = document.createElement("tr");
    tr.innerHTML = '<td><input type="checkbox"></td><td></td><td></td><td class="r"></td><td></td><td></td>';
    const c = tr.children;
    c[1].textContent = f.name; c[2].textContent = f.kind; c[3].textContent = f.size ? size(f.size) : "?";
    c[4].textContent = f.taken && !f.taken.startsWith("0001") ? new Date(f.taken).toLocaleString() : ""; c[5].textContent = f.downloaded ? "✓" : "";
    const cb = c[0].firstChild; cb.dataset.path = f.path;
    cb.onchange = () => { tr.classList.toggle("sel", cb.checked); updateDl(); };
    $("rows").appendChild(tr);
  }
}
async function list() {
  setBusy(true); linkClosed(); $("listTxt").textContent = "Connecting and listing...";
  try { rows = await go().List(); renderRows(); $("listTxt").textContent = rows.length + " files"; }
  catch (e) { $("listTxt").textContent = String(e); }
  setBusy(false);
}
async function download() {
  const paths = [...document.querySelectorAll("#rows input:checked")].map((c) => c.dataset.path);
  setBusy(true); linkClosed(); $("listTxt").textContent = "Downloading " + paths.length + " file(s)...";
  try {
    const s = await go().Download(paths);
    $("listTxt").textContent = s.saved + " saved, " + s.skipped + " already there. Wi-Fi restored.";
    const marks = await go().Downloaded(rows.map((r) => r.path));
    rows.forEach((r) => (r.downloaded = !!marks[r.path]));
    const sel = new Set(paths); renderRows();
    document.querySelectorAll("#rows input").forEach((c) => { if (sel.has(c.dataset.path)) { c.checked = true; c.onchange(); } });
  } catch (e) { $("listTxt").textContent = String(e); }
  setBusy(false);
}

async function init() {
  while (!(window.go && window.go.main && window.runtime)) await new Promise((r) => setTimeout(r, 20));
  window.runtime.EventsOn("osmo", onEvent);
  window.runtime.EventsOn("op", onOp);
  window.runtime.EventsOn("control_closed", linkClosed);
  const info = await go().Init();
  $("name").textContent = info.name; $("lastsync").textContent = when(info.last_sync); $("dest").textContent = info.dest;
  for (const m of info.modes) $("mode").add(new Option(m, m));
  setConn("Idle"); linkClosed();
  go().Battery().catch(() => {}).finally(() => { if (!busy) { setConn("Idle"); $("stage").textContent = "Ready."; } }); // arrives as a "battery" event

  document.querySelectorAll(".tab").forEach((t) => (t.onclick = () => {
    document.querySelectorAll(".tab, .pane").forEach((e) => e.classList.remove("on"));
    t.classList.add("on"); $(t.dataset.tab).classList.add("on");
  }));
  $("btnSync").onclick = () => go().Sync().catch(() => {});
  $("btnCancel").onclick = () => go().Cancel();
  $("btnList").onclick = list;
  $("btnDl").onclick = download;
  $("all").onchange = (e) => document.querySelectorAll("#rows input").forEach((c) => { c.checked = e.target.checked; c.onchange(); });
  $("btnOpen").onclick = openLink;
  $("btnClose").onclick = () => go().CloseControl();
  $("btnShutter").onclick = () => go().Shutter().catch(fail);
  $("mode").onchange = (e) => go().SetMode(e.target.value).catch(fail);
}
init();
