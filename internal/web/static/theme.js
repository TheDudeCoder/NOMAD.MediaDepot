"use strict";
// Loaded before the page is drawn, so it never flashes in the wrong theme.
(() => {
  const root = document.documentElement;
  const key = "media-depot:theme";
  try {
    if (localStorage.getItem(key) === "dark") { root.dataset.theme = "dark"; }
  } catch { /* storage is blocked: the choice lasts for this page only */ }
  document.addEventListener("click", (e) => {
    if (!e.target.closest(".theme")) { return; }
    root.dataset.theme = root.dataset.theme === "dark" ? "light" : "dark";
    try { localStorage.setItem(key, root.dataset.theme); } catch { /* as above */ }
  });
})();
