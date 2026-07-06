// Crossings — front end.
//
// The server sends a snapshot ~once a second, but we don't want vehicles to
// hop once a second — that reads as radar blips. Instead each vehicle is
// *dead-reckoned*: we hold its last server fix plus a velocity (from speed +
// heading) and advance it every animation frame at 60fps, easing toward each
// new fix as it arrives. Planes actually crawl; between fixes they keep flying.

const PUGET = [47.72, -122.5];

const map = L.map("map", {
  zoomControl: true,
  attributionControl: true,
  zoomSnap: 0.5,
}).setView(PUGET, 9.5);

// CARTO dark basemap — free, keyless, and the right mood for a night-water map.
L.tileLayer("https://{s}.basemaps.cartocdn.com/dark_all/{z}/{x}/{y}{r}.png", {
  subdomains: "abcd",
  maxZoom: 19,
  attribution:
    '&copy; <a href="https://www.openstreetmap.org/copyright">OSM</a> &copy; ' +
    '<a href="https://carto.com/attributions">CARTO</a> · aircraft ' +
    '<a href="https://opensky-network.org">OpenSky</a> · ferries WSDOT',
}).addTo(map);

// Don't fight Leaflet's own zoom animation with per-frame repositioning.
let zooming = false;
map.on("zoomstart", () => (zooming = true));
map.on("zoomend", () => (zooming = false));

const layers = {
  plane: L.layerGroup().addTo(map),
  ferry: L.layerGroup().addTo(map),
  trail: L.layerGroup().addTo(map),
};

const fleet = new Map();
const color = { plane: "#f0b866", ferry: "#5ec7d6" };

// Motion tuning.
const KN_TO_DEG = 1 / 216000; // degrees of latitude per second, per knot
const TAU = 0.6; // seconds — how quickly the drawing eases onto a new fix
const SNAP_DEG = 0.25; // a jump larger than this is a teleport, not motion
const TRAIL_SECS = { plane: 120, ferry: 60 }; // wake length, in seconds of history
const SAMPLE_SECS = 0.6; // how often we drop a wake point
const SEG = 6; // wake is drawn as this many segments, tail faint → head bright

// --- icons -----------------------------------------------------------------
// Both silhouettes point north (up); heading rotates the element.

const PLANE_SVG =
  '<svg width="30" height="30" viewBox="-12 -12 24 24"><path d="' +
  "M0,-10.5 C1,-9.5 1.3,-6.5 1.3,-4.2 L9.5,1 L9.5,3 L1.3,0.8 " +
  "L1.1,6.8 L3.6,8.6 L3.6,10 L0,8.9 L-3.6,10 L-3.6,8.6 L-1.1,6.8 " +
  'L-1.3,0.8 L-9.5,3 L-9.5,1 L-1.3,-4.2 C-1.3,-6.5 -1,-9.5 0,-10.5 Z"/></svg>';

const FERRY_SVG =
  '<svg width="19" height="24" viewBox="-9 -12 18 24"><path d="' +
  "M0,-11 C2.4,-8.6 3,-4.6 3,-1 L3,6.6 C3,9.2 1.9,10.4 0,10.4 " +
  'C-1.9,10.4 -3,9.2 -3,6.6 L-3,-1 C-3,-4.6 -2.4,-8.6 0,-11 Z"/></svg>';

function makeIcon(v) {
  const svg = v.kind === "plane" ? PLANE_SVG : FERRY_SVG;
  const size = v.kind === "plane" ? 30 : 19;
  return L.divIcon({
    className: "",
    iconSize: [size, size],
    iconAnchor: [size / 2, size / 2],
    html: `<div class="vehicle ${v.kind}" style="transform: rotate(${v.heading || 0}deg)">${svg}</div>`,
  });
}

// velocity returns degrees/sec of lat and lon for a given speed and heading.
function velocity(speedKn, headingDeg, lat) {
  const v = speedKn * KN_TO_DEG;
  const h = (headingDeg * Math.PI) / 180;
  const cosLat = Math.max(0.2, Math.cos((lat * Math.PI) / 180));
  return [v * Math.cos(h), (v * Math.sin(h)) / cosLat];
}

// --- wake -------------------------------------------------------------------

function makeSegs(kind) {
  const segs = [];
  for (let i = 0; i < SEG; i++) {
    const t = i / (SEG - 1);
    const seg = L.polyline([], {
      color: color[kind],
      weight: 1 + 1.4 * t,
      opacity: 0.04 + 0.42 * t,
      lineCap: "round",
      lineJoin: "round",
      interactive: false,
    });
    segs.push(seg);
    layers.trail.addLayer(seg);
  }
  return segs;
}

function updateSegs(segs, pts) {
  const n = pts.length;
  if (n < 2) {
    for (const s of segs) s.setLatLngs([]);
    return;
  }
  for (let i = 0; i < SEG; i++) {
    const a = Math.floor((i * (n - 1)) / SEG);
    const b = Math.floor(((i + 1) * (n - 1)) / SEG);
    segs[i].setLatLngs(pts.slice(a, b + 1)); // share boundary point → connected
  }
}

// --- ingest -----------------------------------------------------------------

function popupHTML(v) {
  const rows = [];
  if (v.kind === "plane") {
    rows.push(`<div class="pop-row">altitude <b>${fmtInt(v.alt)} ft</b></div>`);
    rows.push(`<div class="pop-row">ground speed <b>${fmtInt(v.speed)} kn</b></div>`);
  } else {
    if (v.route) rows.push(`<div class="pop-row"><b>${v.route}</b></div>`);
    rows.push(
      `<div class="pop-row">${v.onGround ? "at dock" : "speed <b>" + fmt1(v.speed) + " kn</b>"}</div>`
    );
  }
  rows.push(`<div class="pop-row">heading <b>${fmtInt(v.heading)}°</b> · via ${v.source}</div>`);
  return `<div class="pop-name ${v.kind}">${v.name}</div>${rows.join("")}`;
}

// upsert records a new server fix. It never moves the marker directly — the
// animation loop does that — it just updates the anchor and velocity to chase.
function upsert(v, now) {
  let e = fleet.get(v.id);
  const [vLat, vLon] = velocity(v.onGround ? 0 : v.speed, v.heading, v.lat);

  if (!e) {
    const marker = L.marker([v.lat, v.lon], { icon: makeIcon(v), keyboard: false });
    marker.bindPopup(popupHTML(v), { closeButton: false, offset: [0, -2] });
    marker.on("popupopen", () => (e.popupOpen = true));
    marker.on("popupclose", () => (e.popupOpen = false));
    layers[v.kind].addLayer(marker);

    e = {
      marker,
      el: marker._icon ? marker._icon.querySelector(".vehicle") : null,
      kind: v.kind,
      segs: makeSegs(v.kind),
      trail: [{ lat: v.lat, lon: v.lon, t: now }],
      lastSample: now,
      rLat: v.lat, rLon: v.lon, rHead: v.heading, // rendered state
      aLat: v.lat, aLon: v.lon, aT: now, // server anchor + its time
      vLat, vLon, heading: v.heading, speed: v.speed, onGround: v.onGround,
      popupOpen: false,
    };
    fleet.set(v.id, e);
    return;
  }

  // Teleport (demo loop, or a real jump): reset rather than sling across the map.
  if (Math.abs(v.lat - e.rLat) > SNAP_DEG || Math.abs(v.lon - e.rLon) > SNAP_DEG) {
    e.rLat = v.lat;
    e.rLon = v.lon;
    e.trail.length = 0;
  }

  e.aLat = v.lat;
  e.aLon = v.lon;
  e.aT = now;
  e.vLat = vLat;
  e.vLon = vLon;
  e.heading = v.heading;
  e.speed = v.speed;
  e.onGround = v.onGround;
  if (e.popupOpen) e.marker.setPopupContent(popupHTML(v));
}

// --- animation loop ---------------------------------------------------------

let lastT = 0;

function frame(nowMs) {
  const now = nowMs / 1000;
  const dt = lastT ? Math.min(0.1, now - lastT) : 0; // clamp after tab was hidden
  lastT = now;

  for (const e of fleet.values()) {
    // Predicted truth = last fix advanced by its velocity; drawing eases onto it.
    const age = now - e.aT;
    const pLat = e.aLat + e.vLat * age;
    const pLon = e.aLon + e.vLon * age;
    const k = dt > 0 ? 1 - Math.exp(-dt / TAU) : 1;
    e.rLat += (pLat - e.rLat) * k;
    e.rLon += (pLon - e.rLon) * k;
    e.rHead = lerpAngle(e.rHead, e.heading, dt > 0 ? Math.min(1, dt * 5) : 1);

    if (!zooming) e.marker.setLatLng([e.rLat, e.rLon]);
    const el = e.el || (e.el = e.marker._icon?.querySelector(".vehicle"));
    if (el) {
      el.style.transform = `rotate(${e.rHead}deg)`;
      el.classList.toggle("ground", !!e.onGround);
    }

    // Sample the wake on a timer, and drop points older than the window.
    if (now - e.lastSample >= SAMPLE_SECS) {
      e.lastSample = now;
      e.trail.push({ lat: e.rLat, lon: e.rLon, t: now });
      const cutoff = now - TRAIL_SECS[e.kind];
      while (e.trail.length && e.trail[0].t < cutoff) e.trail.shift();
      updateSegs(e.segs, e.trail.map((p) => [p.lat, p.lon]));
    }
  }

  requestAnimationFrame(frame);
}
requestAnimationFrame(frame);

// --- snapshot handling ------------------------------------------------------

function remove(e) {
  layers[e.kind].removeLayer(e.marker);
  for (const s of e.segs) layers.trail.removeLayer(s);
}

function render(snap) {
  const now = performance.now() / 1000;
  const present = new Set();
  let planes = 0, ferries = 0;

  for (const v of snap.vehicles) {
    present.add(v.id);
    upsert(v, now);
    if (v.kind === "plane") planes++;
    else ferries++;
  }

  for (const [id, e] of fleet) {
    if (!present.has(id)) {
      remove(e);
      fleet.delete(id);
    }
  }

  document.getElementById("count-plane").textContent = planes;
  document.getElementById("count-ferry").textContent = ferries;
  renderFeeds(snap.feeds || [], snap.t);
  document.getElementById("clock").textContent = clockOf(snap.t);
}

function renderFeeds(feeds, serverNow) {
  document.getElementById("feeds").innerHTML = feeds
    .map((f) => {
      const age = f.lastMs ? serverNow - f.lastMs : Infinity;
      const cls = !f.lastMs ? "dead" : age < 30000 ? "live" : "stale";
      return (
        `<div class="feed"><span class="fdot ${cls}"></span>` +
        `<span class="fname">${f.name}</span>` +
        `<span class="fcount">${f.count}</span></div>`
      );
    })
    .join("");
}

// --- toggles ---------------------------------------------------------------

function wireToggle(id, key) {
  document.getElementById(id).addEventListener("change", (e) => {
    if (e.target.checked) map.addLayer(layers[key]);
    else map.removeLayer(layers[key]);
  });
}
wireToggle("toggle-plane", "plane");
wireToggle("toggle-ferry", "ferry");
wireToggle("toggle-trail", "trail");

// --- stream ----------------------------------------------------------------

const conn = document.getElementById("conn");

function connect() {
  const es = new EventSource("/events");
  es.onopen = () => {
    conn.className = "conn on";
    conn.textContent = "live";
  };
  es.onmessage = (e) => {
    try {
      render(JSON.parse(e.data));
    } catch (err) {
      console.error("bad frame", err);
    }
  };
  es.onerror = () => {
    conn.className = "conn off";
    conn.textContent = "reconnecting…";
  };
}
connect();

// --- helpers ---------------------------------------------------------------

function lerpAngle(a, b, t) {
  const d = ((b - a + 540) % 360) - 180; // shortest way around
  return a + d * t;
}
function fmtInt(n) {
  return Math.round(n || 0).toLocaleString();
}
function fmt1(n) {
  return (Math.round((n || 0) * 10) / 10).toFixed(1);
}
function clockOf(ms) {
  const d = new Date(ms || Date.now());
  const p = (x) => String(x).padStart(2, "0");
  return `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
}
