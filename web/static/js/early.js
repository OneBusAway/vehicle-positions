// Runs in the head, before the page is first drawn. A page change gives a page two moments to get ready,
// just before it is left (pageswap) and just before it is shown (pagereveal), and both can come before the
// scripts at the end of the page have run.
(function () {
  "use strict";

  /* A page this tab has shown before comes back without its entrances: a chart that has drawn does not draw
     again when the page is opened a second time or refreshes itself. app.js keeps the list of pages. */
  try {
    if (JSON.parse(sessionStorage.getItem("seen") || "{}")[location.pathname + location.search]) document.documentElement.dataset.seen = "1";
  } catch (e) {}

  /* A row travels to the heading of the page it opens, and back. That page's heading has the names for good
     (data-landing, in the stylesheet). A list has many rows, so the one row whose link is the other page is
     given the same names only for the change. A row off the screen is left alone: there is nothing to see. */
  function settle() {
    document.querySelectorAll("[data-travel]").forEach(function (el) { el.style.viewTransitionName = ""; });
  }
  function travel(other) {
    settle();
    if (!other) return;
    var path = new URL(other, location.href).pathname, links = document.querySelectorAll("a.row-link");
    for (var i = 0; i < links.length; i++) {
      var row = links[i].pathname === path && links[i].closest("tr");
      if (!row) continue;
      var box = row.getBoundingClientRect();
      if (box.bottom > 0 && box.top < innerHeight) {
        row.querySelectorAll("[data-travel]").forEach(function (el) { el.style.viewTransitionName = el.dataset.travel; });
      }
      return;
    }
  }
  addEventListener("pageswap", function (ev) {
    if (ev.viewTransition && ev.activation) travel(ev.activation.entry.url);
  });
  addEventListener("pagereveal", function (ev) {
    var from = window.navigation && navigation.activation && navigation.activation.from;
    // A page that comes back as it was left, with no change to play, still has the names its row left with.
    settle();
    if (!ev.viewTransition || !from) return;
    /* A page that refreshes itself, as Alerts and Feed health do, or comes back to itself after a form, is the
       same page: it does not change, it updates. Skipping the change rejects its ready promise, caught here so
       the console shows no uncaught error. */
    if (from.url === location.href) { ev.viewTransition.ready.catch(function () {}); ev.viewTransition.skipTransition(); return; }
    travel(from.url);
    ev.viewTransition.finished.then(settle, settle);
  });
})();
