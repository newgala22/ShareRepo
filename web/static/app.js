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
    var syncToggle = function () {
      var attr = root.getAttribute("data-theme");
      var dark =
        attr === "dark" ||
        (attr !== "light" &&
          window.matchMedia &&
          window.matchMedia("(prefers-color-scheme: dark)").matches);
      toggle.setAttribute("aria-checked", dark ? "true" : "false");
    };
    syncToggle();
    toggle.addEventListener("click", function () {
      var next = root.getAttribute("data-theme") === "dark" ? "light" : "dark";
      root.setAttribute("data-theme", next);
      try {
        localStorage.setItem(STORAGE_KEY, next);
      } catch (e) {
        /* ignore */
      }
      syncToggle();
    });
  }

  var gate = document.getElementById("share-gate");
  if (gate && location.hash.length > 1) {
    autoUnlock(gate);
  }

  // 仓库同时存在无密码分享时，带 #密码 的链接会直接进入代码页而不显示密码页；
  // 这里补一次解锁请求，让访客记录归属到密码对应的分享。
  var trackedVisit = document.body.getAttribute("data-visit");
  if (trackedVisit && location.hash.length > 1) {
    unlockTrackedShare(trackedVisit.replace(/\/visit\/ping$/, "/unlock"));
  }

  // 复制、分支选择与访客面板的点击统一委托到 document，面板被原地替换后依然生效。
  document.addEventListener("click", function (ev) {
    var target = ev.target;

    // 分支数量按钮与分支选择器是兄弟节点，先处理再收起其他菜单，
    // 否则刚打开的选择器会被「点击外部关闭菜单」的逻辑收起。
    var branchBtn = target.closest && target.closest("[data-branch-toggle]");
    if (branchBtn) {
      ev.preventDefault();
      var select = document.querySelector(branchBtn.getAttribute("data-branch-toggle"));
      if (select) {
        select.open = !select.open;
      }
      return;
    }

    var copyBtn = target.closest && target.closest("[data-copy]");
    if (copyBtn) {
      copyText(copyBtn);
    }

    // 访客记录的排序与刷新按钮不带 href，避免悬停时左下角出现链接预览。
    var visitsBtn = target.closest && target.closest("[data-visits-url]");
    if (visitsBtn) {
      reloadVisits(visitsBtn.getAttribute("data-visits-url"), true);
    }

    // 「⋯」菜单同一时间只展开一个，点击外部区域收起。
    var menus = document.querySelectorAll(".menu[open]");
    for (var i = 0; i < menus.length; i++) {
      if (!menus[i].contains(target)) {
        menus[i].removeAttribute("open");
      }
    }
  });

  document.addEventListener("keydown", function (ev) {
    if (ev.key === "Escape") {
      closeMenus();
    }
  });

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

  // 点击分享的截止日期打开日历弹窗，选择日期后提交表单并原地刷新分享列表。
  var expiryDialog = document.getElementById("expiry-dialog");
  if (expiryDialog) {
    var expiryForm = expiryDialog.querySelector("[data-expiry-form]");
    var expiryInput = expiryForm ? expiryForm.querySelector('input[name="expires"]') : null;
    var expiryCancel = expiryDialog.querySelector("[data-expiry-cancel]");
    if (expiryCancel) {
      expiryCancel.addEventListener("click", function () {
        expiryDialog.close();
      });
    }
    // 点击遮罩空白处关闭弹窗。
    expiryDialog.addEventListener("click", function (ev) {
      if (ev.target === expiryDialog) {
        expiryDialog.close();
      }
    });
    document.addEventListener("click", function (ev) {
      var btn = ev.target.closest && ev.target.closest("[data-expiry-edit]");
      if (!btn || !expiryForm || !expiryInput) {
        return;
      }
      ev.preventDefault();
      expiryForm.setAttribute("action", btn.getAttribute("data-action"));
      expiryInput.value = btn.getAttribute("data-expires") || "";
      expiryDialog.showModal();
      // 打开弹窗后直接展开系统日历，少点一次。
      if (typeof expiryInput.showPicker === "function") {
        try {
          expiryInput.showPicker();
        } catch (e) {
          /* 部分浏览器要求更严格的用户手势，忽略即可 */
        }
      }
    });
  }

  // 所有需要在页面内提交的表单统一在此分发，按表单上的标记选择处理方式。
  document.addEventListener("submit", function (ev) {
    var form = ev.target.closest ? ev.target.closest("form") : null;
    if (!form) {
      return;
    }

    // 创建分享：成功后原地更新分享列表并弹出结果，避免整页重载导致滚动。
    if (form.hasAttribute("data-share-create")) {
      ev.preventDefault();
      createShare(form);
      return;
    }

    // 重命名：成功后刷新页面并保留滚动位置，不再跳到 #repos 锚点。
    if (form.classList.contains("repo-menu__rename-form")) {
      ev.preventDefault();
      renameRepo(form);
      return;
    }

    // 修改截止日期：成功后关闭日历弹窗并原地刷新分享列表。
    if (form.hasAttribute("data-expiry-form")) {
      ev.preventDefault();
      updateShareExpiry(form);
      return;
    }

    if (
      !form.hasAttribute("data-share-action") &&
      !form.hasAttribute("data-visit-action") &&
      !form.hasAttribute("data-repo-action")
    ) {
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

  // 统一的异步表单提交：禁用提交按钮并 POST 表单数据。
  // 成功时返回响应，由调用方决定如何更新页面；失败时恢复按钮并退回普通提交，
  // 由服务端渲染错误提示。
  function postForm(form) {
    var btn = form.querySelector('button[type="submit"]');
    if (btn) {
      btn.disabled = true;
    }
    return fetch(form.getAttribute("action"), {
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
          throw new Error("form submit failed");
        }
        return res;
      })
      .catch(function () {
        if (btn) {
          btn.disabled = false;
        }
        form.submit();
        return null;
      });
  }

  function shareAction(form) {
    closeMenus();
    postForm(form).then(function (res) {
      if (!res) {
        return;
      }
      refreshShares().catch(function () {
        // 操作已生效但刷新失败时，退回整页加载。
        location.href = "/dashboard" + location.search;
      });
    });
  }

  // 截止日期保存后关闭弹窗；分享面板由服务端重新渲染，天数和状态随之更新。
  function updateShareExpiry(form) {
    postForm(form).then(function (res) {
      if (!res) {
        return;
      }
      // 刷新分享列表时会复用弹窗，恢复按钮以便下次保存。
      var btn = form.querySelector('button[type="submit"]');
      if (btn) {
        btn.disabled = false;
      }
      var dialog = document.getElementById("expiry-dialog");
      if (dialog) {
        dialog.close();
      }
      refreshShares().catch(function () {
        location.href = "/dashboard" + location.search;
      });
    });
  }

  // 删除访客记录后只刷新访客面板。
  function deleteVisit(form) {
    postForm(form).then(function (res) {
      if (!res) {
        return;
      }
      reloadVisits("/dashboard" + location.search, false);
    });
  }

  // 拉取页面并取出指定面板原地替换，避免整页重载。
  function replacePanel(url, id) {
    return fetch(url, { credentials: "same-origin" })
      .then(function (res) {
        if (!res.ok) {
          throw new Error("load " + id + " panel failed");
        }
        return res.text();
      })
      .then(function (html) {
        var doc = new DOMParser().parseFromString(html, "text/html");
        var next = doc.getElementById(id);
        var current = document.getElementById(id);
        if (!next || !current) {
          throw new Error("missing " + id + " panel");
        }
        current.replaceWith(next);
        syncScrollableLists();
        return next;
      });
  }

  // 重新拉取控制台并原地替换分享面板，状态与按钮由服务端渲染，避免前端推断。
  // 必须固定请求 /dashboard：创建分享后的地址是 POST 的 /dashboard/shares，
  // 按当前地址刷新会 404 并触发整页重载，浏览器可能重放 POST。
  function refreshShares() {
    return replacePanel("/dashboard" + location.search, "shares");
  }

  function renameRepo(form) {
    postForm(form).then(function (res) {
      if (!res) {
        return;
      }
      // 去掉地址里的 #repos 锚点，避免刷新时浏览器再次滚动到仓库区块。
      if (location.hash) {
        history.replaceState(null, "", location.pathname + location.search);
      }
      location.reload();
    });
  }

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
    postForm(form)
      .then(function (res) {
        if (!res) {
          return;
        }
        return res.text();
      })
      .then(function (html) {
        if (!html) {
          return;
        }
        var doc = new DOMParser().parseFromString(html, "text/html");
        var nextDialog = doc.getElementById("share-dialog");
        if (!nextDialog) {
          throw new Error("missing share dialog");
        }
        var nextShares = doc.getElementById("shares");
        var currentShares = document.getElementById("shares");
        if (nextShares && currentShares) {
          currentShares.replaceWith(nextShares);
          syncScrollableLists();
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
        // 响应缺少分享弹窗时退回普通提交，由服务端渲染错误提示。
        form.submit();
      })
      .then(function () {
        // 创建表单在成功后仍留在页面上，恢复按钮以便继续创建。
        var btn = form.querySelector('button[type="submit"]');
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
    var raw = location.hash.slice(1);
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

  // 已进入代码页后再用链接里的密码解锁：成功后刷新页面，让访客记录改用对应分享。
  function unlockTrackedShare(url) {
    var raw = location.hash.slice(1);
    var password = raw;
    try {
      password = decodeURIComponent(raw);
    } catch (e) {
      /* keep the raw value */
    }

    var body = new URLSearchParams();
    body.set("password", password);

    fetch(url, {
      method: "POST",
      headers: {
        "Content-Type": "application/x-www-form-urlencoded",
        "X-Requested-With": "fetch"
      },
      body: body.toString(),
      credentials: "same-origin"
    })
      .then(function (res) {
        history.replaceState(null, "", location.pathname + location.search);
        if (res.ok) {
          location.reload();
        }
      })
      .catch(function () {
        history.replaceState(null, "", location.pathname + location.search);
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
  function reloadVisits(url, scroll) {
    replacePanel(url, "visits")
      .then(function (next) {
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
  // 列表行数少时不需要滚动容器，去掉 is-scrollable 让按钮上方的气泡可以正常溢出显示；
  // 只有内容确实超出高度时才启用内部滚动与顶部预留空间。
  function syncScrollableLists() {
    var lists = document.querySelectorAll(".repo-list, .share-list, .visit-list");
    for (var i = 0; i < lists.length; i++) {
      var list = lists[i];
      list.classList.add("is-scrollable");
      if (list.scrollHeight <= list.clientHeight + 1) {
        list.classList.remove("is-scrollable");
      }
    }
  }

  syncScrollableLists();
  window.addEventListener("resize", syncScrollableLists);
  window.addEventListener("load", syncScrollableLists);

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
