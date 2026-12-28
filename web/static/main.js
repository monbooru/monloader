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

document.addEventListener("keydown", function (e) {
  var box = document.querySelector(".content-scroll");
  var el = document.activeElement;
  if (!box || e.defaultPrevented || e.ctrlKey || e.altKey || e.metaKey || (el && el !== document.body) || document.querySelector("dialog[open]")) {
    return;
  }
  var page = box.clientHeight * 0.9;
  var by = { PageDown: page, PageUp: -page, ArrowDown: 40, ArrowUp: -40, " ": e.shiftKey ? -page : page }[e.key];
  if (e.key === "Home" || e.key === "End") {
    box.scrollTop = e.key === "Home" ? 0 : box.scrollHeight;
  } else if (by) {
    box.scrollBy(0, by);
  } else {
    return;
  }
  e.preventDefault();
});

// The Rules page: one row per rule, its fields following its action.
(function () {
  if (!document.getElementById("rules-rows")) {
    return;
  }
  var rows, holder, form, pick, pop, find, finder, saved, said, sent, helped, moved;
  var finding = "";
  var touched = false;
  function skipRow(row) {
    return row.classList.contains("ur-comment") || row.querySelector('[name="r_action"]').value === "skip";
  }
  function taggerOf(site) {
    return site.indexOf("tagger:") === 0 ? site.slice(7) : "";
  }
  function rulesText(n) {
    return n + " rule" + (n === 1 ? "" : "s");
  }
  function filter() {
    var site = holder.value;
    var own = 0;
    var global = 0;
    var off = 0;
    var all = 0;
    finding = finder.value;
    var q = finding.trim().toLowerCase();
    rows.querySelectorAll(".ur").forEach(function (row) {
      var keep = !site || row.dataset.site === site || row.dataset.shown === "1" || (!row.dataset.site && !taggerOf(site) && !(site === "ptr" && skipRow(row)));
      var counted = !row.classList.contains("ur-comment") && !row.classList.contains("gone");
      if (keep && counted) {
        all++;
      }
      keep = keep && (q === "" || fields(row, ["r_match", "r_target"]).join("\n").toLowerCase().indexOf(q) >= 0);
      row.hidden = !keep;
      if (keep && counted) {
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
    var held = {};
    rows.querySelectorAll(".ur:not([hidden]):not(.ur-comment):not(.gone)").forEach(function (row) {
      var group = row.querySelector('[name="r_group"]').value;
      held[group] = (held[group] || 0) + 1;
    });
    rows.querySelectorAll(".ug").forEach(function (block) {
      block.querySelector(".ug-count").textContent = rulesText(held[block.dataset.group] || 0);
      if (block.classList.contains("ug-none")) {
        block.querySelector(".ug-h").hidden = named.length === 0;
      } else {
        block.hidden = (q !== "" || (site !== "" && block.dataset.group[0] !== "+")) && !block.querySelector(".ur:not([hidden])");
      }
    });
    var text = rulesText(own + global);
    var sets = document.querySelectorAll("#rule-sets .rl-set").length;
    var toSets = document.getElementById("rules-to-sets");
    toSets.hidden = sets === 0;
    toSets.textContent = sets + (sets === 1 ? " set" : " sets") + " ↓";
    document.getElementById("rules-order").hidden = sets === 0;
    if (q) {
      text = own + global + off + " of " + rulesText(all);
    } else if (taggerOf(site)) {
      text = rulesText(own + global) + " for tagger " + taggerOf(site);
    } else if (site) {
      var opt = document.querySelector('#rules-for-pop .rl-opt[data-site="' + CSS.escape(site) + '"]');
      var sets = opt && opt.dataset.sets ? Number(opt.dataset.sets) : 0;
      text = rulesText(own) + " for " + site + ", " + global + " for all sites" + (sets ? " · " + sets + " in sets" : "");
    }
    if (off && !q) {
      text += " · " + off + " more off";
    }
    document.getElementById("rules-count").textContent = text;
    document.querySelector('#rules-box input[name="site"]').value = site;
    form.querySelector('input[name="site"]').value = site;
    review();
  }
  function blank(row) {
    if (row.classList.contains("ur-comment")) {
      return false;
    }
    var typed = fields(row, ["r_action", "r_match", "r_target"]);
    return typed[1] === "" && (typed[0] !== "rename" || typed[2] === "");
  }
  function rowKey(row) {
    return JSON.stringify(fields(row, ["r_action", "r_match", "r_target", "r_site", "r_group"]));
  }
  function savedKeys(text) {
    var left = {};
    JSON.parse(text).r.forEach(function (r) {
      var key = JSON.stringify([r[0], r[1], r[2], r[3], r[5]]);
      left[key] = (left[key] || 0) + 1;
    });
    return left;
  }
  function touch() {
    touched = true;
    form.querySelectorAll(".ur.fresh").forEach(function (row) {
      row.classList.remove("fresh");
    });
  }
  // What Save would change: rows typed, changed or struck, and groups. A row
  // is compared by what it says, not by its place, since a save sorts them.
  function review() {
    var left = savedKeys(saved);
    var added = 0;
    form.querySelectorAll(".ur").forEach(function (row) {
      var gone = row.classList.contains("gone");
      var key = rowKey(row);
      var same = !gone && left[key] > 0;
      if (same) {
        left[key]--;
      }
      var changed = !same && !gone && !blank(row);
      row.classList.toggle("changed", changed);
      if (changed) {
        added++;
      }
    });
    var n = Math.max(added, Object.keys(left).reduce(function (sum, key) { return sum + left[key]; }, 0));
    var was = {};
    JSON.parse(saved).g.forEach(function (g) {
      was[g[0]] = g;
    });
    form.querySelectorAll(".ug:not(.ug-none)").forEach(function (block) {
      var g = fields(block, ["g_key", "g_name", "g_desc", "g_off"]);
      var old = was[g[0]];
      delete was[g[0]];
      var untouched = !old && g[1] === "" && g[2] === "" && !Array.prototype.some.call(form.querySelectorAll('.ur:not(.gone) [name="r_group"]'), function (field) {
        return field.value === g[0];
      });
      if (old ? JSON.stringify(old) !== JSON.stringify(g) : !untouched) {
        n++;
      }
      var waits = old ? old[3] !== g[3] : g[3] !== "";
      var note = block.querySelector(".ug-offnote");
      note.hidden = g[3] === "" && !waits;
      note.textContent = waits ? (g[3] ? "off once saved" : "on once saved") : "off: saved, not applied";
    });
    n += Object.keys(was).length;
    form.querySelector(".ur-foot").classList.toggle("dirty", n > 0);
    if (touched) {
      said.className = "ur-state" + (n ? " warn" : "");
      said.textContent = n ? n + (n === 1 ? " change" : " changes") + " not saved" : "";
    }
    form.querySelectorAll("[data-wait]").forEach(function (link) {
      link.classList.toggle("wait", n > 0);
      link.textContent = n > 0 ? link.dataset.wait : link.dataset.label;
    });
    return n;
  }
  function strike(row, btn, on) {
    row.classList.toggle("gone", on);
    row.querySelectorAll("input, select").forEach(function (field) {
      field.disabled = on;
    });
    btn.className = on ? "btn-link-accent ur-undo" : "rm ur-del";
    btn.textContent = on ? "[undo]" : "[x]";
    btn.title = on ? "Keep it" : row.classList.contains("ur-comment") ? "Remove this line" : "Remove this rule";
    nameRow(row);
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
        next.setAttribute("autocapitalize", "off");
        next.setAttribute("autocorrect", "off");
        next.spellcheck = false;
        next.value = row.dataset.tag || "";
      }
      match.replaceWith(next);
      match = next;
    }
    if (!category) {
      match.placeholder = action.value === "skip" ? "tags" : "tag";
    }
    row.querySelector('[name="r_target"]').type = action.value === "rename" ? "text" : "hidden";
    row.classList.toggle("nt", action.value !== "rename");
    action.className = action.value === "skip" ? "a-skip" : action.value === "rename" ? "" : "a-drop";
    nameRow(row);
  }
  function addRow(tag, site, block) {
    touch();
    finder.value = "";
    var row = document.getElementById("rules-new").content.firstElementChild.cloneNode(true);
    place(row, block || rows.querySelector(".ug-none"));
    var s = site || (taggerOf(holder.value) ? "" : holder.value);
    row.querySelector('select[name="r_site"]').value = s;
    row.dataset.site = s;
    if (taggerOf(holder.value)) {
      row.dataset.shown = "1";
    }
    var match = row.querySelector('[name="r_match"]');
    match.value = tag || "";
    nameRow(row);
    (tag ? row.querySelector('select[name="r_action"]') : match).focus();
    filter();
  }
  function place(row, block) {
    block.insertBefore(row, block.querySelector(":scope > .ug-add"));
    row.querySelector('[name="r_group"]').value = block.dataset.group;
    groupChoices();
  }
  function groupName(block) {
    return block.querySelector('[name="g_name"]').value || "new group";
  }
  // Every row's Group select offers the groups as they are named now.
  function groupChoices() {
    var named = rows.querySelectorAll(".ug:not(.ug-none)");
    rows.classList.toggle("grouped", named.length > 0);
    rows.querySelectorAll(".ur-g, .ur-grp select").forEach(function (choice) {
      choice.replaceChildren();
      named.forEach(function (block) {
        choice.add(new Option(groupName(block), block.dataset.group));
      });
      choice.add(new Option("no group", ""));
      choice.add(new Option("a new group", "+new"));
      choice.value = choice.closest(".ur").querySelector('[name="r_group"]').value;
    });
  }
  function nameGroup(block) {
    var name = block.querySelector('[name="g_name"]').value;
    [block.querySelector(".ug-name"), block.querySelector(".ug-to")].forEach(function (el) {
      el.textContent = name || "new group";
      el.classList.toggle("ug-unnamed", name === "");
    });
    var phrase = name ? "group " + name : "new group";
    block.setAttribute("aria-label", name ? "Group " + name : "New group");
    [[".ug-on", "Apply "], ["a.ug-share", "Share "], [".ug-edit", "Edit "], [".ug-del", "Remove "]].forEach(function (pair) {
      var el = block.querySelector(pair[0]);
      if (el) {
        el.setAttribute("aria-label", pair[1] + phrase);
      }
    });
  }
  function nameRow(row) {
    var match = row.querySelector('[name="r_match"]');
    var del = row.querySelector(".ur-del, .ur-undo");
    if (row.classList.contains("ur-comment")) {
      return;
    }
    row.setAttribute("aria-label", match.value ? "Rule " + match.value : "New rule");
    del.setAttribute("aria-label", (row.classList.contains("gone") ? "Keep " : "Remove ") + (match.value ? "rule " + match.value : "new rule"));
  }
  var groupSeq = 0;
  function newGroup() {
    touch();
    var block = document.createElement("div");
    block.className = "ug";
    block.setAttribute("role", "group");
    do {
      block.dataset.group = "+" + (++groupSeq);
    } while (rows.querySelector('.ug[data-group="' + block.dataset.group + '"]'));
    block.appendChild(document.getElementById("rules-group-new").content.cloneNode(true));
    block.querySelector('[name="g_key"]').value = block.dataset.group;
    var add = document.createElement("button");
    add.type = "button";
    add.className = "btn-link-accent ug-add";
    add.append("[+ add rule to ", Object.assign(document.createElement("span"), { className: "ug-to" }), "]");
    block.appendChild(add);
    rows.insertBefore(block, rows.querySelector(".ug-none"));
    block.querySelector(".ug-fields").dataset.was = '["",""]';
    nameGroup(block);
    groupChoices();
    block.querySelector('[name="g_name"]').focus();
    filter();
    return block;
  }
  // The help is for the row last focused. On a desktop it shows in the last
  // line, so no row grows; on a phone it shows under the row, with the Group
  // select the row has no column for.
  function showHint(row) {
    helped = row;
    var old = rows.querySelector(".ur > .ur-hint");
    if (old) {
      old.remove();
    }
    var help = document.getElementById("rules-help");
    help.replaceChildren();
    var action = row.querySelector('[name="r_action"]').value;
    var hint = document.getElementById("rules-hints").content.querySelector('[data-action="' + action + '"]');
    if (!hint) {
      return;
    }
    hint = hint.cloneNode(true);
    var there = hint.querySelector("a");
    if (there) {
      var link = row.querySelector("a.ro-m");
      if (link) {
        there.href = link.href;
      } else {
        there.remove();
      }
    }
    if (!window.matchMedia("(max-width: 840px)").matches) {
      help.append.apply(help, Array.prototype.slice.call(hint.childNodes));
      return;
    }
    var label = document.createElement("label");
    label.className = "ur-grp";
    label.append("Group ", document.createElement("select"));
    hint.append(label);
    row.appendChild(hint);
    groupChoices();
  }
  function bindRows() {
    rows.addEventListener("focusin", function (e) {
      var row = e.target.closest(".ur");
      if (row && row !== helped && !row.classList.contains("ur-comment") && !e.target.closest(".ur-del, .ur-undo")) {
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
        row.dataset.shown = "1";
        filter();
      } else if (e.target.closest(".ur-grp")) {
        var to = e.target.value;
        place(row, to === "+new" ? newGroup() : rows.querySelector('.ug[data-group="' + CSS.escape(to) + '"]'));
        filter();
        if (to !== "+new") {
          showHint(row);
          row.querySelector(".ur-grp select").focus();
        }
      } else if (e.target.classList.contains("ur-g")) {
        row.querySelector('[name="r_group"]').value = e.target.value === "+new" ? newGroup().dataset.group : e.target.value;
        groupChoices();
        filter();
      }
    });
    rows.addEventListener("input", function (e) {
      if (e.target.name === "r_match") {
        nameRow(e.target.closest(".ur"));
      } else if (e.target.name === "g_name") {
        nameGroup(e.target.closest(".ug"));
        groupChoices();
      } else if (e.target.name === "g_desc") {
        e.target.closest(".ug").querySelector(".ug-desc").textContent = e.target.value;
      }
    });
    rows.addEventListener("click", function (e) {
      var block = e.target.closest(".ug");
      var del = e.target.closest(".ur-del, .ur-undo");
      if (e.target.closest(".wait")) {
        e.preventDefault();
      } else if (del) {
        var row = del.closest(".ur");
        touch();
        if (blank(row) && !row.classList.contains("gone")) {
          var next = row.nextElementSibling;
          row.remove();
          (next && next.matches(".ur") ? next.querySelector('[name="r_match"]') : next || document.getElementById("rules-add")).focus();
          if (helped === row) {
            helped = null;
            document.getElementById("rules-help").replaceChildren();
          }
        } else {
          strike(row, del, !row.classList.contains("gone"));
        }
        filter();
      } else if (e.target.closest(".ug-add")) {
        addRow("", "", block);
      } else if (e.target.closest(".ug-on")) {
        touch();
        var on = block.classList.toggle("ug-off");
        on = !on;
        block.querySelector('[name="g_off"]').value = on ? "" : "1";
        e.target.textContent = on ? "on" : "off";
        e.target.classList.toggle("ok", on);
        e.target.setAttribute("aria-pressed", String(on));
        e.target.title = "Switch this group " + (on ? "off" : "on") + ". Applies when you save.";
        filter();
      } else if (e.target.closest(".ug-edit")) {
        var line = block.querySelector(".ug-fields");
        line.hidden = !line.hidden;
        e.target.setAttribute("aria-expanded", String(!line.hidden));
        if (!line.hidden) {
          line.dataset.was = JSON.stringify(fields(block, ["g_name", "g_desc"]));
          line.querySelector("input").focus();
        }
      } else if (e.target.closest(".ug-del")) {
        var name = block.querySelector('[name="g_name"]').value;
        var note = block.classList.contains("ug-off") ? "Its rules stay, out of any group, and apply once saved." : "Its rules stay, out of any group.";
        showConfirm("Remove the group " + (name || "with no name") + "?", function () {
          touch();
          block.querySelectorAll(".ur").forEach(function (row) {
            place(row, rows.querySelector(".ug-none"));
          });
          rows.querySelectorAll('.ur [name="r_group"]').forEach(function (field) {
            if (field.value === block.dataset.group) {
              field.value = "";
            }
          });
          block.remove();
          groupChoices();
          filter();
          document.getElementById("rules-add").focus();
        }, undefined, "Remove", null, false, note);
      }
    });
    rows.addEventListener("paste", function (e) {
      var row = e.target.closest(".ur");
      var lines = e.clipboardData.getData("text").split(/\r?\n/).map(function (line) { return line.trim(); }).filter(Boolean);
      if (!row || e.target.name !== "r_match" || e.target.tagName !== "INPUT" || lines.length < 2) {
        return;
      }
      e.preventDefault();
      touch();
      e.target.setRangeText(lines[0], e.target.selectionStart, e.target.selectionEnd, "end");
      var from = fields(row, ["r_action", "r_site", "r_group"]);
      lines.slice(1).forEach(function (line) {
        var next = document.getElementById("rules-new").content.firstElementChild.cloneNode(true);
        row.after(next);
        row = next;
        row.querySelector('select[name="r_action"]').value = from[0];
        setAction(row);
        row.querySelector('select[name="r_site"]').value = from[1];
        row.dataset.site = from[1];
        row.dataset.shown = "1";
        row.querySelector('[name="r_group"]').value = from[2];
        row.querySelector('[name="r_match"]').value = line;
        nameRow(row);
      });
      groupChoices();
      filter();
    });
    finder.addEventListener("input", filter);
    finder.addEventListener("keydown", function (e) {
      if (e.key === "Escape" && finder.value !== "") {
        e.preventDefault();
        e.stopPropagation();
        finder.value = "";
        filter();
      }
    });
    rows.addEventListener("keydown", function (e) {
      var line = e.target.closest(".ug-fields");
      if (line && e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation();
        var block = line.closest(".ug");
        if (line.dataset.was) {
          var was = JSON.parse(line.dataset.was);
          block.querySelector('[name="g_name"]').value = was[0];
          block.querySelector('[name="g_desc"]').value = was[1];
          block.querySelector(".ug-desc").textContent = was[1];
        }
        nameGroup(block);
        groupChoices();
        line.hidden = true;
        var edit = block.querySelector(".ug-edit");
        edit.setAttribute("aria-expanded", "false");
        edit.focus();
        touch();
        filter();
        return;
      }
      var row = e.target.closest(".ur");
      if (!row || e.target.tagName !== "INPUT" || e.isComposing) {
        return;
      }
      var rename = row.querySelector('select[name="r_action"]').value === "rename";
      var target = row.querySelector('[name="r_target"]');
      if (e.key === "Enter" && e.target.name === "r_match") {
        if (e.target.value.trim() === "") {
          e.preventDefault();
        } else if (rename && target.value.trim() === "") {
          e.preventDefault();
          target.focus();
        }
      } else if (e.key === "Tab" && rename && !e.ctrlKey && !e.altKey && !e.metaKey) {
        if (!e.shiftKey && e.target.name === "r_match") {
          e.preventDefault();
          target.focus();
        } else if (e.shiftKey && e.target.name === "r_target") {
          e.preventDefault();
          row.querySelector('select[name="r_action"]').focus();
        }
      }
    });
    form.addEventListener("input", function () {
      touch();
      review();
    });
    form.addEventListener("change", function () {
      touch();
      review();
    });
    form.addEventListener("click", function (e) {
      if (e.target.closest("a.wait")) {
        e.preventDefault();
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
    } else if (e.target.closest("[data-try-site]")) {
      choose(e.target.closest("[data-try-site]").dataset.trySite, true);
      document.getElementById("rules-q").focus({ preventScroll: true });
      htmx.trigger("#rules-box", "submit");
    } else if (e.target.closest("#rules-to-try")) {
      e.preventDefault();
      document.getElementById("trace").scrollIntoView();
      document.getElementById("rules-q").focus({ preventScroll: true });
    }
  });

  document.getElementById("rules-answer").addEventListener("htmx:afterSwap", function (e) {
    if (e.target.id === "rules-answer" && e.target.firstElementChild && review() > 0) {
      var note = document.createElement("p");
      note.className = "field-hint o-warn rules-unsaved";
      note.textContent = "Reads your saved rules: the rows you changed are not saved yet.";
      e.target.appendChild(note);
    }
  });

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
      var cur = o.dataset.site === holder.value;
      o.classList.toggle("cur", cur);
      o.tabIndex = -1;
      if (cur) {
        o.setAttribute("aria-current", "true");
      } else {
        o.removeAttribute("aria-current");
      }
    });
    var stop = visible();
    (stop.filter(function (o) { return o.classList.contains("cur"); })[0] || stop[0] || find).tabIndex = 0;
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
  function choose(site, stay) {
    holder.value = site;
    rows.querySelectorAll(".ur[data-shown]").forEach(function (row) {
      delete row.dataset.shown;
    });
    pick.querySelector(".rl-pick-name").textContent = taggerOf(site) ? "tagger " + taggerOf(site) : site || "every site";
    var url = new URL(location.href);
    if (site) {
      url.searchParams.set("site", site);
    } else {
      url.searchParams.delete("site");
    }
    history.replaceState(null, "", url);
    filter();
    close(!stay);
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
      if (!matchMedia("(pointer: coarse)").matches) {
        find.focus();
      }
    });
    find.addEventListener("input", narrow);
    pop.addEventListener("focusin", function (e) {
      if (e.target.classList.contains("rl-opt")) {
        opts().forEach(function (o) {
          o.tabIndex = o === e.target ? 0 : -1;
        });
      }
    });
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
  function focused() {
    var el = document.activeElement;
    var row = el && el.closest ? el.closest("#rules .ur") : null;
    if (row) {
      return { row: JSON.stringify(fields(row, ["r_action", "r_match", "r_target", "r_site"])), name: el.name || "" };
    }
    return el && el.form === form && el.type === "submit" ? { save: true } : null;
  }
  function inView(el) {
    var box = document.querySelector(".content-scroll").getBoundingClientRect();
    var foot = form.querySelector(".ur-foot").getBoundingClientRect();
    var at = el.getBoundingClientRect();
    return at.top >= box.top && at.bottom <= Math.min(box.bottom, foot.top);
  }
  function show(el) {
    if (!inView(el)) {
      el.scrollIntoView({ block: "center" });
    }
  }
  // After a save's answer: the refused row, or the rows the save changed and
  // the field that had the focus, brought back into view.
  function landed() {
    var was = sent;
    sent = null;
    var named = rows.querySelector(".ug-fields .ur-why");
    var bad = rows.querySelector(".ur.bad");
    if ((named || bad) && (named || bad).closest("[hidden]")) {
      finder.value = "";
      filter();
    }
    if (named) {
      show(named.parentElement);
      named.parentElement.querySelector('[name="g_name"]').focus({ preventScroll: true });
      return;
    }
    if (bad) {
      var target = bad.querySelector('input[name="r_target"][type="text"]');
      var match = bad.querySelector('[name="r_match"]:not([type="hidden"])');
      show(bad);
      (target && target.value === "" && match.value !== "" ? target : match || bad.querySelector(".ur-del")).focus({ preventScroll: true });
      return;
    }
    if (!was || !said.classList.contains("ok")) {
      return;
    }
    var left = savedKeys(was.saved);
    var fresh = [];
    var back = null;
    rows.querySelectorAll(".ur").forEach(function (row) {
      var key = rowKey(row);
      if (left[key] > 0) {
        left[key]--;
      } else {
        row.classList.add("fresh");
        if (!row.hidden) {
          fresh.push(row);
        }
      }
      if (!back && was.focus && was.focus.row === JSON.stringify(fields(row, ["r_action", "r_match", "r_target", "r_site"]))) {
        back = row;
      }
    });
    if (was.focus && was.focus.save) {
      form.querySelector('button[type="submit"]').focus({ preventScroll: true });
    } else if (was.focus && (back || fresh[0])) {
      var row = back || fresh[0];
      show(row);
      (row.querySelector('[name="' + was.focus.name + '"]:not([type="hidden"])') || row.querySelector('[name="r_match"]:not([type="hidden"])') || row.querySelector(".ur-g") || row).focus({ preventScroll: true });
    }
    if (fresh.length && !fresh.some(inView)) {
      show(fresh[0]);
    }
  }
  function setUp() {
    rows = document.getElementById("rules-rows");
    holder = document.getElementById("rules-for");
    form = document.getElementById("rules");
    pick = document.getElementById("rules-for-pick");
    pop = document.getElementById("rules-for-pop");
    find = pop.querySelector('input[type="search"]');
    said = document.getElementById("rules-state");
    finder = document.getElementById("rules-find");
    finder.value = finding;
    touched = false;
    helped = null;
    saved = form.dataset.saved ? JSON.stringify(JSON.parse(form.dataset.saved)) : state();
    bindRows();
    bindPick();
    groupChoices();
    filter();
  }
  setUp();
  landed();
  function setNames() {
    return Array.prototype.slice.call(document.querySelectorAll("#rule-sets .set-open"));
  }
  document.body.addEventListener("htmx:beforeRequest", function (e) {
    var act = /^\/rules\/(?:sets|defaults)\/([^/]+)\/(add|update|remove|dismiss)$/.exec(e.detail.requestConfig.path);
    e.detail.requestConfig.acted = act && { set: act[1], at: setNames().findIndex(function (name) { return name.dataset.set === act[1]; }) };
    if (e.target === form) {
      sent = { saved: saved, focus: focused() };
      document.getElementById("your-rules").inert = true;
      said.className = "ur-state";
      said.textContent = "Saving...";
    } else if (e.target.closest("#rule-sets")) {
      moved = /^set-(up|down)-(.+)$/.exec(document.activeElement.id);
    }
  });
  document.body.addEventListener("htmx:afterRequest", function (e) {
    if (e.target === form && !e.detail.successful) {
      document.getElementById("your-rules").inert = false;
      touched = true;
      review();
    }
  });
  document.body.addEventListener("htmx:afterSettle", function (e) {
    if (e.target.id === "your-rules") {
      setUp();
      landed();
    } else if (e.target.closest("#rule-sets, #set-dialog")) {
      filter();
      if (moved && !document.getElementById(moved[0])) {
        var arrow = document.getElementById("set-" + (moved[1] === "up" ? "down" : "up") + "-" + moved[2]);
        var line = document.getElementById("set-" + moved[2]);
        if (arrow || line) {
          (arrow || line.querySelector(".set-open")).focus();
        }
      }
      moved = null;
      var acted = e.detail.requestConfig.acted;
      if (acted && document.activeElement === document.body) {
        var names = setNames();
        var same = names.filter(function (name) { return name.dataset.set === acted.set; })[0];
        (same || names[Math.min(acted.at, names.length - 1)] || document.getElementById("rules-add")).focus();
      }
    }
  });
  window.addEventListener("beforeunload", function (e) {
    if (review() > 0) {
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

var shareFromKeyed = false;
var shareFromWaits = false;
function shareFrom(select) {
  if (select.value !== select.form.elements.group.value) {
    location.assign("/rules/share" + (select.value ? "?group=" + encodeURIComponent(select.value) : ""));
  }
}
document.addEventListener("pointerdown", function () { shareFromKeyed = false; }, true);
document.addEventListener("keydown", function (e) {
  if (e.target.id !== "share-from") return;
  shareFromKeyed = e.key !== "Enter" && e.key !== " " && !e.altKey;
  if (e.key === "Enter") {
    shareFromWaits = false;
    shareFrom(e.target);
  }
});
document.addEventListener("change", function (e) {
  if (e.target.id !== "share-from") return;
  shareFromWaits = shareFromKeyed;
  if (!shareFromKeyed) {
    shareFrom(e.target);
  }
});
document.addEventListener("focusout", function (e) {
  if (e.target.id === "share-from" && shareFromWaits) {
    shareFromWaits = false;
    shareFrom(e.target);
  }
});

var setFind = "";
var setWanted = null;
function openSet(name, rule) {
  setFind = "";
  setWanted = rule;
  htmx.ajax("GET", "/rules/sets/" + encodeURIComponent(name), "#set-dialog-body");
}
onClick(".set-open", function (link, e) {
  e.preventDefault();
  openSet(link.dataset.set, link.dataset.key === undefined ? null : link.dataset);
});

function filterSet() {
  var dialog = document.getElementById("set-dialog");
  var q = dialog.querySelector(".set-find").value.trim().toLowerCase();
  var shown = 0;
  dialog.querySelectorAll(".set-rules").forEach(function (table) {
    var here = 0;
    table.querySelectorAll("tr[data-key]").forEach(function (row) {
      var out = q !== "" && (row.dataset.key + "\n" + row.cells[2].title).toLowerCase().indexOf(q) < 0;
      row.classList.toggle("set-out", out);
      if (!out) here++;
    });
    table.hidden = here === 0;
    if (table.previousElementSibling.matches("h4")) {
      table.previousElementSibling.hidden = here === 0;
    }
    shown += here;
  });
  var count = dialog.querySelector(".set-count");
  var n = Number(count.dataset.n);
  count.textContent = (q === "" ? "" : shown + " of ") + n + (n === 1 ? " rule" : " rules");
}
document.addEventListener("input", function (e) {
  if (e.target.matches(".set-find")) {
    setFind = e.target.value;
    filterSet();
  }
});

function sameSetRule(row, rule) {
  var tag = function (kind) { return kind === "drop" ? "rename" : kind; };
  return row.dataset.site === rule.site && row.dataset.key === rule.key && tag(row.dataset.kind) === tag(rule.kind);
}
document.body.addEventListener("htmx:afterSwap", function (e) {
  if (e.target.id === "rules-answer") {
    e.target.scrollIntoView({ block: "nearest" });
    return;
  }
  if (e.target.id !== "set-dialog-body") {
    return;
  }
  e.target.querySelector(".set-find").value = setFind;
  filterSet();
  var line = e.detail.requestConfig.elt.closest("tr.set-ed");
  if (line) {
    var edit = document.getElementById(line.previousElementSibling.querySelector(".set-edit").id);
    var own = edit.closest("tr");
    if (own.matches(".set-out")) {
      edit = e.target.querySelector(".set-find");
    } else if (!own.nextElementSibling.hidden) {
      edit = own.nextElementSibling.querySelector("input[name=rename]");
    }
    edit.focus({ preventScroll: true });
  }
  var rule = setWanted;
  setWanted = null;
  var row = rule && Array.prototype.find.call(e.target.querySelectorAll("tr[data-key]"), function (r) {
    return sameSetRule(r, rule);
  });
  if (row) {
    row.scrollIntoView({ block: "center" });
    row.classList.add("set-mark");
    setTimeout(function () { row.classList.remove("set-mark"); }, 2000);
  }
});

function closeSetLine(line) {
  var form = line.querySelector("form");
  form.reset();
  form.elements.rename.hidden = form.elements.do.value === "drop";
  line.hidden = true;
  var edit = line.previousElementSibling.querySelector(".set-edit");
  edit.setAttribute("aria-expanded", "false");
  return edit;
}
onClick(".set-edit", function (btn) {
  var line = btn.closest("tr").nextElementSibling;
  btn.closest("dialog").querySelectorAll("tr.set-ed:not([hidden])").forEach(function (open) {
    if (open !== line) {
      closeSetLine(open);
    }
  });
  line.hidden = !line.hidden;
  btn.setAttribute("aria-expanded", String(!line.hidden));
  if (!line.hidden) {
    line.querySelector("select").focus();
  }
});
onClick(".set-cancel", function (btn) {
  closeSetLine(btn.closest("tr")).focus();
});
document.addEventListener("change", function (e) {
  if (e.target.matches(".set-edl select")) {
    e.target.form.elements.rename.hidden = e.target.value === "drop";
  }
});

// ?set=X opens X's dialog.
document.addEventListener("DOMContentLoaded", function () {
  var dialog = document.getElementById("set-dialog");
  if (!dialog) {
    return;
  }
  dialog.addEventListener("keydown", function (e) {
    if (e.key !== "Escape") {
      return;
    }
    var line = e.target.closest("tr.set-ed");
    if (!line && !(e.target.matches(".set-find") && e.target.value !== "")) {
      return;
    }
    e.preventDefault();
    e.stopPropagation();
    if (line) {
      closeSetLine(line).focus();
    } else {
      e.target.value = "";
      setFind = "";
      filterSet();
    }
  });
  if (dialog.dataset.open) {
    openSet(dialog.dataset.open, null);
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
document.body.addEventListener("htmx:afterSwap", function (e) {
  if (e.target.id === "share-result") {
    e.target.scrollIntoView({ block: "nearest" });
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
