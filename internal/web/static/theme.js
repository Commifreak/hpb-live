// Apply the stored theme before first paint (no inline scripts because of the CSP).
(function () {
  try {
    var t = localStorage.getItem("hpb-live-theme");
    if (t === "light" || t === "dark") document.documentElement.setAttribute("data-theme", t);
  } catch (e) { /* storage unavailable */ }
})();
