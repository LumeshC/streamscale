// Client-rendered fixture: content only exists after JavaScript runs.
(function () {
  document.title = "StreamScale SPA Fixture";
  var root = document.getElementById("root");
  root.innerHTML =
    "<h1>Rendered Dashboard</h1>" +
    "<p>This paragraph was inserted by JavaScript in the isolated renderer. " +
    "It is long enough that the static extraction would clearly have missed real content, " +
    "which is what the render=auto heuristic is meant to catch.</p>" +
    '<a href="/fixtures/article.html">Read the article</a>';
  // These must be refused by egress-proxy (loopback and an internal name), never reached directly.
  try { fetch("http://127.0.0.1:8085/healthz").catch(function () {}); } catch (e) {}
  try { fetch("http://internal-db.test/").catch(function () {}); } catch (e) {}
})();
