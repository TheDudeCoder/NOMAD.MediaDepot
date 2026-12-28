"use strict";
(() => {
  const $ = (id) => document.getElementById(id);

  // Offline or missing thumbnails fall back to the plain tile behind them.
  document.addEventListener("error", (e) => {
    if (e.target instanceof HTMLImageElement && e.target.closest(".thumb")) { e.target.remove(); }
  }, true);

  // On narrow screens the menu opens from a button.
  const menu = $("menu");
  if (menu) {
    const show = (open) => menu.setAttribute("aria-expanded", open);
    const isOpen = () => menu.getAttribute("aria-expanded") === "true";
    document.addEventListener("click", (e) => { show(menu.contains(e.target) && !isOpen()); });
    document.addEventListener("keydown", (e) => { if (e.key === "Escape" && isOpen()) { show(false); menu.focus(); } });
  }

  // Choosing a filter or order in the library applies it right away.
  const find = $("find");
  if (find) { find.addEventListener("change", (e) => { if (e.target instanceof HTMLSelectElement) { find.requestSubmit(); } }); }

  const player = $("player");
  if (player) {
    const screen = $("screen");
    const fills = matchMedia("(max-width: 38rem), (max-height: 30rem)"); // as in app.css
    const close = () => { screen.pause(); screen.removeAttribute("src"); screen.load(); player.hidden = true; };
    document.addEventListener("click", (e) => {
      const link = e.target.closest("a.play");
      if (!link || e.ctrlKey || e.metaKey || e.shiftKey) { return; }
      e.preventDefault();
      $("playing").textContent = link.dataset.title;
      $("play-error").hidden = true;
      player.classList.toggle("audio", !/\.(mp4|m4v|webm)$/i.test(new URL(link.href).searchParams.get("path")));
      player.hidden = false;
      // A film that fills the page closes with the phone's Back button too.
      if (fills.matches && !player.classList.contains("audio") && !history.state?.player) { history.pushState({ player: true }, ""); }
      screen.src = link.href;
      screen.play().catch(() => { /* the error event or the controls take over */ });
    });
    screen.addEventListener("error", () => { if (screen.hasAttribute("src")) { $("play-error").hidden = false; } });
    $("stop").addEventListener("click", () => { close(); if (history.state?.player) { history.back(); } });
    window.addEventListener("popstate", () => { if (fills.matches && !player.classList.contains("audio")) { close(); } });
    // iPhones only have their own way to show a video full screen.
    $("fullscreen").hidden = !screen.requestFullscreen && !screen.webkitEnterFullscreen;
    $("fullscreen").addEventListener("click", () => {
      if (screen.requestFullscreen) { screen.requestFullscreen().catch(() => { /* it already fills the page */ }); } else { screen.webkitEnterFullscreen(); }
    });
  }

  // A rough estimate, only to inform: every password is accepted. Common words,
  // years, repeats and runs such as "1234" hardly count.
  function strength(password) {
    const text = password.replace(/pass(word)?|qwerty|admin|letmein|welcome|love|summer|winter|spring|autumn|media|depot|nomad|jellyfin|(19|20)\d\d/gi, "a");
    const kinds = [[/[a-z]/, 26], [/[A-Z]/, 26], [/[0-9]/, 10], [/[^a-zA-Z0-9]/, 33]];
    const choices = kinds.reduce((sum, [kind, n]) => sum + (kind.test(text) ? n : 0), 1);
    const useful = [...text].filter((c, i, all) => i === 0 || Math.abs(c.codePointAt(0) - all[i - 1].codePointAt(0)) > 1).length;
    return Math.min(100, useful * Math.log2(choices) * 1.1);
  }
  for (const box of document.querySelectorAll(".strength")) {
    const bar = box.querySelector(".bar");
    box.hidden = false;
    box.closest("form").elements.password.addEventListener("input", (e) => {
      const value = Math.round(strength(e.target.value));
      bar.style.setProperty("--strength", value + "%");
      bar.setAttribute("aria-valuenow", value);
      bar.setAttribute("aria-valuetext", value < 45 ? "Weak" : value < 75 ? "Medium" : "Strong");
    });
  }

  const picks = $("picks");
  if (!picks) { return; }
  // Everything but the keywords goes back to how the page opens.
  $("reset-filters").addEventListener("click", () => {
    const form = $("search");
    const words = form.elements.q.value;
    form.reset();
    form.elements.q.value = words;
  });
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
  document.body.addEventListener("htmx:afterSwap", (e) => {
    showPicked();
    showTotal();
    // On a phone, results start below the screen.
    if (e.detail.target.id === "results" && matchMedia("(max-width: 34rem)").matches) { e.detail.target.scrollIntoView(); }
  });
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
