// Print for stops. The page works without this script: its list of stops is a form, sent to choose the sheets.
// Here a tick shows or hides that stop's sheet at once, the address keeps the choice for a reload or Back, Print
// waits for the sheets' font, and a sheet whose words run past it says so before it is printed.
(function () {
  const form = document.querySelector("[data-stop-picker]");
  const paper = document.querySelector(".np-paper");
  const print = document.querySelector("[data-print]");
  if (!form || !paper || !print) return;
  const sheets = new Map(Array.from(paper.querySelectorAll(".ss"), s => [s.dataset.stop, s]));
  const hint = paper.querySelector(".np-none");
  const label = print.querySelector("span");
  const full = document.getElementById("np-full");

  // The preview is the paper drawn smaller, so words that run past a sheet here run past it on paper. The
  // description takes the room the rest leaves, so whatever runs over, its box does. A sheet is measured once,
  // the first time it is shown with the font in.
  const measured = new WeakSet();
  const measure = sheet => document.fonts.ready.then(() => {
    if (sheet.hidden || measured.has(sheet)) return;
    measured.add(sheet);
    const text = sheet.querySelector(".ss-text");
    if (text.scrollHeight > text.clientHeight + 1) sheet.append(full.content.cloneNode(true));
  });

  const show = box => {
    const sheet = sheets.get(box.value);
    sheet.hidden = !box.checked;
    measure(sheet);
  };
  const chosen = () => {
    const n = paper.querySelectorAll(".ss:not([hidden])").length;
    hint.hidden = n > 0;
    print.disabled = n === 0;
    label.textContent = n === 0 ? "Print sheets" : n === 1 ? "Print 1 sheet" : "Print " + n + " sheets";
    const url = new URL(location.href);
    url.searchParams.set("pick", "1");
    url.searchParams.delete("stop");
    form.querySelectorAll('input[name="stop"]:checked').forEach(box => url.searchParams.append("stop", box.value));
    history.replaceState(history.state, "", url);
  };

  form.addEventListener("change", e => {
    if (e.target.name !== "stop") return;
    paper.dataset.ready = "";
    show(e.target);
    chosen();
  });
  form.addEventListener("click", e => {
    const choose = e.target.closest("[data-choose]");
    if (!choose) return;
    paper.dataset.ready = "";
    const on = choose.dataset.choose === "all";
    choose.closest(".np-group").querySelectorAll('input[name="stop"]').forEach(box => {
      if (box.checked === on) return;
      box.checked = on;
      show(box);
    });
    chosen();
  });
  print.addEventListener("click", () => document.fonts.ready.then(() => window.print()));
  sheets.forEach(measure);
})();
