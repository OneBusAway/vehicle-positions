// What the admin's two maps share, the live map and a trip's: their tiles.
(function () {
  "use strict";
  var VT = (window.VT = window.VT || {});
  if (typeof L === "undefined") return;
  var reduce = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  // OpenStreetMap's own tiles, which need no API key. Their usage policy
  // (https://operations.osmfoundation.org/policies/tiles/) allows only this
  // exact URL, with no {s} subdomain, and a credit that names the licence,
  // which the link to /copyright does. It also requires a Referer on tile
  // requests: setting it on the tiles keeps it whatever the page's own policy.
  var TILES = "https://tile.openstreetmap.org/{z}/{x}/{y}.png", REFERRER = "strict-origin-when-cross-origin";

  VT.newMap = function (el, options) {
    var map = L.map(el, Object.assign({ zoomControl: false, zoomAnimation: !reduce, fadeAnimation: !reduce, markerZoomAnimation: !reduce }, options)).setView([0, 0], 2);
    // keepBuffer: a tile that has left the view is kept, four deep around it, so dragging the map back asks
    // for nothing again.
    var tiles = L.tileLayer(TILES, {
      attribution: '&copy; <a href="https://www.openstreetmap.org/copyright">OpenStreetMap</a> contributors',
      maxZoom: 19,
      referrerPolicy: REFERRER,
      keepBuffer: 4,
    });
    // The map is made before the page knows where its vehicles are, looking at the whole world. The tiles go
    // on when it first moves to a real view, so the world's are never asked for. If no view has come after a
    // moment, the world is what there is to show.
    var show = function () { if (!map.hasLayer(tiles)) tiles.addTo(map); };
    map.once("moveend", show);
    setTimeout(show, 2500);
    return map;
  };
})();
