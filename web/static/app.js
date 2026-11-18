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

  // 复制按钮用事件委托，分享面板整块替换后依然生效。
  document.addEventListener("click", function (ev) {
    var btn = ev.target.closest ? ev.target.closest("[data-copy]") : null;
    if (btn) {
      copyText(btn);
    }
  });

  // 「⋯」菜单同一时间只展开一个，点击外部区域或按 Esc 收起。
  document.addEventListener("click", function (ev) {
    var menus = document.querySelectorAll(".menu[open]");
    for (var i = 0; i < menus.length; i++) {
      if (!menus[i].contains(ev.target)) {
        menus[i].removeAttribute("open");
      }
    }
  });

  document.addEventListener("keydown", function (ev) {
    if (ev.key === "Escape") {
      closeMenus();
    }
  });

  // 分支数量按钮点击时展开/收起分支选择器；捕获阶段先处理并阻止冒泡，
  // 避免刚打开就被「点击外部关闭菜单」的逻辑收起。
  document.addEventListener(
    "click",
    function (ev) {
      var btn = ev.target.closest ? ev.target.closest("[data-branch-toggle]") : null;
      if (!btn) {
        return;
      }
      var select = document.querySelector(btn.getAttribute("data-branch-toggle"));
      if (!select) {
        return;
      }
      ev.preventDefault();
      ev.stopPropagation();
      select.open = !select.open;
    },
    true
  );

  function closeMenus() {
    var menus = document.querySelectorAll(".menu[open]");
    for (var i = 0; i < menus.length; i++) {
      menus[i].removeAttribute("open");
    }
  }

  // 分享与访客记录的原地更新共用一个确认弹窗。
  var pendingAction = null;
  var confirmDialog = document.getElementById("confirm-dialog");
  if (confirmDialog) {
    var confirmCancel = confirmDialog.querySelector("[data-dialog-cancel]");
    var confirmOk = confirmDialog.querySelector("[data-dialog-confirm]");
    if (confirmCancel) {
      confirmCancel.addEventListener("click", function () {
        confirmDialog.close();
      });
    }
    if (confirmOk) {
      confirmOk.addEventListener("click", function () {
        var action = pendingAction;
        confirmDialog.close();
        if (action) {
          action();
        }
      });
    }
    // Esc 或点击遮罩关闭时放弃本次操作。
    confirmDialog.addEventListener("close", function () {
      pendingAction = null;
    });
    confirmDialog.addEventListener("click", function (ev) {
      if (ev.target === confirmDialog) {
        confirmDialog.close();
      }
    });
  }

  document.addEventListener("submit", function (ev) {
    var form = ev.target.closest
      ? ev.target.closest("form[data-share-action], form[data-visit-action], form[data-repo-action]")
      : null;
    if (!form) {
      return;
    }
    ev.preventDefault();
    closeMenus();
    var action;
    if (form.hasAttribute("data-visit-action")) {
      action = function () {
        deleteVisit(form);
      };
    } else if (form.hasAttribute("data-repo-action")) {
      // 删除仓库等整页操作确认后直接提交表单。
      action = function () {
        form.submit();
      };
    } else {
      action = function () {
        shareAction(form);
      };
    }
    // 删除等不可恢复的操作先弹窗确认。
    if (form.hasAttribute("data-confirm") && confirmDialog) {
      askConfirm(form, action);
      return;
    }
    action();
  });

  // 不同操作的确认文案由表单上的 data-confirm-* 属性提供。
  function askConfirm(form, action) {
    var title = form.getAttribute("data-confirm-title");
    var message = form.getAttribute("data-confirm-message");
    if (title) {
      document.getElementById("confirm-dialog-title").textContent = title;
    }
    if (message) {
      document.getElementById("confirm-dialog-message").textContent = message;
    }
    pendingAction = action;
    confirmDialog.showModal();
  }

  function shareAction(form) {
    closeMenus();
    var btn = form.querySelector('button[type="submit"]');
    if (btn) {
      btn.disabled = true;
    }
    fetch(form.getAttribute("action"), {
      method: "POST",
      headers: {
        "Content-Type": "application/x-www-form-urlencoded",
        "X-Requested-With": "fetch"
      },
      body: new URLSearchParams(new FormData(form)).toString(),
      credentials: "same-origin"
    })
      .then(function (res) {
        if (!res.ok) {
          throw new Error("share action failed");
        }
        refreshShares().catch(function () {
          // 操作已生效但刷新失败时，退回整页加载。
          location.href = "/dashboard" + location.search;
        });
      })
      .catch(function () {
        // 出错时回退到普通提交，由服务端给出错误提示。
        if (btn) {
          btn.disabled = false;
        }
        form.submit();
      });
  }

  // 删除访客记录后只刷新访客面板。
  function deleteVisit(form) {
    var btn = form.querySelector('button[type="submit"]');
    if (btn) {
      btn.disabled = true;
    }
    fetch(form.getAttribute("action"), {
      method: "POST",
      headers: {
        "Content-Type": "application/x-www-form-urlencoded",
        "X-Requested-With": "fetch"
      },
      body: new URLSearchParams(new FormData(form)).toString(),
      credentials: "same-origin"
    })
      .then(function (res) {
        if (!res.ok) {
          throw new Error("delete visit failed");
        }
        reloadVisits("/dashboard" + location.search, false);
      })
      .catch(function () {
        if (btn) {
          btn.disabled = false;
        }
        form.submit();
      });
  }

  // 重新拉取控制台并原地替换分享面板，状态与按钮由服务端渲染，避免前端推断。
  // 必须固定请求 /dashboard：创建分享后的地址是 POST 的 /dashboard/shares，
  // 按当前地址刷新会 404 并触发整页重载，浏览器可能重放 POST。
  function refreshShares() {
    return fetch("/dashboard" + location.search, { credentials: "same-origin" })
      .then(function (res) {
        if (!res.ok) {
          throw new Error("load shares failed");
        }
        return res.text();
      })
      .then(function (html) {
        var doc = new DOMParser().parseFromString(html, "text/html");
        var next = doc.getElementById("shares");
        var current = document.getElementById("shares");
        if (!next || !current) {
          throw new Error("missing shares panel");
        }
        current.replaceWith(next);
      });
  }

  // 重命名在页面内提交，成功后刷新当前页面；刷新会保留滚动位置，
  // 不再跳转到带 #repos 锚点的地址，避免视口跳动。
  document.addEventListener("submit", function (ev) {
    var form = ev.target.closest ? ev.target.closest("form.repo-menu__rename-form") : null;
    if (!form) {
      return;
    }
    ev.preventDefault();
    renameRepo(form);
  });

  function renameRepo(form) {
    var btn = form.querySelector('button[type="submit"]');
    if (btn) {
      btn.disabled = true;
    }
    fetch(form.getAttribute("action"), {
      method: "POST",
      headers: {
        "Content-Type": "application/x-www-form-urlencoded",
        "X-Requested-With": "fetch"
      },
      body: new URLSearchParams(new FormData(form)).toString(),
      credentials: "same-origin"
    })
      .then(function (res) {
        if (!res.ok) {
          throw new Error("rename repo failed");
        }
        // 去掉地址里的 #repos 锚点，避免刷新时浏览器再次滚动到仓库区块。
        if (location.hash) {
          history.replaceState(null, "", location.pathname + location.search);
        }
        location.reload();
      })
      .catch(function () {
        // 校验失败或请求出错时退回普通提交，由服务端渲染错误提示。
        if (btn) {
          btn.disabled = false;
        }
        form.submit();
      });
  }

  // 创建分享改为页面内提交：成功后原地更新分享列表并弹出结果，避免整页重载导致滚动。
  document.addEventListener("submit", function (ev) {
    var form = ev.target.closest ? ev.target.closest("form[data-share-create]") : null;
    if (!form) {
      return;
    }
    ev.preventDefault();
    createShare(form);
  });

  // 有效期选择「自定义」时展开天数输入框。
  var expirySelect = document.getElementById("share-expiry");
  var customExpiry = document.getElementById("custom-expiry");
  if (expirySelect && customExpiry) {
    var customDaysInput = customExpiry.querySelector("input");
    var syncCustomExpiry = function () {
      var custom = expirySelect.value === "custom";
      customExpiry.hidden = !custom;
      if (customDaysInput) {
        customDaysInput.required = custom;
      }
    };
    expirySelect.addEventListener("change", syncCustomExpiry);
    syncCustomExpiry();
  }

  function createShare(form) {
    var btn = form.querySelector('button[type="submit"]');
    if (btn) {
      btn.disabled = true;
    }
    fetch(form.getAttribute("action"), {
      method: "POST",
      headers: {
        "Content-Type": "application/x-www-form-urlencoded",
        "X-Requested-With": "fetch"
      },
      body: new URLSearchParams(new FormData(form)).toString(),
      credentials: "same-origin"
    })
      .then(function (res) {
        if (!res.ok) {
          throw new Error("create share failed");
        }
        return res.text();
      })
      .then(function (html) {
        var doc = new DOMParser().parseFromString(html, "text/html");
        var nextDialog = doc.getElementById("share-dialog");
        if (!nextDialog) {
          throw new Error("missing share dialog");
        }
        var nextShares = doc.getElementById("shares");
        var currentShares = document.getElementById("shares");
        if (nextShares && currentShares) {
          currentShares.replaceWith(nextShares);
        }
        var oldDialog = document.getElementById("share-dialog");
        if (oldDialog) {
          oldDialog.remove();
        }
        document.querySelector("main").appendChild(nextDialog);
        setupShareDialog(nextDialog);
        if (typeof nextDialog.showModal === "function") {
          nextDialog.showModal();
        }
      })
      .catch(function () {
        // 失败时退回普通提交，由服务端渲染错误提示。
        form.submit();
      })
      .then(function () {
        if (btn) {
          btn.disabled = false;
        }
      });
  }

  // 创建分享后的结果用弹窗展示，避免在页面上再占一块面板。
  var shareDialog = document.getElementById("share-dialog");
  if (shareDialog) {
    // 兜底：旧版 POST 渲染留下的地址，还原成 GET 地址，避免刷新时重放表单。
    if (location.pathname === "/dashboard/shares") {
      history.replaceState(null, "", "/dashboard" + location.search);
    }
    setupShareDialog(shareDialog);
    if (typeof shareDialog.showModal === "function") {
      shareDialog.showModal();
    }
  }

  function setupShareDialog(dialog) {
    var closeBtn = dialog.querySelector("[data-dialog-close]");
    if (closeBtn) {
      closeBtn.addEventListener("click", function () {
        dialog.close();
      });
    }
    // 点击遮罩空白处同样关闭弹窗。
    dialog.addEventListener("click", function (ev) {
      if (ev.target === dialog) {
        dialog.close();
      }
    });
  }

  var expandButtons = document.querySelectorAll(".diff-expand-btn");
  for (var j = 0; j < expandButtons.length; j++) {
    expandButtons[j].addEventListener("click", function () {
      expandDiff(this);
    });
  }

  // 展开 diff 中被折叠的一段上下文；同一间隙的上下两个按钮共享不同分段。
  function expandDiff(btn) {
    var gap = btn.getAttribute("data-gap");
    var dir = btn.getAttribute("data-dir");
    var selector = '.diff-chunk[data-gap="' + gap + '"][hidden]';
    var chunks = document.querySelectorAll(selector);
    if (!chunks.length) {
      return;
    }
    if (dir === "all") {
      // 间隙较窄时合并为一个双向按钮，一次展开全部上下文。
      for (var i = 0; i < chunks.length; i++) {
        chunks[i].hidden = false;
      }
    } else {
      chunks[dir === "up" ? chunks.length - 1 : 0].hidden = false;
    }

    // 该间隙的上下文全部展开后，隐藏对应按钮；底部整行按钮连同所在行一起收起。
    if (document.querySelector(selector)) {
      return;
    }
    var btns = document.querySelectorAll('.diff-expand-btn[data-gap="' + gap + '"]');
    for (var k = 0; k < btns.length; k++) {
      var row = btns[k].closest(".diff-expand-row");
      if (row) {
        row.hidden = true;
        continue;
      }
      btns[k].hidden = true;
      // 头行的展开按钮全部收起后，整行连同 @@ 范围文字一起隐藏，与 GitHub 一致。
      var head = btns[k].closest(".diff-hunk-row");
      if (head && !head.querySelector(".diff-expand-btn:not([hidden])")) {
        head.hidden = true;
      }
    }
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

  var visitURL = document.body.getAttribute("data-visit");
  if (visitURL) {
    trackVisit(visitURL);
  }

  // 统计页面处于可见状态的停留时长，页面隐藏或关闭时通过 sendBeacon 上报。
  function trackVisit(url) {
    var visibleSince = document.visibilityState === "visible" ? performance.now() : null;
    var pending = 0;

    function flush() {
      if (visibleSince !== null) {
        pending += performance.now() - visibleSince;
        visibleSince = null;
      }
      if (document.visibilityState === "visible") {
        visibleSince = performance.now();
      }
      if (pending < 1000) {
        return;
      }
      var delta = Math.round(pending);
      pending = 0;
      var payload = '{"delta_ms":' + delta + "}";
      if (navigator.sendBeacon) {
        navigator.sendBeacon(url, new Blob([payload], { type: "application/json" }));
      } else {
        fetch(url, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: payload,
          credentials: "same-origin",
          keepalive: true
        });
      }
    }

    document.addEventListener("visibilitychange", function () {
      if (document.visibilityState === "hidden") {
        flush();
      } else if (visibleSince === null) {
        visibleSince = performance.now();
      }
    });
    window.addEventListener("pagehide", flush);
    setInterval(flush, 30000);
  }

  // 访客记录面板的排序与刷新改为页面内替换，避免整页重载时闪一下。
  // 按钮不带 href，悬停时浏览器不会在左下角显示链接地址预览。
  if (document.getElementById("visits")) {
    document.addEventListener("click", function (ev) {
      var btn = ev.target.closest ? ev.target.closest("[data-visits-url]") : null;
      if (!btn) {
        return;
      }
      reloadVisits(btn.getAttribute("data-visits-url"), true);
    });
  }

  function reloadVisits(url, scroll) {
    fetch(url, { credentials: "same-origin" })
      .then(function (res) {
        if (!res.ok) {
          throw new Error("load visits failed");
        }
        return res.text();
      })
      .then(function (html) {
        var doc = new DOMParser().parseFromString(html, "text/html");
        var next = doc.getElementById("visits");
        var current = document.getElementById("visits");
        if (!next || !current) {
          throw new Error("missing visits panel");
        }
        current.replaceWith(next);
        history.replaceState(null, "", url);
        if (scroll) {
          next.scrollIntoView({ block: "start" });
        }
      })
      .catch(function () {
        // 出错时回退到普通跳转。
        location.href = url;
      });
  }

  function copyText(btn) {
    var text = btn.getAttribute("data-copy");
    if (!text || !navigator.clipboard) {
      return;
    }
    navigator.clipboard.writeText(text).then(function () {
      // 图标按钮没有文字，用气泡提示反馈复制结果。
      var tip = btn.getAttribute("data-tip");
      if (tip) {
        btn.setAttribute("data-tip", "已复制");
        btn.classList.add("is-copied");
        setTimeout(function () {
          btn.setAttribute("data-tip", tip);
          btn.classList.remove("is-copied");
        }, 1500);
        return;
      }
      var original = btn.textContent;
      btn.textContent = "已复制";
      setTimeout(function () {
        btn.textContent = original;
      }, 1500);
    });
  }
  // 提交页左侧文件树：滚动 diff 时高亮当前文件。
  var commitTree = document.querySelector(".commit-tree");
  if (commitTree) {
    var treeLinks = {};
    var treeTargets = [];
    var treeAnchors = commitTree.querySelectorAll('a[href^="#diff-"]');
    for (var i = 0; i < treeAnchors.length; i++) {
      var treeId = treeAnchors[i].getAttribute("href").slice(1);
      var treeEl = document.getElementById(treeId);
      if (!treeEl) {
        continue;
      }
      treeLinks[treeId] = treeAnchors[i];
      treeTargets.push({ id: treeId, el: treeEl });
    }

    var activeTreeId = null;
    var updateActiveTree = function () {
      var nextActive = null;
      for (var n = 0; n < treeTargets.length; n++) {
        if (treeTargets[n].el.getBoundingClientRect().top <= 120) {
          nextActive = treeTargets[n].id;
        }
      }
      // 页面顶部时首个文件已在下方，默认高亮第一个文件，与 GitHub 一致。
      if (nextActive === null && treeTargets.length) {
        nextActive = treeTargets[0].id;
      }
      if (nextActive === activeTreeId) {
        return;
      }
      if (activeTreeId && treeLinks[activeTreeId]) {
        treeLinks[activeTreeId].classList.remove("tree-nav__row--active");
      }
      activeTreeId = nextActive;
      if (activeTreeId && treeLinks[activeTreeId]) {
        treeLinks[activeTreeId].classList.add("tree-nav__row--active");
      }
    };

    var treeScrollPending = false;
    window.addEventListener(
      "scroll",
      function () {
        if (treeScrollPending) {
          return;
        }
        treeScrollPending = true;
        window.requestAnimationFrame(function () {
          treeScrollPending = false;
          updateActiveTree();
        });
      },
      { passive: true }
    );
    updateActiveTree();
  }
})();
