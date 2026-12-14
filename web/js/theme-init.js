(function () {
  'use strict';
  var VALID_THEMES = { frost: true, sage: true, terracotta: true, iris: true };
  var VALID_MODES = { light: true, dark: true };
  try {
    var raw = localStorage.getItem('tasks_expressive_prefs_v2');
    if (!raw) return;
    var parsed = JSON.parse(raw);
    var root = document.documentElement;
    if (parsed && VALID_THEMES[parsed.theme]) {
      root.setAttribute('data-theme', parsed.theme);
    }
    if (parsed && VALID_MODES[parsed.mode]) {
      root.setAttribute('data-mode', parsed.mode);
    }
    if (parsed && typeof parsed.ambient === 'boolean') {
      root.setAttribute('data-ambient', parsed.ambient ? 'on' : 'off');
    }
  } catch (_) {
    // Ignore storage read errors (private browsing / corrupted JSON)
  }
})();
