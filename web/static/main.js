document.addEventListener("DOMContentLoaded", function () {
  var bar = document.getElementById("add-input");
  if (bar && !matchMedia("(pointer: coarse)").matches) {
    bar.focus();
  }
});

// A form reset after an add puts the server's default back, so the stored
// pick is re-applied once the reset is done.
function restoreItemsPick() {
  var pick;
  try {
    pick = localStorage.getItem("monloaderItemsPick");
  } catch (e) {
    return;
  }
  if (pick === null) {
    return;
  }
  document.querySelectorAll(".add-row select[name=items]").forEach(function (sel) {
    if (Array.from(sel.options).some(function (o) { return o.value === pick; })) {
      sel.value = pick;
    }
  });
}
document.addEventListener("DOMContentLoaded", restoreItemsPick);

// The full prompt is cut off at this width, where the field takes a line of its own.
document.addEventListener("DOMContentLoaded", function () {
  if (matchMedia("(max-width: 600px)").matches) {
    document.querySelectorAll("input[data-short-placeholder]").forEach(function (input) {
      input.placeholder = input.dataset.shortPlaceholder;
    });
  }
});
document.addEventListener("paste", function (e) {
  var input = e.target;
  if (!(input instanceof HTMLInputElement) || !input.matches('form[hx-post="/"] input[name=url]')) return;
  var text = e.clipboardData ? e.clipboardData.getData("text") : "";
  if (!/[\r\n]/.test(text)) return;
  e.preventDefault();
  input.setRangeText(text.trim().split(/\s+/).join(" "), input.selectionStart, input.selectionEnd, "end");
});
document.addEventListener("htmx:afterRequest", function (e) {
  var form = e.detail.elt;
  if (form.matches(".add-bar, .add-form") && e.detail.xhr.getResponseHeader("HX-Retarget")) {
    form.reset();
  }
}, true);
document.addEventListener("reset", function () { setTimeout(restoreItemsPick, 0); }, true);
document.addEventListener("change", function (e) {
  if (e.target.matches(".add-row select[name=items]")) {
    try {
      localStorage.setItem("monloaderItemsPick", e.target.value);
    } catch (err) {}
  }
});

// A rows swap re-renders each job open and its "+N more" closed, so the
// operator's toggles are re-applied after it. toggle does not bubble, hence
// the capture; sessionStorage keeps collapsed rows across a reload.
function loadClosedJobs() {
  try {
    return new Set(JSON.parse(sessionStorage.getItem("monloaderClosedJobs") || "[]"));
  } catch (e) {
    return new Set();
  }
}
var closedJobs = loadClosedJobs();
var expandedMore = new Set();
function expandedMoreRoots() {
  return Array.from(expandedMore).join(",");
}
function applyJobStates() {
  closedJobs.forEach(function (id) {
    var d = document.querySelector('#queue-rows details[data-job="' + id + '"]');
    if (d) {
      d.open = false;
    }
  });
  expandedMore.forEach(function (id) {
    var d = document.querySelector('#queue-rows details[data-job="' + id + '"] details.more-items');
    if (d) {
      d.open = true;
    }
  });
}
document.addEventListener("toggle", function (e) {
  var d = e.target;
  if (!d || d.tagName !== "DETAILS") {
    return;
  }
  if (d.dataset.job) {
    if (d.open) {
      closedJobs.delete(d.dataset.job);
    } else {
      closedJobs.add(d.dataset.job);
    }
    try {
      sessionStorage.setItem("monloaderClosedJobs", JSON.stringify(Array.from(closedJobs)));
    } catch (e) {}
  } else if (d.classList.contains("more-items")) {
    var owner = d.closest("details[data-job]");
    if (owner) {
      if (d.open) {
        expandedMore.add(owner.dataset.job);
        // A live row's poll sends these items only once this is open.
        var rows = document.getElementById("queue-rows");
        var body = d.querySelector(".job-items");
        if (rows && body && !body.children.length) {
          htmx.trigger(rows, "more-opened");
        }
      } else {
        expandedMore.delete(owner.dataset.job);
      }
    }
  }
}, true);
document.addEventListener("DOMContentLoaded", applyJobStates);
document.body.addEventListener("htmx:afterSwap", function (e) {
  if (e.target && (e.target.id === "queue-rows" || e.target.classList.contains("job-items"))) {
    applyJobStates();
  }
});

// A swap collapses a text selection, and a row's controls have no id for htmx
// to give focus back to. :focus-visible, so a mouse click on a row does not
// freeze its own progress.
function pollHeld(sel) {
  if (confirmOpen()) {
    return true;
  }
  var box = document.querySelector(sel);
  if (!box) {
    return false;
  }
  var picked = window.getSelection();
  if (picked && !picked.isCollapsed && box.contains(picked.anchorNode)) {
    return true;
  }
  return box.querySelector(":focus-visible") !== null;
}

var bannerSteps = {
  unconfigured: ["/settings#monbooru", "Set its address in Settings"],
  unpaired: ["/settings#pairing", "Pair it in Settings"],
  rejected: ["/settings#pairing", "Pair again in Settings"],
  down: ["/settings#monbooru", "Check the address in Settings"],
};

function applyMonbooruBanner() {
  var light = document.getElementById("peer-light");
  var banner = document.getElementById("monbooru-banner");
  if (!light || !banner || light.dataset.conn === "checking") {
    return;
  }
  var off = light.dataset.peerOff || "";
  banner.hidden = off === "";
  var msg = document.getElementById("monbooru-banner-msg");
  if (msg && off) {
    msg.textContent = off;
  }
  // A pause is the operator's own doing, so the banner points at the
  // light, not the settings.
  var fix = document.getElementById("monbooru-banner-fix");
  if (fix) {
    fix.hidden = light.dataset.conn === "paused";
    var step = bannerSteps[light.dataset.conn] || bannerSteps.down;
    var link = fix.querySelector("a");
    link.href = step[0];
    link.textContent = step[1];
  }
}
document.addEventListener("DOMContentLoaded", applyMonbooruBanner);

document.addEventListener("DOMContentLoaded", function () {
  var url = document.body.dataset.canonicalUrl;
  if (url) {
    history.replaceState(null, "", url);
  }
  var slot = document.getElementById("action-flash");
  if (slot && slot.firstElementChild && !slot.querySelector("a")) {
    timeActionFlash(slot);
  }
});
document.body.addEventListener("htmx:afterSwap", applyMonbooruBanner);

function applyPauseState() {
  var banner = document.getElementById("queue-paused-banner");
  var btn = document.querySelector("#pause-toggle .pause-btn");
  if (banner && btn) {
    banner.hidden = !btn.classList.contains("paused");
  }
}
document.addEventListener("DOMContentLoaded", applyPauseState);
document.body.addEventListener("htmx:afterSwap", applyPauseState);

document.body.addEventListener("action-flash", function () {
  var slot = document.getElementById("action-flash");
  if (!slot || !slot.showPopover || !document.querySelector("dialog:modal")) {
    return;
  }
  slot.popover = "manual";
  if (slot.matches(":popover-open")) {
    slot.hidePopover();
  }
  slot.showPopover();
});

// Bound once on the body: htmx swaps the targets in and out.
function onClick(selector, fn) {
  document.body.addEventListener("click", function (e) {
    var el = e.target.closest && e.target.closest(selector);
    if (el) {
      fn(el, e);
    }
  });
}

onClick(".edit-site", function (btn) {
  htmx.ajax("GET", "/sites/" + encodeURIComponent(btn.dataset.site) + "/dialog", "#site-dialog-body");
});

// A refused save renders the dialog with the page; it opens on what was typed.
function syncSiteDialog() {
  var body = document.getElementById("site-dialog-body");
  if (!body) {
    return;
  }
  var form = body.querySelector("form");
  if (!form) {
    document.getElementById("site-edit-dialog").close();
    return;
  }
  openOnSwap(body);
  var auth = document.getElementById("sd-auth");
  if (auth) {
    applyAuthFields(auth.value);
  }
  var tab = body.querySelector('.dialog-tab[data-panel="' + form.dataset.refusedTab + '"]');
  if (tab) {
    tab.click();
  }
}
document.addEventListener("DOMContentLoaded", function () {
  var dialog = document.getElementById("site-edit-dialog");
  if (dialog) {
    dialog.addEventListener("close", function () {
      document.getElementById("site-dialog-body").replaceChildren();
    });
    syncSiteDialog();
  }
});

document.addEventListener("DOMContentLoaded", function () {
  var site = new URLSearchParams(location.search).get("site");
  if (location.pathname !== "/sites" || !site) {
    return;
  }
  var update = new URLSearchParams(location.search).get("update");
  htmx.ajax("GET", "/sites/" + encodeURIComponent(site) + (update ? "/update" : "/dialog"), "#site-dialog-body");
});

onClick(".item-debug", function (btn) {
  htmx.ajax("GET", "/internal/item-debug?url=" + encodeURIComponent(btn.dataset.url), "#debug-log-body");
});

function applyAuthFields(kind) {
  var family = document.getElementById("sd-family").value;
  var show = {
    "auth-none": kind === "none",
    "auth-oauth": kind === "oauth",
    "auth-username": kind === "api_optional" || kind === "username_password",
    "auth-keyuser": kind === "api_optional" && (family === "danbooru" || family === "e621"),
    "auth-password": kind === "username_password",
    "auth-apikey": kind === "api_optional" || kind === "api_required",
    "auth-userid": kind === "api_required" || family === "danbooru",
    "auth-cookies": kind === "cookies",
  };
  Object.keys(show).forEach(function (cls) {
    document.querySelectorAll("#site-dialog-body ." + cls).forEach(function (el) {
      el.style.display = show[cls] ? "" : "none";
    });
  });
}
document.body.addEventListener("change", function (e) {
  if (e.target.id === "sd-auth" || e.target.id === "sd-family") {
    applyAuthFields(document.getElementById("sd-auth").value);
  }
});
// htmx.ajax resolves on a failed fetch too, so a dialog opens only once its body
// swapped, or a failure would show the last site's form under a Save for it.
function openOnSwap(target) {
  var dialog = target.closest("dialog");
  if (dialog && !dialog.open) {
    dialog.showModal();
  }
}
document.body.addEventListener("htmx:afterSwap", function (e) {
  if (e.target.id === "site-dialog-body" || e.target.id === "site-lines") {
    syncSiteDialog();
  } else if (e.target.id === "debug-log-body" || e.target.id === "set-dialog-body") {
    openOnSwap(e.target);
  } else if (e.target.id === "watch-tags-body") {
    openOnSwap(e.target);
    var input = document.getElementById("watch-tags-input");
    input.focus();
    input.setSelectionRange(input.value.length, input.value.length);
  }
});

suggestPairs["watch-tags-suggest"] = {input: "watch-tags-input", clearOnEmpty: true};

// A refusal lands in the dialog's own flash and keeps it open on what was typed.
document.body.addEventListener("htmx:afterRequest", function (e) {
  var form = e.detail.elt;
  if (!form.matches || !form.matches(".watch-tags-form") || !e.detail.successful ||
      e.detail.xhr.getResponseHeader("HX-Retarget")) {
    return;
  }
  form.closest("dialog").close();
});

onClick(".add-maprow", function (add) {
  var rows = document.getElementById(add.dataset.rows);
  rows.appendChild(rows.querySelector("template").content.cloneNode(true));
});
onClick(".maprow-del", function (del) {
  del.closest(".maprow").remove();
});

function activeSurfaces() {
  return document.getElementById("settings-page") ? ["anywhere", "settings"] : ["anywhere"];
}

// The chords come from the data-chord links; a key typed into a field is the
// field's.
document.addEventListener("keydown", function (e) {
  var tag = e.target.tagName.toLowerCase();
  var isInput = tag === "input" || tag === "textarea" || tag === "select" || e.target.isContentEditable;
  if (e.key === "Escape") {
    if (isInput) {
      e.target.blur();
    }
    return;
  }
  if (isInput || e.ctrlKey || e.metaKey || e.altKey) {
    return;
  }
  if (keyInDialog(e) || chordStep(e)) {
    return;
  }
  if (e.key === "?" && toggleShortcutSheet(e)) {
    return;
  }
  if (settingsSectionKey(e)) {
    return;
  }
  if (e.key === "s" || e.key === "/") {
    var bar = document.querySelector(".add-bar input[name=url]");
    if (bar && !bar.disabled) {
      e.preventDefault();
      bar.focus();
    }
    return;
  }
  var chords = chordMapFromPage();
  if (chords[e.key]) {
    e.preventDefault();
    enterChord(chords[e.key], e.key);
  }
});

// The sections that moved to their own pages are still linked by hash.
(function () {
  var moved = { "#rules": "/rules", "#trace": "/rules#trace", "#sites": "/sites", "#lookup": "/sites#lookup" };
  if (location.pathname === "/settings" && moved[location.hash]) {
    location.replace(moved[location.hash]);
  }
})();

// The Rules page: one row per rule, its fields following its action.
(function () {
  if (!document.getElementById("rules-rows")) {
    return;
  }
  var rows, holder, form, pick, pop, find, saved;
  function skipRow(row) {
    return row.classList.contains("ur-comment") || row.querySelector('select[name="r_action"]').value === "skip";
  }
  function rulesText(n) {
    return n + " rule" + (n === 1 ? "" : "s");
  }
  function filter() {
    var site = holder.value;
    var own = 0;
    var global = 0;
    var off = 0;
    rows.querySelectorAll(".ur").forEach(function (row) {
      var keep = !site || row.dataset.site === site || (!row.dataset.site && !(site === "ptr" && skipRow(row)));
      row.hidden = !keep;
      if (keep && !row.classList.contains("ur-comment")) {
        if (row.closest(".ug-off")) {
          off++;
        } else if (row.dataset.site) {
          own++;
        } else {
          global++;
        }
      }
    });
    var named = rows.querySelectorAll(".ug:not(.ug-none)");
    rows.querySelectorAll(".ug").forEach(function (block) {
      var n = block.querySelectorAll(".ur:not([hidden]):not(.ur-comment)").length;
      block.querySelector(".ug-count").textContent = rulesText(n);
      if (block.classList.contains("ug-none")) {
        block.querySelector(".ug-h").hidden = named.length === 0;
      } else {
        block.hidden = site !== "" && !block.querySelector(".ur:not([hidden])");
      }
    });
    var text = rulesText(own + global);
    if (site) {
      var opt = document.querySelector('#rules-for-pop .rl-opt[data-site="' + CSS.escape(site) + '"]');
      var sets = opt && opt.dataset.sets ? Number(opt.dataset.sets) : 0;
      text = rulesText(own) + " for " + site + ", " + global + " for all sites" + (sets ? " · " + sets + " in sets" : "");
    }
    if (off) {
      text += " · " + off + " off";
    }
    document.getElementById("rules-count").textContent = text;
    document.querySelector('#rules-box input[name="site"]').value = site;
    form.querySelector('input[name="site"]').value = site;
  }
  function setAction(row) {
    var action = row.querySelector('select[name="r_action"]');
    var match = row.querySelector('[name="r_match"]');
    var category = action.value === "category";
    if (category !== (match.tagName === "SELECT")) {
      var next = category ? document.getElementById("rules-cats").content.firstElementChild.cloneNode(true) : document.createElement("input");
      if (category) {
        row.dataset.tag = match.value;
      } else {
        next.type = "text";
        next.name = "r_match";
        next.setAttribute("aria-label", "Tag");
        next.value = row.dataset.tag || "";
      }
      match.replaceWith(next);
    }
    row.querySelector('[name="r_target"]').type = action.value === "rename" ? "text" : "hidden";
    row.classList.toggle("nt", action.value !== "rename");
    action.className = action.value === "skip" ? "a-skip" : action.value === "rename" ? "" : "a-drop";
  }
  function addRow(tag, site, block) {
    var row = document.getElementById("rules-new").content.firstElementChild.cloneNode(true);
    place(row, block || rows.querySelector(".ug-none"));
    var s = site || holder.value;
    row.querySelector('select[name="r_site"]').value = s;
    row.dataset.site = s;
    var match = row.querySelector('[name="r_match"]');
    match.value = tag || "";
    (tag ? row.querySelector('select[name="r_action"]') : match).focus();
    filter();
  }
  function place(row, block) {
    block.insertBefore(row, block.querySelector(":scope > .ug-add"));
    row.querySelector('[name="r_group"]').value = block.dataset.group;
  }
  var groupSeq = 0;
  function newGroup() {
    var block = document.createElement("div");
    block.className = "ug";
    block.dataset.group = "+" + (++groupSeq);
    block.appendChild(document.getElementById("rules-group-new").content.cloneNode(true));
    block.querySelector('[name="g_key"]').value = block.dataset.group;
    var add = document.createElement("button");
    add.type = "button";
    add.className = "btn-link-accent ug-add";
    add.append("[+ add rule to ", Object.assign(document.createElement("span"), { className: "ug-to" }), "]");
    block.appendChild(add);
    rows.insertBefore(block, rows.querySelector(".ug-none"));
    block.querySelector('[name="g_name"]').focus();
    filter();
    return block;
  }
  function groupPick(row) {
    var label = document.createElement("label");
    label.className = "ur-grp";
    var choice = document.createElement("select");
    rows.querySelectorAll(".ug:not(.ug-none)").forEach(function (block) {
      choice.add(new Option(block.querySelector('[name="g_name"]').value || "new group", block.dataset.group));
    });
    choice.add(new Option("no group", ""));
    choice.add(new Option("a new group", "+new"));
    choice.value = row.querySelector('[name="r_group"]').value;
    label.append("Group ", choice);
    return label;
  }
  // The help follows the row last focused, not the [x] or the focus leaving,
  // so the rows below never move under a click.
  function showHint(row) {
    var old = rows.querySelector(".ur > .ur-hint");
    if (old) {
      old.remove();
    }
    var action = row.querySelector('select[name="r_action"]').value;
    var hint = document.getElementById("rules-hints").content.querySelector('[data-action="' + action + '"]');
    if (hint) {
      hint = hint.cloneNode(true);
      hint.append(groupPick(row));
      row.appendChild(hint);
    }
  }
  function bindRows() {
    rows.addEventListener("focusin", function (e) {
      var row = e.target.closest(".ur");
      if (row && !row.classList.contains("ur-comment") && !e.target.closest(".ur-del") && !row.querySelector(":scope > .ur-hint")) {
        showHint(row);
      }
    });
    rows.addEventListener("change", function (e) {
      var row = e.target.closest(".ur");
      if (e.target.name === "r_action") {
        setAction(row);
        showHint(row);
      } else if (e.target.name === "r_site") {
        row.dataset.site = e.target.value;
        filter();
      } else if (e.target.closest(".ur-grp")) {
        var to = e.target.value;
        place(row, to === "+new" ? newGroup() : rows.querySelector('.ug[data-group="' + CSS.escape(to) + '"]'));
        filter();
        if (to !== "+new") {
          showHint(row);
          row.querySelector(".ur-grp select").focus();
        }
      }
    });
    rows.addEventListener("input", function (e) {
      if (e.target.name === "g_name") {
        var block = e.target.closest(".ug");
        block.querySelector(".ug-name").textContent = e.target.value;
        block.querySelector(".ug-to").textContent = e.target.value;
      } else if (e.target.name === "g_desc") {
        e.target.closest(".ug").querySelector(".ug-desc").textContent = e.target.value;
      }
    });
    rows.addEventListener("click", function (e) {
      var block = e.target.closest(".ug");
      if (e.target.closest(".ur-del")) {
        e.target.closest(".ur").remove();
        filter();
      } else if (e.target.closest(".ug-add")) {
        addRow("", "", block);
      } else if (e.target.closest(".ug-on")) {
        var on = block.classList.toggle("ug-off");
        on = !on;
        block.querySelector('[name="g_off"]').value = on ? "" : "1";
        e.target.textContent = on ? "on" : "off";
        e.target.classList.toggle("ok", on);
        e.target.setAttribute("aria-pressed", String(on));
        filter();
      } else if (e.target.closest(".ug-edit")) {
        var fields = block.querySelector(".ug-fields");
        fields.hidden = !fields.hidden;
        e.target.setAttribute("aria-expanded", String(!fields.hidden));
        if (!fields.hidden) {
          fields.querySelector("input").focus();
        }
      } else if (e.target.closest(".ug-del")) {
        var name = block.querySelector('[name="g_name"]').value;
        var note = block.classList.contains("ug-off") ? "Its rules stay, out of any group, and apply once saved." : "Its rules stay, out of any group.";
        showConfirm("Remove the group " + (name || "with no name") + "?", function () {
          block.querySelectorAll(".ur").forEach(function (row) {
            place(row, rows.querySelector(".ug-none"));
          });
          block.remove();
          filter();
        }, undefined, "Remove", null, false, note);
      }
    });
    document.getElementById("rules-add").addEventListener("click", function () {
      addRow("", "");
    });
    document.getElementById("rules-group-add").addEventListener("click", newGroup);
  }
  document.body.addEventListener("click", function (e) {
    var btn = e.target.closest("[data-rule-for]");
    if (btn) {
      addRow(btn.dataset.ruleFor, btn.dataset.ruleSite);
    }
  });

  if (new URLSearchParams(location.search).get("q")) {
    var asked = document.getElementById("trace");
    asked.scrollIntoView();
    document.getElementById("rules-answer").addEventListener("htmx:afterSwap", function () {
      asked.scrollIntoView();
    }, { once: true });
  }

  function opts() {
    return Array.prototype.slice.call(pop.querySelectorAll(".rl-opt"));
  }
  function visible() {
    return opts().filter(function (o) { return !o.hidden; });
  }
  function narrow() {
    var q = find.value.trim().toLowerCase();
    opts().forEach(function (o) {
      o.hidden = q !== "" && o.firstElementChild.textContent.toLowerCase().indexOf(q) < 0;
      o.classList.toggle("cur", o.dataset.site === holder.value);
    });
    pop.querySelectorAll(".rl-grp").forEach(function (g) {
      g.hidden = !g.querySelector(".rl-opt:not([hidden])");
    });
    pop.querySelector(".rl-none").hidden = visible().length > 0;
  }
  function close(back) {
    pop.hidden = true;
    pick.setAttribute("aria-expanded", "false");
    if (back) {
      pick.focus();
    }
  }
  function choose(site) {
    holder.value = site;
    pick.querySelector(".rl-pick-name").textContent = site || "every site";
    var url = new URL(location.href);
    if (site) {
      url.searchParams.set("site", site);
    } else {
      url.searchParams.delete("site");
    }
    history.replaceState(null, "", url);
    filter();
    close(true);
  }
  function bindPick() {
    pick.addEventListener("click", function () {
      if (!pop.hidden) {
        close(false);
        return;
      }
      pop.hidden = false;
      pick.setAttribute("aria-expanded", "true");
      find.value = "";
      narrow();
      find.focus();
    });
    find.addEventListener("input", narrow);
    pop.addEventListener("click", function (e) {
      var opt = e.target.closest(".rl-opt");
      if (opt) {
        choose(opt.dataset.site);
      }
    });
    pop.addEventListener("keydown", function (e) {
      var list = visible();
      var at = list.indexOf(document.activeElement);
      if (e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation();
        close(true);
      } else if (e.key === "Enter" && e.target === find) {
        e.preventDefault();
        if (list.length) {
          choose(list[0].dataset.site);
        }
      } else if (e.key === "ArrowDown" && list.length) {
        e.preventDefault();
        list[Math.min(at + 1, list.length - 1)].focus();
      } else if (e.key === "ArrowUp" && at >= 0) {
        e.preventDefault();
        (at === 0 ? find : list[at - 1]).focus();
      } else if (e.key.length === 1 && e.target !== find && !e.ctrlKey && !e.metaKey && !e.altKey) {
        find.focus();
      }
    });
  }
  document.addEventListener("click", function (e) {
    if (!pop.hidden && !e.target.closest(".rl-for")) {
      close(false);
    }
  });
  document.addEventListener("focusin", function (e) {
    if (!pop.hidden && !e.target.closest(".rl-for")) {
      close(false);
    }
  });

  function fields(el, names) {
    return names.map(function (name) {
      var field = el.querySelector('[name="' + name + '"]');
      return field ? field.value : "";
    });
  }
  function state() {
    return JSON.stringify({
      r: Array.prototype.map.call(form.querySelectorAll(".ur"), function (row) {
        return fields(row, ["r_action", "r_match", "r_target", "r_site", "r_orig", "r_group"]);
      }),
      g: Array.prototype.map.call(form.querySelectorAll(".ug:not(.ug-none)"), function (block) {
        return fields(block, ["g_key", "g_name", "g_desc", "g_off"]);
      }),
    });
  }
  function setUp() {
    rows = document.getElementById("rules-rows");
    holder = document.getElementById("rules-for");
    form = document.getElementById("rules");
    pick = document.getElementById("rules-for-pick");
    pop = document.getElementById("rules-for-pop");
    find = pop.querySelector('input[type="search"]');
    bindRows();
    bindPick();
    filter();
    saved = form.dataset.saved ? JSON.stringify(JSON.parse(form.dataset.saved)) : state();
  }
  setUp();
  document.body.addEventListener("htmx:afterSettle", function (e) {
    if (e.target.id === "your-rules") {
      setUp();
    } else if (e.target.closest("#rule-sets, #set-dialog")) {
      filter();
    }
  });
  window.addEventListener("beforeunload", function (e) {
    if (state() !== saved) {
      e.preventDefault();
      e.returnValue = "";
    }
  });
})();

function filterRegistry() {
  var box = document.getElementById("reg-search");
  if (!box) {
    return;
  }
  var q = box.value.trim().toLowerCase();
  var shown = 0;
  document.querySelectorAll(".registry-table .reg-row").forEach(function (row) {
    row.hidden = q !== "" && row.dataset.search.toLowerCase().indexOf(q) < 0;
    if (!row.hidden) shown++;
  });
  document.querySelector(".reg-none").hidden = q === "" || shown > 0;
}
document.addEventListener("input", function (e) {
  if (e.target.id === "reg-search") {
    filterRegistry();
  }
});
document.body.addEventListener("htmx:afterSwap", function (e) {
  if (e.target.id === "reg-body") {
    filterRegistry();
    showActiveRegView();
  }
});

function showActiveRegView() {
  var views = document.querySelector(".reg-views");
  var active = views && views.querySelector(".reg-view.active");
  if (!active) return;
  var over = active.getBoundingClientRect().right - views.getBoundingClientRect().right;
  if (over > 0) views.scrollLeft += over;
}
document.addEventListener("DOMContentLoaded", showActiveRegView);
document.fonts.ready.then(showActiveRegView);

document.addEventListener("close", function (e) {
  if (e.target.matches("#registry-options, #saucenao-dialog")) {
    e.target.querySelector("form").reset();
    e.target.querySelectorAll("#registry-options-flash").forEach(function (f) { f.replaceChildren(); });
  }
}, true);
document.addEventListener("change", function (e) {
  if (!e.target.matches("dialog select[name=worker]")) return;
  e.target.closest("dialog").querySelectorAll("[data-worker-note]").forEach(function (note) {
    note.hidden = note.dataset.workerNote !== e.target.value;
  });
});

document.addEventListener("change", function (e) {
  if (e.target.id === "share-from") {
    location.assign("/rules/share" + (e.target.value ? "?group=" + encodeURIComponent(e.target.value) : ""));
  }
});

onClick(".set-open", function (link, e) {
  e.preventDefault();
  htmx.ajax("GET", "/rules/sets/" + encodeURIComponent(link.dataset.set), "#set-dialog-body");
});

onClick(".set-edit", function (btn) {
  var line = btn.closest("tr").nextElementSibling;
  line.hidden = !line.hidden;
  btn.setAttribute("aria-expanded", String(!line.hidden));
  if (!line.hidden) {
    line.querySelector("select").focus();
  }
});
onClick(".set-cancel", function (btn) {
  var line = btn.closest("tr");
  btn.form.reset();
  btn.form.elements.rename.hidden = btn.form.elements.do.value === "drop";
  line.hidden = true;
  var edit = line.previousElementSibling.querySelector(".set-edit");
  edit.setAttribute("aria-expanded", "false");
  edit.focus();
});
document.addEventListener("change", function (e) {
  if (e.target.matches(".set-edl select")) {
    e.target.form.elements.rename.hidden = e.target.value === "drop";
  }
});

// ?set=X opens X's dialog.
document.addEventListener("DOMContentLoaded", function () {
  var dialog = document.getElementById("set-dialog");
  if (dialog && dialog.dataset.open) {
    htmx.ajax("GET", "/rules/sets/" + encodeURIComponent(dialog.dataset.open), "#set-dialog-body");
  }
});

onClick(".update-site", function (btn) {
  htmx.ajax("GET", "/sites/" + encodeURIComponent(btn.dataset.site) + "/update", "#site-dialog-body");
});

var shareWait = document.getElementById("share-result");
shareWait = shareWait && shareWait.innerHTML;
function shareStale() {
  var result = document.getElementById("share-result");
  if (result && result.innerHTML !== shareWait) {
    result.innerHTML = shareWait;
  }
}
document.addEventListener("input", function (e) {
  if (e.target.closest && e.target.closest(".share-form")) {
    shareStale();
  }
});

function countTicked(pick) {
  pick.querySelector(".share-ticked").textContent = pick.querySelectorAll('input[type="checkbox"]:checked').length;
}
onClick(".share-pick [data-tick]", function (btn) {
  var pick = btn.closest(".share-pick");
  pick.querySelectorAll('input[type="checkbox"]:not(:disabled)').forEach(function (box) {
    box.checked = btn.dataset.tick === "all";
  });
  countTicked(pick);
  shareStale();
});
document.addEventListener("change", function (e) {
  var pick = e.target.closest && e.target.closest(".share-pick");
  if (pick) {
    countTicked(pick);
    shareStale();
  }
});

onClick(".share-propose", function (btn) {
  var open = function () { window.open(btn.dataset.url, "_blank", "noopener"); };
  if (!btn.dataset.clip) {
    open();
    return;
  }
  var text = btn.parentElement.querySelector(".share-json").value;
  navigator.clipboard.writeText(text).then(function () {
    var flash = btn.parentElement.querySelector(".copy-flash");
    if (flash) flash.hidden = false;
    open();
  }, open);
});
