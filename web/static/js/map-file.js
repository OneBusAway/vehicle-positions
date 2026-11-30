// The agency's own map file (MAP_PMTILES_URL), drawn on the admin's two maps in place of OpenStreetMap's tiles.
// protomaps-leaflet draws it as one more Leaflet layer, so the maps and what is on them stay as maps.js makes
// them. A page loads this script, and the two it needs, only when there is a map file.
(function () {
  "use strict";
  var VT = (window.VT = window.VT || {});
  var el = document.querySelector("[data-map-file]");
  if (!el || typeof L === "undefined" || !window.protomapsL || !window.pmtiles) return;
  var url = el.dataset.mapFile;
  var CREDIT = '&copy; <a href="https://www.openstreetmap.org/copyright">OpenStreetMap</a> contributors';
  var KEPT = "map-file ", PANE = "file";

  /* Browsers keep byte ranges of one big file poorly: on a slow line Chrome kept none of them between visits,
     and on Windows the reader asks with caching off. So what is read is kept here, in cache storage, in a
     cache named for the file's ETag. The first 16 KB, which carry that ETag, are always fetched, so a file
     replaced at the same address is noticed: its ranges go in a cache of their own, and the old one is
     deleted. A host whose ETag the page cannot read (it sends none, sends a weak one, or does not name it in
     Access-Control-Expose-Headers), and a page over plain http, where there is no cache storage, get the
     browser's own cache and nothing more. */
  // A range's key is the file's address with the range added to its query. A cache matches addresses without
  // their fragment, so the fragment goes: written after one, the range would be no part of the key.
  var address = new URL(url, location.href);
  address.hash = "";
  function Kept() { this.source = new pmtiles.FetchSource(url); }
  Kept.prototype.getKey = function () { return url; };
  /* A range can come back as another file's than the first 16 KB (its ETag says so): a cache on the way still
     has the old file's. The reader asks past caches from then on, so the range is asked for once more. Left to
     the reader alone, a directory that failed this way stays failed: it keeps the failure under the file's
     ETag, and here the first 16 KB, read again, give it the same one, for they were fresh to begin with. */
  Kept.prototype.read = function (offset, length, signal, etag) {
    var source = this.source;
    return source.getBytes(offset, length, signal, etag).catch(function (e) {
      if (!(e instanceof pmtiles.EtagMismatch)) throw e;
      return source.getBytes(offset, length, signal, etag);
    });
  };
  Kept.prototype.getBytes = function (offset, length, signal, etag) {
    var source = this.source, self = this;
    if (offset === 0) {
      // The reader looks at this as it starts the request, so it holds for this one only. It goes back to what
      // it was, not to false: the reader sets it itself once a range turns out to be of another file, and then
      // asks past the browser's cache from there on.
      var was = source.mustReload;
      source.mustReload = true;
      var first = source.getBytes(offset, length, signal, etag);
      source.mustReload = was;
      return first.then(function (r) {
        forget(r.etag);
        // Easy to miss: the map is drawn all the same.
        if (!r.etag && window.caches) console.info("The map file is read again on every visit: its host sends no ETag this page can read. It has to be a strong one, named in Access-Control-Expose-Headers.", url);
        return r;
      });
    }
    if (!etag || !window.caches) return self.read(offset, length, signal, etag);
    var range = new URL(address);
    range.searchParams.append("bytes", offset + "-" + length);
    var key = range.href;
    return caches.open(KEPT + etag).then(function (kept) {
      return kept.match(key).then(function (hit) {
        if (hit) return hit.arrayBuffer().then(function (data) { return { data: data, etag: etag }; });
        return self.read(offset, length, signal, etag).then(function (r) {
          kept.put(key, new Response(r.data.slice(0))).catch(function () {});
          return r;
        });
      });
    }, function () { return self.read(offset, length, signal, etag); });
  };
  // Every cache of an earlier file at this address goes.
  function forget(etag) {
    if (!window.caches) return;
    caches.keys().then(function (names) {
      names.forEach(function (n) { if (n.indexOf(KEPT) === 0 && n !== KEPT + etag) caches.delete(n); });
    }).catch(function () {});
  }

  /* The file's first bytes are asked for as the page starts, while its vehicles are still on their way. A file
     that cannot be read leaves the map with OpenStreetMap's tiles, and the console says why: it is not there,
     its host does not let a browser read it (CORS), it is not a vector PMTiles file, or nothing has come in
     four seconds. */
  var archive = new pmtiles.PMTiles(new Kept());
  var readable = new Promise(function (yes, no) {
    setTimeout(function () { no(new Error("no answer in 4 s")); }, 4000);
    archive.getHeader().then(function (h) { if (h.tileType === pmtiles.TileType.Mvt) yes(h); else no(new Error("not a vector PMTiles file")); }, no);
  });
  readable.catch(function (e) { console.warn("The map file is not used, and the map draws OpenStreetMap's tiles:", url, e); });

  /* The colours. In the light theme they are protomaps-leaflet's own. Its dark set puts the roads and every
     name within a shade or two of the ground, too dim to read a street by, so the dark theme has that set with
     the ground, the water, the roads and the names changed. The library does not hand its sets out, so this
     one is written out whole, from the set in version 5.1.0. */
  var DARK = {
    background: "#1a2733", earth: "#25272b", park_a: "#233029", park_b: "#223a2d", hospital: "#2c2829",
    industrial: "#27292d", school: "#2b2a27", wood_a: "#232e29", wood_b: "#232e29", pedestrian: "#2a2c30",
    scrub_a: "#252d2a", scrub_b: "#252d2a", glacier: "#2b2d31", sand: "#2c2b28", beach: "#302e29",
    aerodrome: "#2a2c31", runway: "#3a3d43", water: "#1a2733", zoo: "#253029", military: "#2a2828",
    tunnel_other_casing: "#1c1e21", tunnel_minor_casing: "#1c1e21", tunnel_link_casing: "#1c1e21",
    tunnel_major_casing: "#1c1e21", tunnel_highway_casing: "#1c1e21", tunnel_other: "#2e3135",
    tunnel_minor: "#33363b", tunnel_link: "#3d4147", tunnel_major: "#3d4147", tunnel_highway: "#484d54",
    pier: "#3a3d43", buildings: "#2f3237", minor_service_casing: "#1c1e21", minor_casing: "#1c1e21",
    link_casing: "#1c1e21", major_casing_late: "#1c1e21", highway_casing_late: "#1c1e21", other: "#34373c",
    minor_service: "#34373c", minor_a: "#3f4349", minor_b: "#3f4349", link: "#50555d", major_casing_early: "#1c1e21",
    major: "#50555d", highway_casing_early: "#1c1e21", highway: "#646a74", railway: "#17181a", boundaries: "#6b7384",
    bridges_other_casing: "#1c1e21", bridges_minor_casing: "#1c1e21", bridges_link_casing: "#1c1e21",
    bridges_major_casing: "#1c1e21", bridges_highway_casing: "#1c1e21", bridges_other: "#34373c",
    bridges_minor: "#3f4349", bridges_link: "#50555d", bridges_major: "#50555d", bridges_highway: "#646a74",
    roads_label_minor: "#a4a9b0", roads_label_minor_halo: "#25272b", roads_label_major: "#c1c5cb",
    roads_label_major_halo: "#25272b", ocean_label: "#8fa9c9", subplace_label: "#b3b8bf",
    subplace_label_halo: "#25272b", city_label: "#e3e3e3", city_label_halo: "#25272b", state_label: "#7a8088",
    state_label_halo: "#25272b", country_label: "#959ba4", address_label: "#8e949b", address_label_halo: "#25272b",
    pois: { blue: "#4299BB", green: "#30C573", lapis: "#2B5CEA", pink: "#EF56BA", red: "#F2567A", slategray: "#93939F", tangerine: "#F19B6E", turquoise: "#00C3D4" },
    landcover: { grassland: "rgba(30, 41, 31, 1)", barren: "rgba(38, 38, 36, 1)", urban_area: "rgba(28, 28, 28, 1)", farmland: "rgba(31, 36, 32, 1)", glacier: "rgba(43, 43, 43, 1)", scrub: "rgba(34, 36, 30, 1)", forest: "rgba(28, 41, 37, 1)" },
  };

  /* District names. The library's own rules leave them out. A Protomaps file has them, as "macrohood" for a
     quarter and "neighbourhood" for the smaller ones, each from the zoom the file gives it, so they are drawn
     first, before the streets take the room. */
  function districts(fill, halo) {
    return {
      dataLayer: "places",
      symbolizer: new protomapsL.CenteredTextSymbolizer({ labelProps: ["name:en", "name"], fill: fill, stroke: halo, width: 2, lineHeight: 1.4, letterSpacing: 0.5, font: "600 11px sans-serif", textTransform: "uppercase" }),
      filter: function (z, f) { return f.props.kind === "neighbourhood" || f.props.kind === "macrohood"; },
    };
  }

  var dark = function () { return getComputedStyle(document.documentElement).colorScheme === "dark"; };
  function layer(header) {
    var o = { url: archive, lang: "en", pane: PANE, maxDataZoom: header.maxZoom, maxZoom: 19, keepBuffer: 4, attribution: CREDIT };
    if (dark()) {
      o.paintRules = protomapsL.paintRules(DARK);
      o.labelRules = [districts(DARK.subplace_label, DARK.earth)].concat(protomapsL.labelRules(DARK, o.lang));
      o.backgroundColor = DARK.background;
      return protomapsL.leafletLayer(o);
    }
    o.flavor = "light";
    var l = protomapsL.leafletLayer(o);
    l.labelRules.unshift(districts("#6b6b6b", "#e2dfda"));
    return l;
  }

  /* A layer goes on the map, and comes off it, while the map is at rest. maps.js holds the layers that are on
     the map when a flight or a wheel zoom starts, so that they load only where it comes to rest. One put on in
     the middle is not held, and loads every level on the way. One taken off in the middle is still held, and
     is told to load when the map lets go, which a layer off the map cannot do.

     `then` runs once no move is going on, after everything else that waits for the move to end; with `within`
     after that long at the latest, so that a move that never says it has ended cannot leave the map bare. */
  var moving = new WeakSet();
  L.Map.addInitHook(function () {
    this.on("movestart", function () { moving.add(this); }).on("moveend", function () { moving.delete(this); });
  });
  function atRest(map, then, within) {
    var done = false, go = function () { if (!done) { done = true; then(); } };
    (function wait() {
      if (!moving.has(map)) go(); else map.once("moveend", function () { setTimeout(wait); });
    })();
    if (within) setTimeout(go, within);
  }

  // maps.js asks for the map's layer when the map has its first real view: put(layer), or put() for its own.
  var shown = null;
  VT.mapFile = function (map, put) {
    readable.then(function (header) {
      if (!shown) {
        // A pane of its own at the tiles' height: the stylesheet tones OpenStreetMap's tiles down, and
        // darkens them for the dark theme, and neither is for a map that is drawn in its own colours.
        map.createPane(PANE).style.zIndex = 200;
        var wasDark = dark(), gone = [];
        shown = layer(header);
        // The other theme is another drawing of the same file. The one on the map stays until it is drawn.
        var again = function () {
          if (dark() === wasDark) return;
          wasDark = dark();
          gone.push(shown);
          var next = (shown = layer(header));
          next.once("load", function () {
            atRest(map, function () { if (next === shown) gone.splice(0).forEach(function (l) { map.removeLayer(l); }); });
          });
          atRest(map, function () { put(shown); }, 4000);
        };
        new MutationObserver(again).observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });
        window.matchMedia("(prefers-color-scheme: dark)").addEventListener("change", again);
      }
      atRest(map, function () { put(shown); }, 4000);
    }, function () { atRest(map, function () { put(); }, 4000); });
  };
})();
