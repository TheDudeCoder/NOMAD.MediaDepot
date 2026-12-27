"use strict";
(() => {
  const $ = (id) => document.getElementById(id);

  // Offline or missing thumbnails fall back to the plain tile behind them.
  document.addEventListener("error", (e) => {
    if (e.target instanceof HTMLImageElement && e.target.closest(".thumb")) { e.target.remove(); }
  }, true);

  // Choosing a filter or order in the library applies it right away.
  const find = $("find");
  if (find) { find.addEventListener("change", (e) => { if (e.target instanceof HTMLSelectElement) { find.requestSubmit(); } }); }

  const player = $("player");
  if (player) {
    const screen = $("screen");
    document.addEventListener("click", (e) => {
      const link = e.target.closest("a.play");
      if (!link || e.ctrlKey || e.metaKey || e.shiftKey) { return; }
      e.preventDefault();
      $("playing").textContent = link.dataset.title;
      $("play-error").hidden = true;
      player.classList.toggle("audio", !/\.(mp4|m4v|webm)$/i.test(new URL(link.href).searchParams.get("path")));
      player.hidden = false;
      screen.src = link.href;
      screen.play().catch(() => { /* the error event or the controls take over */ });
    });
    screen.addEventListener("error", () => { if (screen.hasAttribute("src")) { $("play-error").hidden = false; } });
    $("stop").addEventListener("click", () => { screen.pause(); screen.removeAttribute("src"); screen.load(); player.hidden = true; });
  }

  const picks = $("picks");
  if (!picks) { return; }
  const review = $("review");
  const boxes = () => [...picks.querySelectorAll('input[name="pick"]')];

  function showPicked() {
    const count = boxes().filter((b) => b.checked).length;
    $("tray").hidden = boxes().length === 0;
    $("picked").textContent = count + (count === 1 ? " title selected" : " titles selected");
    $("open-review").disabled = count === 0;
  }

  function size(bytes) {
    return bytes >= 1e9 ? (bytes / 1e9).toFixed(1) + " GB" : (bytes / 1e6).toFixed(1) + " MB";
  }

  function showTotal() {
    const total = $("review-total");
    if (!total) { return; }
    const chosen = [...review.querySelectorAll('input[name="file"]:checked')];
    const sizes = chosen.map((f) => Number(f.dataset.size));
    const unknown = sizes.filter((s) => !s).length;
    const limit = Number(total.dataset.limit);
    let text = chosen.length + (chosen.length === 1 ? " file, " : " files, ") + size(sizes.reduce((a, b) => a + b, 0));
    if (unknown) { text += ", plus " + unknown + " of unknown size"; }
    if (chosen.length > limit) { text += ". The limit is " + limit + " files per batch; choose fewer or raise it in Settings."; }
    total.textContent = text;
    total.classList.toggle("over", chosen.length > limit);
  }

  picks.addEventListener("change", showPicked);
  review.addEventListener("change", showTotal);
  // Titles in the library are left out, but can still be picked one by one.
  $("pick-all").addEventListener("click", () => { boxes().forEach((b) => { if (!b.closest(".have")) { b.checked = true; } }); showPicked(); });
  $("pick-none").addEventListener("click", () => { boxes().forEach((b) => { b.checked = false; }); showPicked(); });
  $("close-review").addEventListener("click", () => review.close());

  document.body.addEventListener("htmx:beforeRequest", (e) => {
    if (e.detail.elt === picks) {
      const slow = boxes().some((b) => b.checked && b.value.startsWith("library-of-congress|"));
      $("review-body").textContent = "Checking rights and files at the source…" + (slow ? " The Library of Congress can take a while." : "");
      if (!review.open) { review.showModal(); }
    }
  });
  document.body.addEventListener("htmx:afterSwap", () => { showPicked(); showTotal(); });
  for (const name of ["htmx:sendError", "htmx:timeout", "htmx:responseError"]) {
    document.body.addEventListener(name, (e) => {
      const box = document.createElement("p");
      box.className = "alert";
      box.setAttribute("role", "alert");
      box.textContent = "Media Depot did not answer. Check that it is running, then try again.";
      const target = e.detail.target;
      if (target && target.isConnected) { target.replaceChildren(box); }
    });
  }
})();
