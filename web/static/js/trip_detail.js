// Trip replay: map trail and timeline, with stop ticks, gaps and speed.
// The server renders the page; this script fetches and replays its locations.
(function () {
  const el = document.getElementById("trip-map");
  const dataEl = document.getElementById("trip-data");
  const VT = window.VT || {};
  if (!el || !dataEl || typeof L === "undefined" || !VT.newMap) return;
  const byId = id => document.getElementById(id);

  const cfg = JSON.parse(dataEl.textContent);
  const reduceMotion = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  // The route's colour is the feed's; it reaches a style only as six hex digits.
  const color = /^#[0-9a-fA-F]{6}$/.test(cfg.color) ? cfg.color : "#3B6939";

  // Share map setup with the live map; canvas keeps large trails efficient.
  const map = VT.newMap(el, { preferCanvas: true });
  byId("trip-in").addEventListener("click", () => map.zoomIn());
  byId("trip-out").addEventListener("click", () => map.zoomOut());

  if (cfg.shape.length > 1) {
    L.polyline(cfg.shape, { color: "#8E918F", weight: 4, opacity: 0.7, interactive: false }).addTo(map);
  }
  const stopIcon = L.divIcon({ className: "", html: '<div class="stop-marker"></div>', iconSize: [12, 12], iconAnchor: [6, 6] });
  cfg.stops.forEach(s => {
    L.marker([s.lat, s.lon], { icon: stopIcon, keyboard: false })
      // A stop name is the feed's text, never markup: a string tooltip
      // would be parsed as HTML.
      .bindTooltip(Object.assign(document.createElement("span"), { textContent: s.name }), { direction: "top", offset: [0, -6] })
      .addTo(map);
  });

  const trailLayer = L.layerGroup().addTo(map);
  const marker = L.marker([0, 0], {
    icon: L.divIcon({
      className: "veh-icon",
      html: '<div class="veh-marker selected"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 2.5 19.5 21 12 17.2 4.5 21Z"/></svg></div>',
      iconSize: [30, 30],
      iconAnchor: [15, 15],
    }),
    keyboard: false,
    zIndexOffset: 1000,
  });

  const slider = byId("trip-slider");
  const playButton = byId("trip-play");
  const timeLabel = byId("trip-time");
  const metaLabel = byId("trip-meta");
  const line = document.querySelector("#trip-recorder .the-line");
  const thumb = byId("trip-thumb");
  const ticks = byId("trip-ticks");
  const speedButtons = Array.from(document.querySelectorAll("[data-speed]"));

  let clock;
  try {
    clock = new Intl.DateTimeFormat("en-GB", { timeZone: cfg.timezone, hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23" });
  } catch (e) {
    clock = new Intl.DateTimeFormat("en-GB", { timeZone: "UTC", hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23" });
  }

  let points = [];
  // index is the report the marker is at, or the last one it has passed
  // while playing; playClock is the playback time in unix seconds.
  let index = 0;
  let playClock = 0;
  let speed = 60;
  let playing = false;
  let lastFrame = 0;
  // fitted is whether the view has been fitted to the trail or the shape. A
  // page opened before a trip's first report has nothing to fit to, and
  // starts on the whole world.
  let fitted = false;

  function latLng(p) {
    return [p.latitude, p.longitude];
  }

  function isGap(a, b) {
    return b.reported_at - a.reported_at > cfg.gap_seconds;
  }

  // along is where a time sits on the timeline, as a percentage of its
  // width: the line runs from the first report to the last.
  function along(seconds) {
    const first = points[0].reported_at;
    const span = Math.max(1, points[points.length - 1].reported_at - first);
    return Math.min(100, Math.max(0, ((seconds - first) / span) * 100));
  }

  // Draw the route-coloured trail with a dark casing and dashed gaps.
  function drawTrail() {
    trailLayer.clearLayers();
    let run = [];
    const flush = () => {
      if (run.length > 1) {
        L.polyline(run, { color: "#1F1F1F", weight: 9, opacity: 0.55, interactive: false }).addTo(trailLayer);
        L.polyline(run, { color: color, weight: 5, interactive: false }).addTo(trailLayer);
      }
      run = [];
    };
    points.forEach((p, i) => {
      if (i > 0 && isGap(points[i - 1], p)) {
        flush();
        L.polyline([latLng(points[i - 1]), latLng(p)], { color: color, weight: 4, dashArray: "4 8", interactive: false }).addTo(trailLayer);
      }
      run.push(latLng(p));
    });
    flush();
  }

  // Draw stop ticks, report gaps and speed on the time-based replay line.
  function drawTimeline() {
    ticks.textContent = "";
    document.querySelectorAll("#trip-stops tr[data-passed]").forEach(row => {
      const tick = document.createElement("span");
      tick.className = "stop";
      tick.style.left = along(Number(row.dataset.passed)) + "%";
      tick.title = row.dataset.stop;
      ticks.appendChild(tick);
    });
    // Avoid spreading a large trail into Math.max (stack overflow).
    const fastest = points.reduce((most, p) => Math.max(most, p.speed || 0), 10);
    let path = "";
    let area = "";
    let pen = false;
    points.forEach((p, i) => {
      const x = (along(p.reported_at) * 10).toFixed(1);
      if (i > 0 && isGap(points[i - 1], p)) {
        const from = along(points[i - 1].reported_at);
        const gap = document.createElement("span");
        gap.className = "gap";
        gap.style.left = from + "%";
        gap.style.width = along(p.reported_at) - from + "%";
        gap.title = "No report for " + Math.round((p.reported_at - points[i - 1].reported_at) / 60) + " min";
        ticks.appendChild(gap);
        if (pen) area += "L" + (from * 10).toFixed(1) + " 44";
        pen = false;
      }
      if (p.speed == null) return;
      const y = (42 - (p.speed / fastest) * 36).toFixed(1);
      path += (pen ? "L" : "M") + x + " " + y;
      area += (pen ? "L" : "M" + x + " 44L") + x + " " + y;
      pen = true;
    });
    if (pen) area += "L" + (along(points[points.length - 1].reported_at) * 10).toFixed(1) + " 44";
    const speedChart = byId("trip-speed");
    speedChart.innerHTML = '<path class="area"></path><path class="line" style="stroke-width:1.5" vector-effect="non-scaling-stroke"></path>';
    speedChart.firstChild.setAttribute("d", area);
    speedChart.lastChild.setAttribute("d", path);
  }

  // heading is which way the vehicle faced at report i: the phone's bearing,
  // or the way from the report before when the phone gave none.
  function heading(i) {
    const p = points[i];
    if (p.bearing != null) return p.bearing;
    const from = points[i - 1];
    if (!from || (from.latitude === p.latitude && from.longitude === p.longitude)) return null;
    const east = (p.longitude - from.longitude) * Math.cos((p.latitude * Math.PI) / 180);
    return (Math.atan2(east, p.latitude - from.latitude) * 180) / Math.PI;
  }

  function showReport(i) {
    index = i;
    slider.value = String(i);
    const p = points[i];
    const time = clock.format(new Date(p.reported_at * 1000));
    let meta = "report " + (i + 1) + " of " + points.length;
    if (p.speed != null) meta += ", " + Math.round(p.speed * 3.6) + " km/h";
    timeLabel.textContent = time;
    metaLabel.textContent = meta;
    slider.setAttribute("aria-valuetext", time + ", " + meta);
    const icon = marker.getElement();
    if (icon) {
      const turn = heading(i);
      icon.firstChild.classList.toggle("no-bearing", turn == null);
      if (turn != null) icon.querySelector("svg").style.transform = "rotate(" + turn + "deg)";
    }
  }

  function keepInView(ll) {
    if (!map.getBounds().contains(ll)) map.panTo(ll, { animate: !reduceMotion });
  }

  // goTo moves the marker to report i and the playback time with it.
  function goTo(i) {
    playClock = points[i].reported_at;
    marker.setLatLng(latLng(points[i]));
    thumb.style.left = along(playClock) + "%";
    showReport(i);
    keepInView(latLng(points[i]));
  }

  function setPlaying(on) {
    playing = on;
    playButton.querySelector("span").textContent = on ? "Pause" : "Play";
    // The other icon of the sheet the page drew the button from, whatever its address.
    const use = playButton.querySelector("use");
    use.setAttribute("href", use.getAttribute("href").replace(/#.*$/, "#" + (on ? "pause" : "play_arrow")));
    if (on) {
      lastFrame = performance.now();
      requestAnimationFrame(frame);
    }
  }

  // Advance playback and interpolate between reports, but never across a gap.
  function frame(now) {
    if (!playing) return;
    playClock += ((now - lastFrame) / 1000) * speed;
    lastFrame = now;
    let i = index;
    while (i < points.length - 1 && points[i + 1].reported_at <= playClock) i++;
    if (i >= points.length - 1) {
      goTo(points.length - 1);
      setPlaying(false);
      return;
    }
    if (i !== index) showReport(i);
    const a = points[i];
    const b = points[i + 1];
    let ll = latLng(a);
    if (!isGap(a, b) && b.reported_at > a.reported_at) {
      const f = (playClock - a.reported_at) / (b.reported_at - a.reported_at);
      ll = [a.latitude + (b.latitude - a.latitude) * f, a.longitude + (b.longitude - a.longitude) * f];
    }
    marker.setLatLng(ll);
    thumb.style.left = along(playClock) + "%";
    keepInView(ll);
    requestAnimationFrame(frame);
  }

  playButton.addEventListener("click", () => {
    if (playing) {
      setPlaying(false);
      return;
    }
    if (index >= points.length - 1) goTo(0);
    setPlaying(true);
  });

  speedButtons.forEach(b => {
    b.addEventListener("click", () => {
      speed = Number(b.dataset.speed);
      speedButtons.forEach(o => o.setAttribute("aria-pressed", String(o === b)));
    });
  });

  slider.addEventListener("input", () => {
    setPlaying(false);
    goTo(Number(slider.value));
  });

  // The line is spaced by time and the range input by report, so a pointer
  // on the line goes to the report nearest the time under it.
  function seek(e) {
    const box = line.getBoundingClientRect();
    const first = points[0].reported_at;
    const at = first + Math.min(1, Math.max(0, (e.clientX - box.left) / box.width)) * (points[points.length - 1].reported_at - first);
    let nearest = 0;
    points.forEach((p, i) => {
      if (Math.abs(p.reported_at - at) < Math.abs(points[nearest].reported_at - at)) nearest = i;
    });
    setPlaying(false);
    goTo(nearest);
  }
  line.addEventListener("pointerdown", e => {
    if (!points.length) return;
    line.setPointerCapture(e.pointerId);
    seek(e);
  });
  line.addEventListener("pointermove", e => {
    if (line.hasPointerCapture(e.pointerId)) seek(e);
  });

  // The gap list is drawn by the server and replaced on each refresh of an
  // active trip, so its buttons are handled where they are clicked.
  document.addEventListener("click", e => {
    const button = e.target.closest("[data-gap]");
    if (!button || !points.length) return;
    const i = Math.min(Number(button.dataset.gap), points.length - 1);
    setPlaying(false);
    goTo(i);
    const next = points[Math.min(i + 1, points.length - 1)];
    VT.fly(map, [latLng(points[i]), latLng(next)], { padding: [60, 60], maxZoom: 17 });
    el.scrollIntoView({ behavior: reduceMotion ? "auto" : "smooth", block: "center" });
  });

  // setPoints shows a new trail, keeping the marker on the newest report if
  // it was there, as it is when the page opens.
  function buildCSVParts(pts) {
    const limit = Number(cfg.csv_limit) || 1000;
    if (!cfg.csv_url || !pts.length) return [];
    const parts = [];
    for (let start = 0; start < pts.length;) {
      let end = Math.min(start + limit, pts.length);
      let cut = end;
      while (cut > start && cut < pts.length && pts[cut].reported_at === pts[cut - 1].reported_at) {
        cut--;
      }
      if (cut > start) {
        end = cut;
      } else {
        while (end < pts.length && pts[end].reported_at === pts[end - 1].reported_at) {
          end++;
        }
      }
      const from = pts[start].reported_at;
      let to = pts[end - 1].reported_at;
      if (end < pts.length) {
        to = pts[end].reported_at - 1;
      }
      const url = new URL(cfg.csv_url, window.location.href);
      url.searchParams.set("format", "csv");
      url.searchParams.set("from", String(from));
      url.searchParams.set("to", String(to));
      url.searchParams.set("limit", String(limit));
      parts.push({
        url: url.pathname + url.search,
        label: clock.format(new Date(pts[start].reported_at * 1000)) + " to " + clock.format(new Date(pts[end - 1].reported_at * 1000)),
      });
      start = end;
    }
    return parts;
  }

  function renderCSVParts() {
    const header = byId("trip-header");
    if (!header || !points.length) return;
    const parts = buildCSVParts(points);
    if (!parts.length) return;
    const single = header.querySelector('.page-actions a[href*="format=csv"]');
    const existing = byId("trip-csv-parts");
    if (parts.length === 1) {
      if (single) single.setAttribute("href", parts[0].url);
      if (existing) existing.remove();
      return;
    }
    if (single) single.remove();
    const p = existing || document.createElement("p");
    p.className = "help";
    p.id = "trip-csv-parts";
    p.style.flexBasis = "100%";
    p.style.margin = "0";
    p.textContent = "Download CSV in " + parts.length + " parts: ";
    parts.forEach((part, i) => {
      if (i > 0) p.appendChild(document.createTextNode(", "));
      const a = document.createElement("a");
      a.setAttribute("href", part.url);
      a.textContent = part.label;
      p.appendChild(a);
    });
    if (!existing) {
      const note = byId("trip-truncation-note");
      header.insertBefore(p, note || null);
    }
  }

  function setPoints(fresh) {
    const following = !points.length || index >= points.length - 1;
    points = fresh;
    renderCSVParts();
    drawTrail();
    const empty = points.length === 0;
    byId("trip-empty").hidden = !empty;
    slider.disabled = empty;
    playButton.disabled = empty;
    if (empty) return;
    if (!fitted) fitView();
    drawTimeline();
    slider.max = String(points.length - 1);
    if (!map.hasLayer(marker)) marker.addTo(map);
    if (following && !playing) {
      goTo(points.length - 1);
    } else {
      showReport(Math.min(index, points.length - 1));
      thumb.style.left = along(playClock) + "%";
    }
  }

  // Fetch bounded pages; cursorKey selects the request and response cursor fields.
  async function fetchPages(params, cursorKey, nextKey, onPage) {
    const points = [];
    let cursor = null;
    let trip = null;
    let serverTime = null;
    let pages = 0;
    for (;;) {
      const url = new URL(cfg.trail_url, window.location.href);
      url.searchParams.set("limit", "1000");
      Object.entries(params).forEach(([key, value]) => url.searchParams.set(key, String(value)));
      if (cursor !== null) url.searchParams.set(cursorKey, cursor);
      const res = await fetch(url, { headers: { Accept: "application/json" } });
      if (!res.ok) throw new Error("HTTP " + res.status);
      const data = await res.json();
      if (data.trip) trip = data.trip;
      points.push(...(data.points || []));
      pages++;
      if (onPage) onPage(points, pages);
      const pagination = data.pagination || {};
      const pageServerTime = Number(pagination.server_time);
      if (!Number.isSafeInteger(pageServerTime) || pageServerTime <= 0) {
        throw new Error("trip location response has an invalid server watermark");
      }
      if (serverTime === null) serverTime = pageServerTime;
      if (!pagination.has_more) return { trip, points, serverTime };
      const next = pagination[nextKey];
      if (cursorKey === "after_id"
        ? !Number.isSafeInteger(Number(next)) || Number(next) <= Number(cursor || params.after_id)
        : !next) {
        throw new Error("trip location pagination cursor did not advance");
      }
      cursor = String(next);
      if (pages > 10000) throw new Error("trip location pagination exceeded safety limit");
    }
  }

  function fetchTrail(onPage) {
    return fetchPages({}, "cursor", "next_cursor", onPage);
  }

  let lastUpdateReceivedAt = 0;
  let historyLoaded = false;
  let finalHistoryReconciled = false;

  async function fetchTripUpdates() {
    const data = await fetchPages(
      { after_id: 0, received_after: Math.max(0, lastUpdateReceivedAt) },
      "after_id",
      "next_after_id"
    );
    lastUpdateReceivedAt = Math.max(lastUpdateReceivedAt, data.serverTime);
    return data;
  }

  function mergeTripUpdates(incoming) {
    if (!incoming.length) return points;
    const byID = new Map(points.map(point => [point.id, point]));
    incoming.forEach(point => byID.set(point.id, point));
    return [...byID.values()].sort((a, b) =>
      a.reported_at - b.reported_at ||
      Date.parse(a.received_at) - Date.parse(b.received_at) ||
      a.id - b.id
    );
  }

  // Refresh server-rendered trip sections without losing the active focus.
  async function refreshSections() {
    const res = await fetch(location.href, { headers: { Accept: "text/html" } });
    if (!res.ok) return false;
    const doc = new DOMParser().parseFromString(await res.text(), "text/html");
    // An expired session is sent to the sign-in page, which has no header.
    if (!doc.getElementById("trip-header")) return false;
    // End trip's dialog submits the form it was opened from, and a form taken
    // out of the page submits nothing, so the sections wait for it to close.
    if (document.querySelector("dialog[open]")) return false;
    const focused = document.activeElement;
    let refocus = null;
    ["trip-header", "trip-facts", "trip-stops", "trip-gaps"].forEach(id => {
      const fresh = doc.getElementById(id);
      const old = document.getElementById(id);
      if (!fresh || !old) return;
      if (old !== focused && old.contains(focused)) refocus = twin(focused, old, fresh);
      old.replaceWith(fresh);
    });
    // The keyboard stays on the control it was on, not dropped to the page.
    if (refocus) refocus.focus({ preventScroll: true });
    renderCSVParts();
    if (points.length) drawTimeline();
    return true;
  }

  // Find the corresponding control in a refreshed section to restore focus.
  function twin(el, old, fresh) {
    const key = e => [e.tagName, e.dataset.gap, e.form && e.form.getAttribute("action"), e.textContent.trim()].join("\n");
    const want = key(el);
    const alike = root => [...root.querySelectorAll("a[href], button, input, select, textarea")].filter(e => key(e) === want);
    return alike(fresh)[alike(old).indexOf(el)] || null;
  }

  let timer = null;
  // refreshing stops the timer and the tab coming back into view from
  // starting a second refresh before the first ends, so an older answer can
  // never land after a newer one.
  let refreshing = false;
  // sectionsStale is set while the page's sections are behind the trail.
  let sectionsStale = false;

  async function refresh() {
    if (refreshing) return;
    refreshing = true;
    try {
      let data;
      if (!historyLoaded) {
        data = await fetchTrail();
        historyLoaded = true;
        lastUpdateReceivedAt = Math.max(lastUpdateReceivedAt, data.serverTime);
        finalHistoryReconciled = !!(data.trip && data.trip.status !== "active");
        setPoints(data.points || []);
        if (points.length) fitView();
        sectionsStale = true;
      } else {
        data = await fetchTripUpdates();
        const ended = data.trip && data.trip.status !== "active";
        if (ended && !finalHistoryReconciled) {
          data = await fetchTrail();
          setPoints(data.points || []);
          lastUpdateReceivedAt = Math.max(lastUpdateReceivedAt, data.serverTime);
          finalHistoryReconciled = true;
          sectionsStale = true;
        } else if (!ended) {
          const merged = mergeTripUpdates(data.points || []);
          if (merged.length !== points.length) {
            setPoints(merged);
            sectionsStale = true;
          }
        }
      }
      const ended = data.trip && data.trip.status !== "active";
      if (ended) sectionsStale = true;
      if (sectionsStale) sectionsStale = !(await refreshSections());
      // The page keeps polling until it shows the trip as ended.
      if (ended && finalHistoryReconciled && !sectionsStale) {
        cfg.active = false;
        clearInterval(timer);
        document.getElementById("trip-live-note")?.remove();
      }
    } catch (e) {
      console.error("trip refresh failed", e);
    } finally {
      refreshing = false;
    }
  }

  // fitView shows the whole trail and the route's shape, when there is either.
  function fitView() {
    const bounds = points.map(latLng).concat(cfg.shape);
    if (!bounds.length) return;
    map.fitBounds(bounds, { padding: [40, 40], maxZoom: 16, animate: false });
    fitted = true;
  }

  async function load() {
    try {
      const data = await fetchTrail((partial, pageNumber) => {
        // Put the first bounded page on screen immediately; later pages are
        // appended in memory and the complete trail is rendered at the end.
        if (pageNumber === 1) {
          setPoints(partial.slice());
          if (!fitted) fitView();
        }
      });
      historyLoaded = true;
      lastUpdateReceivedAt = Math.max(lastUpdateReceivedAt, data.serverTime);
      finalHistoryReconciled = !!(data.trip && data.trip.status !== "active");
      setPoints(data.points || []);
      // The first page makes the replay usable quickly; fit again after all
      // pages arrive so the initial view includes the complete trip.
      if (data.points && data.points.length) fitView();
      else if (!fitted) fitView();
    } catch (e) {
      console.error("trail load failed", e);
    }
    // Poll active trips, and retry an incomplete initial history even when
    // the trip has already ended.
    if (cfg.active || !historyLoaded) {
      timer = setInterval(() => {
        if (!document.hidden && (cfg.active || !historyLoaded || sectionsStale)) refresh();
      }, 10000);
      document.addEventListener("visibilitychange", () => {
        if (!document.hidden && (cfg.active || !historyLoaded || sectionsStale)) refresh();
      });
    }
  }

  load();
})();
