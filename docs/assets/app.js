(function () {
  'use strict';

  var MSG = {
    copied: 'Copied to clipboard',
    copyFailed: 'Copy failed, select manually',
    colName: 'Name',
    colSize: 'Size',
    colUpdated: 'Updated',
    colActions: 'Actions',
    home: 'Home',
    emptyTitle: 'No releases yet',
    emptyText: 'Publish a release to this repository and the download tree appears here.',
    notFoundTitle: 'Directory not found',
    notFoundText: 'This path is not part of the current index.',
    download: 'Download',
    copyUrl: 'Copy URL',
    jsonLoadError: 'Failed to load this JSON file',
  };

  var ICONS = {
    folder:
      '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M3 7a2 2 0 0 1 2-2h4l2 2h6a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2Z" fill="currentColor" stroke="none"/></svg>',
    json:
      '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M7 3h7l5 5v11a1 1 0 0 1-1 1H7a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1Z"/><path d="M14 3v5h5"/><path d="M10.5 12.5c-1 1-1 2 0 3M13.5 12.5c1 1 1 2 0 3"/></svg>',
    binary:
      '<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="7" y="7" width="10" height="10" rx="2"/><path d="M10 3.5v3M14 3.5v3M10 17.5v3M14 17.5v3M3.5 10h3M3.5 14h3M17.5 10h3M17.5 14h3"/></svg>',
    home:
      '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 11 12 4l8 7"/><path d="M6 10v9a1 1 0 0 0 1 1h10a1 1 0 0 0 1-1v-9"/></svg>',
    download:
      '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 4v11"/><path d="m8 11 4 4 4-4"/><path d="M5 19h14"/></svg>',
    copy:
      '<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="9" y="9" width="11" height="11" rx="2"/><path d="M5 15V6a2 2 0 0 1 2-2h9"/></svg>',
  };

  var state = {
    theme: 'dark',
    index: { generated_at: '', products: [] },
    files: [],
    tree: null,
    route: [],
    sortKey: 'updated',
    sortDir: 'desc',
    modalFile: null,
    modalRaw: '',
  };

  var els = {};

  function $(id) {
    return document.getElementById(id);
  }

  function escHtml(value) {
    return String(value === undefined || value === null ? '' : value)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;');
  }

  function escAttr(value) {
    return escHtml(value).replace(/"/g, '&quot;').replace(/'/g, '&#39;');
  }

  function fmtSize(bytes) {
    var n = Number(bytes);
    if (!isFinite(n) || n < 0) {
      return '-';
    }
    if (n < 1024) {
      return n + ' B';
    }
    var units = ['KiB', 'MiB', 'GiB'];
    var value = n / 1024;
    var i = 0;
    while (value >= 1024 && i < units.length - 1) {
      value /= 1024;
      i += 1;
    }
    return (value >= 100 ? value.toFixed(0) : value.toFixed(1)) + ' ' + units[i];
  }

  function fmtTime(iso) {
    if (!iso) {
      return '-';
    }
    var date = new Date(iso);
    if (isNaN(date.getTime())) {
      return iso;
    }
    function pad(num) {
      return num < 10 ? '0' + num : '' + num;
    }
    return (
      date.getFullYear() +
      '-' +
      pad(date.getMonth() + 1) +
      '-' +
      pad(date.getDate()) +
      ' ' +
      pad(date.getHours()) +
      ':' +
      pad(date.getMinutes())
    );
  }

  function toast(message) {
    var node = els.toast;
    if (!node) {
      node = document.createElemenMSG.div;
      node.className = 'toast';
      els.toast = node;
      document.body.appendChild(node);
    }
    node.textContent = message;
    node.classList.add('show');
    window.clearTimeout(toast.timer);
    toast.timer = window.setTimeout(function () {
      node.classList.remove('show');
    }, 1600);
  }

  function copyText(text, okMessage) {
    function done(ok) {
      toast(ok ? okMessage || MSG.copied : MSG.copyFailed);
    }
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).then(
        function () {
          done(true);
        },
        function () {
          fallbackCopy(text, done);
        }
      );
      return;
    }
    fallbackCopy(text, done);
  }

  function fallbackCopy(text, done) {
    var area = document.createElemenMSG.textarea;
    area.value = text;
    area.setAttribute('readonly', 'readonly');
    area.style.position = 'fixed';
    area.style.opacity = '0';
    document.body.appendChild(area);
    area.select();
    var ok = false;
    try {
      ok = document.execCommand('copy');
    } catch (err) {
      ok = false;
    }
    document.body.removeChild(area);
    done(ok);
  }

  // --- routing ----------------------------------------------------------

  function parseHash() {
    var raw = window.location.hash || '';
    if (raw.indexOf('#/') === 0) {
      raw = raw.slice(2);
    } else if (raw.charAt(0) === '#') {
      raw = raw.slice(1);
    }
    var parts = raw.split('/').filter(function (part) {
      return part.length > 0;
    });
    return parts.map(function (part) {
      try {
        return decodeURIComponent(part);
      } catch (err) {
        return part;
      }
    });
  }

  function hashForRoute(parts) {
    if (!parts.length) {
      return '#/';
    }
    return (
      '#/' +
      parts
        .map(function (part) {
          return encodeURIComponent(part);
        })
        .join('/')
    );
  }

  function navigate(parts) {
    var target = hashForRoute(parts);
    if (window.location.hash === target) {
      render();
      return;
    }
    window.location.hash = target;
  }

  // --- data -------------------------------------------------------------

  function buildTree(files) {
    var root = { type: 'dir', name: '', path: '', children: new Map() };
    files.forEach(function (file) {
      var parts = file.path.split('/');
      var node = root;
      var prefix = [];
      for (var i = 0; i < parts.length - 1; i += 1) {
        prefix.push(parts[i]);
        var next = node.children.get(parts[i]);
        if (!next) {
          next = { type: 'dir', name: parts[i], path: prefix.join('/'), children: new Map() };
          node.children.set(parts[i], next);
        }
        node = next;
      }
      node.children.set(parts[parts.length - 1], Object.assign({ type: 'file' }, file));
    });
    return root;
  }

  function findNode(root, route) {
    var node = root;
    for (var i = 0; i < route.length; i += 1) {
      if (!node || node.type !== 'dir') {
        return null;
      }
      node = node.children.get(route[i]);
      if (!node) {
        return null;
      }
    }
    return node || null;
  }

  function dirStats(dir) {
    var updated = '';
    var count = 0;
    dir.children.forEach(function (child) {
      if (child.type === 'dir') {
        var stats = dirStats(child);
        count += stats.count;
        if (stats.updated > updated) {
          updated = stats.updated;
        }
      } else {
        count += 1;
        if (child.updated > updated) {
          updated = child.updated;
        }
      }
    });
    return { updated: updated, count: count };
  }

  // --- rendering --------------------------------------------------------

  function renderCrumbs() {
    var row = els.crumbs.parentNode;
    if (state.route.length === 0) {
      row.hidden = true;
      els.crumbs.innerHTML = '';
      return;
    }
    row.hidden = false;
    var html = [];
    html.push(
      '<button type="button" class="crumb" data-crumb="0" aria-label="' +
        escAttr(MSG.home) +
        '">' +
        ICONS.home +
        '</button>'
    );
    state.route.forEach(function (segment, index) {
      html.push('<span class="crumb-sep">/</span>');
      var isLast = index === state.route.length - 1;
      html.push(
        '<button type="button" class="crumb' +
          (isLast ? ' current' : '') +
          '" data-crumb="' +
          (index + 1) +
          '">' +
          escHtml(segment) +
          '</button>'
      );
    });
    els.crumbs.innerHTML = html.join('');
    els.crumbs.querySelectorAll('[data-crumb]').forEach(function (btn) {
      btn.addEventListener('click', function () {
        var depth = Number(btn.getAttribute('data-crumb'));
        navigate(state.route.slice(0, depth));
      });
    });
  }

  function sortArrow(key) {
    if (state.sortKey !== key) {
      return '';
    }
    return state.sortDir === 'asc' ? ' ↑' : ' ↓';
  }

  function renderTableHead() {
    var html = [];
    html.push(
      '<button type="button" class="th sortable" data-sort="name">' +
        escHtml(MSG.colName) +
        '<span class="arrow">' +
        sortArrow('name') +
        '</span></button>'
    );
    html.push(
      '<button type="button" class="th sortable numeric" data-sort="size">' +
        escHtml(MSG.colSize) +
        '<span class="arrow">' +
        sortArrow('size') +
        '</span></button>'
    );
    html.push(
      '<button type="button" class="th sortable" data-sort="updated">' +
        escHtml(MSG.colUpdated) +
        '<span class="arrow">' +
        sortArrow('updated') +
        '</span></button>'
    );
    html.push('<span class="th th-actions">' + escHtml(MSG.colActions) + '</span>');
    els.tableHead.innerHTML = html.join('');
    els.tableHead.querySelectorAll('[data-sort]').forEach(function (btn) {
      btn.addEventListener('click', function () {
        var key = btn.getAttribute('data-sort');
        if (state.sortKey === key) {
          state.sortDir = state.sortDir === 'asc' ? 'desc' : 'asc';
        } else {
          state.sortKey = key;
          state.sortDir = key === 'name' ? 'asc' : 'desc';
        }
        render();
      });
    });
  }

  function compareFiles(a, b) {
    var key = state.sortKey;
    var dir = state.sortDir === 'asc' ? 1 : -1;
    var left;
    var right;
    if (key === 'name') {
      left = (a.name || '').toLowerCase();
      right = (b.name || '').toLowerCase();
      return left < right ? -dir : left > right ? dir : 0;
    }
    if (key === 'size') {
      left = Number(a.type === 'dir' ? 0 : a.size || a.declared_size || 0);
      right = Number(b.type === 'dir' ? 0 : b.size || b.declared_size || 0);
    } else {
      left = a.updated || '';
      right = b.updated || '';
    }
    if (left === right) {
      return (a.name || '').toLowerCase() < (b.name || '').toLowerCase() ? -1 : 1;
    }
    return left < right ? -dir : dir;
  }

  function fileIcon(file) {
    if (file.kind === 'manifest' || /\.json$/i.test(file.name || '')) {
      return ICONS.json;
    }
    return ICONS.binary;
  }

  function renderRow(node) {
    var isDir = node.type === 'dir';
    var stats = isDir ? dirStats(node) : null;
    var title = node.name;
    var updated = isDir ? stats.updated : node.updated;
    var size = isDir ? '-' : fmtSize(node.size || node.declared_size || 0);
    var html = [];
    html.push(
      '<span class="row-name">' +
        (isDir ? ICONS.folder : fileIcon(node)) +
        '<span class="row-title">' +
        '<span class="name">' +
        escHtml(title) +
        '</span>' +
        '</span>' +
        '</span>'
    );
    html.push('<span class="row-size">' + escHtml(size) + '</span>');
    html.push('<span class="row-updated">' + escHtml(fmtTime(updated)) + '</span>');
    html.push('<span class="row-actions">');
    if (!isDir) {
      html.push(
        '<button type="button" class="row-action" data-action="download" title="' +
          escAttr(MSG.download) +
          '">' +
          ICONS.download +
          '<span>' +
          escHtml(MSG.download) +
          '</span></button>' +
          '<button type="button" class="row-action" data-action="copyurl" title="' +
          escAttr(MSG.copyUrl) +
          '">' +
          ICONS.copy +
          '<span>' +
          escHtml(MSG.copyUrl) +
          '</span></button>'
      );
    }
    html.push('</span>');
    return html.join('');
  }

  function renderEmpty(title, text) {
    return (
      '<div class="empty"><strong>' +
      escHtml(title) +
      '</strong><span>' +
      escHtml(text) +
      '</span></div>'
    );
  }

  function renderTable() {
    var rows = [];
    var html = [];
    var empty = null;
    var node = findNode(state.tree, state.route);
    if (!node || node.type !== 'dir') {
      empty = renderEmpty(MSG.notFoundTitle, MSG.notFoundText);
    } else {
      var dirs = [];
      var files = [];
      node.children.forEach(function (child) {
        if (child.type === 'dir') {
          dirs.push(child);
        } else {
          files.push(child);
        }
      });
      dirs.sort(function (a, b) {
        return a.name.toLowerCase() < b.name.toLowerCase() ? -1 : 1;
      });
      files.sort(compareFiles);
      rows = dirs.concat(files);
      if (!rows.length) {
        empty = renderEmpty(MSG.emptyTitle, MSG.emptyText);
      }
    }

    if (empty) {
      els.tableBody.innerHTML = empty;
      return;
    }

    rows.forEach(function (row) {
      html.push(
        '<div class="row" role="button" tabindex="0" data-path="' +
          escAttr(row.path) +
          '" data-kind="' +
          (row.type === 'dir' ? 'dir' : row.kind || 'file') +
          '">' +
          renderRow(row) +
          '</div>'
      );
    });
    els.tableBody.innerHTML = html.join('');

    els.tableBody.querySelectorAll('.row').forEach(function (row) {
      row.addEventListener('click', function (event) {
        var action = event.target.closest ? event.target.closest('.row-action') : null;
        if (action) {
          event.stopPropagation();
          var actionPath = row.getAttribute('data-path');
          var actionKind = action.getAttribute('data-action');
          if (actionKind === 'download') {
            triggerDownload(actionPath, actionPath.split('/').pop());
          } else if (actionKind === 'copyurl') {
            copyText(absoluteUrl(actionPath));
          }
          return;
        }
        handleRowClick(row.getAttribute('data-path'), row.getAttribute('data-kind'));
      });
      row.addEventListener('keydown', function (event) {
        if (event.target !== row) {
          return;
        }
        if (event.key === 'Enter' || event.key === ' ') {
          event.preventDefault();
          handleRowClick(row.getAttribute('data-path'), row.getAttribute('data-kind'));
        }
      });
    });
  }

  function handleRowClick(path, kind) {
    if (kind === 'dir') {
      navigate(path.split('/'));
      return;
    }
    var file = null;
    state.files.forEach(function (item) {
      if (item.path === path) {
        file = item;
      }
    });
    if (!file) {
      return;
    }
    if (kind === 'manifest') {
      openJsonModal(file);
      return;
    }
    triggerDownload(file.path, file.name);
  }

  function triggerDownload(path, name) {
    var link = document.createElemenMSG.a;
    link.href = path;
    link.setAttribute('download', name || '');
    link.rel = 'noopener';
    document.body.appendChild(link);
    link.click();
    document.body.removeChild(link);
  }

  function absoluteUrl(path) {
    var base = window.location.href.split('#')[0];
    base = base.replace(/[^/]*$/, '');
    return base + path;
  }

  function render() {
    renderCrumbs();
    renderTableHead();
    renderTable();
  }

  // --- JSON modal -------------------------------------------------------

  function highlightJson(raw) {
    var escaped = String(raw).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
    return escaped.replace(
      /("(?:\\.|[^"\\])*")(\s*:)?|\b(true|false|null)\b|(-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?)/g,
      function (match, str, colon, bool, num) {
        if (str) {
          if (colon) {
            return '<span class="tok-key">' + str + '</span>' + colon;
          }
          return '<span class="tok-string">' + str + '</span>';
        }
        if (bool) {
          return '<span class="tok-bool">' + bool + '</span>';
        }
        if (num) {
          return '<span class="tok-number">' + num + '</span>';
        }
        return match;
      }
    );
  }

  function openJsonModal(file) {
    state.modalFile = file;
    els.jsonTitle.textContent = file.path;
    els.jsonRaw.innerHTML = '…';
    els.jsonModal.hidden = false;

    fetch(file.path, { cache: 'no-cache' })
      .then(function (response) {
        if (!response.ok) {
          throw new Error('HTTP ' + response.status);
        }
        return response.text();
      })
      .then(function (text) {
        state.modalRaw = text;
        var data = null;
        try {
          data = JSON.parse(text);
        } catch (err) {
          data = null;
        }
        if (data !== null) {
          els.jsonRaw.innerHTML = highlightJson(JSON.stringify(data, null, 2));
        } else {
          els.jsonRaw.textContent = text;
        }
      })
      .catch(function (err) {
        els.jsonRaw.textContent = MSG.jsonLoadError + ': ' + err.message;
      });
  }

  function closeJsonModal() {
    els.jsonModal.hidden = true;
    state.modalFile = null;
  }

  // --- theme / language -------------------------------------------------

  function applyTheme() {
    document.documentElement.setAttribute('data-theme', state.theme);
    var btn = $('themeToggle');
    if (btn) {
      btn.setAttribute('aria-label', state.theme === 'dark' ? 'Switch to light mode' : 'Switch to dark mode');
    }
  }

  function toggleTheme() {
    state.theme = state.theme === 'dark' ? 'light' : 'dark';
    try {
      window.localStorage.setItem('luckfox-config-ota-theme', state.theme);
    } catch (err) {
      /* ignore storage errors */
    }
    applyTheme();
  }

  function loadPreferences() {
    try {
      var storedTheme = window.localStorage.getItem('luckfox-config-ota-theme');
      if (storedTheme === 'light' || storedTheme === 'dark') {
        state.theme = storedTheme;
      } else if (window.matchMedia && window.matchMedia('(prefers-color-scheme: light)').matches) {
        state.theme = 'light';
      }
    } catch (err) {
      /* ignore storage errors */
    }
  }

  // --- boot -------------------------------------------------------------

  function bindEvents() {
    $('themeToggle').addEventListener('click', toggleTheme);

    window.addEventListener('hashchange', function () {
      state.route = parseHash();
      render();
    });

    $('jsonClose').addEventListener('click', closeJsonModal);
    $('jsonModal').querySelector('[data-close]').addEventListener('click', closeJsonModal);
    $('jsonCopyRaw').addEventListener('click', function () {
      if (state.modalRaw) {
        copyText(state.modalRaw);
      }
    });
    document.addEventListener('keydown', function (event) {
      if (event.key === 'Escape' && !els.jsonModal.hidden) {
        closeJsonModal();
      }
    });
  }

  function loadIndex() {
    return fetch('index.json', { cache: 'no-cache' })
      .then(function (response) {
        if (!response.ok) {
          throw new Error('HTTP ' + response.status);
        }
        return response.json();
      })
      .then(function (data) {
        if (!data || !Array.isArray(data.products)) {
          throw new Error('invalid index');
        }
        state.index = data;
      })
      .catch(function () {
        state.index = { generated_at: '', products: [] };
      });
  }

  function init() {
    els.crumbs = $('crumbs');
    els.tableHead = $('tableHead');
    els.tableBody = $('tableBody');
    els.jsonModal = $('jsonModal');
    els.jsonTitle = $('jsonTitle');
    els.jsonRaw = $('jsonRaw');

    loadPreferences();
    applyTheme();
    bindEvents();

    state.route = parseHash();
    loadIndex().then(function () {
      state.files = [];
      (state.index.products || []).forEach(function (product) {
        (product.files || []).forEach(function (file) {
          state.files.push(file);
        });
      });
      state.tree = buildTree(state.files);
      render();
    });
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }
})();
