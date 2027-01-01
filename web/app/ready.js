/* A button of an old message opens the address maply had then, and in Telegram the app stays there: Telegram takes its
   methods from no other address than the one it opened, so a redirect would leave the app without Back, sharing and
   haptics. That is why the old address answers the three pages the buttons name itself, and a browser that comes to
   them goes on from here, to the address the page names as its own. docs/releases.md has the rule for the rest. */
(() => {
  const tg = window.Telegram && Telegram.WebApp, own = document.querySelector('link[rel="canonical"]');
  if (!own || (tg && tg.platform !== "unknown") || !/^\/(?:today|play)?$/.test(location.pathname)) return;
  const to = new URL(own.href);
  if (to.host !== location.host) location.replace(to.origin + location.pathname + location.search + location.hash);
})();
/* Telegram is told the app is ready before MapLibre and Pannellum, about a megabyte, arrive: until then it keeps its own
   placeholder over maply's loading screen, which is here precisely to cover that wait. tg.js does the rest. */
(() => {
  const tg = window.Telegram && Telegram.WebApp;
  if (!tg || tg.platform === "unknown") return;
  const at = (v) => tg.isVersionAtLeast(v);
  tg.ready(); tg.expand();
  // Telegram header and backdrop in the field colour, bottom bar in the credits-row colour.
  if (at("6.9")) { tg.setHeaderColor("#245A3C"); tg.setBackgroundColor("#245A3C"); }
  if (at("7.10")) tg.setBottomBarColor("#1A412B");
  // The panorama and globe are dragged in every direction: a swipe down must not collapse the app.
  if (at("7.7")) tg.disableVerticalSwipes();
})();
