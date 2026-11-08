(function () {
  "use strict";

  var root = document.documentElement;
  var STORAGE_KEY = "sharerepo-theme";

  try {
    var saved = localStorage.getItem(STORAGE_KEY);
    if (saved === "light" || saved === "dark") {
      root.setAttribute("data-theme", saved);
    }
  } catch (e) {
    /* localStorage may be unavailable */
  }

  var toggle = document.getElementById("theme-toggle");
  if (toggle) {
    toggle.addEventListener("click", function () {
      var next = root.getAttribute("data-theme") === "dark" ? "light" : "dark";
      root.setAttribute("data-theme", next);
      try {
        localStorage.setItem(STORAGE_KEY, next);
      } catch (e) {
        /* ignore */
      }
    });
  }

  var gate = document.getElementById("share-gate");
  if (gate && location.hash.indexOf("#p=") === 0) {
    autoUnlock(gate);
  }

  var copyButtons = document.querySelectorAll("[data-copy]");
  for (var i = 0; i < copyButtons.length; i++) {
    copyButtons[i].addEventListener("click", function () {
      copyText(this);
    });
  }

  function autoUnlock(el) {
    var raw = location.hash.slice(3);
    var password = raw;
    try {
      password = decodeURIComponent(raw);
    } catch (e) {
      /* keep the raw value */
    }

    var body = new URLSearchParams();
    body.set("password", password);

    fetch(el.getAttribute("data-unlock-url"), {
      method: "POST",
      headers: {
        "Content-Type": "application/x-www-form-urlencoded",
        "X-Requested-With": "fetch"
      },
      body: body.toString(),
      credentials: "same-origin"
    })
      .then(function (res) {
        if (!res.ok) {
          throw new Error("unlock failed");
        }
        history.replaceState(null, "", location.pathname);
        location.replace(el.getAttribute("data-tree-url"));
      })
      .catch(function () {
        history.replaceState(null, "", location.pathname);
        var err = document.getElementById("gate-error");
        if (err) {
          err.hidden = false;
          err.textContent = "密码不正确，或链接已失效";
        }
      });
  }

  function copyText(btn) {
    var text = btn.getAttribute("data-copy");
    if (!text || !navigator.clipboard) {
      return;
    }
    navigator.clipboard.writeText(text).then(function () {
      var original = btn.textContent;
      btn.textContent = "已复制";
      setTimeout(function () {
        btn.textContent = original;
      }, 1500);
    });
  }
})();
