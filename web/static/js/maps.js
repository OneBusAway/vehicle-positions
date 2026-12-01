// What the admin's two maps share, the live map and a trip's: their tiles, how the wheel zooms them and how
// they fly from one view to another.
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
  // A flight crosses a city, so it takes longer than anything the stylesheet times.
  var FLIGHT = 0.7;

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
    // Leaflet loads tiles as the map moves, a fifth of a second apart at most, so a load it has put off can come
    // after the map is held (below). The layer asks first.
    var asks = function (l) { l._onMove = L.Util.throttle(function () { if (!held.has(map)) l._onMoveEnd(); }, l.options.updateInterval, l); return l; };
    asks(tiles);
    // The map is made before the page knows where its vehicles are, looking at the whole world. The tiles go
    // on when it first moves to a real view, so the world's are never asked for. If no view has come after a
    // moment, the world is what there is to show.
    var put = function (l) { if (l && l !== tiles) tiles = asks(l); if (!map.hasLayer(tiles)) tiles.addTo(map); };
    // With a map file the map draws that: map-file.js hands its layer over, or nothing if it cannot read the file.
    var show = function () { if (VT.mapFile) VT.mapFile(map, put); else put(); };
    map.once("moveend", show);
    setTimeout(show, 2500);
    if (!reduce) {
      wheel(map);
      map.on("dragstart", function () { taken(map); });
      // Leaflet stops the map before it moves it another way: a drag, a pan to a followed vehicle, a zoom
      // button. That is how any of them takes it from a flight.
      var stop = map._stop;
      map._stop = function () { stop.call(map); if (flying.has(map)) taken(map); return map; };
    }
    return map;
  };

  /* Leaflet's tile layer loads as the map zooms and as it moves: every level a zoom crosses, each one dropped
     as the next is reached. While the wheel turns or a flight is in the air that is tiles asked for and thrown
     away. So the layer is held: it loads nothing by itself and keeps the tiles it has, stretched, until the
     map has come to rest. The view the map is about to rest on is asked for once, as soon as it is known, and
     put on over them.

     Leaflet has no way to say this, so it is done with the tile layer's own workings, for the Leaflet in
     vendor/: the layer is told the map is already at the view it will rest on, which makes it load that view.
     `able` is whether this Leaflet has those workings. Without them the tiles load as Leaflet loads them. */
  var grid = L.GridLayer.prototype;
  var able = !!(grid._setView && grid._resetView && grid._setZoomTransforms && grid._pruneTiles && L.Map.prototype._getBoundsCenterZoom);
  var held = new WeakMap(), wheels = new WeakMap();
  function hold(map) {
    if (!able || held.has(map)) return;
    var layers = [];
    map.eachLayer(function (l) { if (l instanceof L.GridLayer) layers.push(l); });
    held.set(map, layers);
    layers.forEach(function (l) {
      l.options.updateWhenZooming = false;
      l._pruneTiles = function () {};
    });
    map.once("moveend", function () { if (held.get(map) === layers) letGo(map); });
  }
  function letGo(map) {
    var layers = held.get(map);
    if (!layers) return;
    held.delete(map);
    layers.forEach(function (l) {
      l.options.updateWhenZooming = true;
      delete l._pruneTiles;
      l._noPrune = false;
      // If the map came to rest somewhere it was not expected to, the layer loads that now.
      if (l._tileZoom !== Math.round(map.getZoom())) l._resetView(); else l._pruneTiles();
    });
  }
  function ahead(map, center, zoom) {
    var now = map.getZoom();
    (held.get(map) || []).forEach(function (l) {
      map._zoom = zoom;
      l._setView(center, zoom, true);
      map._zoom = now;
      l._setZoomTransforms(map.getCenter(), now);
    });
  }

  /* A wheel zoom and a flight say zoomstart when they begin and zoomend when they are over. What takes the map
     from one of them stops it where it is, and Leaflet may then say no zoomend at all: the page would go on
     believing the map is zooming, and the map could rest between two levels with its tiles stretched. So it
     is ended here, and the tiles load again. On a whole level, where a flight still is on its first frame, the
     map says zoomend at once. Between two, it goes to the nearest once what took it has put it down, which
     says zoomend, unless Leaflet has by then: it rounds the level itself when a pan or a button takes the map. */
  var zooming = new WeakSet(), flying = new WeakSet(), leaving = new WeakSet();
  function begin(map) {
    if (zooming.has(map)) return;
    zooming.add(map);
    map.once("zoomend", function () { zooming.delete(map); });
  }
  function taken(map) {
    if (!zooming.has(map)) return;
    flying.delete(map);
    if (wheels.has(map)) wheels.get(map)();
    letGo(map);
    if (map.getZoom() % 1 === 0) { map.fire("zoomend"); return; }
    if (leaving.has(map)) return;
    leaving.add(map);
    map.once("moveend", function () {
      leaving.delete(map);
      if (!zooming.has(map)) return;
      var level = Math.round(map.getZoom());
      if (level !== map.getZoom()) map.setZoom(level); else map.fire("zoomend");
    });
  }
  // A wheel turn or a flight ends what was moving the map before it takes it, and says zoomend itself when it
  // is over. Leaflet's own zoom, from a button, plays for a quarter of a second and ends on a timer that
  // nothing stops, which would end it in the middle of what follows.
  function over(map) {
    flying.delete(map);
    if (map._animatingZoom && map._onZoomTransitionEnd) map._onZoomTransitionEnd();
    map._stop();
  }

  /* The wheel zooms without steps. Each turn moves a goal, and the map closes a part of the distance to it on
     every frame, about the place under the pointer. When the wheel stops the goal becomes a whole level, where
     the tiles are sharp: the nearest, or the next one along when the wheel moved the map at all, so one notch
     of a mouse wheel is still one level. That level's tiles are asked for then, and none before, but for a
     long turn, which is refreshed when what is shown is more than two levels behind. Leaflet's own wheel zoom
     goes a level at a time and drops the turns that come while a step is playing. */
  function wheel(map) {
    var goal = 0, began = 0, shown = 0, at = null, frame = 0, rest = 0;
    var within = function (zoom) { return Math.max(map.getMinZoom(), Math.min(map.getMaxZoom(), zoom)); };
    // Where the middle of the map is once it has zoomed to a level about the pointer.
    var about = function (zoom) {
      var half = map.getSize().divideBy(2);
      return map.containerPointToLatLng(half.add(at.subtract(half).multiplyBy(1 - 1 / map.getZoomScale(zoom, map.getZoom()))));
    };
    map.scrollWheelZoom.disable();
    // A flight ends the wheel's zoom where it is (VT.fly).
    wheels.set(map, function () { cancelAnimationFrame(frame); clearTimeout(rest); frame = rest = 0; });
    function step() {
      var zoom = map.getZoom(), next = Math.abs(goal - zoom) < 0.01 ? goal : zoom + (goal - zoom) * 0.28;
      if (next !== zoom) map._move(about(next), next, { flyTo: true });
      if (rest && Math.abs(next - shown) > 2.5) { shown = Math.round(next); ahead(map, map.getCenter(), shown); }
      if (next !== goal || rest) { frame = requestAnimationFrame(step); return; }
      frame = 0;
      map._moveEnd(true);
    }
    map.getContainer().addEventListener("wheel", function (ev) {
      ev.preventDefault();
      if (!frame) {
        over(map);
        began = goal = shown = map.getZoom();
        map._moveStart(true, false);
        begin(map);
        hold(map);
        frame = requestAnimationFrame(step);
      }
      at = map.mouseEventToContainerPoint(ev);
      // A pinch on a trackpad arrives as a wheel turn with Ctrl held, in finer steps.
      goal = within(goal + (ev.ctrlKey ? -ev.deltaY / 70 : L.DomEvent.getWheelDelta(ev) / 50));
      clearTimeout(rest);
      rest = setTimeout(function () {
        rest = 0;
        var level = Math.round(goal);
        if (level === Math.round(began) && Math.abs(goal - began) > 0.15) level += goal > began ? 1 : -1;
        goal = shown = within(level);
        ahead(map, about(goal), goal);
      }, 140);
    }, { passive: false });
  }

  /* A flight to the view that holds the given places. The tiles of the view it lands on are put on the map as
     it takes off, over the ones already there, so the map is covered all the way: flying out, they fill what
     would be grey around the shrinking view, and flying in, the place it is going to is sharp before it
     arrives. Nothing else is asked for on the way. */
  VT.fly = function (map, places, options) {
    options = options || {};
    var bounds = L.latLngBounds(places);
    if (reduce) { map.fitBounds(bounds, Object.assign({ animate: false }, options)); return; }
    // What is moving the map ends first. A wheel zoom still closing on its level would go on writing the map
    // under the flight, and end it on the wheel's zoom. An animated pan, as following a vehicle is, says moveend
    // when the flight stops it, which would let go of the hold taken below.
    if (wheels.has(map)) wheels.get(map)();
    over(map);
    begin(map);
    if (able) {
      var landing = map._getBoundsCenterZoom(bounds, options);
      hold(map);
      ahead(map, landing.center, landing.zoom);
      map.flyTo(landing.center, landing.zoom, { duration: FLIGHT });
    } else map.flyToBounds(bounds, Object.assign({ duration: FLIGHT }, options));
    // Marked once it is in the air: taking off, the flight stops the map itself.
    if (zooming.has(map)) flying.add(map);
  };
})();
