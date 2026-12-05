// Light / dark theme shared by both pages. Loaded synchronously in <head> so the
// stored choice is applied before first paint (no flash of the wrong theme).
(function () {
  'use strict';
  var listeners = [];

  try {
    var stored = localStorage.gymTheme;
    if (stored === 'light' || stored === 'dark') document.documentElement.setAttribute('data-theme', stored);
  } catch (e) { /* storage unavailable: follow the system theme */ }

  function isDark() {
    var t = document.documentElement.getAttribute('data-theme');
    if (t === 'dark') return true;
    if (t === 'light') return false;
    return !!(window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches);
  }

  function updateButton() {
    var b = document.getElementById('themeToggle');
    if (b) b.textContent = isDark() ? '☀️' : '🌙';
  }

  function notify() {
    updateButton();
    listeners.forEach(function (fn) { fn(); });
  }

  function setTheme(mode) {
    if (mode === 'auto') {
      document.documentElement.removeAttribute('data-theme');
      try { localStorage.removeItem('gymTheme'); } catch (e) { /* ignore */ }
    } else {
      document.documentElement.setAttribute('data-theme', mode);
      try { localStorage.gymTheme = mode; } catch (e) { /* ignore */ }
    }
    notify();
  }

  window.GymTheme = {
    isDark: isDark,
    setTheme: setTheme,
    toggle: function () { setTheme(isDark() ? 'light' : 'dark'); },
    // Called after any theme change, including a system change while on "auto".
    onChange: function (fn) { listeners.push(fn); }
  };

  document.addEventListener('DOMContentLoaded', function () {
    var b = document.getElementById('themeToggle');
    if (b) b.addEventListener('click', function () { window.GymTheme.toggle(); });
    updateButton();
  });

  if (window.matchMedia) {
    window.matchMedia('(prefers-color-scheme: dark)').addEventListener('change', function () {
      var explicit = false;
      try { explicit = !!localStorage.gymTheme; } catch (e) { /* ignore */ }
      if (!explicit) notify();
    });
  }
})();
