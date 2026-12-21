"use strict";
// LOTUS admin: sign in, a dashboard, and the Sites page (add, edit, delete).
// Everything shown is put in with textContent; nothing from the server is parsed as HTML.
(function () {
  var $ = function (id) { return document.getElementById(id); };
  var csrf = "";
  var role = "";
  var view = "dashboard";
  var editing = null; // the name of the site being edited, or null when adding
  var editingSite = null; // its spec (the files of an own certificate travel with it)

  function el(tag, text, cls) {
    var e = document.createElement(tag);
    if (text !== undefined && text !== null) e.textContent = String(text);
    if (cls) e.className = cls;
    return e;
  }

  function api(method, path, body) {
    var headers = { "Accept": "application/json" };
    var opts = { method: method, headers: headers, credentials: "same-origin" };
    if (method !== "GET") headers["X-CSRF-Token"] = csrf;
    if (body !== undefined) { headers["Content-Type"] = "application/json"; opts.body = JSON.stringify(body); }
    return fetch(path, opts).then(function (r) {
      return r.json().catch(function () { return {}; }).then(function (data) {
        if (!r.ok) { var err = new Error(data.message || ("Request failed (" + r.status + ")")); err.status = r.status; err.data = data; throw err; }
        return data;
      });
    });
  }

  function toast(msg, cls, ms) {
    var t = $("toast");
    t.textContent = msg; t.className = "toast " + (cls || "ok"); t.hidden = false;
    clearTimeout(toast.timer);
    toast.timer = setTimeout(function () { t.hidden = true; }, ms || 6000);
  }

  // ask shows a confirmation panel inside the page (a modal <dialog>, not the browser's own
  // window.confirm) and resolves true when the person presses the action button. Escape, Cancel and
  // a click outside the panel resolve false. Cancel has the focus first, so Enter does not delete.
  function ask(message, okLabel, danger) {
    return new Promise(function (resolve) {
      var d = el("dialog", null, "confirm");
      d.setAttribute("aria-label", "Please confirm");
      var buttons = el("div", null, "confirm-buttons");
      var no = el("button", "Cancel", "btn btn-quiet");
      var yes = el("button", okLabel || "OK", danger === false ? "btn" : "btn btn-danger");
      no.type = "button"; yes.type = "button";
      no.addEventListener("click", function () { d.close("no"); });
      yes.addEventListener("click", function () { d.close("yes"); });
      d.addEventListener("click", function (ev) { if (ev.target === d) d.close("no"); });
      d.addEventListener("close", function () { var ok = d.returnValue === "yes"; d.remove(); resolve(ok); });
      buttons.appendChild(no); buttons.appendChild(yes);
      d.appendChild(el("p", message)); d.appendChild(buttons);
      document.body.appendChild(d);
      d.showModal();
      no.focus();
    });
  }

  // The restart notice: what the files ask for that only a restart of the service applies. It comes from the status,
  // so it stays until the service has restarted, whichever page is open and whoever is signed in.
  var canRestart = false;

  function showRestartBanner(items) {
    var ul = $("restart-items");
    ul.replaceChildren();
    (items || []).forEach(function (i) { ul.appendChild(el("li", i)); });
    var pending = !!(items && items.length);
    $("restart-banner").hidden = !pending;
    $("restart-now").hidden = !(canRestart && role === "admin");
    $("restart-hand").hidden = canRestart;
    // The same alert in the sidebar (always in view) and a dot on the menu button of a narrow screen.
    $("side-restart").hidden = !pending;
    $("side-restart-items").textContent = pending ? items.join("; ") : "";
    $("side-restart-btn").hidden = !(canRestart && role === "admin");
    $("side-restart-hand").hidden = canRestart;
    $("menu-btn").classList.toggle("alert", pending);
  }

  function refreshBanner() {
    if (!csrf) return Promise.resolve();
    return api("GET", "/v1/status").then(function (s) { canRestart = !!s.can_restart; showRestartBanner(s.restart_required); showRestartCard(); }).catch(function () {});
  }

  function showRestartCard() {
    $("server-restart").hidden = !canRestart || role !== "admin";
    $("restart-manual").hidden = canRestart;
  }

  // Restart the service: ask, send the request, then wait until the admin answers again and load the page anew (the
  // sessions are in memory, so the sign-in page shows).
  function restartService() {
    ask("Restart LOTUS? Running requests finish first, then the service starts again. This page is unavailable for a few seconds and you sign in again.", "Restart").then(function (yes) {
      if (!yes) return;
      api("POST", "/v1/server/restart").then(function () {
        $("restarting").hidden = false;
        $("restarting-title").textContent = "Restarting LOTUS...";
        var started = Date.now();
        function poll() {
          fetch("/v1/health", { cache: "no-store" }).then(function (r) {
            // The new process has no sessions, so it answers 401; the old one answers 200 until it stops.
            if (r.status === 401) { location.reload(); return; }
            again();
          }).catch(again);
        }
        function again() {
          if (Date.now() - started > 90000) {
            $("restarting-title").textContent = "LOTUS did not come back";
            $("restarting-text").textContent = "It has not answered for 90 seconds. Check the service: on Windows run Get-Service LOTUS and read the log in the logs folder of the LOTUS program folder; on Linux run systemctl status lotus.";
            return;
          }
          setTimeout(poll, 1000);
        }
        setTimeout(poll, 1000);
      }).catch(function (e) {
        if (e.status === 401) { signedOut(); return; }
        toast(e.message, "bad");
      });
    });
  }
  $("restart-now").addEventListener("click", restartService);
  $("side-restart-btn").addEventListener("click", restartService);
  $("server-restart").addEventListener("click", restartService);

  // The menu is a drawer on a narrow screen: the button opens it; a link, the dimmed page or Esc close it.
  function closeDrawer() {
    document.body.classList.remove("drawer-open");
    $("scrim").hidden = true;
    $("menu-btn").setAttribute("aria-expanded", "false");
  }
  function openDrawer() {
    document.body.classList.add("drawer-open");
    $("scrim").hidden = false;
    $("menu-btn").setAttribute("aria-expanded", "true");
    var cur = document.querySelector('#nav a[aria-current="page"]') || document.querySelector("#nav a");
    if (cur) cur.focus();
  }
  $("menu-btn").addEventListener("click", function () {
    if (document.body.classList.contains("drawer-open")) closeDrawer(); else openDrawer();
  });
  $("scrim").addEventListener("click", closeDrawer);
  $("nav").addEventListener("click", function (ev) { if (ev.target.closest("a")) closeDrawer(); });
  document.addEventListener("keydown", function (ev) {
    if (ev.key === "Escape" && document.body.classList.contains("drawer-open")) { closeDrawer(); $("menu-btn").focus(); }
  });

  function signedOut() {
    csrf = ""; role = "";
    showRestartBanner([]);
    $("login").hidden = false;
    $("side").hidden = true; $("topbar").hidden = true; closeDrawer();
    document.querySelectorAll("[data-page]").forEach(function (p) { p.hidden = true; });
  }

  // ---- views ----

  function showView(name) {
    var parts = String(name).split("/"), arg = parts[1] || "";
    name = parts[0];
    view = ["sites", "listeners", "upstreams", "cache", "php", "phpsettings", "server", "logs", "config", "traffic", "users", "settings"].indexOf(name) >= 0 ? name : "dashboard";
    if ((view === "logs" || view === "config" || view === "users" || view === "settings") && role !== "admin") view = "dashboard"; // the raw files, logs and settings are for admins
    refreshBanner();
    document.querySelectorAll("[data-page]").forEach(function (p) { p.hidden = p.getAttribute("data-page") !== view; });
    document.querySelectorAll("#nav a").forEach(function (a) {
      var mine = a.getAttribute("data-view") === view || (view === "phpsettings" && a.getAttribute("data-view") === "php");
      if (mine) a.setAttribute("aria-current", "page"); else a.removeAttribute("aria-current");
    });
    var loaders = { traffic: loadTraffic, sites: loadSites, listeners: loadListeners, upstreams: loadUpstreams, settings: loadSettings, cache: loadCache, php: loadPHP, server: loadServer, logs: loadLogs, config: loadConfig, users: loadUsers, phpsettings: loadPhpSettings };
    return (loaders[view] || loadDashboard)(arg);
  }

  window.addEventListener("hashchange", function () { if (csrf) showView(location.hash.slice(1)); });

  // ---- dashboard ----

  function bytes(n) {
    if (!n) return "0 B";
    var u = ["B", "KiB", "MiB", "GiB", "TiB"], i = 0;
    while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
    return (i ? n.toFixed(1) : n) + " " + u[i];
  }

  function fillRows(id, rows, cols, emptyText) {
    var body = $(id);
    body.replaceChildren();
    if (!rows || !rows.length) {
      var tr = el("tr"), td = el("td", emptyText, "empty");
      td.colSpan = cols; tr.appendChild(td); body.appendChild(tr);
      return;
    }
    rows.forEach(function (cells) {
      var tr = el("tr");
      cells.forEach(function (c) {
        var td = el("td");
        if (c instanceof Node) td.appendChild(c); else td.textContent = c;
        tr.appendChild(td);
      });
      body.appendChild(tr);
    });
  }

  function pill(status) {
    var cls = status === "ok" ? "ok" : (status === "expiring" || status === "pending" || status === "degraded") ? "warn" : "bad";
    return el("span", status, "pill " + cls);
  }

  function stat(k, v) {
    var d = el("div", null, "stat");
    d.appendChild(el("div", k, "k")); d.appendChild(el("div", v, "v"));
    d.title = k + ": " + v; // a long text is cut at the end of the line; this shows all of it
    return d;
  }

  function renderDashboard(status, health, sites, certs) {
    $("cards").replaceChildren(
      stat("Version", status.version),
      stat("Uptime", status.uptime),
      stat("Sites", status.sites),
      stat("Configuration", "generation " + status.generation),
      stat("Memory", bytes(status.memory_bytes)),
      stat("Goroutines", status.goroutines),
      stat("Connections refused", status.rejected_connections),
      stat("Requests dropped", status.dropped_requests)
    );
    var hl = $("health");
    hl.replaceChildren();
    (health.checks || []).forEach(function (c) {
      var li = el("li");
      li.appendChild(pill(c.status));
      li.appendChild(document.createTextNode(" " + c.name + (c.detail ? ": " + c.detail : "")));
      hl.appendChild(li);
    });
    fillRows("listeners", (status.listeners || []).map(function (l) { return [l.name, l.address, l.https ? "yes" : "no"]; }), 3, "No listeners.");
    fillRows("sites", (sites || []).map(function (s) {
      return [s.name, (s.aliases || []).join(", ") || "-", (s.listeners || []).join(", ") || "-", s.tls || "off"];
    }), 4, "No sites yet.");
    fillRows("certs", (certs || []).map(function (c) {
      var act = el("span");
      if (c.managed && role === "admin") act = renewButton(c);
      return [(c.domains || []).join(", "), c.issuer || "-", c.not_after ? new Date(c.not_after).toLocaleString() : "-", pill(c.status), act];
    }), 5, "No certificates.");
  }

  // A certificate that LOTUS obtains itself (tls automatic) can be renewed here. The name asked for is the managed
  // name of the certificate, not the first domain in the list.
  function renewButton(c) {
    var b = el("button", "Renew", "btn btn-quiet");
    b.type = "button"; b.title = "Renew the certificate of " + c.name; b.setAttribute("aria-label", "Renew the certificate of " + c.name);
    b.addEventListener("click", function () {
      ask("Ask the certificate authority for a new certificate for " + c.name + " now? It can take up to a minute.", "Renew", false).then(function (yes) {
        if (!yes) return;
        b.disabled = true; b.textContent = "Renewing...";
        api("POST", "/v1/certs/renew", { domain: c.name })
          .then(function () { toast("Certificate for " + c.name + " renewed."); return loadDashboard(); })
          .catch(function (e) { if (e.status === 401) { signedOut(); return; } toast(e.message, "bad"); b.disabled = false; b.textContent = "Renew"; });
      });
    });
    return b;
  }

  function failed(e) {
    if (e.status === 401) { signedOut(); return; }
    toast(e.message, "bad");
  }

  function loadDashboard() {
    return Promise.all([api("GET", "/v1/status"), api("GET", "/v1/health"), api("GET", "/v1/sites"), api("GET", "/v1/certs")])
      .then(function (r) { renderDashboard(r[0], r[1], r[2], r[3]); })
      .catch(failed);
  }

  // ---- sites ----

  var defaultRoot = "";
  var phpBackends = [];
  var phpLabels = {};
  var defaultPHP = "";
  var listenerNames = [];
  var upstreamNames = [];
  var upstreamInfo = {};
  var cacheNames = [];
  var cacheEditing = null;
  var TEMPLATE_NAMES = { static: "Static files", php: "PHP", wordpress: "WordPress", laravel: "Laravel", symfony: "Symfony", lphp: "LPHP", drupal: "Drupal", joomla: "Joomla", proxy: "Reverse proxy" };
  var TEMPLATE_NOTES = {
    static: "Serves the files of the web directory.",
    php: "Runs .php files and sends other URLs to index.php (a front controller).",
    wordpress: "As PHP, and never runs PHP inside wp-content/uploads.",
    laravel: "As PHP, serving the public folder inside the web directory.",
    symfony: "As PHP, serving the public folder inside the project directory.",
    lphp: "As PHP, serving the public folder inside the project directory.",
    drupal: "As PHP, and never runs PHP inside sites/default/files. The web directory holds Drupal's index.php.",
    joomla: "As PHP, and never runs PHP inside images. The web directory holds Joomla's index.php.",
    proxy: "Sends every request to another server (an app on a port). No web directory is needed."
  };

  function loadSites() {
    return Promise.all([api("GET", "/v1/site-files"), api("GET", "/v1/certs").catch(function () { return []; })]).then(function (both) {
      var d = both[0], certInfo = {};
      (both[1] || []).forEach(function (c) { (c.domains || []).forEach(function (n) { certInfo[n] = c; }); if (c.site) certInfo[c.site] = c; });
      defaultRoot = d.default_root || "";
      phpBackends = d.php_backends || [];
      phpLabels = d.php_labels || {};
      defaultPHP = d.default_php || "";
      listenerNames = d.listeners || [];
      upstreamNames = d.upstreams || [];
      upstreamInfo = d.upstream_info || {};
      cacheNames = d.cache_zones || [];
      var hint = $("site-hint");
      hint.textContent = d.hint || ""; hint.hidden = !d.hint;
      var admin = role === "admin";
      $("site-add").hidden = !admin;
      var body = $("site-rows");
      body.replaceChildren();
      if (!d.entries || !d.entries.length) {
        var tr = el("tr"), td = el("td", "No sites made here yet.", "empty");
        td.colSpan = 7; tr.appendChild(td); body.appendChild(tr);
        return;
      }
      d.entries.forEach(function (s) {
        var tr = el("tr");
        tr.appendChild(el("td", s.name));
        if (!s.editable) {
          var td = el("td", "Written by hand: it is not changed here.", "empty");
          td.colSpan = 5; tr.appendChild(td);
          tr.appendChild(el("td", "-"));
        } else {
          tr.appendChild(el("td", TEMPLATE_NAMES[s.template || "static"] || s.template));
          tr.appendChild(el("td", (s.aliases || []).join(", ") || "-"));
          tr.appendChild(el("td", s.template === "proxy" ? (s.proxy_group ? "group " + s.proxy_group : s.proxy_url) : s.root));
          tr.appendChild(el("td", (s.index || []).join(", ")));
          tr.appendChild(el("td", tlsLabel(s, certInfo[s.name])));
          var act = el("td"), box = el("div", null, "row-actions");
          var ssl = el("button", "SSL", "btn btn-quiet");
          ssl.type = "button"; ssl.title = "Certificate of " + s.name; ssl.setAttribute("aria-label", "Certificate of " + s.name);
          ssl.addEventListener("click", function () { openSSL(s); });
          box.appendChild(ssl);
          if (admin) {
            var edit = el("button", "Edit", "btn btn-quiet");
            edit.type = "button"; edit.title = "Edit " + s.name; edit.setAttribute("aria-label", "Edit " + s.name);
            edit.addEventListener("click", function () { openForm(s); });
            var del = el("button", "Delete", "btn btn-danger");
            del.type = "button"; del.title = "Delete " + s.name; del.setAttribute("aria-label", "Delete " + s.name);
            del.addEventListener("click", function () { removeSite(s.name); });
            box.appendChild(edit); box.appendChild(del);
          }
          act.appendChild(box); tr.appendChild(act);
        }
        body.appendChild(tr);
      });
    }).catch(failed);
  }

  // What the TLS column says: the mode, and when the certificate ends when LOTUS holds one.
  function tlsLabel(s, c) {
    if (s.tls === "off") return "off";
    var name = s.tls === "manual" ? "own certificate" : "automatic";
    if (!c || c.status === "pending") return name + (s.tls === "automatic" ? " (waiting for the certificate)" : "");
    var until = c.not_after ? " until " + new Date(c.not_after).toLocaleDateString() : "";
    return name + until + (c.status === "expired" ? " (expired)" : c.status === "expiring" ? " (ends soon)" : "");
  }

  // The SSL panel of one site: its certificate, a Renew button for an automatic one, and a form for an own one.
  var sslSite = null;
  function openSSL(site) {
    sslSite = site;
    var card = $("site-ssl"), admin = role === "admin";
    $("ssl-title").textContent = "SSL: " + site.name;
    $("ssl-state").textContent = "Reading...";
    $("ssl-renew").hidden = true; $("ssl-form").hidden = !admin; $("ssl-errors").hidden = true;
    $("ssl-cert").value = ""; $("ssl-key").value = "";
    card.hidden = false;
    card.scrollIntoView({ block: "nearest" });
    api("GET", "/v1/site-files/" + encodeURIComponent(site.name) + "/ssl").then(function (d) {
      var until = d.not_after ? " It ends on " + new Date(d.not_after).toLocaleDateString() + "." : "";
      var text;
      if (d.mode === "off") text = "This site is served without TLS (plain HTTP). Set TLS to Automatic on the site's Edit form to get a free certificate, or install your own below.";
      else if (d.mode === "manual") text = d.found ? "This site uses a certificate you installed" + (d.issuer ? " (issued by " + d.issuer + ")" : "") + "." + until + " LOTUS does not renew it: install a new one before it ends." : "This site is set to use a certificate you installed, but LOTUS does not hold one yet. Install it below.";
      else text = d.found && d.status !== "pending" ? "LOTUS got a certificate for this site" + (d.issuer ? " from " + d.issuer : "") + "." + until + " It renews by itself about a month before the end." : "LOTUS has no certificate for this site yet. It asks the authority when the site is first visited over HTTPS, and needs the site's name to point to this server with ports 80 and 443 open. If that is all in place, press Renew.";
      if (d.status === "expired") text += " The certificate has ended.";
      $("ssl-state").textContent = text;
      $("ssl-renew").hidden = !(admin && d.mode === "automatic");
      $("ssl-renew").dataset.name = d.renew_name || site.name;
    }).catch(function (e) { if (e.status === 401) { signedOut(); return; } $("ssl-state").textContent = e.message; });
  }
  $("ssl-close").addEventListener("click", function () { $("site-ssl").hidden = true; sslSite = null; });
  $("ssl-renew").addEventListener("click", function () {
    var btn = $("ssl-renew"), name = btn.dataset.name;
    ask("Ask the certificate authority for a new certificate for " + name + " now? It can take up to a minute.", "Renew", false).then(function (yes) {
      if (!yes) return;
      btn.disabled = true; btn.textContent = "Renewing...";
      api("POST", "/v1/certs/renew", { domain: name })
        .then(function () { toast("Certificate for " + name + " renewed."); return loadSites().then(function () { if (sslSite) openSSL(sslSite); }); })
        .catch(function (e) { if (e.status === 401) { signedOut(); return; } toast(e.message, "bad"); })
        .then(function () { btn.disabled = false; btn.textContent = "Renew the certificate now"; });
    });
  });
  $("ssl-form").addEventListener("submit", function (ev) {
    ev.preventDefault();
    if (!sslSite) return;
    var btn = $("ssl-install"), box = $("ssl-errors"), site = sslSite;
    btn.disabled = true; box.hidden = true;
    api("PUT", "/v1/site-files/" + encodeURIComponent(site.name) + "/certificate", { certificate: $("ssl-cert").value, key: $("ssl-key").value }).then(function () {
      $("ssl-cert").value = ""; $("ssl-key").value = "";
      toast("Certificate installed and loaded.");
      return loadSites().then(function () { openSSL(Object.assign({}, site, { tls: "manual" })); });
    }).catch(function (e) {
      if (e.status === 401) { signedOut(); return; }
      box.replaceChildren(); box.appendChild(el("div", e.message)); box.hidden = false;
    }).then(function () { btn.disabled = false; });
  });

  function showErrors(e) {
    var box = $("site-errors");
    box.replaceChildren();
    box.appendChild(el("div", e.message));
    var list = e.data && e.data.diagnostics;
    if (Array.isArray(list) && list.length) {
      var ul = el("ul");
      list.slice(0, 8).forEach(function (d) {
        ul.appendChild(el("li", (d.where ? d.where + ": " : "") + d.message + (d.hint ? " (" + d.hint + ")" : "")));
      });
      box.appendChild(ul);
    }
    box.hidden = false;
  }

  function openForm(site) {
    editing = site ? site.name : null;
    editingSite = site || null;
    $("site-form-title").textContent = site ? "Edit " + site.name : "Add a site";
    $("f-name").value = site ? site.name : "";
    $("f-name").readOnly = !!site;
    $("f-aliases").value = site ? (site.aliases || []).join(", ") : "";
    // A new site starts with the web directory made from its name (C:/www/<name>, /var/www/<name> on Linux); the box follows the name until
    // the person types in the box themselves. An existing site shows the directory it has.
    if (site) {
      $("f-root").value = site.root;
      $("f-root").removeAttribute("data-auto");
    } else {
      $("f-root").value = autoRoot("");
      $("f-root").setAttribute("data-auto", $("f-root").value);
    }
    $("f-root").placeholder = autoRoot("example.com");
    $("f-index").value = site ? (site.index || []).join(", ") : "index.html";
    $("f-tls").value = site ? site.tls : "off";
    $("f-create").checked = !site;
    fillAdvanced(site || {});
    $("site-errors").hidden = true;
    $("site-form").hidden = false;
    $("f-name").focus();
  }

  function setSel(id, v) { $(id).value = v || ""; }

  function fillAdvanced(s) {
    setSel("f-template", s.template || "static");
    var sel = $("f-php");
    sel.replaceChildren();
    var names = phpBackends.slice();
    if (s.php_backend && names.indexOf(s.php_backend) < 0) names.push(s.php_backend);
    names.forEach(function (n) { var o = el("option", (phpLabels[n] || n) + (n === defaultPHP ? " - default" : "")); o.value = n; sel.appendChild(o); });
    if (!names.length) { var none = el("option", "(no php_backend in the configuration)"); none.value = ""; sel.appendChild(none); }
    setSel("f-php", s.php_backend || defaultPHP);
    $("f-proxy").value = s.proxy_url || "";
    var gsel = $("f-group");
    gsel.replaceChildren();
    var groups = upstreamNames.slice();
    if (s.proxy_group && groups.indexOf(s.proxy_group) < 0) groups.push(s.proxy_group);
    groups.forEach(function (n) { var o = el("option", n); o.value = n; gsel.appendChild(o); });
    gsel.value = s.proxy_group || (groups.length ? groups[0] : "");
    setSel("f-proxy-mode", s.proxy_group ? "group" : "ip");
    var csel = $("f-cachezone");
    csel.replaceChildren();
    var nocache = el("option", "No cache"); nocache.value = ""; csel.appendChild(nocache);
    var zones = cacheNames.slice();
    if (s.cache_zone && zones.indexOf(s.cache_zone) < 0) zones.push(s.cache_zone);
    zones.forEach(function (n) { var o = el("option", "Zone " + n); o.value = n; csel.appendChild(o); });
    csel.value = s.cache_zone || "";
    $("f-cachettl").value = s.cache_ttl || ""; $("f-cachestale").value = s.cache_stale || "";
    $("f-rate").value = s.rate_requests || 0;
    setSel("f-per", s.rate_per || "1s");
    $("f-burst").value = s.rate_burst || 0;
    setSel("f-compression", s.compression);
    setSel("f-headers", s.security_headers);
    setSel("f-symlinks", s.symlinks);
    setSel("f-dotfiles", s.dotfiles);
    $("f-htaccess").checked = !!s.htaccess;
    $("f-listeners").value = (s.listeners || []).join(", ");
    $("f-listeners").placeholder = listenerNames.join(", ");
    var ep = s.error_pages || {};
    $("f-e403").value = ep["403"] || ""; $("f-e404").value = ep["404"] || ""; $("f-e500").value = ep["500"] || "";
    $("f-alog").value = s.access_log || ""; $("f-elog").value = s.error_log || "";
    showTemplate();
  }

  // The fields a type of site needs: PHP types a backend, a proxy an address and no web directory.
  function showTemplate() {
    var t = $("f-template").value, isPHP = /^(php|wordpress|laravel|symfony|lphp|drupal|joomla)$/.test(t);
    $("f-template-note").textContent = TEMPLATE_NOTES[t] || "";
    $("f-files").hidden = t === "proxy";
    $("f-root").required = t !== "proxy";
    $("f-php-wrap").hidden = !isPHP;
    $("f-proxy-wrap").hidden = t !== "proxy";
    var grouped = $("f-proxy-mode").value === "group";
    $("f-proxy-one").hidden = grouped;
    $("f-proxy-group").hidden = !grouped;
    var gv = $("f-group").value, gi = $("f-group-info"), g = upstreamInfo[gv];
    $("f-group-none").hidden = !grouped || upstreamNames.length > 0 || !!gv;
    gi.hidden = !grouped || !gv;
    gi.textContent = !grouped || !gv ? "" : g
      ? "Requests are spread over " + g.servers.length + " server" + (g.servers.length === 1 ? "" : "s") + " (" + g.balance.replace("_", " ") + "): " + g.servers.join(", ") + ". Change the group on the Load Balancer page."
      : "The servers of this group are set on the Load Balancer page.";
    $("f-group").required = t === "proxy" && grouped;
    $("f-proxy").required = t === "proxy" && !grouped;
    var cacheable = isPHP || t === "proxy", zoned = $("f-cachezone").value !== "";
    $("f-cache-wrap").hidden = !cacheable;
    $("f-cache-more").hidden = !cacheable || !zoned;
    var ch = $("f-cache-hint");
    ch.hidden = !cacheable || zoned || cacheNames.length > 0;
    ch.textContent = "There is no cache zone yet. Make one on the Cache page, then pick it here.";
    $("f-root-wrap").hidden = !!editing || t === "proxy";
    if (!editing && isPHP && $("f-index").value === "index.html") $("f-index").value = "index.php, index.html";
    if (!editing && !isPHP && $("f-index").value === "index.php, index.html") $("f-index").value = "index.html";
  }
  $("f-template").addEventListener("change", showTemplate);
  $("f-group").addEventListener("change", showTemplate);
  $("f-proxy-mode").addEventListener("change", showTemplate);
  $("f-cachezone").addEventListener("change", showTemplate);

  function advancedBody() {
    var ep = {};
    [["403", "f-e403"], ["404", "f-e404"], ["500", "f-e500"]].forEach(function (p) {
      var v = $(p[1]).value.trim(); if (v) ep[p[0]] = v;
    });
    var t = $("f-template").value;
    return {
      template: t,
      php_backend: $("f-php-wrap").hidden ? "" : $("f-php").value,
      proxy_url: t === "proxy" && $("f-proxy-mode").value === "ip" ? $("f-proxy").value.trim() : "",
      proxy_group: t === "proxy" && $("f-proxy-mode").value === "group" ? $("f-group").value : "",
      cache_zone: $("f-cache-wrap").hidden ? "" : $("f-cachezone").value,
      cache_ttl: $("f-cache-wrap").hidden || $("f-cachezone").value === "" ? "" : $("f-cachettl").value.trim(),
      cache_stale: $("f-cache-wrap").hidden || $("f-cachezone").value === "" ? "" : $("f-cachestale").value.trim(),
      rate_requests: parseInt($("f-rate").value, 10) || 0,
      rate_per: $("f-per").value,
      rate_burst: parseInt($("f-burst").value, 10) || 0,
      compression: $("f-compression").value,
      security_headers: $("f-headers").value,
      symlinks: $("f-symlinks").value,
      dotfiles: $("f-dotfiles").value,
      htaccess: $("f-htaccess").checked,
      listeners: splitList($("f-listeners").value),
      error_pages: ep,
      access_log: $("f-alog").value.trim(),
      error_log: $("f-elog").value.trim()
    };
  }

  function closeForm() { $("site-form").hidden = true; editing = null; }

  function splitList(v) {
    return v.split(",").map(function (s) { return s.trim(); }).filter(function (s) { return s !== ""; });
  }

  $("site-add").addEventListener("click", function () { openForm(null); });
  $("site-cancel").addEventListener("click", closeForm);

  // The web directory of a new site: the default base (the part of default_root before NAME, C:/www on Windows)
  // plus the site name as the folder. Only letters, digits, dot and dash are kept, as the server requires of a name.
  function autoRoot(name) {
    var base = (defaultRoot || "C:/www/NAME").replace(/NAME$/, "").replace(/\/+$/, "");
    return base + "/" + name.trim().toLowerCase().replace(/[^a-z0-9.-]/g, "");
  }

  // Typing a new name rebuilds the web directory, until the person changes that field.
  $("f-name").addEventListener("input", function () {
    if (editing) return;
    var root = $("f-root");
    if (root.value === "" || root.value === root.getAttribute("data-auto")) {
      var v = autoRoot($("f-name").value);
      root.value = v; root.setAttribute("data-auto", v);
    }
  });

  $("site-form").addEventListener("submit", function (ev) {
    ev.preventDefault();
    var btn = $("site-save");
    var body = advancedBody();
    body.name = $("f-name").value.trim(); body.aliases = splitList($("f-aliases").value);
    body.root = $("f-template").value === "proxy" ? "" : $("f-root").value.trim();
    body.index = splitList($("f-index").value); body.tls = $("f-tls").value;
    if (body.tls === "manual" && editingSite) { body.certificate = editingSite.certificate || ""; body.certificate_key = editingSite.certificate_key || ""; }
    var req;
    if (editing) {
      delete body.name;
      req = api("PUT", "/v1/site-files/" + encodeURIComponent(editing), body);
    } else {
      body.create_root = $("f-create").checked;
      req = api("POST", "/v1/site-files", body);
    }
    btn.disabled = true; $("site-errors").hidden = true;
    req.then(function () {
      toast(editing ? "Site saved and loaded." : "Site added and loaded.");
      closeForm();
      return loadSites();
    }).catch(function (e) {
      if (e.status === 401) { signedOut(); return; }
      showErrors(e);
    }).then(function () { btn.disabled = false; });
  });

  function removeSite(name) {
    ask("Delete the site " + name + "? Its web directory is not touched.", "Delete").then(function (yes) {
      if (!yes) return;
      api("DELETE", "/v1/site-files/" + encodeURIComponent(name))
        .then(function () { toast("Site " + name + " deleted."); return loadSites(); })
        .catch(failed);
    });
  }

  // ---- live traffic ----

  var trafficTimer = null;
  var samples = [];      // the last readings: {t: seconds, total, bytes, errors, sites: {name: {requests, bytes}}, raw}
  var MAX_SAMPLES = 60;  // 3 minutes at one reading every 3 seconds
  var SVGNS = "http://www.w3.org/2000/svg";

  function rate(a, b, key) { var dt = b.t - a.t; return dt > 0 ? Math.max(0, (b[key] - a[key]) / dt) : 0; }

  function fmtRate(n) { return n >= 100 ? Math.round(n).toString() : n.toFixed(n >= 10 ? 1 : 2); }

  function drawChart(id, values, format) {
    var svg = $(id);
    svg.replaceChildren();
    if (values.length < 2) return;
    var max = Math.max.apply(null, values.concat([0.0001])), w = 300, h = 70, pts = [];
    values.forEach(function (v, i) { pts.push((i * w / (MAX_SAMPLES - 1)).toFixed(1) + "," + (h - 4 - (v / max) * (h - 10)).toFixed(1)); });
    var last = pts[pts.length - 1].split(",")[0];
    var area = document.createElementNS(SVGNS, "polygon");
    area.setAttribute("class", "area"); area.setAttribute("points", "0," + h + " " + pts.join(" ") + " " + last + "," + h);
    var line = document.createElementNS(SVGNS, "polyline");
    line.setAttribute("class", "line"); line.setAttribute("points", pts.join(" "));
    svg.appendChild(area); svg.appendChild(line);
    var cap = svg.parentNode.querySelector("figcaption .now");
    if (!cap) { cap = el("span", "", "now"); svg.parentNode.querySelector("figcaption").appendChild(cap); }
    cap.textContent = "  " + format(values[values.length - 1]) + " now, peak " + format(max);
  }

  function renderTraffic() {
    if (samples.length < 1) return;
    var cur = samples[samples.length - 1], prev = samples[samples.length - 2] || cur;
    var reqRates = [], byteRates = [], errRates = [];
    for (var i = 1; i < samples.length; i++) {
      reqRates.push(rate(samples[i - 1], samples[i], "total"));
      byteRates.push(rate(samples[i - 1], samples[i], "bytes"));
      errRates.push(rate(samples[i - 1], samples[i], "errors"));
    }
    drawChart("chart-req", reqRates, function (v) { return fmtRate(v) + "/s"; });
    drawChart("chart-bytes", byteRates, function (v) { return bytes(v) + "/s"; });
    drawChart("chart-err", errRates, function (v) { return fmtRate(v) + "/s"; });

    var raw = cur.raw;
    var errShare = cur.total > 0 ? (cur.errors / cur.total * 100) : 0;
    $("traffic-cards").replaceChildren(
      stat("Requests per second", fmtRate(rate(prev, cur, "total"))),
      stat("Data sent per second", bytes(rate(prev, cur, "bytes")) + "/s"),
      stat("Open connections", raw.connections + " of " + raw.connection_limit),
      stat("Errors since start", errShare.toFixed(1) + "% of " + cur.total),
      stat("Refused connections", raw.rejected),
      stat("Dropped requests", raw.dropped)
    );

    var rows = [];
    var all = (raw.sites || []).concat([raw.unrouted]);
    all.forEach(function (s) {
      if (s.name === "" && s.requests === 0) return;
      var name = s.name === "" ? "(no site matched)" : s.name;
      var p = prev.sites[s.name] || { requests: s.requests, bytes: s.bytes };
      var dt = cur.t - prev.t;
      var rps = dt > 0 ? Math.max(0, (s.requests - p.requests) / dt) : 0;
      var bps = dt > 0 ? Math.max(0, (s.bytes - p.bytes) / dt) : 0;
      var avg = s.requests > 0 ? (s.latency_seconds / s.requests * 1000).toFixed(1) + " ms" : "-";
      var c = s.class || [];
      rows.push([name, fmtRate(rps), bytes(bps) + "/s", c[1] || 0, c[2] || 0, c[3] || 0, c[4] || 0, avg, s.rate_limited || 0]);
    });
    fillRows("traffic-rows", rows, 9, "No sites yet.");
    document.querySelectorAll("#traffic-rows td:not(:first-child)").forEach(function (td) { td.classList.add("num"); });
  }

  function readTraffic() {
    return api("GET", "/v1/traffic").then(function (d) {
      var errors = 0, total = 0, byteSum = 0, map = {};
      (d.sites || []).concat([d.unrouted]).forEach(function (s) {
        var c = s.class || [];
        total += s.requests; byteSum += s.bytes; errors += (c[3] || 0) + (c[4] || 0);
        map[s.name] = { requests: s.requests, bytes: s.bytes };
      });
      samples.push({ t: d.time_ms / 1000, total: total, bytes: byteSum, errors: errors, sites: map, raw: d });
      if (samples.length > MAX_SAMPLES) samples.shift();
      $("traffic-state").textContent = "Updating every 3 seconds";
      renderTraffic();
    }).catch(function (e) {
      if (e.status === 401) { stopTraffic(); signedOut(); return; }
      $("traffic-state").textContent = "Could not read the figures: " + e.message;
    });
  }

  function stopTraffic() { if (trafficTimer) { clearInterval(trafficTimer); trafficTimer = null; } }

  function loadTraffic() {
    stopTraffic();
    samples = [];
    var first = readTraffic();
    // Poll only while this page is open and the browser tab is visible.
    trafficTimer = setInterval(function () {
      if (view !== "traffic" || !csrf) { stopTraffic(); return; }
      if (!document.hidden) readTraffic();
    }, 3000);
    return first;
  }

  // ---- cache ----

  function loadCache() {
    refreshCacheZones();
    return api("GET", "/v1/cache").then(function (zones) {
      fillRows("cache-rows", (zones || []).map(function (z) {
        return [z.zone, z.entries, bytes(z.bytes) + " of " + bytes(z.max_bytes), z.hits, z.misses, z.stale, z.evictions, z.purged];
      }), 8, "Nothing is running yet. Add a zone above.");
      var extra = (zones || []).filter(function (z) {
        return z.disk_on || z.revalidated || z.updating || z.refreshes || z.refreshes_skipped;
      });
      $("cache-more").hidden = !extra.length;
      fillRows("cache-more-rows", extra.map(function (z) {
        var dash = function (v) { return v || 0; };
        return [z.zone,
          z.disk_on ? dash(z.disk_entries) + (z.disk_scanning ? " (scanning)" : "") : "-",
          z.disk_on ? bytes(z.disk_bytes || 0) + " of " + bytes(z.disk_max_bytes || 0) : "-",
          z.disk_on ? dash(z.disk_hits) : "-", z.disk_on ? dash(z.disk_writes) : "-",
          z.disk_on ? dash(z.disk_dropped) : "-", z.disk_on ? dash(z.disk_errors) : "-", z.disk_on ? dash(z.disk_corrupt) : "-",
          dash(z.revalidated), dash(z.updating), dash(z.refreshes), dash(z.refreshes_skipped)];
      }), 12, "");
      var sel = $("p-zone");
      sel.replaceChildren();
      (zones || []).forEach(function (z) { var o = el("option", z.zone); o.value = z.zone; sel.appendChild(o); });
      $("purge-form").hidden = role !== "admin" || !zones || !zones.length;
    }).catch(failed);
  }

  function refreshCacheZones() {
    return api("GET", "/v1/cache-zones").then(function (data) {
      var canEdit = role === "admin" && data.editable;
      $("cache-add").hidden = !canEdit;
      if (!canEdit) closeCacheForm();
      var rows = (data.zones || []).map(function (z) {
        var act = el("div", null, "row-actions");
        if (z.source === "managed" && canEdit) {
          var edit = el("button", "Edit", "btn btn-quiet");
          edit.type = "button"; edit.setAttribute("aria-label", "Edit the zone " + z.name);
          edit.addEventListener("click", function () { openCacheForm(z); });
          var del = el("button", "Delete", "btn btn-danger");
          del.type = "button"; del.setAttribute("aria-label", "Delete the zone " + z.name);
          del.addEventListener("click", function () { deleteCacheZone(z); });
          act.appendChild(edit); act.appendChild(del);
        } else if (z.source === "config" && role === "admin") {
          act.appendChild(el("span", "In a configuration file on the server", "muted"));
        }
        return [z.name, z.max_size, z.max_entry_size, (z.used_by || []).length ? z.used_by.join(", ") : "-", z.source === "managed" ? "Here" : "A configuration file", act];
      });
      fillRows("cz-rows", rows, 6, "No zones yet. A zone lets PHP and proxy sites keep their answers in memory.");
    }).catch(failed);
  }

  function openCacheForm(z) {
    cacheEditing = z ? z.name : null;
    $("cz-form-title").textContent = z ? "Edit " + z.name : "Add a zone";
    $("cz-name").value = z ? z.name : ""; $("cz-name").readOnly = !!z;
    var sp = z && z.spec ? z.spec : {};
    $("cz-size").value = sp.max_size || ""; $("cz-entry").value = sp.max_entry_size || "";
    $("cz-errors").hidden = true;
    $("cz-form").hidden = false;
    (z ? $("cz-size") : $("cz-name")).focus();
  }

  function closeCacheForm() { $("cz-form").hidden = true; cacheEditing = null; }

  $("cache-add").addEventListener("click", function () { openCacheForm(null); });
  $("cz-cancel").addEventListener("click", closeCacheForm);

  $("cz-form").addEventListener("submit", function (ev) {
    ev.preventDefault();
    var name = cacheEditing || $("cz-name").value.trim();
    var btn = $("cz-save");
    btn.disabled = true; $("cz-errors").hidden = true;
    var body = {};
    if ($("cz-size").value.trim()) body.max_size = $("cz-size").value.trim();
    if ($("cz-entry").value.trim()) body.max_entry_size = $("cz-entry").value.trim();
    api("PUT", "/v1/cache-zones/" + encodeURIComponent(name), body).then(function () {
      toast(cacheEditing ? "Zone changed and applied." : "Zone added and applied.");
      closeCacheForm();
      return loadCache();
    }).catch(function (e) {
      if (e.status === 401) { signedOut(); return; }
      var box = $("cz-errors"); box.replaceChildren();
      box.appendChild(el("div", e.message));
      var list = e.data && e.data.diagnostics;
      if (Array.isArray(list)) list.slice(0, 6).forEach(function (d) { box.appendChild(el("div", (d.where ? d.where + ": " : "") + d.message)); });
      box.hidden = false;
    }).then(function () { btn.disabled = false; });
  });

  function deleteCacheZone(z) {
    if ((z.used_by || []).length) { toast("The zone " + z.name + " is used by " + z.used_by.join(", ") + ". Change those sites first.", "bad"); return; }
    ask("Delete the zone " + z.name + "? Everything stored in it is dropped; no site uses it.", "Delete").then(function (yes) {
      if (!yes) return;
      api("DELETE", "/v1/cache-zones/" + encodeURIComponent(z.name))
        .then(function () { toast("Zone " + z.name + " deleted."); return loadCache(); })
        .catch(function (e) { if (e.status === 401) { signedOut(); return; } toast(e.message, "bad"); });
    });
  }

  function syncPurgeForm() { $("p-path-wrap").hidden = $("p-what").value === "all"; }
  $("p-what").addEventListener("change", syncPurgeForm);
  $("cache-refresh").addEventListener("click", function () { loadCache(); });

  $("purge-form").addEventListener("submit", function (ev) {
    ev.preventDefault();
    var what = $("p-what").value, body = { zone: $("p-zone").value, host: $("p-host").value.trim() };
    if (what === "all") body.all = true; else body[what] = $("p-path").value.trim();
    var btn = $("purge-go"), box = $("purge-errors");
    function purge() {
      btn.disabled = true; box.hidden = true;
      api("POST", "/v1/cache/purge", body)
        .then(function (r) { toast(r.purged + " stored response(s) removed."); return loadCache(); })
        .catch(function (e) {
          if (e.status === 401) { signedOut(); return; }
          box.textContent = e.message; box.hidden = false;
        })
        .then(function () { btn.disabled = false; });
    }
    if (what === "all") ask("Remove everything stored in the zone " + body.zone + "?", "Remove all").then(function (yes) { if (yes) purge(); });
    else purge();
  });

  // ---- php ----

  var poolEditing = null;
  var poolList = [];
  var phpInstalled = [];
  var jobTimer = null;
  var jobMakePool = false;

  // ---- php versions ----

  function loadPHPVersions() {
    var admin = role === "admin";
    return api("GET", "/v1/php-versions").then(function (d) {
      var rt = $("pv-runtime");
      rt.replaceChildren();
      if (d.supported && !d.runtime_ok) {
        rt.appendChild(el("div", d.runtime_message));
        var a = el("a", "Download the Visual C++ Redistributable (x64)");
        a.href = "https://aka.ms/vs/17/release/vc_redist.x64.exe"; a.rel = "noopener noreferrer"; a.target = "_blank";
        rt.appendChild(a);
      }
      rt.hidden = !(d.supported && !d.runtime_ok);
      $("pv-unsupported").hidden = d.supported;
      var pkg = d.kind === "packages";
      $("pv-avail-head").textContent = pkg ? "On this server, or from the package manager" : "Available from windows.php.net";
      $("pv-note-zip").hidden = pkg; $("pv-note-pkg").hidden = !pkg;
      var feed = $("pv-feed");
      feed.textContent = d.feed_error ? "Could not read the list of versions: " + d.feed_error : "";
      feed.hidden = !d.feed_error;

      phpInstalled = d.installed || [];
      var defPool = d.default_pool || "";
      fillRows("pv-installed", phpInstalled.map(function (v) {
        var box = el("div", null, "row-actions");
        var settings = el("button", "Settings", "btn btn-quiet");
        settings.type = "button"; settings.setAttribute("aria-label", "Settings and extensions of PHP " + v.version);
        settings.addEventListener("click", function () { location.hash = "#phpsettings/" + encodeURIComponent(v.version); });
        box.appendChild(settings);
        if (admin) {
          var mk = el("button", "Make pool", "btn btn-quiet");
          mk.type = "button"; mk.setAttribute("aria-label", "Make a pool for PHP " + v.version);
          mk.addEventListener("click", function () {
            act_(mk, api("POST", "/v1/php-versions/" + encodeURIComponent(v.version) + "/pool", {}), "Pool made.", loadPHP);
          });
          var rm = el("button", "Remove", "btn btn-danger");
          rm.type = "button"; rm.setAttribute("aria-label", "Remove PHP " + v.version);
          rm.addEventListener("click", function () {
            ask(pkg ? "Stop using PHP " + v.version + "? The system's package stays installed." : "Remove PHP " + v.version + "? Its folder is deleted.", pkg ? "Stop using" : "Remove").then(function (yes) {
              if (!yes) return;
              act_(rm, api("DELETE", "/v1/php-versions/" + encodeURIComponent(v.version)), "PHP " + v.version + " removed.", loadPHPVersions);
            });
          });
          var first = (v.pools || [])[0];
          if (first && (v.pools || []).indexOf(defPool) < 0) {
            var df = el("button", "Make default", "btn btn-quiet");
            df.type = "button"; df.setAttribute("aria-label", "Make PHP " + v.version + " the default");
            df.addEventListener("click", function () { setDefaultPool(df, first); });
            box.appendChild(df);
          }
          box.appendChild(mk); box.appendChild(rm);
        }
        if (v.found) { // a PHP LOTUS did not install: only the ini copy is LOTUS's
          var rmf = box.querySelector(".btn-danger");
          if (rmf) {
            rmf.textContent = "Forget";
            rmf.setAttribute("aria-label", "Forget PHP " + v.version);
            var rmf2 = rmf.cloneNode(true); // drop the click handler made above
            rmf.replaceWith(rmf2);
            rmf2.addEventListener("click", function () {
              ask("Forget PHP " + v.version + "? LOTUS stops using it and deletes only its own php.ini copy. The PHP in " + v.php_dir + " is not touched.", "Forget").then(function (yes) {
                if (!yes) return;
                act_(rmf2, api("DELETE", "/v1/php-versions/" + encodeURIComponent(v.version)), "PHP " + v.version + " forgotten.", loadPHPVersions);
              });
            });
          }
        }
        var poolCell = el("span", null);
        (v.pools || []).forEach(function (n, i) {
          if (i) poolCell.appendChild(document.createTextNode(", "));
          poolCell.appendChild(document.createTextNode(n));
          if (n === defPool) { poolCell.appendChild(document.createTextNode(" ")); poolCell.appendChild(el("span", "default", "pill ok")); }
        });
        if (!(v.pools || []).length) poolCell.textContent = "-";
        var where = v.found ? v.php_dir + " (found; LOTUS's php.ini copy is in " + v.dir + ")" : v.dir;
        return ["PHP " + v.version, poolCell, where, box];
      }), 4, d.supported ? "No PHP installed here yet. Install one below." : "-");

      var det = d.detected || [];
      $("pv-detected-wrap").hidden = !det.length;
      fillRows("pv-detected", det.map(function (x) {
        var cell = el("span", "-");
        if (admin && d.runtime_ok) {
          cell = el("button", "Use", "btn");
          cell.type = "button"; cell.setAttribute("aria-label", "Use PHP " + x.version + " in " + x.dir);
          cell.addEventListener("click", function () { useDetected(x, cell); });
        }
        var from = el("div"); from.appendChild(document.createTextNode(x.source));
        if (x.writable) {
          from.appendChild(el("div", "Ordinary users can change files in this folder. The service runs PHP as SYSTEM, so anyone who can replace php-cgi.exe there could run code as SYSTEM.", "error"));
        }
        return ["PHP " + x.version, x.dir, from, cell];
      }), 4, "-");

      fillRows("pv-available", (d.available || []).map(function (a) {
        var cell;
        if (a.installed) cell = el("span", "Installed", "pill ok");
        else if (!admin || !d.runtime_ok) cell = el("span", "-");
        else {
          cell = el("button", a.found ? "Use" : "Install", "btn");
          cell.type = "button"; cell.setAttribute("aria-label", (a.found ? "Use PHP " : "Install PHP ") + a.version);
          if (!a.found && !d.can_install) {
            cell.disabled = true;
            cell.classList.add("blocked");
            cell.title = "The LOTUS service does not run as root and the install helper (lotus-php-install.path) is not set up, so it can't install packages. Install the package yourself, then press Refresh.";
          }
          cell.addEventListener("click", function () { startInstall(a.version, cell); });
        }
        return ["PHP " + a.branch, a.version, a.size ? Math.round(a.size / 1048576) + " MB" : "-", cell];
      }), 4, d.supported ? "No list of versions." : "-");
      $("pv-noroot").hidden = !(admin && d.supported && !d.can_install);
      loadRepo(d, admin);
      $("pv-mkpool").parentNode.hidden = !d.supported || !admin;

      var fills = $("pl-fills");
      fills.querySelectorAll("[data-version]").forEach(function (b) { b.remove(); });
      phpInstalled.forEach(function (v) {
        var b = el("button", "PHP " + v.version, "btn btn-quiet");
        b.type = "button"; b.setAttribute("data-version", v.version);
        b.addEventListener("click", function () { $("pl-command").value = v.exe.replace(/\\/g, "/"); $("pl-ini").value = v.ini.replace(/\\/g, "/"); });
        fills.appendChild(b);
      });
      if (d.job && d.job.state === "running") watchJob(d.job.id, "pv", afterInstall);
    }).catch(failed);
  }

  // The extra PHP repository (Debian and Ubuntu): the card says what it is, and offers the button only when the
  // repository has packages for this release and the panel can add it. It asks the network, so it is its own call.
  function loadRepo(d, admin) {
    var card = $("pv-repo");
    if (d.kind !== "packages" || !d.supported) { card.hidden = true; return; }
    api("GET", "/v1/php-repo").then(function (r) {
      var text = $("pv-repo-text"), btn = $("pv-repo-add");
      btn.hidden = true;
      if (r.enabled) {
        card.hidden = false;
        text.textContent = "The repository of Ondřej Surý is added (" + r.distro + "). The versions it carries are in the list below.";
        return;
      }
      if (!r.available && !r.reason) { card.hidden = true; return; }
      card.hidden = false;
      if (!r.available) { text.textContent = r.reason; return; }
      text.textContent = "Your " + r.distro + " offers only its own PHP version. Ondřej Surý's repository (a PPA on Ubuntu, packages.sury.org on Debian) carries the others. Adding it lets this server install software from that repository, as root, now and in every later update, so add it only if you trust it. Nothing is installed until you press Install on a version.";
      if (admin) {
        btn.hidden = false;
        btn.disabled = !r.can_add;
        btn.classList.toggle("blocked", !r.can_add);
        btn.title = r.can_add ? "" : "The LOTUS service does not run as root and the install helper (lotus-php-install.path) is not set up.";
      }
    }).catch(function () { card.hidden = true; });
  }

  function addRepo() {
    ask("Add Ondřej Surý's PHP repository to this server? The server will then install and update software from it, as root. It adds more PHP versions to the list. Add it only if you trust that repository.", "Add repository").then(function (yes) {
      if (!yes) return;
      var btn = $("pv-repo-add");
      btn.disabled = true;
      api("POST", "/v1/php-repo", {}).then(function (r) {
        watchJob(r.job, "pv", afterInstall);
      }).catch(function (e) {
        if (e.status === 401) { signedOut(); return; }
        toast(e.message, "bad");
      }).then(function () { btn.disabled = false; });
    });
  }
  $("pv-repo-add").addEventListener("click", addRepo);

  // useDetected registers a PHP that is already on the computer. The server is told its token, never a path.
  function useDetected(x, btn) {
    var go = function () {
      btn.disabled = true;
      api("POST", "/v1/php-versions/use", { token: x.token }).then(function (r) {
        watchJob(r.job, "pv", afterInstall);
      }).catch(function (e) {
        if (e.status === 401) { signedOut(); return; }
        toast(e.message, "bad");
      }).then(function () { btn.disabled = false; });
    };
    if (!x.writable) { go(); return; }
    ask("Ordinary users can change files in " + x.dir + ". The service runs PHP as SYSTEM, so anyone who can replace php-cgi.exe there could run code as SYSTEM. Use this PHP anyway?", "Use anyway").then(function (yes) { if (yes) go(); });
  }

  function startInstall(version, btn) {
    jobMakePool = $("pv-mkpool").checked;
    btn.disabled = true;
    api("POST", "/v1/php-versions", { version: version }).then(function (r) {
      watchJob(r.job, "pv", afterInstall);
    }).catch(function (e) {
      if (e.status === 401) { signedOut(); return; }
      toast(e.message, "bad");
    }).then(function () { btn.disabled = false; });
  }

  // After an install: make the pool if it was asked for, then show the pools.
  function afterInstall(j) {
    var wants = jobMakePool && j.label.indexOf("Installing PHP") === 0;
    var after = wants
      ? api("POST", "/v1/php-versions/" + encodeURIComponent(j.version) + "/pool", {}).then(function () { toast("Pool made."); }, function (e) { toast(e.message, "bad"); })
      : Promise.resolve();
    return after.then(function () { jobMakePool = false; return loadPHP(); });
  }

  // Polls a background job every second until it ends, and shows its progress in the box with this id prefix.
  function watchJob(id, prefix, onDone) {
    if (jobTimer) clearInterval(jobTimer);
    var box = $(prefix + "-job");
    box.hidden = false;
    var tick = function () {
      api("GET", "/v1/php-jobs/" + encodeURIComponent(id)).then(function (j) {
        $(prefix + "-job-title").textContent = j.state === "failed" ? j.label + ": failed" : j.label;
        $(prefix + "-progress").value = j.state === "failed" ? 0 : j.percent;
        $(prefix + "-job-text").textContent = j.message;
        if (j.state === "running") return;
        clearInterval(jobTimer); jobTimer = null;
        if (j.state === "done") { toast(j.message + "."); box.hidden = true; return onDone(j); }
      }).catch(function (e) {
        clearInterval(jobTimer); jobTimer = null;
        if (e.status === 401) { signedOut(); return; }
        $(prefix + "-job-text").textContent = e.message;
      });
    };
    tick();
    jobTimer = setInterval(tick, 1000);
  }

  // ---- php settings page (#phpsettings/8.3.37) ----

  var iniVersion = null;
  var iniExtsEditable = true;

  function loadPhpSettings(version) {
    if (!version) { location.hash = "#php"; return Promise.resolve(); }
    iniVersion = version;
    $("ini-title").textContent = "PHP " + version + ": settings";
    var admin = role === "admin", base = "/v1/php-versions/" + encodeURIComponent(version);
    return Promise.all([api("GET", base + "/ini"), api("GET", base + "/ioncube")]).then(function (r) {
      var d = r[0];
      var fields = $("ini-fields");
      fields.replaceChildren();
      var group = "", grid = null, current = d.settings || {};
      (d.setting_info || []).forEach(function (s) {
        if (s.group !== group || !grid) {
          group = s.group;
          fields.appendChild(el("h3", group, "ini-group"));
          grid = el("div", null, "grid2 two");
          fields.appendChild(grid);
        }
        var wrap = el("div", null, "field"), lab = el("label", s.label), input;
        var raw = current[s.key], has = raw !== undefined;
        if (s.type === "switch") {
          // php.ini spells a switch many ways (1, on, true, yes); show them as On or Off.
          var val = has ? (/^(1|on|true|yes)$/i.test(raw) ? "On" : "Off") : "";
          input = el("select");
          (has ? [] : [["", "Not set (PHP default)"]]).concat([["On", "On"], ["Off", "Off"]]).forEach(function (v) { var o = el("option", v[1]); o.value = v[0]; input.appendChild(o); });
          input.value = val;
          input.setAttribute("data-orig", val);
        } else {
          input = el("input"); input.type = "text"; input.maxLength = 1000; input.spellcheck = false;
          input.value = has ? raw : "";
          input.setAttribute("data-orig", input.value);
        }
        input.id = "ini-" + s.key.replace(/[^a-z0-9]/g, "-"); input.setAttribute("data-key", s.key);
        lab.htmlFor = input.id;
        input.disabled = !admin;
        wrap.appendChild(lab); wrap.appendChild(input); wrap.appendChild(el("span", s.hint, "muted field-hint"));
        grid.appendChild(wrap);
      });
      var exts = $("ini-exts");
      exts.replaceChildren();
      iniExtsEditable = d.extensions_editable !== false;
      $("ini-ext-note").hidden = iniExtsEditable;
      (d.available || []).forEach(function (n) {
        var lab = el("label", null, "check"), cb = el("input");
        cb.type = "checkbox"; cb.checked = (d.enabled || []).indexOf(n) >= 0; cb.setAttribute("data-ext", n);
        cb.disabled = !admin || !iniExtsEditable;
        lab.appendChild(cb); lab.appendChild(document.createTextNode(" " + n)); exts.appendChild(lab);
      });
      $("ini-save").hidden = !admin;
      $("ini-ext-save").hidden = !admin || !iniExtsEditable;
      $("ini-errors").hidden = true;
      renderIon(r[1]);
    }).catch(failed);
  }

  function saveIni(settings, extensions, btn) {
    btn.disabled = true; $("ini-errors").hidden = true;
    api("PUT", "/v1/php-versions/" + encodeURIComponent(iniVersion) + "/ini", { settings: settings, extensions: extensions }).then(function (r) {
      toast("Saved." + ((r.restarted || []).length ? " Pool " + r.restarted.join(", ") + " restarted." : ""));
      return loadPhpSettings(iniVersion);
    }).catch(function (e) {
      if (e.status === 401) { signedOut(); return; }
      var box = $("ini-errors"); box.textContent = e.message; box.hidden = false;
    }).then(function () { btn.disabled = false; });
  }

  $("ini-form").addEventListener("submit", function (ev) {
    ev.preventDefault();
    var settings = {};
    $("ini-fields").querySelectorAll("[data-key]").forEach(function (i) { if (i.value !== i.getAttribute("data-orig")) settings[i.getAttribute("data-key")] = i.value; });
    if (!Object.keys(settings).length) { toast("Nothing changed."); return; }
    saveIni(settings, {}, $("ini-save"));
  });

  $("ini-ext-save").addEventListener("click", function () {
    var extensions = {};
    $("ini-exts").querySelectorAll("[data-ext]").forEach(function (i) { if (!i.disabled) extensions[i.getAttribute("data-ext")] = i.checked; });
    saveIni({}, extensions, $("ini-ext-save"));
  });

  // ionCube Loader card
  function renderIon(st) {
    var admin = role === "admin";
    $("ic-state").textContent = !st.available ? st.message : st.enabled ? "Enabled: PHP loads the ionCube Loader." : st.downloaded ? "Downloaded, but not enabled." : "Not installed.";
    $("ic-install").hidden = !(admin && st.available && !st.downloaded);
    $("ic-enable").hidden = !(admin && st.available && st.downloaded && !st.enabled);
    $("ic-disable").hidden = !(admin && st.available && st.enabled);
  }

  function refreshIon() {
    return api("GET", "/v1/php-versions/" + encodeURIComponent(iniVersion) + "/ioncube").then(renderIon).catch(failed);
  }

  function ionAction(action, btn) {
    btn.disabled = true;
    api("POST", "/v1/php-versions/" + encodeURIComponent(iniVersion) + "/ioncube", { action: action }).then(function (r) {
      if (r.job) { watchJob(r.job, "ic", refreshIon); return; }
      toast("ionCube Loader " + (action === "enable" ? "enabled." : "disabled.") + ((r.restarted || []).length ? " Pool " + r.restarted.join(", ") + " restarted." : ""));
      return refreshIon();
    }).catch(function (e) {
      if (e.status === 401) { signedOut(); return; }
      toast(e.message, "bad");
    }).then(function () { btn.disabled = false; });
  }
  $("ic-install").addEventListener("click", function () { ionAction("install", $("ic-install")); });
  $("ic-enable").addEventListener("click", function () { ionAction("enable", $("ic-enable")); });
  $("ic-disable").addEventListener("click", function () { ionAction("disable", $("ic-disable")); });

  function loadPHP() {
    var admin = role === "admin";
    loadPHPVersions();
    $("pool-add").hidden = !admin;
    return Promise.all([api("GET", "/v1/php"), api("GET", "/v1/php-pools")]).then(function (r) {
      var pools = r[0] || [], set = r[1], canRestart = set.can_restart && admin;
      fillRows("php-rows", pools.map(function (p) {
        var state = p.alive === p.processes ? el("span", p.alive + " of " + p.processes, "pill ok") : el("span", p.alive + " of " + p.processes, "pill warn");
        var act = el("div", null, "row-actions");
        if (canRestart) {
          var b = el("button", "Restart", "btn btn-quiet");
          b.type = "button"; b.setAttribute("aria-label", "Restart the pool " + p.name);
          b.addEventListener("click", function () {
            act_(b, api("POST", "/v1/php/" + encodeURIComponent(p.name) + "/restart"), "Pool " + p.name + " restarted.", loadPHP);
          });
          act.appendChild(b);
        }
        return [p.name, p.command, p.processes, state, p.restarts, act];
      }), 6, "No managed PHP pools are running.");

      poolList = set.pools || [];
      var note = $("pool-note");
      note.textContent = set.editable ? "" : "The file sites.d/00-lotus-server.conf was changed by hand, so pools can't be changed here.";
      note.hidden = set.editable;
      $("pool-add").disabled = !set.editable;
      fillRows("pool-rows", poolList.map(function (p) {
        var box = el("div", null, "row-actions");
        if (admin && set.editable) {
          var edit = el("button", "Edit", "btn btn-quiet");
          edit.type = "button"; edit.setAttribute("aria-label", "Edit the pool " + p.name);
          edit.addEventListener("click", function () { openPoolForm(p); });
          var del = el("button", "Delete", "btn btn-danger");
          del.type = "button"; del.setAttribute("aria-label", "Delete the pool " + p.name);
          del.addEventListener("click", function () { deletePool(p.name); });
          box.appendChild(edit); box.appendChild(del);
        }
        var nameCell = el("span", p.name);
        if (p.name === set.default) { nameCell.appendChild(document.createTextNode(" ")); nameCell.appendChild(el("span", "default", "pill ok")); }
        else if (admin && set.editable) {
          var mkdef = el("button", "Make default", "btn btn-quiet");
          mkdef.type = "button"; mkdef.setAttribute("aria-label", "Make the pool " + p.name + " the default");
          mkdef.addEventListener("click", function () { setDefaultPool(mkdef, p.name); });
          box.insertBefore(mkdef, box.firstChild);
        }
        return [nameCell, p.command, p.processes, p.max_requests ? p.max_requests + " requests" : "never", p.timeout + " s", box];
      }), 6, "No pools made here yet.");
    }).catch(failed);
  }
  $("php-refresh").addEventListener("click", function () { loadPHP(); });

  function setDefaultPool(btn, name) {
    act_(btn, api("PUT", "/v1/php-default", { name: name }), "The pool " + name + " is now the default for new PHP sites.", loadPHP);
  }

  // Runs a request on a button, shows a toast, and calls then() when it worked.
  function act_(btn, request, okText, then) {
    btn.disabled = true;
    request.then(function () { toast(okText); if (then) return then(); })
      .catch(function (e) { if (e.status === 401) { signedOut(); return; } toast(e.message, "bad"); })
      .then(function () { btn.disabled = false; });
  }

  function openPoolForm(p) {
    poolEditing = p ? p.name : null;
    $("pool-form-title").textContent = p ? "Edit the pool " + p.name : "Add a pool";
    $("pl-name").value = p ? p.name : "app"; $("pl-name").readOnly = !!p;
    $("pl-command").value = p ? p.command : "";
    $("pl-processes").value = p ? p.processes : 4;
    $("pl-max").value = p ? (p.max_requests || 0) : 500;
    $("pl-timeout").value = p ? p.timeout : 60;
    $("pl-ini").value = p ? (p.php_ini || "") : "";
    $("pool-errors").hidden = true;
    $("pool-form").hidden = false;
    $("pl-command").focus();
  }
  $("pool-add").addEventListener("click", function () { openPoolForm(null); });
  $("pool-cancel").addEventListener("click", function () { $("pool-form").hidden = true; poolEditing = null; });
  $("pl-xampp").addEventListener("click", function () { $("pl-command").value = "C:/xampp/php/php-cgi.exe"; });
  $("pl-path").addEventListener("click", function () { $("pl-command").value = "php-cgi"; });

  $("pool-form").addEventListener("submit", function (ev) {
    ev.preventDefault();
    var btn = $("pool-save"), name = $("pl-name").value.trim();
    var body = {
      command: $("pl-command").value.trim(), processes: parseInt($("pl-processes").value, 10) || 0,
      max_requests: parseInt($("pl-max").value, 10) || 0, timeout: parseInt($("pl-timeout").value, 10) || 0, php_ini: $("pl-ini").value.trim()
    };
    btn.disabled = true; $("pool-errors").hidden = true;
    api("PUT", "/v1/php-pools/" + encodeURIComponent(name), body).then(function () {
      toast("Pool saved and loaded.");
      $("pool-form").hidden = true; poolEditing = null;
      return loadPHP();
    }).catch(function (e) {
      if (e.status === 401) { signedOut(); return; }
      var box = $("pool-errors"); box.replaceChildren();
      box.appendChild(el("div", e.message));
      var list = e.data && e.data.diagnostics;
      if (Array.isArray(list)) list.slice(0, 6).forEach(function (d) { box.appendChild(el("div", (d.where ? d.where + ": " : "") + d.message)); });
      box.hidden = false;
    }).then(function () { btn.disabled = false; });
  });

  function deletePool(name) {
    ask("Delete the pool " + name + "? Sites that use it must be changed first.", "Delete").then(function (yes) {
      if (!yes) return;
      api("DELETE", "/v1/php-pools/" + encodeURIComponent(name))
        .then(function () { toast("Pool " + name + " deleted."); return loadPHP(); })
        .catch(function (e) { if (e.status === 401) { signedOut(); return; } toast(e.message, "bad"); });
    });
  }

  // ---- listeners ----

  var listenerEditing = null; // the name of the listener being changed, or null when adding

  // splitAddress turns "127.0.0.1:80" or "[::]:443" into {host, port}.
  function splitAddress(a) {
    var i = String(a).lastIndexOf(":");
    return i < 0 ? { host: a, port: "" } : { host: a.slice(0, i), port: a.slice(i + 1) };
  }

  function loadListeners() {
    return Promise.all([api("GET", "/v1/listeners"), api("GET", "/v1/sites")]).then(function (r) {
      var data = r[0], sites = r[1] || [], canEdit = role === "admin" && data.editable;
      $("lis-add").hidden = !canEdit;
      if (!canEdit) closeListenerForm();
      var rows = (data.listeners || []).map(function (l) {
        var on = sites.filter(function (s) { return (s.listeners || []).indexOf(l.name) >= 0; }).map(function (s) { return s.name; });
        var act = el("div", null, "row-actions");
        if (l.source === "managed" && canEdit) {
          var edit = el("button", "Edit", "btn btn-quiet");
          edit.type = "button"; edit.setAttribute("aria-label", "Edit the listener " + l.name);
          edit.addEventListener("click", function () { openListenerForm(l); });
          var del = el("button", "Delete", "btn btn-danger");
          del.type = "button"; del.setAttribute("aria-label", "Delete the listener " + l.name);
          del.addEventListener("click", function () { deleteListener(l.name); });
          act.appendChild(edit); act.appendChild(del);
        } else if (l.source === "https") {
          var a1 = el("a", "Server page"); a1.href = "#server"; act.appendChild(a1);
        } else if (l.source === "config" && role === "admin") {
          act.appendChild(el("span", "In a configuration file on the server", "muted"));
        }
        var made = { managed: "Here", https: "HTTPS setup", config: "A configuration file" }[l.source] || l.source;
        var pp = l.proxy_protocol ? "from " + (l.proxy_protocol_from || []).join(", ") : "no";
        return [l.name, l.address, l.https ? "yes" : "no", l.http3 ? "yes" : "no", pp, on.length ? on.join(", ") : "-", made, act];
      });
      fillRows("lis-rows", rows, 8, "No listeners.");
    }).catch(failed);
  }

  function updateListenerForm() {
    $("li-custom-wrap").hidden = $("li-host").value !== "custom";
    var secure = $("li-https").checked, proxied = $("li-proxy").checked;
    $("li-http3-wrap").hidden = !secure || proxied; // QUIC carries no PROXY header
    if (!secure || proxied) $("li-http3").checked = false;
    $("li-proxy-wrap").hidden = !proxied;
  }

  function openListenerForm(l) {
    listenerEditing = l ? l.name : null;
    $("lis-form-title").textContent = l ? "Edit " + l.name : "Add a listener";
    $("li-name").value = l ? l.name : ""; $("li-name").readOnly = !!l;
    var a = l ? splitAddress(l.address) : { host: "127.0.0.1", port: "80" };
    var known = ["127.0.0.1", "0.0.0.0", "[::]"];
    $("li-host").value = known.indexOf(a.host) >= 0 ? a.host : "custom";
    $("li-custom").value = known.indexOf(a.host) >= 0 ? "" : a.host;
    $("li-port").value = a.port || "80";
    $("li-https").checked = !!(l && l.https);
    $("li-http3").checked = !!(l && l.http3);
    $("li-proxy").checked = !!(l && l.proxy_protocol);
    $("li-proxy-from").value = l && l.proxy_protocol_from ? l.proxy_protocol_from.join("\n") : "";
    updateListenerForm();
    $("lis-errors").hidden = true;
    $("lis-form").hidden = false;
    (l ? $("li-port") : $("li-name")).focus();
  }

  function closeListenerForm() { $("lis-form").hidden = true; listenerEditing = null; }

  $("lis-add").addEventListener("click", function () { openListenerForm(null); });
  $("lis-cancel").addEventListener("click", closeListenerForm);
  $("li-host").addEventListener("change", updateListenerForm);
  $("li-proxy").addEventListener("change", updateListenerForm);
  $("li-https").addEventListener("change", function () {
    // Plain HTTP on 80 and HTTPS on 443 are what people mean: follow the toggle while the port is still the usual one.
    if ($("li-https").checked && $("li-port").value === "80") $("li-port").value = "443";
    else if (!$("li-https").checked && $("li-port").value === "443") $("li-port").value = "80";
    updateListenerForm();
  });

  $("lis-form").addEventListener("submit", function (ev) {
    ev.preventDefault();
    var host = $("li-host").value === "custom" ? $("li-custom").value.trim() : $("li-host").value;
    if (host.indexOf(":") >= 0 && host.charAt(0) !== "[") host = "[" + host + "]"; // an IPv6 address needs brackets
    var name = listenerEditing || $("li-name").value.trim();
    var body = { address: host + ":" + $("li-port").value, https: $("li-https").checked, http3: $("li-http3").checked,
      proxy_protocol: $("li-proxy").checked,
      proxy_protocol_from: $("li-proxy").checked ? $("li-proxy-from").value.split(/[\s,]+/).filter(function (x) { return x; }) : [] };
    var btn = $("lis-save");
    btn.disabled = true; $("lis-errors").hidden = true;
    api("PUT", "/v1/listeners/" + encodeURIComponent(name), body).then(function () {
      toast(listenerEditing ? "Listener changed and applied." : "Listener added and applied.");
      closeListenerForm();
      return loadListeners();
    }).catch(function (e) {
      if (e.status === 401) { signedOut(); return; }
      var box = $("lis-errors"); box.replaceChildren();
      box.appendChild(el("div", e.message));
      var list = e.data && e.data.diagnostics;
      if (Array.isArray(list)) list.slice(0, 6).forEach(function (d) { box.appendChild(el("div", (d.where ? d.where + ": " : "") + d.message)); });
      box.hidden = false;
    }).then(function () { btn.disabled = false; });
  });

  function deleteListener(name) {
    ask("Delete the listener " + name + "? It stops accepting new connections at once; requests that are running finish first. Sites that use only this listener must be changed first.", "Delete").then(function (yes) {
      if (!yes) return;
      api("DELETE", "/v1/listeners/" + encodeURIComponent(name))
        .then(function () { toast("Listener " + name + " deleted."); return loadListeners(); })
        .catch(function (e) { if (e.status === 401) { signedOut(); return; } toast(e.message, "bad"); });
    });
  }

  // ---- upstreams ----

  var upstreamEditing = null; // the name of the group being changed, or null when adding
  var upstreamBalances = { round_robin: "take turns", least_conn: "fewest requests", random: "random", ip_hash: "by visitor", uri_hash: "by path" };

  function backendState(b) {
    if (!b.live) return el("span", "not applied yet", "muted");
    if (!b.live.checked) return el("span", b.live.probing ? "checking..." : "no requests yet, not checked", "muted");
    var txt = (b.live.healthy ? "up" : "down") + ", " + b.live.active + " running, " + b.live.requests + " requests" + (b.live.failures ? ", " + b.live.failures + " failed" : "");
    return el("span", txt, b.live.healthy ? "ok" : "bad");
  }

  // The state of the servers changes by itself (a check finishes, a server goes down): refresh while the page is open and
  // nobody is typing in the form.
  var upstreamTimer = null;
  function loadUpstreams() {
    if (upstreamTimer) clearInterval(upstreamTimer);
    upstreamTimer = setInterval(function () {
      if (view !== "upstreams" || !csrf) { clearInterval(upstreamTimer); upstreamTimer = null; return; }
      if (!document.hidden && $("up-form").hidden) refreshUpstreams();
    }, 3000);
    return refreshUpstreams();
  }

  function refreshUpstreams() {
    return api("GET", "/v1/upstreams").then(function (data) {
      var canEdit = role === "admin" && data.editable;
      $("up-add").hidden = !canEdit;
      if (!canEdit) closeUpstreamForm();
      var rows = (data.upstreams || []).map(function (u) {
        var servers = el("div");
        (u.backends || []).forEach(function (b) {
          var line = el("div"); line.appendChild(el("code", b.address)); line.appendChild(document.createTextNode(" ")); line.appendChild(backendState(b));
          servers.appendChild(line);
        });
        var act = el("div", null, "row-actions");
        if (u.source === "managed" && canEdit) {
          var edit = el("button", "Edit", "btn btn-quiet");
          edit.type = "button"; edit.setAttribute("aria-label", "Edit the group " + u.name);
          edit.addEventListener("click", function () { openUpstreamForm(u); });
          var del = el("button", "Delete", "btn btn-danger");
          del.type = "button"; del.setAttribute("aria-label", "Delete the group " + u.name);
          del.addEventListener("click", function () { deleteUpstream(u); });
          act.appendChild(edit); act.appendChild(del);
        } else if (u.source === "site") {
          var a1 = el("a", "Sites page"); a1.href = "#sites"; act.appendChild(a1);
        } else if (u.source === "config" && role === "admin") {
          act.appendChild(el("span", "In a configuration file on the server", "muted"));
        }
        var made = { managed: "Here", site: "A proxy site", config: "A configuration file" }[u.source] || u.source;
        return [u.name, servers, upstreamBalances[u.balance] || u.balance, (u.used_by || []).length ? u.used_by.join(", ") : "-", made, act];
      });
      fillRows("up-rows", rows, 6, "No groups yet. A group lets one site use several servers.");
    }).catch(failed);
  }

  // backendRow adds one server line to the form and returns its address box.
  function backendRow(b) {
    b = b || {};
    var row = el("div", null, "grid2");
    row.style.gridTemplateColumns = "minmax(0, 3fr) minmax(0, 1fr) minmax(0, 1fr) 5.5rem";
    row.style.alignItems = "end";
    var a = el("input"); a.type = "text"; a.maxLength = 200; a.placeholder = "http://127.0.0.1:3000"; a.value = b.address || "";
    a.spellcheck = false; a.setAttribute("aria-label", "Server address"); a.setAttribute("data-f", "address"); a.setAttribute("autocapitalize", "off");
    var w = el("input"); w.type = "number"; w.min = 1; w.max = 1000; w.placeholder = "weight 1"; w.value = b.weight > 1 ? b.weight : ""; w.setAttribute("aria-label", "Weight"); w.setAttribute("data-f", "weight");
    var m = el("input"); m.type = "number"; m.min = 1; m.placeholder = "no limit"; m.value = b.max_conns || ""; m.setAttribute("aria-label", "Most requests at once"); m.setAttribute("data-f", "max_conns");
    var rm = el("button", "Remove", "btn btn-quiet"); rm.type = "button";
    rm.addEventListener("click", function () { row.remove(); });
    [a, w, m, rm].forEach(function (x) { row.appendChild(x); });
    $("up-backends").appendChild(row);
    return a;
  }

  function setNum(id, v) { $(id).value = v === undefined || v === null ? "" : v; }
  function numOrNull(id) { var v = $(id).value.trim(); return v === "" ? null : parseInt(v, 10); }

  function openUpstreamForm(u) {
    var sp = u ? u.spec : null;
    upstreamEditing = u ? u.name : null;
    $("up-form-title").textContent = u ? "Edit " + u.name : "Add a group";
    $("up-name").value = u ? u.name : ""; $("up-name").readOnly = !!u;
    $("up-balance").value = (sp && sp.balance) || "round_robin";
    $("up-backends").replaceChildren();
    var list = sp && sp.backends && sp.backends.length ? sp.backends : [{}, {}];
    list.forEach(function (b) { backendRow(b); });
    // A new group checks its servers by default (a server that is down is then noticed at once); an existing group keeps
    // what it has, including no check.
    var h = sp && sp.health_check;
    var checking = u ? !!h : true;
    $("up-health").checked = checking;
    $("up-hpath").value = (h && h.path) || ""; $("up-hinterval").value = (h && h.interval) || ""; $("up-htimeout").value = (h && h.timeout) || "";
    setNum("up-hhealthy", h && h.healthy_threshold || ""); setNum("up-hunhealthy", h && h.unhealthy_threshold || "");
    $("up-health-wrap").hidden = !checking;
    setNum("up-retries", sp ? sp.retries : ""); setNum("up-maxfails", sp ? sp.max_fails : "");
    $("up-failtimeout").value = (sp && sp.fail_timeout) || ""; setNum("up-maxconns", sp && sp.max_conns || "");
    $("up-connect").value = (sp && sp.connect_timeout) || ""; $("up-response").value = (sp && sp.response_timeout) || ""; $("up-idle").value = (sp && sp.idle_timeout) || "";
    $("up-ca").value = (sp && sp.tls_ca) || "";
    $("up-verify").checked = !(sp && sp.tls_verify === false);
    $("up-errors").hidden = true;
    $("up-form").hidden = false;
    (u ? $("up-balance") : $("up-name")).focus();
  }

  function closeUpstreamForm() { $("up-form").hidden = true; upstreamEditing = null; }

  function upstreamBody() {
    var backends = [];
    Array.prototype.forEach.call($("up-backends").children, function (row) {
      var g = function (f) { return row.querySelector('[data-f="' + f + '"]').value.trim(); };
      if (!g("address") && !g("weight") && !g("max_conns")) return; // an empty line
      var b = { address: g("address") };
      if (g("weight")) b.weight = parseInt(g("weight"), 10);
      if (g("max_conns")) b.max_conns = parseInt(g("max_conns"), 10);
      backends.push(b);
    });
    var body = { balance: $("up-balance").value, backends: backends };
    var t = function (id, k) { var v = $(id).value.trim(); if (v) body[k] = v; };
    t("up-connect", "connect_timeout"); t("up-response", "response_timeout"); t("up-idle", "idle_timeout"); t("up-failtimeout", "fail_timeout"); t("up-ca", "tls_ca");
    var r = numOrNull("up-retries"); if (r !== null) body.retries = r;
    var f = numOrNull("up-maxfails"); if (f !== null) body.max_fails = f;
    var mc = numOrNull("up-maxconns"); if (mc !== null) body.max_conns = mc;
    if (!$("up-verify").checked) body.tls_verify = false;
    if ($("up-health").checked) {
      var h = {};
      if ($("up-hpath").value.trim()) h.path = $("up-hpath").value.trim();
      if ($("up-hinterval").value.trim()) h.interval = $("up-hinterval").value.trim();
      if ($("up-htimeout").value.trim()) h.timeout = $("up-htimeout").value.trim();
      var hh = numOrNull("up-hhealthy"); if (hh !== null) h.healthy_threshold = hh;
      var hu = numOrNull("up-hunhealthy"); if (hu !== null) h.unhealthy_threshold = hu;
      body.health_check = h;
    }
    return body;
  }

  $("up-add").addEventListener("click", function () { openUpstreamForm(null); });
  $("up-cancel").addEventListener("click", closeUpstreamForm);
  $("up-addbackend").addEventListener("click", function () { backendRow().focus(); });
  $("up-health").addEventListener("change", function () { $("up-health-wrap").hidden = !$("up-health").checked; });
  $("up-verify").addEventListener("change", function () {
    if ($("up-verify").checked) return;
    ask("Turn off the certificate check? Anyone between LOTUS and the servers could then read and change the traffic. Use a certificate authority file for a private authority instead.", "Turn off").then(function (yes) { if (!yes) $("up-verify").checked = true; });
  });

  $("up-form").addEventListener("submit", function (ev) {
    ev.preventDefault();
    var name = upstreamEditing || $("up-name").value.trim();
    var btn = $("up-save");
    btn.disabled = true; $("up-errors").hidden = true;
    api("PUT", "/v1/upstreams/" + encodeURIComponent(name), upstreamBody()).then(function () {
      toast(upstreamEditing ? "Group changed and applied." : "Group added and applied.");
      closeUpstreamForm();
      return loadUpstreams();
    }).catch(function (e) {
      if (e.status === 401) { signedOut(); return; }
      var box = $("up-errors"); box.replaceChildren();
      box.appendChild(el("div", e.message));
      var list = e.data && e.data.diagnostics;
      if (Array.isArray(list)) list.slice(0, 6).forEach(function (d) { box.appendChild(el("div", (d.where ? d.where + ": " : "") + d.message)); });
      box.hidden = false;
    }).then(function () { btn.disabled = false; });
  });

  function deleteUpstream(u) {
    if ((u.used_by || []).length) { toast("The group " + u.name + " is used by " + u.used_by.join(", ") + ". Change those sites first.", "bad"); return; }
    ask("Delete the group " + u.name + "? Its servers are not touched; no site sends requests to it.", "Delete").then(function (yes) {
      if (!yes) return;
      api("DELETE", "/v1/upstreams/" + encodeURIComponent(u.name))
        .then(function () { toast("Group " + u.name + " deleted."); return loadUpstreams(); })
        .catch(function (e) { if (e.status === 401) { signedOut(); return; } toast(e.message, "bad"); });
    });
  }

  // ---- settings ----

  // The groups of the Settings page. The keys of fields are the names the API uses. A "toggle" group is off until it is
  // written (compression, metrics); a "noReset" group can't be removed (the admin).
  var SETTING_DEFS = [
    { id: "default_site", title: "Default site",
      desc: "Which site answers a request for a host name that no site has (for example a new domain you pointed here before making its site, or the server's IP address). Applies at once.",
      fields: [{ k: "default_site", label: "Default site", type: "select", options: [],
        hint: "None (the default): such requests get the plain 404 page, and nobody's content shows under a name it does not own. The first site: the first one in the list on the Sites page answers (how LOTUS behaved before December 2026)." }] },
    { id: "limits", title: "Limits and timeouts", restart: true,
      desc: "How many connections the server accepts and how long it waits for clients. Too high a limit lets one client use up the server; too low a timeout cuts off slow uploads.",
      fields: [
        { k: "max_connections", label: "Most connections at once", type: "number", min: 1 },
        { k: "max_connections_per_ip", label: "Most connections from one address", type: "number", min: 1, hint: "Empty: no limit. Many users behind one address share it." },
        { k: "max_request_body", label: "Largest request body", hint: "A size such as 10mib. A site or route can set its own." },
        { k: "max_header_bytes", label: "Largest request headers", hint: "A size such as 64kib." },
        { k: "header_timeout", label: "Time to send the headers", hint: "A time such as 15s." },
        { k: "read_timeout", label: "Time to send the whole request", hint: "Such as 60s or 2m." },
        { k: "write_timeout", label: "Time to send the response", hint: "Such as 60s." },
        { k: "idle_timeout", label: "Time an idle connection is kept", hint: "Such as 120s." }
      ] },
    { id: "runtime", title: "Runtime",
      desc: "Limits for the server process itself. They apply at once.",
      fields: [
        { k: "max_procs", label: "Most CPUs used", type: "number", min: 1, hint: "Empty: all of them." },
        { k: "memory_limit", label: "Memory limit", hint: "A size such as 512mib. Keep it below the machine's memory. Empty: none." }
      ] },
    { id: "proxies", title: "Trusted proxies",
      desc: "Networks of load balancers or proxies in front of LOTUS whose forwarded client address is believed. Listing a network that clients can reach lets them fake their address.",
      fields: [{ k: "networks", label: "Networks", type: "list", hint: "One or more, separated by commas: 10.0.0.0/8, 192.168.1.5." }] },
    { id: "tls", title: "TLS", restart: true,
      desc: "The lowest TLS version the server accepts.",
      fields: [{ k: "min_version", label: "Lowest TLS version", type: "select", options: [["", "Default (1.2)"], ["1.2", "1.2"], ["1.3", "1.3 (blocks older clients)"]] }] },
    { id: "compression", title: "Compression", toggle: "Compress responses",
      desc: "Compresses text responses (Brotli, Zstandard, gzip) for clients that accept it. Applies at once.",
      fields: [
        { k: "algorithms", label: "Codings, most preferred first", type: "list", hint: "br, zstd, gzip." },
        { k: "types", label: "Media types", type: "list", hint: "Such as text/*, application/json. Empty: the usual text types." },
        { k: "min_size", label: "Smallest body compressed", hint: "A size such as 1kib." },
        { k: "level", label: "Level", type: "select", options: [["", "Default"], ["default", "default"], ["fast", "fast (least CPU)"], ["best", "best (most CPU)"]] },
        { k: "precompressed", label: "Use .br / .zst / .gz files made beforehand", type: "check" }
      ] },
    { id: "admin", title: "Web admin", restart: true, noReset: true,
      desc: "This page's own settings. Changing the address cuts off the page you are using: after the restart, open the new address. Off this computer the admin needs a certificate (HTTPS) and should have an allowed-networks list.",
      fields: [
        { k: "address", label: "Address", hint: "host:port, such as 127.0.0.1:7080 (this computer only)." },
        { k: "session_ttl", label: "How long a sign-in lasts", hint: "Such as 8h." },
        { k: "allow", label: "Networks that may connect", type: "list", hint: "Empty: any that can reach the address." },
        { k: "certificate", label: "Certificate file (PEM)", hint: "A full path such as C:/lotus/admin.pem. With the key, it makes the admin HTTPS." },
        { k: "certificate_key", label: "Certificate key file (PEM)", hint: "A full path." },
        { k: "domain", label: "Domain name (automatic certificate)", hint: "A public name that points to this server, such as panel.example.com. LOTUS then gets and renews a Let's Encrypt certificate for it, and browsers that use this name see no warning. Needs the HTTPS card on the Server page (the e-mail for the authority) and port 80 open. Visits by IP address keep the certificate file above." }
      ] },
    { id: "metrics", title: "Metrics", restart: true, toggle: "Serve metrics (Prometheus)",
      desc: "A separate listener with request, latency and connection figures for a monitoring system. Off this computer it needs a token or an allowed-networks list.",
      fields: [
        { k: "address", label: "Address", hint: "host:port, such as 127.0.0.1:9100." },
        { k: "path", label: "URL path", hint: "Such as /metrics." },
        { k: "bearer_token", label: "Token", type: "secret", hint: "8 to 200 letters, digits and . _ ~ + / = -. Write-only: it is never shown again." },
        { k: "allow", label: "Networks that may read it", type: "list", hint: "Empty: any that can reach the address." }
      ] }
  ];

  var SETTING_KEY = { default_site: "default_site", limits: "limits", runtime: "runtime", proxies: "trusted_proxies", tls: "tls_min_version", compression: "compression", admin: "admin", metrics: "metrics" };

  // groupValues reads one group out of a set of settings (managed, effective or defaults).
  function groupValues(set, g) {
    var v = (set || {})[SETTING_KEY[g]];
    if (g === "proxies") return { networks: v || [] };
    if (g === "tls") return { min_version: v || "" };
    if (g === "default_site") return { default_site: v || "" };
    return v || {};
  }

  function splitItems(s) {
    return String(s).split(/[\s,]+/).filter(function (x) { return x; });
  }

  function loadSettings() {
    return api("GET", "/v1/settings").then(function (data) {
      var box = $("set-cards");
      box.replaceChildren();
      if (!data.valid) box.appendChild(el("p", "The configuration files do not load, so the settings can't be shown. Fix the files on the server first.", "error"));
      if (!data.editable) box.appendChild(el("p", "The server settings file was changed by hand, so it can't be changed here.", "notice"));
      SETTING_DEFS.forEach(function (def) { box.appendChild(settingCard(def, data)); });
    }).catch(failed);
  }

  function settingCard(def, data) {
    var src = data.sources[def.id] || "default";
    var editable = data.editable && data.valid && src !== "config";
    var values = groupValues(src === "managed" ? data.managed : src === "config" ? data.effective : null, def.id);
    var defaults = groupValues(data.defaults, def.id);
    var inputs = {};

    var card = el("form", null, "card form setcard");
    card.setAttribute("autocomplete", "off");
    var h = el("h2", def.title);
    h.appendChild(el("span", { managed: "set here", config: "in a configuration file", "default": "defaults" }[src], "badge"));
    if (def.restart) h.appendChild(el("span", "needs a restart", "badge warn"));
    card.appendChild(h);
    card.appendChild(el("p", def.desc, "desc"));
    if (src === "config") card.appendChild(el("p", "These settings are written in a configuration file on the server. The values in effect are shown; change them in that file.", "hint"));

    var toggle = null;
    if (def.toggle) {
      var tl = el("label", null, "check");
      toggle = el("input"); toggle.type = "checkbox"; toggle.checked = src !== "default"; toggle.disabled = !editable;
      tl.appendChild(toggle); tl.appendChild(document.createTextNode(" " + def.toggle));
      card.appendChild(tl);
    }

    if (def.id === "default_site") {
      // The choices are the sites there are now, and the one that is set even if it is gone.
      var f0 = def.fields[0], cur0 = values.default_site, names = (data.sites || []).slice();
      if (cur0 && cur0 !== "none" && cur0 !== "first" && names.indexOf(cur0) < 0) names.push(cur0);
      f0.options = [["", "None: unknown host names get the 404 page (default)"], ["first", "The first site (the older behaviour)"]].concat(names.map(function (n) { return [n, n]; }));
    }
    var grid = el("div", null, "grid2");
    def.fields.forEach(function (f) {
      var wrap = el("div", null, "field");
      var lab = el("label", f.label);
      var input;
      if (f.type === "select") {
        input = el("select");
        f.options.forEach(function (o) { var op = el("option", o[1]); op.value = o[0]; input.appendChild(op); });
        input.value = values[f.k] || "";
      } else if (f.type === "check") {
        input = el("input"); input.type = "checkbox"; input.checked = !!values[f.k];
        wrap = el("label", null, "check"); // a box and its text on one line
        wrap.appendChild(input); wrap.appendChild(document.createTextNode(" " + f.label));
      } else {
        input = el("input");
        input.type = f.type === "number" ? "number" : f.type === "secret" ? "password" : "text";
        if (f.type === "number") { input.min = f.min || 0; }
        if (f.type === "secret") input.autocomplete = "new-password";
        input.spellcheck = false;
        var cur = values[f.k];
        input.value = f.type === "list" ? (cur || []).join(", ") : f.type === "secret" ? "" : (cur === undefined || cur === 0 ? "" : cur);
        var dv = defaults[f.k];
        input.placeholder = f.type === "list" ? (dv || []).join(", ") : f.type === "secret" ? (data.token_set && src === "managed" ? "(set: leave empty to keep it)" : "") : (dv === undefined || dv === 0 ? "" : String(dv));
      }
      input.disabled = !editable;
      inputs[f.k] = { input: input, field: f };
      if (f.type !== "check") { wrap.appendChild(lab); wrap.appendChild(input); }
      if (f.hint) wrap.appendChild(el("div", f.hint, "field-hint"));
      grid.appendChild(wrap);
    });
    card.appendChild(grid);

    var clearTok = null;
    if (def.id === "metrics" && data.token_set && src === "managed" && editable) {
      var cl = el("label", null, "check");
      clearTok = el("input"); clearTok.type = "checkbox";
      cl.appendChild(clearTok); cl.appendChild(document.createTextNode(" Remove the token"));
      card.appendChild(cl);
    }

    var errors = el("div", null, "error"); errors.setAttribute("role", "alert"); errors.hidden = true;
    card.appendChild(errors);

    var actions = el("div", null, "actions");
    if (editable) {
      var save = el("button", "Save", "btn"); save.type = "submit";
      actions.appendChild(save);
      if (src === "managed" && !def.noReset) {
        var reset = el("button", "Reset to defaults", "btn btn-quiet"); reset.type = "button";
        reset.addEventListener("click", function () {
          ask("Reset " + def.title.toLowerCase() + " to the defaults?" + (def.restart ? " The change applies after the service restarts." : ""), "Reset").then(function (yes) {
            if (yes) sendSetting(def, "DELETE", undefined, errors, [save, reset]);
          });
        });
        actions.appendChild(reset);
      }
    }
    card.appendChild(actions);

    card.addEventListener("submit", function (ev) {
      ev.preventDefault();
      var save = actions.querySelector("button[type=submit]");
      if (toggle && !toggle.checked) { // turned off: the same as resetting
        if (src === "managed") sendSetting(def, "DELETE", undefined, errors, [save]);
        else toast("Already off.");
        return;
      }
      var body = {};
      Object.keys(inputs).forEach(function (k) {
        var f = inputs[k].field, v = inputs[k].input;
        if (f.type === "check") { body[k] = v.checked; return; }
        var raw = v.value.trim();
        if (f.type === "list") { body[k] = splitItems(raw); return; }
        if (f.type === "number") { if (raw !== "") body[k] = parseInt(raw, 10); return; }
        if (raw !== "") body[k] = raw;
      });
      if (clearTok && clearTok.checked) body.clear_token = true;
      sendSetting(def, "PUT", body, errors, [save]);
    });
    return card;
  }

  function sendSetting(def, method, body, errors, buttons) {
    buttons.forEach(function (b) { if (b) b.disabled = true; });
    errors.hidden = true;
    api(method, "/v1/settings/" + def.id, body).then(function (r) {
      // r.restart_required says something is waiting for a restart, maybe from an earlier change: only this group's own
      // need for one is said here.
      var waits = def.restart && (r.restart_items || []).length > 0;
      if (waits) toast((method === "DELETE" ? def.title + " reset to the defaults." : def.title + " saved.") + " This change needs a restart of LOTUS to take effect. Use Restart in the sidebar.", "warn", 12000);
      else toast(method === "DELETE" ? def.title + " reset to the defaults." : def.title + " saved" + (def.restart ? ". It applies after the restart." : " and applied."));
      refreshBanner();
      return loadSettings();
    }).catch(function (e) {
      if (e.status === 401) { signedOut(); return; }
      errors.replaceChildren();
      errors.appendChild(el("div", e.message));
      var list = e.data && e.data.diagnostics;
      if (Array.isArray(list)) list.slice(0, 6).forEach(function (d) { errors.appendChild(el("div", (d.where ? d.where + ": " : "") + d.message)); });
      errors.hidden = false;
      buttons.forEach(function (b) { if (b) b.disabled = false; });
    });
  }

  // ---- logs ----

  function loadLogs() {
    return api("GET", "/v1/logs").then(function (list) {
      var sel = $("l-source"), keep = sel.value;
      sel.replaceChildren();
      (list || []).forEach(function (s) { var o = el("option", s.name); o.value = s.id; sel.appendChild(o); });
      if (keep) sel.value = keep;
      if (!list || !list.length) {
        $("logs-view").textContent = "";
        showLogNote("No log files are configured for the admin to show.");
        return;
      }
      return showLog();
    }).catch(failed);
  }

  function showLogNote(text) { var n = $("logs-note"); n.textContent = text || ""; n.hidden = !text; }

  function showLog() {
    var id = $("l-source").value;
    if (!id) return Promise.resolve();
    var q = "?lines=" + encodeURIComponent($("l-lines").value) + "&filter=" + encodeURIComponent($("l-filter").value.trim());
    return api("GET", "/v1/logs/" + encodeURIComponent(id) + q).then(function (d) {
      var view = $("logs-view");
      view.textContent = (d.lines || []).join("\n");
      showLogNote(d.note || ((d.lines || []).length ? "" : "No lines match."));
      view.scrollTop = view.scrollHeight;
    }).catch(failed);
  }

  $("logs-refresh").addEventListener("click", function () { showLog(); });
  $("l-source").addEventListener("change", showLog);
  $("l-lines").addEventListener("change", showLog);
  $("l-filter").addEventListener("keydown", function (ev) { if (ev.key === "Enter") { ev.preventDefault(); showLog(); } });
  $("l-filter").addEventListener("change", showLog);

  // ---- configuration editor ----

  var cfgOriginal = "";
  var cfgFiles = [];

  function loadConfig() {
    return api("GET", "/v1/config/files").then(function (d) {
      cfgFiles = d.files || [];
      var sel = $("c-file"), keep = sel.value;
      sel.replaceChildren();
      cfgFiles.forEach(function (f) { var o = el("option", f.name); o.value = f.name; sel.appendChild(o); });
      if (keep && cfgFiles.some(function (f) { return f.name === keep; })) sel.value = keep;
      var none = cfgFiles.length === 0; // a new install has no site file written by hand
      $("c-empty").hidden = !none;
      ["c-text", "c-validate", "c-save", "c-revert"].forEach(function (id) { $(id).disabled = none; });
      return openConfigFile();
    }).catch(failed);
  }

  function openConfigFile() {
    var name = $("c-file").value;
    $("c-file").dataset.open = name; // remembered so a cancelled switch can go back to it
    $("c-result").hidden = true;
    var f = cfgFiles.filter(function (x) { return x.name === name; })[0];
    $("c-managed").hidden = !(f && f.managed);
    if (!name) { $("c-text").value = ""; $("c-history").replaceChildren(); return Promise.resolve(); }
    return api("GET", "/v1/config/file?name=" + encodeURIComponent(name)).then(function (d) {
      cfgOriginal = d.content; $("c-text").value = d.content;
      return loadHistory();
    }).catch(failed);
  }

  function loadHistory() {
    var name = $("c-file").value;
    return api("GET", "/v1/config/history?name=" + encodeURIComponent(name)).then(function (d) {
      var body = $("c-history");
      body.replaceChildren();
      if (!d.versions || !d.versions.length) {
        var tr = el("tr"), td = el("td", "No earlier versions yet.", "empty");
        td.colSpan = 4; tr.appendChild(td); body.appendChild(tr);
        return;
      }
      d.versions.forEach(function (v) {
        var tr = el("tr");
        tr.appendChild(el("td", new Date(v.time).toLocaleString()));
        tr.appendChild(el("td", v.who));
        tr.appendChild(el("td", v.size + " bytes"));
        var act = el("td"), btn = el("button", "Load into editor", "btn btn-quiet");
        btn.type = "button"; btn.setAttribute("aria-label", "Load the version of " + new Date(v.time).toLocaleString() + " into the editor");
        btn.addEventListener("click", function () { loadVersion(name, v); });
        act.appendChild(btn); tr.appendChild(act); body.appendChild(tr);
      });
    }).catch(failed);
  }

  function loadVersion(name, v) {
    var go = function () {
      api("GET", "/v1/config/version?name=" + encodeURIComponent(name) + "&id=" + encodeURIComponent(v.id)).then(function (d) {
        $("c-text").value = d.content;
        showCfgResult(true, {}, "Version of " + new Date(v.time).toLocaleString() + " is in the editor. Press Check, then Save and reload, to use it.");
      }).catch(failed);
    };
    if ($("c-text").value !== cfgOriginal) ask("Replace your unsaved changes in the editor with this version?", "Replace").then(function (yes) { if (yes) go(); });
    else go();
  }

  function showCfgResult(ok, e, okText) {
    var box = $("c-result");
    box.replaceChildren();
    box.className = ok ? "success" : "error";
    box.appendChild(el("div", ok ? okText : e.message));
    var list = ok ? e.diagnostics : (e.data && e.data.diagnostics);
    if (Array.isArray(list) && list.length) {
      var ul = el("ul");
      list.slice(0, 12).forEach(function (d) {
        ul.appendChild(el("li", (d.where ? d.where + ": " : "") + d.message + (d.hint ? " (" + d.hint + ")" : "")));
      });
      box.appendChild(ul);
    }
    box.hidden = false;
  }

  function cfgBody() { return { name: $("c-file").value, content: $("c-text").value }; }

  $("c-file").addEventListener("change", function () {
    var picker = $("c-file");
    if ($("c-text").value === cfgOriginal) { openConfigFile(); return; }
    ask("Discard your changes to this file?", "Discard").then(function (yes) {
      if (yes) openConfigFile();
      else if (picker.dataset.open !== undefined) picker.value = picker.dataset.open; // stay on the file being edited
    });
  });

  $("c-revert").addEventListener("click", function () { $("c-text").value = cfgOriginal; $("c-result").hidden = true; });

  $("c-validate").addEventListener("click", function () {
    var b = $("c-validate"); b.disabled = true;
    api("POST", "/v1/config/validate", cfgBody())
      .then(function (r) { showCfgResult(true, r, "The configuration is valid with this file."); })
      .catch(function (e) { if (e.status === 401) { signedOut(); return; } showCfgResult(false, e); })
      .then(function () { b.disabled = false; });
  });

  $("c-save").addEventListener("click", function () {
    var b = $("c-save"); b.disabled = true;
    api("PUT", "/v1/config/file", cfgBody())
      .then(function (r) {
        cfgOriginal = $("c-text").value;
        showCfgResult(true, {}, "Saved and loaded (generation " + r.generation + ").");
        toast("Configuration saved and loaded.");
        loadHistory();
      })
      .catch(function (e) { if (e.status === 401) { signedOut(); return; } showCfgResult(false, e); })
      .then(function () { b.disabled = false; });
  });

  // Tab inserts a tab in the editor, not a move to the next control (Escape then Tab leaves it).
  $("c-text").addEventListener("keydown", function (ev) {
    if (ev.key === "Tab" && !ev.shiftKey && !ev.ctrlKey && !ev.altKey && !ev.metaKey && !ev.defaultPrevented && ev.target.dataset.tabs !== "off") {
      ev.preventDefault();
      var t = ev.target, s = t.selectionStart;
      t.value = t.value.slice(0, s) + "    " + t.value.slice(t.selectionEnd);
      t.selectionStart = t.selectionEnd = s + 4;
    } else if (ev.key === "Escape") {
      ev.target.dataset.tabs = "off";
    }
  });
  $("c-text").addEventListener("blur", function (ev) { delete ev.target.dataset.tabs; });

  window.addEventListener("beforeunload", function (ev) {
    if (csrf && $("c-text").value !== cfgOriginal) { ev.preventDefault(); ev.returnValue = ""; }
  });

  // ---- users ----

  var userEditing = null;

  function loadUsers() {
    return api("GET", "/v1/users").then(function (list) {
      var body = $("user-rows");
      body.replaceChildren();
      list.forEach(function (u) {
        var tr = el("tr");
        tr.appendChild(el("td", u.name + (u.self ? " (you)" : "")));
        tr.appendChild(el("td", u.role));
        var act = el("td"), box = el("div", null, "row-actions");
        var edit = el("button", "Change", "btn btn-quiet");
        edit.type = "button"; edit.setAttribute("aria-label", "Change the account " + u.name);
        edit.addEventListener("click", function () { openUserForm(u); });
        box.appendChild(edit);
        if (!u.self) {
          var del = el("button", "Delete", "btn btn-danger");
          del.type = "button"; del.setAttribute("aria-label", "Delete the account " + u.name);
          del.addEventListener("click", function () { deleteUser(u.name); });
          box.appendChild(del);
        }
        act.appendChild(box); tr.appendChild(act); body.appendChild(tr);
      });
    }).catch(failed);
  }

  function openUserForm(u) {
    userEditing = u ? u.name : null;
    $("user-form-title").textContent = u ? "Change " + u.name : "Add an account";
    $("u-name").value = u ? u.name : ""; $("u-name").readOnly = !!u;
    $("u-role").value = u ? u.role : "viewer";
    $("u-role").disabled = !!(u && u.self); // your own role is changed by another admin
    $("u-pass").value = ""; $("u-current").value = "";
    $("u-pass").required = !u;
    $("u-pass-label").textContent = u ? "New password (leave empty to keep the old one)" : "Password";
    $("u-current-wrap").hidden = !(u && u.self);
    $("user-errors").hidden = true;
    $("user-form").hidden = false;
    (u ? $("u-pass") : $("u-name")).focus();
  }

  function closeUserForm() { $("user-form").hidden = true; $("u-pass").value = ""; $("u-current").value = ""; userEditing = null; }

  $("user-add").addEventListener("click", function () { openUserForm(null); });
  $("user-cancel").addEventListener("click", closeUserForm);

  $("user-form").addEventListener("submit", function (ev) {
    ev.preventDefault();
    var btn = $("user-save"), req;
    if (userEditing) {
      var body = {};
      if ($("u-pass").value) { body.password = $("u-pass").value; if (!$("u-current-wrap").hidden) body.current_password = $("u-current").value; }
      if (!$("u-role").disabled) body.role = $("u-role").value;
      req = api("PUT", "/v1/users/" + encodeURIComponent(userEditing), body);
    } else {
      req = api("POST", "/v1/users", { name: $("u-name").value.trim(), role: $("u-role").value, password: $("u-pass").value });
    }
    btn.disabled = true; $("user-errors").hidden = true;
    req.then(function () {
      toast(userEditing ? "Account changed." : "Account added.");
      closeUserForm();
      return loadUsers();
    }).catch(function (e) {
      if (e.status === 401) { signedOut(); return; }
      var box = $("user-errors"); box.textContent = e.message; box.hidden = false;
    }).then(function () { btn.disabled = false; });
  });

  function deleteUser(name) {
    ask("Delete the account " + name + "? It is signed out at once.", "Delete").then(function (yes) {
      if (!yes) return;
      api("DELETE", "/v1/users/" + encodeURIComponent(name))
        .then(function () { toast("Account " + name + " deleted."); return loadUsers(); })
        .catch(function (e) { if (e.status === 401) { signedOut(); return; } toast(e.message, "bad"); });
    });
  }

  // ---- server ----

  function loadServer() {
    var admin = role === "admin";
    ["server-reload", "server-logs"].forEach(function (id) { $(id).disabled = !admin; });
    $("restart-card").hidden = !admin;
    showRestartCard();
    $("https-card").hidden = !admin;
    $("pcert-card").hidden = !admin;
    if (!admin) return Promise.resolve();
    loadPanelCert();
    return api("GET", "/v1/https").then(function (d) {
      var state = $("https-state"), s = d.spec;
      $("https-after").hidden = true;
      var listeners = (d.listeners || []).map(function (l) { return l.name + " " + l.address + (l.https ? " (HTTPS)" : ""); }).join(", ") || "none";
      if (s) {
        state.textContent = "Set up here: certificates are requested automatically (" + (s.staging ? "test authority" : "real authority") + "). Listeners in the files: " + listeners + ".";
        $("h-email").value = s.email; $("h-https").value = s.https;
        $("h-http-on").checked = !!s.http; $("h-staging").checked = !!s.staging; $("h-http3").checked = !!s.http3;
      } else if (d.acme) {
        state.textContent = "Automatic certificates are already set up in a configuration file on the server (contact " + d.acme_email + "). Listeners: " + listeners + ". They are changed in that file, not here.";
      } else {
        state.textContent = "Not set up. Listeners in the files: " + listeners + ".";
      }
      var blocked = !d.editable || (!s && d.acme);
      ["h-email", "h-https", "h-http-on", "h-http3", "h-staging", "https-save"].forEach(function (id) { $(id).disabled = blocked; });
      $("https-remove").hidden = !s;
      if (!d.editable) state.textContent += " The file sites.d/00-lotus-server.conf was changed by hand, so it can't be changed here.";
    }).catch(failed);
  }

  // The panel's own certificate: the domain name of the Settings page plus what it needs, in one button.
  function loadPanelCert() {
    api("GET", "/v1/panel-cert").then(function (d) {
      var state = $("pcert-state"), c = d.certificate;
      $("pcert-after").hidden = true;
      $("pc-email-row").hidden = d.acme;
      $("pc-email").required = !d.acme;
      if (d.domain) $("pc-domain").value = d.domain;
      if (!d.domain) state.textContent = "The panel uses a self-signed certificate: browsers warn about it.";
      else if (c && c.status !== "pending") state.textContent = "https://" + d.domain + ":" + (d.address.split(":").pop()) + " has a trusted certificate from " + (c.issuer || "the authority") + (c.not_after ? ", valid until " + new Date(c.not_after).toLocaleDateString() : "") + ". LOTUS renews it by itself.";
      else state.textContent = "The domain " + d.domain + " is set, but LOTUS holds no certificate for it yet. If you have not restarted LOTUS since saving, restart it now (Restart in the sidebar); the certificate then arrives within a minute, if the domain points to this server and ports 80 and 443 are open.";
      ["pc-domain", "pc-email", "pcert-save"].forEach(function (id) { $(id).disabled = !d.editable; });
      $("pcert-remove").hidden = !d.editable || !d.domain;
      if (!d.editable) state.textContent += " It can't be changed here: " + d.why + ".";
    }).catch(function (e) { if (e.status === 401) { signedOut(); return; } $("pcert-state").textContent = e.message; });
  }

  $("pcert-form").addEventListener("submit", function (ev) {
    ev.preventDefault();
    var btn = $("pcert-save"), box = $("pcert-errors");
    btn.disabled = true; box.hidden = true; $("pcert-after").hidden = true;
    api("PUT", "/v1/panel-cert", { domain: $("pc-domain").value.trim(), email: $("pc-email").value.trim() }).then(function (r) {
      var n = $("pcert-after");
      n.textContent = r.restart_required ? "Saved. Restart LOTUS now (Restart in the sidebar): the panel asks the authority for the certificate when it starts, and https://" + $("pc-domain").value.trim() + ":7080 then shows no warning. The domain must point to this server and ports 80 and 443 must be open." : "Saved and loaded.";
      n.hidden = false;
      if (r.restart_required) toast("Saved. Restart LOTUS to get the certificate. Use Restart in the sidebar.", "warn", 12000);
      refreshBanner();
      loadPanelCert();
    }).catch(function (e) {
      if (e.status === 401) { signedOut(); return; }
      box.replaceChildren();
      box.appendChild(el("div", e.message));
      var list = e.data && e.data.diagnostics;
      if (Array.isArray(list)) list.slice(0, 6).forEach(function (d) { box.appendChild(el("div", (d.where ? d.where + ": " : "") + d.message)); });
      box.hidden = false;
    }).then(function () { btn.disabled = false; });
  });

  $("pcert-remove").addEventListener("click", function () {
    ask("Stop using a domain certificate for the panel? It goes back to the self-signed certificate (browsers warn). Takes effect after a restart.", "Go back").then(function (yes) {
      if (!yes) return;
      api("DELETE", "/v1/panel-cert").then(function () {
        $("pc-domain").value = "";
        toast("Saved. Restart LOTUS to finish. Use Restart in the sidebar.", "warn", 12000);
        refreshBanner();
        loadPanelCert();
      }).catch(function (e) { if (e.status === 401) { signedOut(); return; } toast(e.message, "bad"); });
    });
  });

  $("https-form").addEventListener("submit", function (ev) {
    ev.preventDefault();
    var btn = $("https-save");
    var body = { email: $("h-email").value.trim(), https: $("h-https").value.trim(), http: $("h-http-on").checked ? "0.0.0.0:80" : "", staging: $("h-staging").checked, http3: $("h-http3").checked };
    btn.disabled = true; $("https-errors").hidden = true; $("https-after").hidden = true;
    api("PUT", "/v1/https", body).then(function (r) {
      if (r.restart_required) showHTTPSAfter("Saved. These settings (how certificates are obtained) need a restart of the service: restart LOTUS (Windows: Start Menu, Restart LOTUS, or Restart-Service LOTUS in an Administrator shell; Linux: systemctl restart lotus). The admin page is unavailable for a moment. The listeners themselves are already applied.");
      else showHTTPSAfter("Saved and loaded.");
      if (r.restart_required) toast("Saved. This change needs a restart of LOTUS to take effect. Use Restart in the sidebar.", "warn", 12000);
      refreshBanner();
      return loadServer();
    }).catch(function (e) {
      if (e.status === 401) { signedOut(); return; }
      var box = $("https-errors"); box.replaceChildren();
      box.appendChild(el("div", e.message));
      var list = e.data && e.data.diagnostics;
      if (Array.isArray(list)) list.slice(0, 6).forEach(function (d) { box.appendChild(el("div", (d.where ? d.where + ": " : "") + d.message)); });
      box.hidden = false;
    }).then(function () { btn.disabled = false; });
  });

  $("https-remove").addEventListener("click", function () {
    ask("Remove the HTTPS setup made here? Its listeners are closed at once; requests that are running finish first.", "Remove").then(function (yes) {
      if (!yes) return;
      api("DELETE", "/v1/https").then(function (r) {
        showHTTPSAfter(r.restart_required ? "Removed. Restart the LOTUS service to finish removing the certificate settings." : "Removed.");
        if (r.restart_required) toast("Removed. LOTUS needs a restart to finish. Use Restart in the sidebar.", "warn", 12000);
        refreshBanner();
        return loadServer();
      }).catch(function (e) { if (e.status === 401) { signedOut(); return; } toast(e.message, "bad"); });
    });
  });

  function showHTTPSAfter(text) { var n = $("https-after"); n.textContent = text; n.hidden = false; }

  function act(btn, request, okText) {
    btn.disabled = true;
    request.then(function (r) { toast(typeof okText === "function" ? okText(r) : okText); })
      .catch(function (e) { if (e.status === 401) { signedOut(); return; } toast(e.message, "bad"); })
      .then(function () { btn.disabled = false; });
  }

  $("server-reload").addEventListener("click", function () {
    act($("server-reload"), api("POST", "/v1/reload"), function (r) { return "Configuration loaded (generation " + r.generation + ")."; });
  });
  $("server-logs").addEventListener("click", function () {
    act($("server-logs"), api("POST", "/v1/logs/reopen"), function (r) { return r.reopened + " log file(s) reopened."; });
  });

  // ---- sign in and out ----

  function enter(sess) {
    csrf = sess.csrf; role = sess.role;
    $("who").textContent = sess.user; $("who").title = sess.user;
    $("role").textContent = sess.role;
    $("avatar").textContent = String(sess.user).charAt(0);
    $("reload").hidden = sess.role !== "admin";
    document.querySelectorAll("#nav [data-admin]").forEach(function (a) { a.hidden = sess.role !== "admin"; });
    $("login").hidden = true;
    $("side").hidden = false; $("topbar").hidden = false;
    return showView(location.hash.slice(1));
  }

  $("login-form").addEventListener("submit", function (ev) {
    ev.preventDefault();
    var btn = ev.target.querySelector("button"), err = $("login-error");
    btn.disabled = true; err.hidden = true;
    api("POST", "/v1/login", { name: $("name").value, password: $("password").value })
      .then(function (sess) { $("password").value = ""; return enter(sess); })
      .catch(function (e) { err.textContent = e.message; err.hidden = false; })
      .then(function () { btn.disabled = false; });
  });

  $("logout").addEventListener("click", function () {
    api("POST", "/v1/logout").catch(function () {}).then(signedOut);
  });

  $("refresh").addEventListener("click", function () { loadDashboard().then(function () { toast("Refreshed."); }); });

  $("reload").addEventListener("click", function () {
    var b = $("reload");
    b.disabled = true;
    api("POST", "/v1/reload")
      .then(function (r) { toast("Configuration loaded (generation " + r.generation + ")."); return loadDashboard(); })
      .catch(function (e) { toast("Not reloaded: " + e.message, "bad"); })
      .then(function () { b.disabled = false; });
  });

  api("GET", "/v1/session").then(enter).catch(signedOut);
})();
