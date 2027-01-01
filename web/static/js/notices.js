// The notice form's stop picker and its map of what the notice covers. The form works without this script: its
// routes are checkboxes and its stops a plain list, and those stay the form's own state here. The script reads
// them, offers the stops by name and on the map in place of the list, and draws what is chosen.
(function () {
  "use strict";
  var VT = window.VT || {};
  var form = document.querySelector("[data-notice-form]");
  if (!form) return;
  var locked = form.dataset.noticeForm === "ro";
  var all = function (sel) { return Array.prototype.slice.call(form.querySelectorAll(sel)); };
  var make = function (tag, cls, text) { var e = document.createElement(tag); if (cls) e.className = cls; if (text) e.textContent = text; return e; };
  var list = document.getElementById("stops"), network = form.querySelector('input[name="covers"][value="network"]');
  var routes = all("input[data-trip]");

  // Each stop of the schedule, from the list's options: the first is the stop whatever the route, the rest the
  // stop for one route alone.
  var stops = Object.create(null), order = [];
  (list ? Array.prototype.slice.call(list.options) : []).forEach(function (o) {
    var id = o.dataset.stop, s = stops[id];
    if (!s) { s = stops[id] = { id: id, name: o.dataset.name, at: [Number(o.dataset.lat), Number(o.dataset.lon)], options: [] }; order.push(s); }
    s.options.push(o);
  });
  var picked = function (s) { return s.options.some(function (o) { return o.selected; }); };
  var count = function (n, one, many) { return n + " " + (n === 1 ? one : many); };

  var changed = function () {};

  /* The picker: a box that finds a stop by name, and the chosen stops under it, each with whether it is for
     every route or one. Two stops can share a name, the two sides of a road often do, so those are offered with
     their ids. */
  var chosen, find;
  if (list) {
    var pick = make("div", "nt-pick"), help = document.getElementById("stops-help"), label = form.querySelector('label[for="stops"]');
    if (locked) { help.hidden = true; label.removeAttribute("for"); }
    else {
      var named = Object.create(null), twice = Object.create(null), keys = Object.create(null);
      order.forEach(function (s) { if (named[s.name]) twice[s.name] = true; named[s.name] = true; });
      var names = make("datalist");
      names.id = "stop-names";
      order.forEach(function (s) {
        var key = twice[s.name] ? s.name + " (" + s.id + ")" : s.name;
        keys[key] = s;
        names.appendChild(make("option")).value = key;
      });
      find = make("input", "input");
      find.id = label.htmlFor = "stop-find";
      find.type = "search";
      find.placeholder = "Add a stop by name";
      find.autocomplete = "off";
      find.setAttribute("list", names.id);
      find.setAttribute("aria-describedby", help.id);
      var add = function () {
        var s = keys[find.value];
        if (!s) return;
        if (!picked(s)) s.options[0].selected = true;
        find.value = "";
        changed();
      };
      // A name picked from the offered ones is added at once. A typed one waits for Enter or for the box to be
      // left, since it may be the start of a longer name, and so does what deleting leaves, which may be the
      // start of the name being corrected. Enter in the box is not the form's Publish.
      var edits = /^(insertText|insertCompositionText|delete)/;
      find.addEventListener("input", function (e) { if (!edits.test(e.inputType || "")) add(); });
      find.addEventListener("change", function (e) { e.stopPropagation(); add(); });
      find.addEventListener("keydown", function (e) { if (e.key === "Enter") { e.preventDefault(); add(); } });
      pick.appendChild(find);
      pick.appendChild(names);
      help.textContent = "Or choose a stop on the map. Where several routes call at a stop, the notice can be for every route or only one.";
    }
    chosen = pick.appendChild(make("ul", "nt-chosen"));
    list.parentNode.insertBefore(pick, list);
    list.hidden = true;
  }

  function rows() {
    if (!chosen) return;
    chosen.textContent = "";
    order.forEach(function (s) {
      s.options.forEach(function (o) {
        if (!o.selected) return;
        var li = chosen.appendChild(make("li"));
        li.appendChild(make("span", "nm", locked ? o.textContent : s.name));
        if (locked) return;
        if (s.options.length > 1) {
          var which = li.appendChild(make("select", "select input-sm"));
          which.setAttribute("aria-label", s.name + ": which routes");
          s.options.forEach(function (c, i) {
            var text = c.textContent.slice(s.name.length + 2);
            var opt = which.appendChild(make("option", "", text.charAt(0).toUpperCase() + text.slice(1)));
            opt.value = i;
            opt.selected = c === o;
          });
          which.addEventListener("change", function (e) {
            e.stopPropagation();
            o.selected = false;
            s.options[Number(which.value)].selected = true;
            changed();
          });
        }
        var off = li.appendChild(make("button", "icon-btn"));
        off.type = "button";
        off.setAttribute("aria-label", "Remove " + s.name);
        var svg = off.appendChild(document.createElementNS("http://www.w3.org/2000/svg", "svg"));
        svg.setAttribute("class", "icon");
        svg.setAttribute("aria-hidden", "true");
        svg.appendChild(document.createElementNS("http://www.w3.org/2000/svg", "use")).setAttribute("href", VT.icon ? VT.icon("close") : "");
        off.addEventListener("click", function () { o.selected = false; changed(); find.focus(); });
      });
    });
  }

  /* The map. Every stop is a dot, and a chosen one is drawn larger and darker; a chosen route is its
     line, in its own colour. A click on a dot chooses the stop or lets it go. The line is the shape of one of
     the route's trips, asked for when the route is first chosen. */
  var mapEl = document.getElementById("notice-map"), note = document.getElementById("notice-covers");
  // shown is what the map was last moved to show: null before its first view, and when a line has come since.
  var map, dots = Object.create(null), lines = Object.create(null), shown = null, fitted = false;
  if (mapEl && typeof L !== "undefined" && VT.newMap && VT.getJSON && order.length) {
    map = VT.newMap(mapEl, { preferCanvas: true });
    document.getElementById("notice-in").addEventListener("click", function () { map.zoomIn(); });
    document.getElementById("notice-out").addEventListener("click", function () { map.zoomOut(); });
    order.forEach(function (s) {
      var dot = dots[s.id] = L.circleMarker(s.at, { radius: 4, weight: 1.5, color: "#FFFFFF", fillColor: "#8E918F", fillOpacity: 1, bubblingMouseEvents: false });
      // A stop's name is the schedule's text, never markup: a string tooltip would be parsed as HTML.
      dot.bindTooltip(make("span", "", s.name), { direction: "top", offset: [0, -6] });
      if (!locked) dot.on("click", function () {
        if (network.checked) return;
        var on = picked(s);
        s.options.forEach(function (o) { o.selected = false; });
        if (!on) s.options[0].selected = true;
        changed();
      });
      dot.addTo(map);
    });
  }

  function line(route) {
    var id = route.dataset.route;
    if (!lines[id]) {
      var mine = lines[id] = { layer: null, asking: !!route.dataset.trip };
      var answered = function () { mine.asking = false; shown = null; draw(); };
      if (mine.asking) VT.getJSON(mapEl.dataset.gtfsUrl + "/trips/" + encodeURIComponent(route.dataset.trip)).then(function (t) {
        // The colour is the schedule's; it reaches a style only as six hex digits.
        var color = /^#[0-9a-fA-F]{6}$/.test(route.dataset.color) ? route.dataset.color : "#3B6939";
        if (t.shape && t.shape.points.length > 1) mine.layer = L.polyline(t.shape.points, { color: color, weight: 5, opacity: 0.9, interactive: false });
        answered();
      }, answered);
    }
    return lines[id];
  }

  function draw() {
    if (!map) return;
    // A chosen stop is drawn in the page's ink, which stands out on a line of any colour.
    var whole = network.checked, ink = getComputedStyle(document.documentElement).getPropertyValue("--ink").trim() || "#1B1C1B";
    var places = [], sig = whole ? "*" : "", waiting = false;
    // With the whole network chosen every route is drawn, unless there are so many that asking for each
    // line would be a flood: the stops then show the network by themselves.
    routes.forEach(function (r) {
      var on = whole ? routes.length <= 12 : r.checked, known = on ? line(r) : lines[r.dataset.route] || {}, layer = known.layer;
      if (on && known.asking) waiting = true;
      if (!layer) return;
      if (on) { if (!map.hasLayer(layer)) layer.addTo(map).bringToBack(); places = places.concat(layer.getLatLngs()); sig += "r" + r.dataset.route; }
      else layer.remove();
    });
    order.forEach(function (s) {
      var on = whole || picked(s);
      dots[s.id].setStyle({ fillColor: on ? ink : "#8E918F" }).setRadius(on && !whole ? 7 : 4);
      if (on && !whole) { dots[s.id].bringToFront(); places.push(s.at); sig += "s" + s.id; }
    });
    // The map moves only when what is covered has changed, to all of it, or to the whole network when nothing is.
    // Its first view waits for the lines it has asked for, so it opens on the notice and not on part of it.
    if (sig === shown || (waiting && !fitted)) return;
    shown = sig;
    if (!places.length) places = order.map(function (s) { return s.at; });
    var view = { padding: [32, 32], maxZoom: 15 };
    if (fitted) VT.fly(map, places, view);
    else map.fitBounds(places, Object.assign({ animate: false }, view));
    fitted = true;
  }

  function say() {
    if (!note) return;
    var r = routes.filter(function (x) { return x.checked; }).length;
    var s = list ? Array.prototype.filter.call(list.options, function (o) { return o.selected; }).length : 0;
    var parts = [];
    if (r) parts.push(count(r, "route", "routes"));
    if (s) parts.push(count(s, "stop", "stops"));
    note.textContent = network.checked ? "The whole network: every route and stop."
      : parts.length ? "Covers " + parts.join(" and ") + "."
      : locked ? "Nothing in the schedule loaded now is covered."
      : "Nothing is covered yet. Choose a route above, or a stop here on the map.";
  }

  /* What riders will see, and what the notice reaches. The words are copied from the fields as they are typed.
     When it runs, its reach and its hints are the server's, which reads the form as a post to publish it would
     be read, and are asked for once the typing has paused. */
  var by = function (id) { return document.getElementById(id); };
  var header = by("header"), words = by("description"), link = by("url"), left = by("header-left");
  var asking = 0, asked = 0;
  function mirror() {
    if (!by("pv-header")) return;
    var effect = form.querySelector('input[name="effect"]:checked');
    by("pv-effect").textContent = effect ? effect.parentNode.textContent : "";
    by("pv-header").textContent = header.value;
    by("pv-text").textContent = words.value;
    by("pv-link").hidden = !link.value;
    by("pv-link").lastChild.textContent = link.value;
    if (left) left.textContent = count(header.maxLength - header.value.length, "character", "characters") + " left.";
    // "No service" for the whole network is the one notice that asks before it goes out.
    if (locked) return;
    if (network.checked && effect && effect.value === "NO_SERVICE") {
      form.dataset.confirm = "Tell riders that nothing is running?";
      form.dataset.confirmText = "This notice says there is no service on any route or at any stop.";
      form.dataset.confirmOk = form.querySelector('[type="submit"]').textContent;
    } else delete form.dataset.confirm;
  }
  function outlook() {
    if (locked || !by("notice-reach")) return;
    clearTimeout(asking);
    asking = setTimeout(function () {
      var mine = ++asked;
      fetch("/admin/notices/reach", { method: "POST", headers: { Accept: "application/json" }, body: new URLSearchParams(new FormData(form)) })
        .then(function (r) { return r.ok ? r.json() : Promise.reject(); })
        .then(function (o) {
          // An answer to an older state of the form is dropped.
          if (mine !== asked) return;
          by("pv-period").textContent = o.period;
          by("notice-reach").textContent = o.reach;
          var hints = by("notice-hints");
          hints.textContent = "";
          o.hints.forEach(function (h) { hints.appendChild(make("li", "", h)); });
        }, function () {});
    }, 350);
  }

  changed = function () { rows(); draw(); say(); mirror(); outlook(); };
  form.addEventListener("change", changed);
  form.addEventListener("input", function (e) { if (e.target !== find) { mirror(); outlook(); } });
  rows(); draw(); say(); mirror();
})();
