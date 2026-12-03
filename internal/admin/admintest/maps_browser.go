package admintest

// MapProbe runs in the page before its own scripts. It keeps the Leaflet map
// the page makes where a test can reach it, and gives the tests the hands of
// a dispatcher: a click, a drag and a turn of the wheel, as events the page's
// scripts cannot tell from real ones.
const MapProbe = `(() => {
  let lib;
  Object.defineProperty(window, "L", { configurable: true, get() { return lib; }, set(v) {
    lib = v;
    try { v.Map.addInitHook(function () { (window.maps = window.maps || []).push(this); }); } catch (e) {}
  } });
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const frame = () => new Promise((r) => requestAnimationFrame(r));
  const box = () => window.maps[0].getContainer();
  const middle = () => { const r = box().getBoundingClientRect(); return [r.left + r.width / 2, r.top + r.height / 2]; };
  const marked = () => box().classList.contains("is-zooming");
  const mouse = (type, x, y) => box().dispatchEvent(new MouseEvent(type, { bubbles: true, cancelable: true, view: window, button: 0, buttons: type === "mouseup" ? 0 : 1, clientX: x, clientY: y }));
  let held;
  window.probe = {
    marked,
    zoom: () => window.maps[0].getZoom(),
    // Gives a count of how many times the map has said something since this was asked for.
    heard(type) { let n = 0; window.maps[0].on(type, () => n++); return () => n; },
    press: (selector) => document.querySelector(selector).click(),
    async frames(n) { while (n-- > 0) await frame(); },
    // What a case looks at on the way has to hold, or the case ends there and says why.
    expect(holds, what) { if (!holds) throw new Error(what); },
    // Where the map has come to rest: its level, and whether the page still takes it to be zooming. It is at
    // rest when its level has not changed and it has not been marked as zooming for half a second. A map that
    // does not get there in six seconds is reported as it is.
    async rest() {
      const map = window.maps[0], began = performance.now();
      let zoom = map.getZoom(), since = began;
      for (;;) {
        await frame();
        const now = performance.now();
        if (map.getZoom() !== zoom || marked()) { zoom = map.getZoom(); since = now; }
        if (now - since >= 500 || now - began >= 6000) return { zoom, marked: marked(), rested: now - since >= 500 };
      }
    },
    // Resolves on the first frame that finds the map between two levels: a flight or a wheel zoom is then
    // under way, however fast the machine.
    async between() {
      const map = window.maps[0], began = performance.now();
      while (map.getZoom() % 1 === 0) {
        if (performance.now() - began > 3000) throw new Error("the map never left its level");
        await frame();
      }
    },
    // The mouse takes the map by its middle, carries it and holds it still for a moment, so that it is put
    // down and not thrown when drop() lets go. Every event is the map's, as under a real pointer: Leaflet
    // marks what the pointer is over, and cannot mark the document.
    async grab(dx, dy) {
      const [x, y] = middle();
      mouse("mousedown", x, y);
      for (let i = 1; i <= 6; i++) { mouse("mousemove", x + dx * i / 6, y + dy * i / 6); await frame(); }
      await sleep(150);
      held = [x + dx, y + dy];
    },
    drop: () => mouse("mouseup", held[0], held[1]),
    async drag(dx, dy) { await this.grab(dx, dy); this.drop(); },
    // One turn of the wheel over the middle of the map; a negative one zooms in.
    wheel(deltaY) {
      const [x, y] = middle();
      box().dispatchEvent(new WheelEvent("wheel", { bubbles: true, cancelable: true, view: window, deltaY, deltaMode: 0, clientX: x, clientY: y }));
    },
  };
})();`
