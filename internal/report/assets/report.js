(function () {
  function copy(text, btn) {
    var done = function () {
      var old = btn.textContent;
      btn.textContent = "Copied";
      setTimeout(function () { btn.textContent = old; }, 1500);
    };
    if (navigator.clipboard && window.isSecureContext) {
      navigator.clipboard.writeText(text).then(done, function () { fallback(text); done(); });
    } else {
      fallback(text);
      done();
    }
  }
  function fallback(text) {
    var t = document.createElement("textarea");
    t.value = text;
    t.style.position = "fixed";
    t.style.opacity = "0";
    document.body.appendChild(t);
    t.select();
    try { document.execCommand("copy"); } catch (e) {}
    document.body.removeChild(t);
  }
  document.querySelectorAll("[data-copy]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var src = document.getElementById(btn.getAttribute("data-copy"));
      if (src) copy(src.textContent, btn);
    });
  });

  var exp = document.getElementById("export-json");
  if (exp) {
    exp.addEventListener("click", function () {
      var blob = new Blob([document.getElementById("cm-json").textContent], { type: "application/json" });
      var a = document.createElement("a");
      a.href = URL.createObjectURL(blob);
      a.download = "countermark-results.json";
      document.body.appendChild(a);
      a.click();
      setTimeout(function () { URL.revokeObjectURL(a.href); a.remove(); }, 0);
    });
  }

  // Long failure lists start folded. Without this script, everything shows.
  var extra = document.querySelectorAll("[data-extra]");
  var more = document.getElementById("more-failures");
  if (more && extra.length) {
    extra.forEach(function (el) { el.hidden = true; });
    more.hidden = false;
    more.addEventListener("click", function () {
      extra.forEach(function (el) { el.hidden = false; });
      more.hidden = true;
    });
  }

  var q = document.getElementById("search");
  var sel = document.getElementById("verdict");
  var rows = document.querySelectorAll("#tests tbody tr[data-v]");
  var none = document.getElementById("no-match");
  function filter() {
    var term = (q.value || "").toLowerCase().trim();
    var v = sel.value;
    var shown = 0;
    rows.forEach(function (r) {
      var ok = (!v || r.getAttribute("data-v") === v) && (!term || r.textContent.toLowerCase().indexOf(term) >= 0);
      r.hidden = !ok;
      if (ok) shown++;
    });
    none.hidden = shown > 0;
  }
  if (q && sel) {
    q.addEventListener("input", filter);
    sel.addEventListener("change", filter);
  }
})();
