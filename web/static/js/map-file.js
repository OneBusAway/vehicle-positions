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
     deleted. A host that sends no ETag, and a page over plain http, where there is no cache storage, get the
     browser's own cache and nothing more. */
  function Kept() { this.source = new pmtiles.FetchSource(url); }
  Kept.prototype.getKey = function () { return url; };
  Kept.prototype.getBytes = function (offset, length, signal, etag) {
    var source = this.source;
    if (offset === 0) {
      // The reader looks at this as it starts the request, so it holds for this one only.
      source.mustReload = true;
      var first = source.getBytes(offset, length, signal, etag);
      source.mustReload = false;
      return first.then(function (r) { forget(r.etag); return r; });
    }
    if (!etag || !window.caches) return source.getBytes(offset, length, signal, etag);
    var key = url + (url.indexOf("?") < 0 ? "?" : "&") + "bytes=" + offset + "-" + length;
    return caches.open(KEPT + etag).then(function (kept) {
      return kept.match(key).then(function (hit) {
        if (hit) return hit.arrayBuffer().then(function (data) { return { data: data, etag: etag }; });
        return source.getBytes(offset, length, signal, etag).then(function (r) {
          kept.put(key, new Response(r.data.slice(0))).catch(function () {});
          return r;
        });
      });
    }, function () { return source.getBytes(offset, length, signal, etag); });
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

  var dark = function () { return getComputedStyle(document.documentElement).colorScheme === "dark"; };
  function layer(header) {
    return protomapsL.leafletLayer({ url: archive, flavor: dark() ? "dark" : "light", lang: "en", pane: PANE, maxDataZoom: header.maxZoom, maxZoom: 19, keepBuffer: 4, attribution: CREDIT });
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
          shown = layer(header);
          shown.once("load", function () { gone.splice(0).forEach(function (l) { map.removeLayer(l); }); });
          put(shown);
        };
        new MutationObserver(again).observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });
        window.matchMedia("(prefers-color-scheme: dark)").addEventListener("change", again);
      }
      put(shown);
    }, function () { put(); });
  };
})();
