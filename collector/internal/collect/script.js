// StreamScale visitor statistics.
//   streamscale("signed-up")          counts a named action
//   streamscale.consent(true|false)   the visitor agreed to the cookie, or withdrew that
// Without consent nothing is stored in the browser. Page parameters other than utm_* are never sent.
(function () {
  "use strict";
  try {
    var tag = document.currentScript;
    var key = tag && tag.getAttribute("data-site");
    var early = window.streamscale; // calls made before this script was loaded
    if (!key || (early && early.ready)) return;

    var NAME = "_streamscale";
    var target = new URL("collect", tag.src).href;
    var off = navigator.globalPrivacyControl === true || navigator.doNotTrack === "1";
    var last = null; // path of the last page view
    var from = document.referrer;
    var arrival = {}; // how the last page view came about
    var fresh = false; // the cookie was just set, and nothing has been sent since

    var cookie = function () {
      var m = document.cookie.match(/(?:^|; )_streamscale=([0-9a-f]{32})(?:;|$)/);
      return m ? m[1] : "";
    };
    var store = function (value, seconds) {
      document.cookie = NAME + "=" + value + "; Path=/; Max-Age=" + seconds + "; SameSite=Lax" +
        (location.protocol === "https:" ? "; Secure" : "");
    };
    var random = function () {
      return Array.prototype.map.call(crypto.getRandomValues(new Uint8Array(16)), function (b) {
        return (b + 256).toString(16).slice(1);
      }).join("");
    };
    var page = function () {
      var q = new URLSearchParams(location.search), kept = new URLSearchParams();
      ["utm_source", "utm_medium", "utm_campaign"].forEach(function (n) {
        if (q.get(n)) kept.set(n, q.get(n).slice(0, 100));
      });
      var s = kept.toString();
      return location.origin + location.pathname.slice(0, 1000) + (s ? "?" + s : "");
    };
    var send = function (type, more) {
      if (off || !/^https?:$/.test(location.protocol)) return;
      var m = { k: key, t: type, u: page(), v: cookie() };
      for (var n in more) m[n] = more[n];
      if (fresh && m.v && type !== "action") { m.n = 1; fresh = false; }
      fetch(target, {
        method: "POST", mode: "no-cors", credentials: "omit", keepalive: true,
        referrerPolicy: "strict-origin", // with the website's own "no-referrer" the collector could not check the host
        headers: { "Content-Type": "text/plain" }, body: JSON.stringify(m)
      }).catch(function () {});
    };
    var view = function () {
      last = location.pathname;
      var ref = "";
      try { ref = new URL(from).hostname; } catch (e) { /* none */ }
      arrival = from === null ? { i: 1 } : { r: ref };
      from = null; // later page views come from inside the website
      send("pageview", arrival);
    };
    var moved = function () { if (location.pathname !== last) view(); };

    var api = function (action) {
      try { send("action", { a: String(action) }); } catch (e) { /* never disturb the page */ }
    };
    api.consent = function (yes) {
      try {
        if (!yes) return store("", 0);
        if (off || cookie()) return;
        store(random(), 34128000); // 395 days, not renewed
        fresh = true;
        if (last !== null && cookie()) send("consent", arrival);
      } catch (e) { /* never disturb the page */ }
    };
    api.ready = true;

    if (tag.getAttribute("data-consent") === "granted") api.consent(true);
    window.streamscale = api;

    // Navigation inside single-page apps.
    ["pushState", "replaceState"].forEach(function (n) {
      var original = history[n];
      history[n] = function () {
        var r = original.apply(this, arguments);
        try { moved(); } catch (e) { /* never disturb the page */ }
        return r;
      };
    });
    addEventListener("popstate", function () { try { moved(); } catch (e) { /* */ } });
    addEventListener("pageshow", function (e) { if (e.persisted) try { view(); } catch (x) { /* */ } });

    var start = function () {
      var calls = Array.prototype.slice.call((early && early.q) || []);
      calls.forEach(function (a) { if (a.length === 2 && a[0] === "consent") api.consent(a[1]); });
      view();
      calls.forEach(function (a) { if (a.length === 1) api(a[0]); });
    };
    if (document.prerendering) document.addEventListener("prerenderingchange", start, { once: true });
    else start();
  } catch (e) { /* never disturb the page */ }
})();
