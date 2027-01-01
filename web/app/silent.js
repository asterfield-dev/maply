/* Signing in by itself. Somebody is signed in to the Asterfield account in this browser and nobody is here, as far as the
   server sees (internal/account/silent.go): the page goes for a sign-in before it draws or loads anything, and is back at
   the same address, signed in or as it was. Nothing is asked on the way and nothing is said of it. The rest of the
   conditions only the page sees. The time in localStorage is what keeps it from going round in a circle: where that
   cannot be written, it does not go. */
(() => {
  const WENT = "maply.silent", HOUR = 36e5;
  // telegram-web-app.js is not here yet. It goes by the launch parameters in the fragment, and after a reload by those
  // it has put away for the tab.
  const launched = () => {
    let kept = "";
    try { kept = sessionStorage.getItem("__telegram__initParams") || ""; } catch {}
    return (location.href + kept).includes("tgWebApp");
  };
  function go() {
    const at = location.pathname + location.search;
    // What a sign-in has just brought is for the person to read: how it ended, or a ticket of the Mini App.
    if (window.top !== window || launched() || /[?&]auth=/.test(location.search) || /^#link=/.test(location.hash)) return;
    // A longer one the server would not take, and the way back would end on the menu.
    if (at.length > 512) return;
    const now = Date.now();
    try {
      if (Math.abs(now - localStorage.getItem(WENT)) < HOUR) return;
      localStorage.setItem(WENT, String(now));
      if (localStorage.getItem(WENT) !== String(now)) return;
    } catch { return; }
    // A browser carries the fragment through the redirects and back. The game waits (account.js), but not for ever:
    // whoever stops the loading is to get the page.
    window.SILENT = new Promise((done) => setTimeout(done, 15000));
    location.replace("/auth/asterfield/start?silent=1&return_to=" + encodeURIComponent(at) + location.hash);
  }
  // A page drawn ahead of a visit that may never come.
  if (document.prerendering) document.addEventListener("prerenderingchange", go, { once: true }); else go();
})();
