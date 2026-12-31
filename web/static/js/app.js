// Shell behaviour for every admin page. No framework, no build step. Every
// page works without it; controls that need it carry the class js-only.
(function () {
  "use strict";
  var $ = function (s, r) { return (r || document).querySelector(s); };
  var $$ = function (s, r) { return Array.prototype.slice.call((r || document).querySelectorAll(s)); };
  var reduce = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  var VT = (window.VT = window.VT || {});
  var store = {
    get: function (k) { try { return localStorage.getItem(k); } catch (e) { return null; } },
    set: function (k, v) { try { localStorage.setItem(k, v); } catch (e) {} },
  };
  /* The icon sheet sits beside this script's folder, so its address carries the same version as this
     script's and the browser answers from the copy it kept. */
  var icons = new URL("../icons.svg", document.currentScript.src).pathname;
  VT.icon = function (name) { return icons + "#" + name; };
  VT.getJSON = function (url) {
    return fetch(url, { headers: { Accept: "application/json" } }).then(function (r) {
      if (!r.ok) { var e = new Error("HTTP " + r.status); e.status = r.status; throw e; }
      return r.json();
    });
  };
  /* A 401 is the server saying the session has ended (it lasts 24 h, and Sign out in another tab ends it too),
     not a server that does not answer. Signing in again comes back to this page. */
  VT.signedOut = function (e) { return !!e && e.status === 401; };
  VT.signIn = function () { return "/admin/login?next=" + encodeURIComponent(location.pathname + location.search); };

  /* Menu rail: fold and open, remembered. */
  var shell = $(".shell");
  $$("[data-rail-toggle]").forEach(function (b) {
    b.addEventListener("click", function () {
      var next = shell.dataset.rail === "folded" ? "open" : "folded";
      shell.dataset.rail = next;
      store.set("rail", next);
      window.dispatchEvent(new Event("resize"));
    });
  });

  /* Light or dark: the system setting until someone picks one here. Where the browser can, and motion is
     wanted, the window cross-fades from one to the other as a single picture. */
  var fade;
  $$("[data-theme-toggle]").forEach(function (b) {
    b.addEventListener("click", function () {
      var root = document.documentElement;
      var flip = function () {
        var dark = root.dataset.theme ? root.dataset.theme === "dark" : window.matchMedia("(prefers-color-scheme: dark)").matches;
        root.dataset.theme = dark ? "light" : "dark";
        store.set("theme", root.dataset.theme);
      };
      if (reduce || !document.startViewTransition) { flip(); return; }
      // A second click starts a new fade, which ends the one still playing. The window stays one picture until
      // the newest is over.
      root.classList.add("theming");
      var mine = (fade = document.startViewTransition(flip));
      var done = function () { if (fade === mine) root.classList.remove("theming"); };
      mine.finished.then(done, done);
    });
  });

  /* The account menu, with Sign out, is a popover. A browser without popovers opens the account page
     instead, which has Sign out too. Such a browser does not hide the menu either, so it is hidden here:
     it would sit open over the top right of every page. */
  if (!("popover" in HTMLElement.prototype)) {
    var account = $("#account");
    if (account) account.hidden = true;
    $$('[popovertarget="account"]').forEach(function (b) { b.addEventListener("click", function () { location.href = "/admin/more"; }); });
  }

  /* Numbers count to their value once, and from their old value when they change. The values a page showed
     are kept for the tab, each under its tile's key, so a page that is opened again, or refreshes itself,
     counts from what it showed, whichever tiles have a number this time. */
  var fmt = new Intl.NumberFormat("en");
  VT.setCount = function (el, to) {
    var from = Number(el.dataset.shown || 0), changed = Number(el.dataset.count) !== to;
    el.dataset.count = to;
    // A number the page changes while it is open is the one to count from next time.
    if (changed) keep();
    if (reduce || from === to) { el.textContent = fmt.format(to); el.dataset.shown = to; return; }
    var t0 = performance.now();
    cancelAnimationFrame(el._raf);
    (function step(now) {
      var p = Math.min(1, (now - t0) / 600), e = 1 - Math.pow(1 - p, 3);
      el.textContent = fmt.format(Math.round(from + (to - from) * e));
      if (p < 1) el._raf = requestAnimationFrame(step); else el.dataset.shown = to;
    })(t0);
  };
  var here = location.pathname + location.search, counts = $$(".count-up[data-count]");
  var keyOf = function (el) { var tile = el.closest("[data-count-key]"); return tile && tile.dataset.countKey; };
  var stored = function () { try { return JSON.parse(sessionStorage.getItem("seen")) || {}; } catch (e) { return {}; } };
  var was = stored()[here] || {};
  counts.forEach(function (el) { var n = was[keyOf(el)]; if (typeof n === "number") el.dataset.shown = n; });
  /* early.js reads this list before a page is drawn: one that is on it arrives without its entrances. The
     thirty pages shown last are kept. */
  function keep() {
    var seen = stored(), mine = {};
    $$(".count-up[data-count]").forEach(function (el) { var key = keyOf(el); if (key) mine[key] = Number(el.dataset.count); });
    delete seen[here];
    seen[here] = mine;
    if (Object.keys(seen).length > 30) delete seen[Object.keys(seen)[0]];
    try { sessionStorage.setItem("seen", JSON.stringify(seen)); } catch (e) {}
  }
  keep();

  /* A number counts, and a chart draws, when it is on the screen: one below the fold is held at its start
     until it scrolls into view. */
  var held = function (el) { return el.getAnimations ? el.getAnimations({ subtree: true }) : []; };
  var inView = !reduce && window.IntersectionObserver && new IntersectionObserver(function (found) {
    found.forEach(function (f) {
      if (!f.isIntersecting) return;
      inView.unobserve(f.target);
      if (f.target.dataset.count) VT.setCount(f.target, Number(f.target.dataset.count));
      else held(f.target).forEach(function (a) { a.play(); });
    });
  }, { threshold: 0.25 });
  counts.concat($$(".chart, .grow-x")).forEach(function (el) {
    var counted = !!el.dataset.count;
    if (!inView || el.getBoundingClientRect().top < window.innerHeight) { if (counted) VT.setCount(el, Number(el.dataset.count)); return; }
    if (counted) el.textContent = fmt.format(Number(el.dataset.shown || 0));
    else held(el).forEach(function (a) { a.pause(); a.currentTime = 0; });
    inView.observe(el);
  });

  /* A chart's value under the pointer. The same numbers are in the page as text. */
  var tip = $("#tip");
  if (tip) {
    document.addEventListener("pointermove", function (ev) {
      var hit = ev.target.closest(".chart .hit[data-tip]");
      if (!hit) { tip.classList.toggle("show", false); return; }
      var parts = hit.dataset.tip.split("|"), b = document.createElement("b");
      b.textContent = parts[0];
      tip.textContent = "";
      tip.appendChild(b);
      tip.appendChild(document.createTextNode(parts[1] || ""));
      tip.style.left = Math.min(window.innerWidth - tip.offsetWidth - 12, ev.clientX + 14) + window.scrollX + "px";
      tip.style.top = ev.clientY - 12 - tip.offsetHeight + window.scrollY + "px";
      tip.classList.add("show");
    });
  }

  /* The pulse: how many vehicles are reporting, and how old that answer is. The page arrives with the
     server's counts; after that the live answer is asked for every 10 s and the alerts every 30 s. */
  var pulse = $("#pulse"), age = $("#pulse-age"), heardAt = Date.now(), sharedAt = 0, alertsAt = 0, quiet = {}, out = false;
  function span(s) { return s < 2 ? "just now" : s < 90 ? s + " s" : Math.round(s / 60) + " min"; }
  /* The counts are a live region: written only when they change, so nothing is read out again. */
  function say(el, n) { if (el.textContent !== String(n)) el.textContent = n; }
  function showHeard(ids) {
    heardAt = Date.now();
    out = false;
    var reporting = ids.filter(function (id) { return !quiet[id]; }).length;
    pulse.dataset.state = reporting ? "live" : "idle";
    delete pulse.dataset.known;
    say($("#pulse-reporting"), reporting);
    if (!reduce) { pulse.classList.remove("beat"); void pulse.offsetWidth; pulse.classList.add("beat"); }
  }
  function showAlerts(quietIds, count) {
    alertsAt = Date.now();
    quiet = {};
    quietIds.forEach(function (id) { quiet[id] = true; });
    say($("#pulse-quiet"), quietIds.length);
    $("#pulse-q").hidden = !quietIds.length;
    $$("[data-alert-count]").forEach(function (c) { c.textContent = count || ""; c.hidden = !count; });
    $$("[data-alert-link]").forEach(function (a) { a.setAttribute("aria-label", count ? "Alerts, " + count + " open" : "Alerts"); });
  }
  /* Open admin tabs share what they hear, so one asks and the others listen: a tab does not ask while
     another has shared an answer in the last 9 s, and takes over by itself when that one is closed or hidden. */
  var tabs = pulse && window.BroadcastChannel ? new BroadcastChannel("vt-pulse") : null;
  if (tabs) tabs.onmessage = function (ev) {
    if (ev.data.live) { sharedAt = Date.now(); showHeard(ev.data.live); } else showAlerts(ev.data.quiet, ev.data.count);
  };
  VT.heard = function (live) {
    var ids = live.vehicles.map(function (v) { return v.vehicle_id; });
    showHeard(ids);
    if (tabs) tabs.postMessage({ live: ids });
  };
  /* unknown: the page has had no live answer at all, so the counts it was drawn with are not shown as current. */
  VT.lost = function (unknown, signedOut) { pulse.dataset.state = "stale"; if (unknown) pulse.dataset.known = "0"; out = !!signedOut; };
  VT.alerts = function (list) {
    var ids = list.alerts.filter(function (a) { return a.kind === "quiet"; }).map(function (a) { return a.trip.vehicle_id; });
    showAlerts(ids, list.count);
    if (tabs) tabs.postMessage({ quiet: ids, count: list.count });
  };
  /* The live map asks for the same answers itself and hands them over, so the shell does not ask twice. */
  function poll() {
    if (document.hidden || VT.ownsPulse || Date.now() - sharedAt < 9000) return;
    var alerts = Date.now() - alertsAt < 29000 ? Promise.resolve() : VT.getJSON("/api/v1/admin/alerts").then(VT.alerts).catch(function () {});
    alerts.then(function () { return VT.getJSON("/api/v1/admin/vehicles/live"); }).then(VT.heard, function (e) { VT.lost(false, VT.signedOut(e)); });
  }
  if (pulse) {
    setInterval(function () {
      var s = Math.round((Date.now() - heardAt) / 1000);
      if (s > 30 && !document.hidden) pulse.dataset.state = "stale";
      var stale = pulse.dataset.state === "stale";
      age.textContent = out ? "signed out" : stale ? "no answer for " + (s < 90 ? s + " s" : span(s)) : s < 2 ? "updated just now" : "updated " + span(s) + " ago";
    }, 1000);
    setInterval(poll, 10000);
    document.addEventListener("visibilitychange", poll);
  }

  /* A message that confirms something leaves by itself. One that says something failed stays until closed. */
  $$("[data-toast]").forEach(function (t) {
    var close = function () { t.hidden = true; };
    $("[data-toast-close]", t).addEventListener("click", close);
    if (!t.hasAttribute("data-toast-stay")) setTimeout(close, 6000);
  });

  /* Alerts and Feed health reload themselves, which would shut a table someone opened to look into a problem.
     The ones that are open are kept for the tab, by name, and opened again. */
  var keeps = $$("details[data-keep-open]"), keptOpen = "open " + location.pathname;
  if (keeps.length) {
    var named = [];
    try { named = JSON.parse(sessionStorage.getItem(keptOpen)) || []; } catch (e) {}
    keeps.forEach(function (d) {
      if (named.indexOf(d.dataset.keepOpen) !== -1) d.open = true;
      d.addEventListener("toggle", function () {
        var open = keeps.filter(function (k) { return k.open; }).map(function (k) { return k.dataset.keepOpen; });
        try { sessionStorage.setItem(keptOpen, JSON.stringify(open)); } catch (e) {}
      });
    });
  }

  /* Alerts and Feed health reload themselves, at a fragment too (reloadData in the server);
     Alerts waits while #alerts-q or #wh-q is focused or edited. */
  var reloads = $("main[data-reload]"), inputs = $$("#alerts-q, #wh-q");
  if (reloads) setInterval(function () {
    if (!inputs.some(function (el) {
      return document.activeElement === el || el.value !== el.defaultValue;
    })) location.reload();
  }, reloads.dataset.reload * 1000);

  /* Chips that show the alerts of one kind. The Alerts page reloads itself every 30 s, so the chip picked
     is kept for the tab. A kind with no open alert says so, and one kept from before the reload goes back
     to All, which is then kept: a later alert of that kind does not pick its chip again by itself. */
  var chips = $$("[data-filter]"), rows = $$("[data-kind]");
  function hasKind(kind) { return kind === "all" || rows.some(function (row) { return row.dataset.kind === kind; }); }
  function showKind(kind) {
    chips.forEach(function (c) { c.setAttribute("aria-pressed", String(c.dataset.filter === kind)); });
    rows.forEach(function (row) { row.hidden = kind !== "all" && row.dataset.kind !== kind; });
    var none = $("#alert-none");
    if (none) none.hidden = hasKind(kind);
  }
  chips.forEach(function (chip) {
    chip.addEventListener("click", function () {
      showKind(chip.dataset.filter);
      try { sessionStorage.setItem("alert-kind", chip.dataset.filter); } catch (e) {}
    });
  });
  if (chips.length) {
    var kept = null;
    try { kept = sessionStorage.getItem("alert-kind"); } catch (e) {}
    if (kept && !hasKind(kept)) { kept = null; try { sessionStorage.removeItem("alert-kind"); } catch (e) {} }
    showKind(kept || "all");
  }

  /* A real dialog in place of confirm(). Without JS the form posts as it is. */
  var dlg;
  document.addEventListener("submit", function (ev) {
    var f = ev.target;
    if (!f.dataset.confirm) return;
    ev.preventDefault();
    if (!dlg) {
      dlg = document.createElement("dialog");
      dlg.className = "dialog";
      dlg.setAttribute("aria-labelledby", "confirm-title");
      dlg.innerHTML = '<div class="dialog-body"><h2 class="dialog-title" id="confirm-title"></h2><p class="muted" style="margin:0"></p></div><div class="dialog-actions"><button class="btn" type="button" data-no>Cancel</button><button class="btn btn-danger-fill" type="button" data-yes></button></div>';
      document.body.appendChild(dlg);
      $("[data-no]", dlg).addEventListener("click", function () { dlg.close(); });
    }
    $(".dialog-title", dlg).textContent = f.dataset.confirm;
    $("p", dlg).textContent = f.dataset.confirmText || "";
    var yes = $("[data-yes]", dlg);
    yes.textContent = f.dataset.confirmOk || "OK";
    yes.onclick = function () { dlg.close(); sending(f); VT.going(null, f); f.submit(); };
    dlg.showModal();
  });

  /* Copy buttons take the text of the element they name, so a key or a password is on the page once. A second
     press while one says Copied starts its 1.5 s again, and the button goes back to what it said first. */
  document.addEventListener("click", function (ev) {
    var b = ev.target.closest("[data-copy-from]");
    if (!b || !navigator.clipboard) return;
    navigator.clipboard.writeText(document.getElementById(b.dataset.copyFrom).textContent).then(function () {
      if (!b._label) b._label = b.innerHTML;
      b.setAttribute("aria-live", "polite");
      b.textContent = "Copied";
      clearTimeout(b._copied);
      b._copied = setTimeout(function () { b.innerHTML = b._label; b._label = ""; }, 1500);
    }, function () {});
  });

  /* A file dropped on the import box goes into its file field. */
  $$(".drop").forEach(function (d) {
    ["dragenter", "dragover"].forEach(function (n) {
      d.addEventListener(n, function (ev) { ev.preventDefault(); d.classList.add("over"); });
    });
    d.addEventListener("dragleave", function () { d.classList.toggle("over", false); });
    d.addEventListener("drop", function (ev) {
      ev.preventDefault();
      d.classList.toggle("over", false);
      if (ev.dataTransfer.files.length) $("input", d).files = ev.dataTransfer.files;
    });
  });

  /* A page is fetched while the pointer rests on its link, so the click finds it there (Chrome and Edge;
     other browsers load it at the click, as before). Chrome would keep that copy for five minutes, and a page
     here shows what was true when it was fetched, so every ten seconds the rule comes out, which drops a copy
     not yet used, and goes back in a moment later: put back at once, Chrome never sees it gone and keeps the
     copy. The CSV template is a download, not a page. A form that changes something ends on a page that the
     change has made stale, often the very list a link beside its button goes to, so the rule comes out for
     good as it is sent. */
  var sending = function () {};
  if (HTMLScriptElement.supports && HTMLScriptElement.supports("speculationrules")) {
    var ahead = null, sent = false;
    var fetchAhead = function () {
      if (sent) return;
      ahead = document.createElement("script");
      ahead.type = "speculationrules";
      ahead.textContent = '{"prefetch":[{"where":{"and":[{"href_matches":"/admin/*"},{"not":{"href_matches":"/admin/*.csv"}}]},"eagerness":"moderate"}]}';
      document.head.appendChild(ahead);
    };
    fetchAhead();
    setInterval(function () { ahead.remove(); setTimeout(fetchAhead, 100); }, 10000);
    sending = function (f) { if (f.method === "post") { sent = true; ahead.remove(); } };
  }

  /* A click on a link or a form's button is answered at once: it looks pressed, and a line runs along the top
     if the next page has not come within 150 ms (the stylesheet holds the line back that long). The next page
     replaces all of it; it is taken off here for a page brought back by Back, and after ten seconds when no
     page came: a download, or a navigation that was stopped. Until then a form that changes something is not
     sent again: a second click would publish a notice twice, or make a second key. */
  var pressed = null, posted = null, waited = 0;
  function arrived() {
    clearTimeout(waited);
    if (pressed) pressed.classList.remove("going");
    pressed = posted = null;
    document.documentElement.classList.remove("waiting");
  }
  VT.going = function (el, form) {
    arrived();
    pressed = el || null;
    posted = form && form.method === "post" ? form : null;
    if (pressed) pressed.classList.add("going");
    document.documentElement.classList.add("waiting");
    waited = setTimeout(arrived, 10000);
  };
  document.addEventListener("click", function (ev) {
    var a = ev.target.closest("a[href]");
    /* Not a click that opens a new tab or window, and only a page of the admin: not a download, not a place
       on this page. */
    if (!a || ev.defaultPrevented || ev.metaKey || ev.ctrlKey || ev.shiftKey || ev.altKey) return;
    if (a.origin !== location.origin || !/^\/admin(\/|$)/.test(a.pathname) || /\.csv$/.test(a.pathname)) return;
    if (a.hash && a.pathname === location.pathname && a.search === location.search) return;
    VT.going(a);
  });
  // On the way down, so that a form already sent does not open its dialog again either.
  document.addEventListener("submit", function (ev) { if (ev.target === posted) { ev.preventDefault(); ev.stopImmediatePropagation(); } }, true);
  document.addEventListener("submit", function (ev) { if (!ev.defaultPrevented) { sending(ev.target); VT.going(ev.submitter, ev.target); } });
  window.addEventListener("pageshow", arrived);

  /* Search: jump to a page, route, vehicle, driver or trip. "/" or Ctrl K opens it. Pages come from the
     menu, routes from the schedule (asked for once), the rest from the list endpoints as the term is typed. */
  var pal = $("#palette"), q = $("#palette-q"), list = $("#palette-list"), shown = [], found = [], foundFor = "", failed = null, sel = 0, routes = null, asked = 0, timer = 0;
  var pages = $$(".rail a.rail-item").map(function (a) {
    return { g: "Pages", i: $("use", a).getAttribute("href").split("#")[1], t: $(".rail-label", a).textContent, h: a.getAttribute("href") };
  });
  function has(it, term) { return (it.t + " " + (it.s || "")).toLowerCase().indexOf(term) !== -1; }
  function draw() {
    var term = q.value.trim().toLowerCase();
    // Until the server has been asked about this term, what it found for the last one is kept only where it
    // still matches, so Enter does not open a result of the term before the last key.
    shown = pages.concat(routes || []).filter(function (it) { return !term || has(it, term); })
      .concat(term ? found.filter(function (it) { return foundFor === term || has(it, term); }) : []);
    sel = Math.min(sel, Math.max(0, shown.length - 1));
    list.textContent = "";
    var group = "";
    shown.forEach(function (it, i) {
      if (it.g !== group) {
        group = it.g;
        var h = document.createElement("div"); h.className = "palette-group"; h.setAttribute("role", "presentation"); h.textContent = group; list.appendChild(h);
      }
      var a = document.createElement("a"), text = document.createElement("span"), sub = document.createElement("span");
      a.className = "palette-item"; a.href = it.h; a.id = "palette-" + i;
      a.setAttribute("role", "option"); a.setAttribute("aria-selected", String(i === sel));
      a.innerHTML = '<svg class="icon" aria-hidden="true"><use></use></svg>';
      $("use", a).setAttribute("href", VT.icon(it.i));
      text.style.cssText = "min-width:0;flex:1"; text.textContent = it.t;
      sub.className = "sub"; sub.style.display = "block"; sub.textContent = it.s || "";
      text.appendChild(sub); a.appendChild(text); list.appendChild(a);
    });
    // A search the server did not answer has not found nothing: it says so, and when the session has ended,
    // where to sign in again.
    if (term && failed) {
      var f = document.createElement("div"); f.className = "empty";
      f.textContent = VT.signedOut(failed) ? "You are signed out, so vehicles, drivers and trips are not searched. " : "No answer from the server, so vehicles, drivers and trips are not searched.";
      if (VT.signedOut(failed)) { var a = document.createElement("a"); a.href = VT.signIn(); a.textContent = "Sign in again"; f.appendChild(a); }
      list.appendChild(f);
    } else if (!shown.length) {
      var e = document.createElement("div"); e.className = "empty";
      e.textContent = "Nothing matches. Try a vehicle label, a driver's name or a trip id."; list.appendChild(e);
    }
    q.setAttribute("aria-activedescendant", shown.length ? "palette-" + sel : "");
  }
  function ask() {
    var term = q.value.trim(), mine = ++asked;
    if (!term) return;
    var p = "?limit=5&q=" + encodeURIComponent(term), lost = null;
    Promise.all(["vehicles", "users", "trips"].map(function (k) {
      return VT.getJSON("/api/v1/admin/" + k + p).then(function (d) { return d[k]; }, function (e) { lost = VT.signedOut(lost) ? lost : e; return []; });
    })).then(function (r) {
      if (mine !== asked) return;
      failed = lost;
      found = r[0].map(function (v) {
        return { g: "Vehicles", i: "directions_bus", t: v.label || v.id, s: v.id, h: "/admin/vehicles/" + encodeURIComponent(v.id) + "/edit" };
      }).concat(r[1].map(function (u) {
        return { g: "Drivers and users", i: "person", t: u.name, s: u.email, h: "/admin/users/" + u.id + "/edit" };
      }), r[2].map(function (t) {
        return { g: "Trips", i: "timeline", t: "Trip " + t.id + ", " + t.gtfs_trip_id, s: (t.vehicle_label || t.vehicle_id) + ", " + (t.status === "active" ? "running" : "ended"), h: "/admin/trips/" + t.id };
      }));
      foundFor = term.toLowerCase();
      draw();
    });
  }
  function openPalette() {
    if (pal.open) return;
    if (!routes) {
      routes = [];
      VT.getJSON("/api/v1/gtfs/routes").then(function (d) {
        routes = d.routes.map(function (r) {
          return { g: "Routes", i: "route", t: (r.short_name + " " + r.long_name).trim() || r.id, s: "", h: "/admin/reports?route_id=" + encodeURIComponent(r.id) };
        });
        draw();
      }, function () { routes = null; });
    }
    sel = 0; q.value = ""; found = []; failed = null; draw(); pal.showModal(); q.focus();
  }
  if (pal) {
    $$("[data-palette-open]").forEach(function (b) { b.addEventListener("click", openPalette); });
    document.addEventListener("keydown", function (ev) {
      var typing = /INPUT|TEXTAREA|SELECT/.test(ev.target.tagName || "") || ev.target.isContentEditable;
      if ((ev.key === "/" && !typing) || ((ev.ctrlKey || ev.metaKey) && ev.key.toLowerCase() === "k")) { ev.preventDefault(); openPalette(); }
    });
    q.addEventListener("input", function () { sel = 0; clearTimeout(timer); if (q.value.trim()) timer = setTimeout(ask, 150); else { ++asked; failed = null; found = []; foundFor = ""; } draw(); });
    q.addEventListener("keydown", function (ev) {
      if ((ev.key === "ArrowDown" || ev.key === "ArrowUp") && shown.length) {
        ev.preventDefault();
        sel = Math.max(0, Math.min(shown.length - 1, sel + (ev.key === "ArrowDown" ? 1 : -1)));
        $$(".palette-item", list).forEach(function (a, i) { a.setAttribute("aria-selected", String(i === sel)); });
        q.setAttribute("aria-activedescendant", "palette-" + sel);
        $("#palette-" + sel).scrollIntoView({ block: "nearest" });
      }
      if (ev.key === "Enter" && shown[sel]) { VT.going($("#palette-" + sel)); location.href = shown[sel].h; }
    });
    pal.addEventListener("click", function (ev) { if (ev.target === pal) pal.close(); });
  }
})();
