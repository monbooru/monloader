function getCSRFToken() {
  var meta = document.querySelector('meta[name="csrf-token"]');
  return meta ? meta.content : '';
}

document.body.addEventListener('htmx:configRequest', function(e) {
  e.detail.headers['X-CSRF-Token'] = getCSRFToken();
});

function escapeHTML(s) {
  var d = document.createElement('div');
  d.textContent = s;
  return d.innerHTML;
}

// textContent, so a name in the text cannot inject markup.
function setFlashText(slot, kind, text) {
  if (!slot) return;
  var d = document.createElement('div');
  d.className = 'flash flash-' + kind;
  d.textContent = text;
  slot.textContent = '';
  slot.appendChild(d);
}

function handleSuggestKey(e, dropdownId) {
  var dd = document.getElementById(dropdownId);
  if (!dd) return;
  var items = Array.from(dd.querySelectorAll('.suggest-item'));
  var focused = dd.querySelector('.suggest-item.kbd-focused');
  var idx = focused ? items.indexOf(focused) : -1;
  if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
    e.preventDefault();
    items.forEach(function(i){ i.classList.remove('kbd-focused'); });
    idx = e.key === 'ArrowDown' ? Math.min(idx + 1, items.length - 1) : Math.max(idx - 1, 0);
    if (idx >= 0) {
      items[idx].classList.add('kbd-focused');
      items[idx].scrollIntoView({ block: 'nearest' });
    }
  } else if (e.key === 'Enter' && focused) {
    e.preventDefault();
    focused.click();
  } else if (e.key === 'Escape') {
    // An open list takes this Escape, so a dialog around the input stays open.
    if (dd.childElementCount > 0) e.preventDefault();
    dd.innerHTML = '';
  }
}

function clearSlots() {
  for (var i = 0; i < arguments.length; i++) {
    var el = document.getElementById(arguments[i]);
    if (el) el.innerHTML = '';
  }
}

// The suggestion lists, by dropdown id; each app adds its own. input is the
// field the list answers. blurOnSubmit: after Enter the arrow keys drive the
// page, not the input. clearOnEmpty: drop a swap landing on an input emptied
// by an add, which keeps focus.
var suggestPairs = {};

function suggestDropdownOf(inputId) {
  for (var ddId in suggestPairs) {
    if (suggestPairs[ddId].input === inputId) return ddId;
  }
  return '';
}

function clearSuggestFresh(e) {
  e.currentTarget.classList.remove('suggest-fresh');
}

// Resolved per event and delegated to document: some inputs live in
// re-rendered fragments, where listeners on the first nodes would be
// orphaned.
document.addEventListener('click', function(e) {
  for (var ddId in suggestPairs) {
    var dd = document.getElementById(ddId);
    if (dd && !dd.contains(e.target) && e.target.id !== suggestPairs[ddId].input) {
      dd.innerHTML = '';
    }
  }
});

document.addEventListener('submit', function(e) {
  for (var ddId in suggestPairs) {
    var input = document.getElementById(suggestPairs[ddId].input);
    if (!input || e.target !== input.form) continue;
    clearSlots(ddId);
    if (suggestPairs[ddId].blurOnSubmit) input.blur();
  }
});

// A late response can land after a submit or a focus move, so it is dropped
// unless the input still has focus. suggest-fresh holds off :hover until the
// mouse moves, or the item under a still cursor looks picked.
document.addEventListener('htmx:afterSwap', function(e) {
  var pair = suggestPairs[e.target.id];
  if (!pair) return;
  var input = document.getElementById(pair.input);
  if (document.activeElement !== input || (pair.clearOnEmpty && input.value === '')) { e.target.innerHTML = ''; return; }
  e.target.classList.add('suggest-fresh');
  e.target.addEventListener('mousemove', clearSuggestFresh, {once: true});
});

// Suggest endpoints answer 204 on no match, and htmx swaps nothing on a
// 204, which would leave stale matches showing.
document.addEventListener('htmx:afterRequest', function(e) {
  if (!e.detail || !e.detail.elt) return;
  var ddId = suggestDropdownOf(e.detail.elt.id);
  if (!ddId) return;
  if (e.detail.xhr && e.detail.xhr.status === 204) clearSlots(ddId);
});

function suggestInputOf(btn) {
  var dd = btn.closest('.suggest-dropdown');
  var input = dd && dd.parentElement && dd.parentElement.querySelector('input[type="text"]');
  if (!input) return null;
  dd.innerHTML = '';
  return input;
}

// The word the caret sits in or at the end of; an input keeps its caret
// while a click on a suggestion has the focus.
function wordAtCaret(input) {
  var v = input.value;
  var at = input.selectionStart == null ? v.length : input.selectionStart;
  var start = at, end = at;
  while (start > 0 && !/\s/.test(v[start - 1])) start--;
  while (end < v.length && !/\s/.test(v[end])) end++;
  return {start: start, end: end, word: v.slice(start, end)};
}

// A field of several tags takes the pick in place of the word at the caret.
function applyTagSuggest(btn) {
  var tagName = btn.dataset.tagName;
  if (!tagName) return;
  var input = suggestInputOf(btn);
  if (!input) return;
  if (input.dataset.multiTags) {
    var w = wordAtCaret(input);
    var after = input.value.slice(w.end);
    if (!/^\s/.test(after)) after = ' ' + after;
    input.value = input.value.slice(0, w.start) + tagName + after;
    input.focus();
    var caret = w.start + tagName.length + 1;
    input.setSelectionRange(caret, caret);
    return;
  }
  input.value = tagName;
  input.focus();
}

function writeStash(key, obj) {
  obj.t = Date.now();
  try { sessionStorage.setItem(key, JSON.stringify(obj)); } catch (e) {}
}

function readStash(key, maxAgeMs, take) {
  var raw = null;
  try {
    raw = sessionStorage.getItem(key);
    if (raw && take) sessionStorage.removeItem(key);
  } catch (e) {}
  var stash = null;
  try { stash = JSON.parse(raw); } catch (e) {}
  if (!stash || Date.now() - stash.t > maxAgeMs) return null;
  return stash;
}

function showActionFlash(html, kind) {
  var slot = document.querySelector('[data-action-flash]');
  if (!slot || !html) return;
  var cls = kind === 'err' ? 'flash-err' : 'flash-ok';
  if (/class\s*=\s*"[^"]*flash\b/.test(html)) {
    slot.innerHTML = html;
  } else {
    slot.innerHTML = '<div class="flash ' + cls + '">' + html + '</div>';
  }
  timeActionFlash(slot, kind);
}

function timeActionFlash(slot, kind) {
  var token = String(Date.now()) + Math.random();
  slot.dataset.token = token;
  if (kind === 'err' || /flash-(err|warn)/.test(slot.innerHTML) || slot.querySelector('.flash a')) return;
  setTimeout(function() {
    if (slot.dataset.token === token) slot.innerHTML = '';
  }, 5000);
}

['htmx:afterSwap', 'htmx:oobAfterSwap'].forEach(function(name) {
  document.body.addEventListener(name, function(e) {
    var slot = e.detail && e.detail.target;
    if (slot && slot.matches && slot.matches('[data-action-flash]')) timeActionFlash(slot);
  });
});

function stashActionFlash(html, kind) {
  if (html) writeStash('action_flash', {h: html, k: kind || 'ok'});
}

// Covers an action's own reload, not a later visit after an action that
// never navigated.
var stashStalenessMs = 10000;

document.addEventListener('DOMContentLoaded', function() {
  var footer = document.getElementById('footer');
  if (!footer || !window.ResizeObserver) return;
  new ResizeObserver(function() {
    document.documentElement.style.setProperty('--footer-h', footer.offsetHeight + 'px');
  }).observe(footer);
});

document.addEventListener('DOMContentLoaded', function() {
  if (!document.querySelector('[data-action-flash]')) return;
  var stash = readStash('action_flash', stashStalenessMs, true);
  if (stash && stash.h) showActionFlash(stash.h, stash.k);
});

// Shown and stashed both: the same response may or may not end in a
// redirect or refresh.
document.body.addEventListener('action-flash', function(e) {
  if (!e || !e.detail) return;
  var text = e.detail.text || '';
  var kind = e.detail.kind || 'ok';
  showActionFlash(text, kind);
  stashActionFlash(text, kind);
});

var _chordNode = null;
var _chordLabel = '';
var _chordTimer = null;
var _chordHint = null;
var chordTimeoutMs = 500;

function clearChord() {
  _chordNode = null;
  _chordLabel = '';
  if (_chordTimer) { clearTimeout(_chordTimer); _chordTimer = null; }
  if (_chordHint && _chordHint.parentNode) _chordHint.parentNode.removeChild(_chordHint);
  _chordHint = null;
}

function enterChord(node, label) {
  _chordNode = node;
  _chordLabel = label;
  showChordHint(node, label);
  if (_chordTimer) clearTimeout(_chordTimer);
  _chordTimer = setTimeout(clearChord, chordTimeoutMs);
}

function showChordHint(node, label) {
  if (_chordHint && _chordHint.parentNode) _chordHint.parentNode.removeChild(_chordHint);
  _chordHint = document.createElement('div');
  _chordHint.className = 'chord-leader-hint';
  var keys = Object.keys(node || {}).filter(function(k) {
    var leaf = node[k];
    return !Array.isArray(leaf) || leaf.some(function(sel) { return document.querySelector(sel); });
  });
  var digits = typeof chordDigitTargets === 'function' ? chordDigitTargets(node) : null;
  if (digits) {
    for (var i = 1; i <= digits.length && i <= 9; i++) keys.push(String(i));
  }
  keys.sort();
  _chordHint.textContent = label + ' → ' + keys.join(' / ');
  document.body.appendChild(_chordHint);
}

// Takes the key while a chord is open; chordDigitTargets, when defined,
// numbers a node's buttons. An unknown key returns false so it still does
// its single-key job.
function chordStep(e) {
  if (!_chordNode) return false;
  // A modifier's own keydown comes first: a next key that needs Shift, a
  // digit on AZERTY, must find the chord still open.
  if (/^(Shift|Control|Alt|AltGraph|Meta|CapsLock)$/.test(e.key)) return false;
  var node = _chordNode;
  var label = _chordLabel;
  var next = node[e.key];
  if (next && typeof next === 'object' && !Array.isArray(next)) {
    e.preventDefault();
    enterChord(next, label + ' ' + e.key);
    return true;
  }
  clearChord();
  if (next !== undefined) {
    e.preventDefault();
    if (typeof next === 'string') window.location.href = next;
    else if (Array.isArray(next)) clickFirstSelector(next);
    else next();
    return true;
  }
  var digitTargets = typeof chordDigitTargets === 'function' ? chordDigitTargets(node) : null;
  if (digitTargets && /^[1-9]$/.test(e.key)) {
    var picked = digitTargets[parseInt(e.key, 10) - 1];
    if (picked) { e.preventDefault(); picked.click(); return true; }
  }
  return false;
}

function chordMapFromPage() {
  var map = {};
  document.querySelectorAll('[data-chord]').forEach(function(el) {
    var keys = el.dataset.chord.split(' ');
    var node = map;
    keys.slice(0, -1).forEach(function(k) { node = node[k] = node[k] || {}; });
    node[keys[keys.length - 1]] = function() { el.click(); };
  });
  return map;
}

function clickFirstSelector(selectors) {
  for (var i = 0; i < selectors.length; i++) {
    var el = document.querySelector(selectors[i]);
    if (el) { el.click(); return true; }
  }
  return false;
}

// A row's data-when must be the selector its key's handler looks for;
// activeSurfaces, when defined, names the sections that apply here.
function syncShortcutSheet(dlg) {
  var all = dlg.classList.contains('show-all');
  var active = typeof activeSurfaces === 'function' ? activeSurfaces() : ['anywhere'];
  dlg.querySelectorAll('section[data-surface]').forEach(function(sec) {
    sec.hidden = !all && active.indexOf(sec.dataset.surface) === -1;
  });
  dlg.querySelectorAll('[data-when]').forEach(function(row) {
    row.hidden = !all && !document.querySelector(row.dataset.when);
  });
}

function openShortcutSheet() {
  var dlg = document.getElementById('shortcuts-help');
  if (!dlg) return false;
  dlg.classList.remove('show-all');
  var toggle = document.getElementById('shortcuts-all');
  if (toggle) toggle.textContent = '[all surfaces]';
  syncShortcutSheet(dlg);
  if (!dlg.open) dlg.showModal();
  // showModal scrolls to the first focusable element, which on a short
  // viewport hides the title.
  dlg.scrollTop = 0;
  return true;
}

// An open dialog keeps the page's keys off; ? still closes the sheet.
function keyInDialog(e) {
  if (!document.querySelector('dialog[open]')) return false;
  var dlg = document.getElementById('shortcuts-help');
  if (e.key === '?' && dlg && dlg.open) {
    e.preventDefault();
    dlg.close();
  }
  return true;
}

// The desktop profile's own section takes no digit, so the others keep theirs.
function settingsSectionKey(e) {
  if (!document.getElementById('settings-page') || !/^[0-9]$/.test(e.key)) return false;
  var nth = e.key === '0' ? 9 : parseInt(e.key, 10) - 1;
  var link = document.querySelectorAll('.settings-nav a:not([href="#desktop"])')[nth];
  var sec = link && document.querySelector(link.getAttribute('href'));
  if (!sec) return false;
  e.preventDefault();
  sec.scrollIntoView({ block: 'start' });
  return true;
}

function toggleShortcutSheet(e) {
  var dlg = document.getElementById('shortcuts-help');
  if (!dlg) return false;
  e.preventDefault();
  if (dlg.open) dlg.close();
  else openShortcutSheet();
  return true;
}

document.addEventListener('click', function(e) {
  if (!e.target.closest || !e.target.closest('#shortcuts-all')) return;
  var dlg = document.getElementById('shortcuts-help');
  var all = dlg.classList.toggle('show-all');
  e.target.textContent = all ? '[this page]' : '[all surfaces]';
  syncShortcutSheet(dlg);
});

function showPageNotice(text) {
  const el = document.getElementById('page-notice');
  if (!el) return null;
  el.textContent = text;
  delete el.dataset.session;
  el.hidden = false;
  return el;
}

function loginURL() {
  const el = document.getElementById('page-notice');
  return (el && el.dataset.loginUrl) || '/login';
}

// fetch follows the login redirect a write without a session gets, and
// reports the login page as a success.
function sessionLost(res) {
  return res.status === 401 || (res.redirected && new URL(res.url).pathname === loginURL());
}

function showLoginNotice() {
  const el = showPageNotice('You are logged out: ');
  if (!el) return;
  const a = document.createElement('a');
  a.href = loginURL();
  a.target = '_blank';
  a.textContent = '[log in]';
  el.append(a, ' in another tab, then retry here. This page keeps what you typed.');
  el.dataset.session = '1';
}

document.body.addEventListener('htmx:beforeSwap', function(e) {
  const xhr = e.detail.xhr;
  if (!xhr) return;
  if (xhr.status === 401) {
    showLoginNotice();
    return;
  }
  if (xhr.status === 403) {
    showPageNotice(xhr.responseText);
    return;
  }
  const notice = document.getElementById('page-notice');
  const saved = xhr.status < 400 && e.detail.requestConfig && e.detail.requestConfig.verb !== 'get';
  if (saved && notice && notice.dataset.session) notice.hidden = true;
});

// A GET saves nothing, and a poll fails on every tick of an outage.
document.body.addEventListener('htmx:sendError', function(e) {
  if (e.detail.requestConfig && e.detail.requestConfig.verb === 'get') return;
  [e.detail.target].concat(Array.from(document.querySelectorAll('[data-action-flash]'))).forEach(function(slot) {
    if (slot) slot.querySelectorAll('.flash-ok').forEach(function(f) { f.remove(); });
  });
  showUnansweredNotice();
});

// htmx swaps no error status, so a refused action would say nothing. A
// handler that shows the refusal itself cancels the event.
document.body.addEventListener('htmx:responseError', function(e) {
  const xhr = e.detail.xhr;
  const trigger = e.detail.elt && e.detail.elt.getAttribute && e.detail.elt.getAttribute('hx-trigger');
  if (e.defaultPrevented || !xhr || xhr.status === 401 || xhr.status === 403 || (trigger && trigger.indexOf('every') !== -1)) return;
  const plain = (xhr.getResponseHeader('Content-Type') || '').indexOf('text/plain') === 0;
  const el = showPageNotice((plain && xhr.responseText.trim()) || 'The server refused that (' + xhr.status + ').');
  if (el) el.dataset.session = '1';
});

function showUnansweredNotice() {
  const el = showPageNotice('The server did not answer: nothing was saved.');
  if (el) el.dataset.session = '1';
}

function confirmOpen() {
  var dlg = document.getElementById('confirm-dialog');
  return !!(dlg && dlg.open);
}

// alt is an optional {label, run} third choice beside OK and Cancel.
function showConfirm(message, onOk, danger, okLabel, alt, focusCancel, note) {
  var dlg = document.getElementById('confirm-dialog');
  if (!dlg) { if (window.confirm(message)) onOk(); return; }
  document.getElementById('confirm-dialog-msg').textContent = message || '';
  var plain = note !== undefined;
  var line = document.getElementById('confirm-dialog-danger');
  line.textContent = danger || note || '';
  line.classList.toggle('confirm-dialog-note', plain);
  var okBtn = document.getElementById('confirm-dialog-ok');
  okBtn.classList.toggle('btn-danger', !plain);
  var cancelBtn = document.getElementById('confirm-dialog-cancel');
  var altBtn = document.getElementById('confirm-dialog-alt');
  okBtn.textContent = okLabel || 'OK';
  altBtn.hidden = !alt;
  altBtn.textContent = alt ? alt.label : '';
  var close = function() { dlg.close(); okBtn.onclick = null; cancelBtn.onclick = null; altBtn.onclick = null; };
  okBtn.onclick = function() { close(); onOk(); };
  altBtn.onclick = alt ? function() { close(); alt.run(); } : null;
  cancelBtn.onclick = close;
  dlg.showModal();
  if (focusCancel === undefined ? danger : focusCancel) cancelBtn.focus(); else okBtn.focus();
}

function fieldChanged(el) {
  if (!el.name || el.disabled || el.type === 'hidden' || el.type === 'submit' || el.type === 'button') return false;
  if (el.type === 'checkbox' || el.type === 'radio') return el.checked !== el.defaultChecked;
  if (el.tagName === 'SELECT') {
    var options = Array.from(el.options);
    if (!el.multiple && !options.some(function(o) { return o.defaultSelected; })) return el.selectedIndex > 0;
    return options.some(function(o) { return o.selected !== o.defaultSelected; });
  }
  return 'defaultValue' in el && el.value !== el.defaultValue;
}

function settleFields(form) {
  Array.from(form.elements).forEach(function(el) {
    if (el.type === 'checkbox' || el.type === 'radio') el.defaultChecked = el.checked;
    else if (el.tagName === 'SELECT') Array.from(el.options).forEach(function(o) { o.defaultSelected = o.selected; });
    else if (el.type !== 'hidden' && el.type !== 'file' && 'defaultValue' in el) el.defaultValue = el.value;
  });
}

function unsavedSections(sent) {
  var names = [];
  document.querySelectorAll('.settings-section').forEach(function(section) {
    var changed = Array.from(section.querySelectorAll('form')).some(function(form) {
      return form !== sent && !form.closest('dialog') && Array.from(form.elements).some(fieldChanged);
    });
    var title = section.querySelector('h3');
    if (changed && title) names.push(title.textContent.trim());
  });
  return names;
}

var reloading = null;

document.body.addEventListener('htmx:beforeRequest', function(e) {
  var elt = e.detail && e.detail.elt;
  if (!e.defaultPrevented && elt && elt.dataset && 'reloads' in elt.dataset) reloading = elt;
});

document.body.addEventListener('htmx:afterRequest', function(e) {
  var form = e.detail && e.detail.elt;
  if (!form) return;
  var failed = !e.detail.successful || /flash-err/.test(e.detail.xhr.responseText) || /"kind":"err"/.test(e.detail.xhr.getResponseHeader('HX-Trigger') || '');
  if (failed && form === reloading) reloading = null;
  if (failed || form.tagName !== 'FORM' || !form.closest('.settings-section')) return;
  setTimeout(function() { settleFields(form); }, 0);
});

window.addEventListener('beforeunload', function(e) {
  if (!reloading && document.querySelector('.settings-nav') && unsavedSections().length) e.preventDefault();
});

document.body.addEventListener('htmx:confirm', function(e) {
  if (!e.detail) return;
  var elt = e.detail.elt;
  var ds = elt && elt.dataset ? elt.dataset : {};
  var unsaved = 'reloads' in ds ? unsavedSections(elt) : [];
  if (!e.detail.question && !unsaved.length) return;
  e.preventDefault();
  var lost = unsaved.length ? 'The unsaved changes in ' + unsaved.join(', ') + ' will be lost.' : '';
  if (!e.detail.question) {
    showConfirm('Reload the page?', function() { e.detail.issueRequest(true); }, lost, 'Discard changes');
    return;
  }
  var alt = null;
  if (ds.confirmAlt && ds.confirmAltUrl) {
    // The form's hidden fields carry the origin's identity.
    alt = {label: ds.confirmAlt, run: function() {
      var values = {};
      var form = elt.closest('form');
      if (form) {
        form.querySelectorAll('input[type="hidden"]').forEach(function(i) { values[i.name] = i.value; });
      }
      if (ds.confirmAltValue) {
        values[ds.confirmAltValue.split('=')[0]] = ds.confirmAltValue.split('=')[1];
      }
      // No source element, or htmx inherits the hx-confirm and asks the
      // same question again.
      var target = ds.confirmAltTarget ? document.querySelector(ds.confirmAltTarget) : document.querySelector('[data-action-flash]');
      htmx.ajax('POST', ds.confirmAltUrl, {values: values, target: target});
    }};
  }
  var focusCancel = !!(elt && elt.hasAttribute && elt.hasAttribute('data-confirm-danger'));
  showConfirm(e.detail.question, function() { e.detail.issueRequest(true); }, [ds.confirmDanger, lost].filter(Boolean).join(' '), ds.confirmOk, alt, focusCancel, ds.confirmNote);
});

// htmx:confirm only fires for htmx requests, so hx-confirm on a plain form is
// handled here; form.submit() fires no submit event, so it cannot loop.
var htmxVerbs = ['hx-get', 'hx-post', 'hx-put', 'hx-patch', 'hx-delete'];
document.body.addEventListener('submit', function(e) {
  var form = e.target;
  if (!form.hasAttribute || !form.hasAttribute('hx-confirm')) return;
  if (htmxVerbs.some(function(v) { return form.hasAttribute(v); })) return;
  e.preventDefault();
  var ds = form.dataset;
  showConfirm(form.getAttribute('hx-confirm'), function() { form.submit(); }, ds.confirmDanger, ds.confirmOk, null, form.hasAttribute('data-confirm-danger'), ds.confirmNote);
});

function closeDialogFromSaveEvent(e) {
  var id = e.detail && e.detail.dialog;
  if (!id) return;
  var dlg = document.getElementById(id);
  if (dlg && dlg.open) dlg.close();
}
document.body.addEventListener('token-saved', closeDialogFromSaveEvent);

// The execCommand fallback is for plain-HTTP LAN installs, which have no
// secure context and so no navigator.clipboard.
function copyToClipboard(text, flashEl) {
  var done = function () {
    if (!flashEl) return;
    flashEl.hidden = false;
    setTimeout(function () { flashEl.hidden = true; }, 1500);
  };
  if (navigator.clipboard && navigator.clipboard.writeText) {
    navigator.clipboard.writeText(text).then(done, function () {
      copyToClipboardLegacy(text, done);
    });
    return;
  }
  copyToClipboardLegacy(text, done);
}

function copyToClipboardLegacy(text, done) {
  var ta = document.createElement('textarea');
  ta.value = text;
  ta.setAttribute('readonly', '');
  ta.style.position = 'fixed';
  ta.style.opacity = '0';
  document.body.appendChild(ta);
  ta.select();
  try { document.execCommand('copy'); } catch (e) { /* fall through */ }
  document.body.removeChild(ta);
  done();
}

document.addEventListener('click', function (e) {
  if (e.target.closest('a, button')) return;
  if (e.target.closest('[data-action-flash] .flash')) e.target.closest('[data-action-flash]').innerHTML = '';
});

document.addEventListener('click', function (e) {
  var x = e.target.closest('.dlg-x');
  if (!x) return;
  var dlg = x.closest('dialog');
  if (dlg && dlg.dispatchEvent(new Event('cancel', { cancelable: true }))) dlg.close();
});

document.addEventListener('click', function (e) {
  var btn = e.target.closest('[data-copy], [data-copy-from]');
  if (!btn) return;
  e.preventDefault();
  var text = btn.dataset.copy;
  if (!text && btn.dataset.copyFrom) {
    var src = document.querySelector(btn.dataset.copyFrom);
    text = src ? (src.value !== undefined ? src.value : src.textContent) : '';
  }
  var flash = btn.parentElement && btn.parentElement.querySelector('.copy-flash');
  copyToClipboard(text, flash);
});

// Browse only opens the dialog; the button's own hx-get fetches the listing.
document.addEventListener('click', function (e) {
  if (e.target.closest('.dir-picker-open')) {
    var dlg = document.getElementById('dir-picker-dialog');
    if (dlg && !dlg.open) dlg.showModal();
    return;
  }
  var use = e.target.closest('.dir-picker-use');
  if (!use) return;
  var input = document.getElementById(use.dataset.into || '');
  if (input) {
    input.value = use.dataset.path || '';
    input.dispatchEvent(new Event('input', { bubbles: true }));
  }
  var open = use.closest('dialog');
  if (open) open.close();
});

document.body.addEventListener('click', function(e) {
  var tab = e.target.closest && e.target.closest('.dialog-tab');
  if (!tab || !tab.dataset.panel) return;
  var strip = tab.closest('.dialog-tabs');
  var scope = strip && strip.parentElement;
  if (!scope) return;
  strip.querySelectorAll('.dialog-tab').forEach(function(t) {
    t.classList.toggle('active', t === tab);
  });
  scope.querySelectorAll('.dialog-panel').forEach(function(p) {
    p.hidden = p.id !== tab.dataset.panel;
  });
});

// A light without data-peer-off says nothing about the peer.
function applyPeerGating(scope) {
  const light = document.getElementById('peer-light');
  if (!light || !light.hasAttribute('data-peer-off')) return;
  const off = light.dataset.peerOff || '';
  const gate = function(el) {
    el.disabled = off !== '';
    const title = off || el.dataset.peerTitle;
    if (title) el.title = title;
    else el.removeAttribute('title');
  };
  if (scope.matches && scope.matches('[data-peer-title]')) gate(scope);
  scope.querySelectorAll('[data-peer-title]').forEach(gate);
}
applyPeerGating(document);

// The tab title carries the notice too: the operator is usually in the
// peer's tab when its request lands.
function syncPairTitle() {
  const notice = document.getElementById('pair-notice');
  const title = document.title.replace(/^\(!\) /, '');
  document.title = notice && !notice.hidden ? '(!) ' + title : title;
}
syncPairTitle();

// The nav's width moves with its counts, so no breakpoint can promise the
// notice a place: one left alone on a row of its own, which would add a row
// to the bar, shortens to [!] and then takes its room from the entries.
function fitPairNotice() {
  const notice = document.getElementById('pair-notice');
  if (!notice || notice.parentElement.id !== 'nav') return;
  const nav = notice.parentElement;
  notice.classList.remove('pn-fit');
  nav.classList.remove('pn-squeeze');
  if (notice.hidden) return;
  const alone = () => {
    const top = notice.getBoundingClientRect().top;
    return ![...nav.children].some((a) => a !== notice && Math.abs(a.getBoundingClientRect().top - top) < 2);
  };
  if (alone()) notice.classList.add('pn-fit');
  if (alone()) nav.classList.add('pn-squeeze');
}
fitPairNotice();
document.fonts.ready.then(fitPairNotice);

function showActiveNav() {
  const nav = document.getElementById('nav');
  const active = nav && nav.querySelector('a.active');
  if (!active) return;
  const notice = nav.querySelector('.pair-notice:not([hidden])');
  const edge = notice && getComputedStyle(notice).position === 'sticky' ? notice.getBoundingClientRect().left : nav.getBoundingClientRect().right;
  const over = active.getBoundingClientRect().right - edge;
  if (over > 0) nav.scrollLeft += over + 24;
}
showActiveNav();
document.fonts.ready.then(showActiveNav);
let fitFrame = 0;
window.addEventListener('resize', function() {
  cancelAnimationFrame(fitFrame);
  fitFrame = requestAnimationFrame(fitPairNotice);
});
document.body.addEventListener('htmx:oobAfterSwap', function(e) {
  if (e.detail && e.detail.target && e.detail.target.id === 'pair-notice') {
    syncPairTitle();
    fitPairNotice();
  }
  if (e.detail && e.detail.target && e.detail.target.classList.contains('pair-notice')) showActiveNav();
});

// History restore swaps with neither target nor xhr.
document.body.addEventListener('htmx:afterSwap', function(e) {
  const target = e.detail && e.detail.target;
  if (!target) return;
  applyPeerGating(target.id === 'peer-light' || !target.isConnected ? document : target);
});

// A [data-reorder] container's children move by the .reorder-grip inside
// them, dragged or with the arrow keys on the grip; containers that share a
// data-reorder-group take each other's rows. Each kept move fires "reorder"
// on the row's container, with detail.keyboard for a key; Escape or a
// cancelled pointer puts the rows back.
var _reorderDrag = null;

function reorderRow(grip) {
  var row = grip;
  while (row.parentElement && !row.parentElement.hasAttribute('data-reorder')) row = row.parentElement;
  return row;
}

function reorderLists(list) {
  var group = list.dataset.reorderGroup;
  if (!group) return [list];
  return Array.from(document.querySelectorAll('[data-reorder-group]')).filter(function(l) { return l.dataset.reorderGroup === group; });
}

function reorderSnapshot(lists) {
  return lists.map(function(l) { return [l, Array.from(l.children)]; });
}

function reorderMoved(snapshot) {
  return snapshot.some(function(s) {
    var now = s[0].children;
    return now.length !== s[1].length || s[1].some(function(c, i) { return now[i] !== c; });
  });
}

function reorderMidY(el) {
  var r = el.getBoundingClientRect();
  return r.top + r.height / 2;
}

// The neighbours move rather than the row: moving the row out of the DOM
// would drop its focus.
function reorderStep(row, up) {
  var other = up ? row.previousElementSibling : row.nextElementSibling;
  if (!other) return false;
  row.parentNode.insertBefore(other, up ? row.nextElementSibling : row);
  return true;
}

function reorderFollow() {
  var d = _reorderDrag, row = d.row;
  var into = d.lists.find(function(l) {
    var r = l.getBoundingClientRect();
    return d.x >= r.left && d.x <= r.right && d.y >= r.top && d.y <= r.bottom;
  });
  if (into && into !== row.parentNode) {
    var next = Array.from(into.children).find(function(c) { return d.y < reorderMidY(c); });
    into.insertBefore(row, next || null);
    return;
  }
  while (row.previousElementSibling && d.y < reorderMidY(row.previousElementSibling)) reorderStep(row, true);
  while (row.nextElementSibling && d.y > reorderMidY(row.nextElementSibling)) reorderStep(row, false);
}

function reorderScroller(el) {
  for (var n = el.parentElement; n; n = n.parentElement) {
    var oy = getComputedStyle(n).overflowY;
    if ((oy === 'auto' || oy === 'scroll') && n.scrollHeight > n.clientHeight) return n;
  }
  return document.scrollingElement;
}

function reorderScroll() {
  var d = _reorderDrag, scroller = reorderScroller(d.row);
  var box = scroller === document.scrollingElement ? {top: 0, bottom: window.innerHeight} : scroller.getBoundingClientRect();
  var step = d.y < box.top + 40 ? -12 : d.y > box.bottom - 40 ? 12 : 0;
  if (!step) return;
  scroller.scrollTop += step;
  reorderFollow();
}

function reorderEnd(keep) {
  var d = _reorderDrag;
  if (!d) return;
  _reorderDrag = null;
  clearInterval(d.timer);
  d.row.classList.remove('reorder-dragging');
  if (!keep) {
    d.before.forEach(function(s) { s[1].forEach(function(c) { s[0].appendChild(c); }); });
  } else if (reorderMoved(d.before)) {
    d.row.parentNode.dispatchEvent(new CustomEvent('reorder', {bubbles: true, detail: {row: d.row, keyboard: false}}));
  }
}

document.addEventListener('pointerdown', function(e) {
  var grip = e.target.closest && e.target.closest('[data-reorder] .reorder-grip');
  if (!grip || e.button !== 0) return;
  e.preventDefault();
  grip.setPointerCapture(e.pointerId);
  var row = reorderRow(grip), lists = reorderLists(row.parentNode);
  _reorderDrag = {row: row, lists: lists, before: reorderSnapshot(lists), x: e.clientX, y: e.clientY, timer: setInterval(reorderScroll, 30)};
  row.classList.add('reorder-dragging');
});

document.addEventListener('pointermove', function(e) {
  if (!_reorderDrag) return;
  _reorderDrag.x = e.clientX;
  _reorderDrag.y = e.clientY;
  reorderFollow();
});

document.addEventListener('pointerup', function() { reorderEnd(true); });
document.addEventListener('pointercancel', function() { reorderEnd(false); });

document.addEventListener('keydown', function(e) {
  if (_reorderDrag && e.key === 'Escape') {
    reorderEnd(false);
    return;
  }
  var grip = e.target.closest && e.target.closest('[data-reorder] .reorder-grip');
  if (!grip || (e.key !== 'ArrowUp' && e.key !== 'ArrowDown')) return;
  e.preventDefault();
  var row = reorderRow(grip);
  if (!reorderStep(row, e.key === 'ArrowUp')) return;
  row.parentNode.dispatchEvent(new CustomEvent('reorder', {bubbles: true, detail: {row: row, keyboard: true}}));
});

// A change, not an input: what reads the field hears the pick, and the
// field's own suggestions, which listen for input, stay shut.
function folderPick(picker, path) {
  var input = picker.querySelector('.folder-picker-input input');
  input.value = path;
  input.dispatchEvent(new Event('change', {bubbles: true}));
  picker.querySelector('.suggest-dropdown').innerHTML = '';
  picker.querySelectorAll('.folder-node-row.active').forEach(function(r) { r.classList.remove('active'); });
  var row = picker.querySelector('.folder-node-row[data-folder-pick="' + CSS.escape(path) + '"]');
  if (row) row.classList.add('active');
}

function folderNewDone(picker) {
  var form = picker.querySelector('.folder-new-form');
  if (form.hidden) return;
  var name = form.querySelector('.folder-new-name').value.trim().replace(/^\/+|\/+$/g, '');
  folderNewClose(picker);
  if (name) folderPick(picker, form.dataset.under + name);
}

// Back to its own row, also ahead of a reload: the tree's swap would take
// a form sitting under one of its rows with it.
function folderNewClose(picker) {
  var form = picker.querySelector('.folder-new-form');
  form.hidden = true;
  picker.querySelector('.folder-new-row').appendChild(form);
  picker.querySelector('[data-folder-new]').hidden = false;
}

// Every opening reloads, so a folder made or removed since shows.
function folderPanel(picker, open) {
  var panel = picker.querySelector('.folder-picker-panel');
  if (!panel || panel.hidden === !open) return;
  if (!open) folderNewDone(picker);
  panel.hidden = !open;
  if (!open) return;
  picker.querySelector('.suggest-dropdown').innerHTML = '';
  picker.querySelector('.folder-tree[id]').dispatchEvent(new CustomEvent('folder-open'));
}

document.addEventListener('click', function(e) {
  var picker = e.target.closest('.folder-picker');
  document.querySelectorAll('.folder-picker .suggest-dropdown').forEach(function(d) {
    if (!picker || !picker.contains(d) || !e.target.closest('.folder-picker-input')) d.innerHTML = '';
  });
  document.querySelectorAll('.folder-picker-panel:not([hidden])').forEach(function(p) {
    var own = p.closest('.folder-picker');
    if (own !== picker) folderPanel(own, false);
  });
  if (!picker) return;
  var t = e.target;
  if (t.matches('.folder-picker-input input')) {
    folderPanel(picker, true);
  } else if (t.closest('[data-folder-toggle]')) {
    var btn = t.closest('[data-folder-toggle]');
    // The branch's own list comes first, ahead of any deeper one.
    var kids = btn.closest('li').querySelector('.folder-children');
    kids.hidden = !kids.hidden;
    btn.textContent = kids.hidden ? '▶' : '▼';
    if (!kids.hidden) {
      if (kids.contains(picker.querySelector('.folder-new-form'))) folderNewClose(picker);
      kids.dispatchEvent(new CustomEvent('folder-open'));
    }
  } else if (t.closest('[data-folder-suggest]')) {
    folderPick(picker, t.closest('[data-folder-suggest]').dataset.folderSuggest);
  } else if (t.closest('[data-folder-new]')) {
    var form = picker.querySelector('.folder-new-form');
    var under = picker.querySelector('.folder-picker-input input').value.trim().replace(/\/+$/, '');
    var active = picker.querySelector('.folder-node-row.active:not([data-folder-pick=""])');
    form.dataset.under = under ? under + '/' : '';
    form.querySelector('.folder-new-under').textContent = active ? '' : form.dataset.under;
    if (active) active.after(form);
    t.closest('[data-folder-new]').hidden = true;
    form.hidden = false;
    form.querySelector('.folder-new-name').value = '';
    form.querySelector('.folder-new-name').focus();
  } else if (t.closest('[data-folder-pick]') && !t.closest('.folder-new-form')) {
    folderPick(picker, t.closest('[data-folder-pick]').dataset.folderPick);
  }
});

// Typing hands the place under the field to the suggestions.
document.addEventListener('input', function(e) {
  if (e.target.matches('.folder-picker-input input')) folderPanel(e.target.closest('.folder-picker'), false);
});

document.addEventListener('focusin', function(e) {
  if (e.target.matches('.folder-picker-input input')) folderPanel(e.target.closest('.folder-picker'), true);
});

document.addEventListener('focusout', function(e) {
  var picker = e.target.closest && e.target.closest('.folder-picker');
  if (!picker) return;
  if (e.target.matches('.folder-new-name')) folderNewDone(picker);
  var to = e.relatedTarget;
  // A click on a row inside a dialog moves the focus to the dialog itself.
  if (to && !picker.contains(to) && !to.contains(picker)) folderPanel(picker, false);
});

document.body.addEventListener('htmx:beforeSwap', function(e) {
  var slot = e.detail.target;
  if (!slot || !slot.matches || !slot.matches('.folder-picker .suggest-dropdown')) return;
  var panel = slot.closest('.folder-picker').querySelector('.folder-picker-panel');
  if (document.activeElement !== slot.parentNode.querySelector('input') || (panel && !panel.hidden)) e.detail.shouldSwap = false;
});

// Enter in the new folder's name takes it rather than submitting the form;
// Escape closes the innermost open thing, so a dialog around it stays open.
document.addEventListener('keydown', function(e) {
  var picker = e.target.closest && e.target.closest('.folder-picker');
  if (!picker) return;
  var naming = e.target.matches('.folder-new-name');
  if (e.key === 'Enter' && naming) {
    e.preventDefault();
    folderNewDone(picker);
  } else if (e.key === 'Escape' && naming) {
    e.preventDefault();
    folderNewClose(picker);
    picker.querySelector('.folder-picker-input input').focus();
  } else if (e.key === 'Escape' && picker.querySelector('.folder-picker-panel:not([hidden])') && !e.defaultPrevented) {
    e.preventDefault();
    folderPanel(picker, false);
  }
});
