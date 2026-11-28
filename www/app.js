/* Lemmings v2.1.0 Static Website Controller
 * 100% offline, zero external dependencies, DOM-safe textContent rendering only.
 */
(function () {
  "use strict";

  var THEME_KEY = "lemmings-www-theme";

  var PROTOCOL_DEFAULTS = {
    auto: "https://api.example.com/",
    http: "https://api.example.com/",
    mcp: "https://api.example.com/mcp",
    grpc: "grpcs://api.example.com:443",
    jsonrpc: "https://api.example.com/rpc",
    ws: "wss://api.example.com/ws",
    sse: "https://api.example.com/events"
  };

  var PROTOCOL_PLAN_DEFAULTS = {
    auto: "examples/plans/neon-arcade-auth.yaml",
    http: "examples/plans/neon-arcade-auth.yaml",
    mcp: "examples/plans/graphicle-mcp.yaml",
    grpc: "examples/plans/grpc-service.yaml",
    jsonrpc: "examples/plans/rpc-loadbalancer.yaml",
    ws: "examples/plans/websocket-arcade.yaml",
    sse: "examples/plans/sse-telemetry.yaml"
  };

  var IMPORT_DEFAULTS = {
    curl: { input: "request.curl", output: "plan.yaml" },
    har: { input: "session.har", output: "plan.yaml" },
    openapi: { input: "openapi.yaml", output: "plan.yaml" }
  };

  var SAFE_BARE_TOKEN_RE = /^[A-Za-z0-9._/:@%+=,-]+$/;
  var SAFE_TILDE_PATH_RE = /^~\/[A-Za-z0-9._/:@%+=,-]+$/;

  /**
   * Quote a shell token safely for POSIX sh/bash/zsh while preserving ~/ expansion.
   * @param {string} value
   * @returns {string}
   */
  function shellQuote(value) {
    var str = String(value == null ? "" : value);
    if (str === "") {
      return "''";
    }
    if (SAFE_BARE_TOKEN_RE.test(str) || SAFE_TILDE_PATH_RE.test(str)) {
      return str;
    }
    if (str.slice(0, 2) === "~/") {
      return "~/" + "'" + str.slice(2).replace(/'/g, "'\\''") + "'";
    }
    return "'" + str.replace(/'/g, "'\\''") + "'";
  }

  /**
   * Copy plain text to clipboard with graceful fallback for file:// origins.
   * @param {string} text
   * @returns {Promise<boolean>}
   */
  function copyText(text) {
    if (navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
      return navigator.clipboard.writeText(text).then(
        function () { return true; },
        function () { return fallbackCopy(text); }
      );
    }
    return Promise.resolve(fallbackCopy(text));
  }

  function fallbackCopy(text) {
    var ta = document.createElement("textarea");
    ta.value = text;
    ta.setAttribute("readonly", "");
    ta.style.position = "fixed";
    ta.style.left = "-9999px";
    ta.style.top = "0";
    document.body.appendChild(ta);
    ta.select();
    var ok = false;
    try {
      ok = document.execCommand("copy");
    } catch (err) {
      ok = false;
    }
    document.body.removeChild(ta);
    return ok;
  }

  function flashCopied(btn, success) {
    if (!btn) {
      return;
    }
    if (!btn.dataset.origLabel) {
      btn.dataset.origLabel = btn.textContent;
    }
    btn.dataset.copied = success ? "true" : "false";
    btn.textContent = success ? "Copied!" : "Select & Copy";
    window.clearTimeout(btn._copyTimer);
    btn._copyTimer = window.setTimeout(function () {
      btn.dataset.copied = "false";
      btn.textContent = btn.dataset.origLabel;
    }, 1800);
  }

  /* ── Theme Toggle ─────────────────────────────────────────────────────── */

  function initTheme() {
    var root = document.documentElement;
    var btn = document.getElementById("theme-toggle");
    var icon = document.getElementById("theme-icon");
    var label = document.getElementById("theme-label");

    function applyTheme(theme, persist) {
      var normalized = theme === "light" ? "light" : "dark";
      root.setAttribute("data-theme", normalized);
      if (persist) {
        try {
          localStorage.setItem(THEME_KEY, normalized);
        } catch (err) {}
      }
      if (btn) {
        var isLight = normalized === "light";
        btn.setAttribute("aria-pressed", isLight ? "true" : "false");
        btn.setAttribute(
          "aria-label",
          isLight ? "Switch to Synthwave dark mode" : "Switch to daylight light mode"
        );
        if (icon) {
          icon.textContent = isLight ? "◐" : "☀";
        }
        if (label) {
          label.textContent = isLight ? "Synthwave" : "Daylight";
        }
      }
    }

    var current = root.getAttribute("data-theme");
    if (current !== "light" && current !== "dark") {
      current = "dark";
    }
    applyTheme(current, false);

    if (btn) {
      btn.addEventListener("click", function () {
        var next = root.getAttribute("data-theme") === "light" ? "dark" : "light";
        applyTheme(next, true);
      });
    }

    document.addEventListener("keydown", function (ev) {
      if (ev.metaKey || ev.ctrlKey || ev.altKey) {
        return;
      }
      var tag = ev.target && ev.target.tagName ? ev.target.tagName.toLowerCase() : "";
      if (tag === "input" || tag === "textarea" || tag === "select" || (ev.target && ev.target.isContentEditable)) {
        return;
      }
      if (ev.key === "t" || ev.key === "T") {
        var next = root.getAttribute("data-theme") === "light" ? "dark" : "light";
        applyTheme(next, true);
      }
    });
  }

  /* ── Static Copy Buttons ──────────────────────────────────────────────── */

  function initCopyButtons() {
    var buttons = document.querySelectorAll("[data-copy-target]");
    buttons.forEach(function (btn) {
      btn.addEventListener("click", function () {
        var targetId = btn.getAttribute("data-copy-target");
        var el = targetId ? document.getElementById(targetId) : null;
        if (!el) {
          return;
        }
        copyText(el.textContent.trim()).then(function (ok) {
          flashCopied(btn, ok);
        });
      });
    });
  }

  /* ── Accessible Keyboard-Navigable Installation Tabs ──────────────────── */

  function initInstallTabs() {
    var tablist = document.querySelector(".tablist[role='tablist']");
    if (!tablist) {
      return;
    }
    var tabs = Array.prototype.slice.call(tablist.querySelectorAll("[role='tab']"));

    function activateTab(nextTab, moveFocus) {
      tabs.forEach(function (tab) {
        var selected = tab === nextTab;
        tab.setAttribute("aria-selected", selected ? "true" : "false");
        tab.setAttribute("tabindex", selected ? "0" : "-1");
        var panelId = tab.getAttribute("aria-controls");
        var panel = panelId ? document.getElementById(panelId) : null;
        if (panel) {
          panel.hidden = !selected;
        }
      });
      if (moveFocus) {
        nextTab.focus();
      }
    }

    tabs.forEach(function (tab, idx) {
      tab.addEventListener("click", function () {
        activateTab(tab, false);
      });

      tab.addEventListener("keydown", function (ev) {
        var targetIdx = null;
        if (ev.key === "ArrowRight" || ev.key === "ArrowDown") {
          targetIdx = (idx + 1) % tabs.length;
        } else if (ev.key === "ArrowLeft" || ev.key === "ArrowUp") {
          targetIdx = (idx - 1 + tabs.length) % tabs.length;
        } else if (ev.key === "Home") {
          targetIdx = 0;
        } else if (ev.key === "End") {
          targetIdx = tabs.length - 1;
        }
        if (targetIdx !== null) {
          ev.preventDefault();
          activateTab(tabs[targetIdx], true);
        }
      });
    });
  }

  /* ── Interactive Zero-Backend CLI Command Builder ─────────────────────── */

  function initCommandBuilder() {
    var outputEl = document.getElementById("builder-cmd-output");
    var summaryEl = document.getElementById("builder-summary");
    if (!outputEl || !summaryEl) {
      return;
    }

    var modeButtons = Array.prototype.slice.call(document.querySelectorAll("[data-mode]"));
    var protoButtons = Array.prototype.slice.call(document.querySelectorAll("[data-protocol]"));
    var presetButtons = Array.prototype.slice.call(document.querySelectorAll("[data-preset]"));

    var protocolGroup = document.getElementById("protocol-group");
    var targetGroup = document.getElementById("target-group");
    var togglesGroup = document.getElementById("toggles-group");
    var extraPaths = document.getElementById("extra-paths");

    var knobPanels = {
      swarm: document.getElementById("knobs-swarm"),
      terrains: document.getElementById("knobs-terrains"),
      rate: document.getElementById("knobs-rate"),
      capacity: document.getElementById("knobs-capacity"),
      import: document.getElementById("knobs-import")
    };

    var fields = {
      target: document.getElementById("cfg-target"),
      vus: document.getElementById("cfg-vus"),
      swarmUntil: document.getElementById("cfg-swarm-until"),
      swarmRamp: document.getElementById("cfg-swarm-ramp"),
      terrain: document.getElementById("cfg-terrain"),
      pack: document.getElementById("cfg-pack"),
      limit: document.getElementById("cfg-limit"),
      terrainsUntil: document.getElementById("cfg-terrains-until"),
      terrainsRamp: document.getElementById("cfg-terrains-ramp"),
      rate: document.getElementById("cfg-rate"),
      rateRamp: document.getElementById("cfg-rate-ramp"),
      rateUntil: document.getElementById("cfg-rate-until"),
      rateVus: document.getElementById("cfg-rate-vus"),
      capStart: document.getElementById("cfg-cap-start"),
      capMax: document.getElementById("cfg-cap-max"),
      capLevel: document.getElementById("cfg-cap-level"),
      capP95: document.getElementById("cfg-cap-p95"),
      capFail: document.getElementById("cfg-cap-fail"),
      capTerrains: document.getElementById("cfg-cap-terrains"),
      importSource: document.getElementById("cfg-import-source"),
      importIn: document.getElementById("cfg-import-in"),
      importOut: document.getElementById("cfg-import-out"),
      tlsCert: document.getElementById("cfg-tls-cert"),
      tlsKey: document.getElementById("cfg-tls-key"),
      tlsCa: document.getElementById("cfg-tls-ca"),
      bearerFile: document.getElementById("cfg-bearer-file"),
      lbHeader: document.getElementById("cfg-lb-header"),
      planFile: document.getElementById("cfg-plan-file")
    };

    var checks = {
      tls13: document.getElementById("opt-tls13"),
      mtls: document.getElementById("opt-mtls"),
      bearer: document.getElementById("opt-bearer"),
      lb: document.getElementById("opt-lb"),
      fresh: document.getElementById("opt-fresh"),
      plan: document.getElementById("opt-plan"),
      dryrun: document.getElementById("opt-dryrun")
    };

    var wraps = {
      mtlsCert: document.getElementById("wrap-mtls-cert"),
      mtlsKey: document.getElementById("wrap-mtls-key"),
      mtlsCa: document.getElementById("wrap-mtls-ca"),
      bearer: document.getElementById("wrap-bearer"),
      lb: document.getElementById("wrap-lb"),
      plan: document.getElementById("wrap-plan")
    };

    var wrapToggleBtn = document.getElementById("wrap-toggle");
    var resetBtn = document.getElementById("reset-builder");
    var copyCmdBtn = document.getElementById("copy-builder-cmd");

    var state = {
      mode: "swarm",
      protocol: "auto",
      multiLine: true,
      targetEdited: false,
      planEdited: false,
      importInEdited: false
    };

    function cleanVal(input, fallback) {
      if (!input) {
        return fallback;
      }
      var v = input.value.trim();
      return v === "" ? fallback : v;
    }

    function setMode(nextMode) {
      state.mode = nextMode;
      modeButtons.forEach(function (btn) {
        btn.setAttribute("aria-pressed", btn.getAttribute("data-mode") === nextMode ? "true" : "false");
      });
      Object.keys(knobPanels).forEach(function (k) {
        if (knobPanels[k]) {
          knobPanels[k].hidden = k !== nextMode;
        }
      });

      var isImport = nextMode === "import";
      if (protocolGroup) {
        protocolGroup.hidden = isImport;
      }
      if (targetGroup) {
        targetGroup.hidden = isImport;
      }
      if (togglesGroup) {
        togglesGroup.hidden = isImport;
      }
      render();
    }

    function setProtocol(nextProto, forceTargetUpdate) {
      state.protocol = nextProto;
      protoButtons.forEach(function (btn) {
        btn.setAttribute("aria-pressed", btn.getAttribute("data-protocol") === nextProto ? "true" : "false");
      });
      if (fields.target && (forceTargetUpdate || !state.targetEdited)) {
        fields.target.value = PROTOCOL_DEFAULTS[nextProto] || PROTOCOL_DEFAULTS.auto;
      }
      if (fields.planFile && (forceTargetUpdate || !state.planEdited)) {
        fields.planFile.value = PROTOCOL_PLAN_DEFAULTS[nextProto] || PROTOCOL_PLAN_DEFAULTS.auto;
      }
      render();
    }

    function updateExtraPathVisibility() {
      if (!extraPaths) {
        return;
      }
      var showMtls = Boolean(checks.mtls && checks.mtls.checked);
      var showBearer = Boolean(checks.bearer && checks.bearer.checked);
      var showLb = Boolean(checks.lb && checks.lb.checked);
      var showPlan = Boolean(checks.plan && checks.plan.checked);

      if (wraps.mtlsCert) { wraps.mtlsCert.hidden = !showMtls; }
      if (wraps.mtlsKey) { wraps.mtlsKey.hidden = !showMtls; }
      if (wraps.mtlsCa) { wraps.mtlsCa.hidden = !showMtls; }
      if (wraps.bearer) { wraps.bearer.hidden = !showBearer; }
      if (wraps.lb) { wraps.lb.hidden = !showLb; }
      if (wraps.plan) { wraps.plan.hidden = !showPlan; }

      extraPaths.hidden = !(showMtls || showBearer || showLb || showPlan);
    }

    function buildCommandParts() {
      var groups = [];

      if (state.mode === "import") {
        var source = cleanVal(fields.importSource, "curl");
        var inPath = cleanVal(fields.importIn, IMPORT_DEFAULTS[source].input);
        var outPath = cleanVal(fields.importOut, IMPORT_DEFAULTS[source].output);
        groups.push(["lemmings", "import"]);
        groups.push(["-from", shellQuote(source)]);
        groups.push(["-in", shellQuote(inPath)]);
        groups.push(["-out", shellQuote(outPath)]);
        return groups;
      }

      if (state.mode === "capacity") {
        groups.push(["lemmings", "capacity"]);
      } else {
        groups.push(["lemmings"]);
      }

      var target = cleanVal(fields.target, PROTOCOL_DEFAULTS[state.protocol] || PROTOCOL_DEFAULTS.auto);
      groups.push(["-hit", shellQuote(target)]);

      if (state.protocol !== "auto") {
        groups.push(["-protocol", shellQuote(state.protocol)]);
      }

      if (state.mode === "swarm") {
        groups.push(["-vus", shellQuote(cleanVal(fields.vus, "24"))]);
        groups.push(["-until", shellQuote(cleanVal(fields.swarmUntil, "60s"))]);
        var sRamp = fields.swarmRamp ? fields.swarmRamp.value.trim() : "";
        if (sRamp !== "") {
          groups.push(["-ramp", shellQuote(sRamp)]);
        }
      } else if (state.mode === "terrains") {
        groups.push(["-terrain", shellQuote(cleanVal(fields.terrain, "4"))]);
        groups.push(["-pack", shellQuote(cleanVal(fields.pack, "10"))]);
        groups.push(["-limit", shellQuote(cleanVal(fields.limit, "40"))]);
        groups.push(["-until", shellQuote(cleanVal(fields.terrainsUntil, "60s"))]);
        var tRamp = fields.terrainsRamp ? fields.terrainsRamp.value.trim() : "";
        if (tRamp !== "") {
          groups.push(["-ramp", shellQuote(tRamp)]);
        }
      } else if (state.mode === "rate") {
        groups.push(["-rate", shellQuote(cleanVal(fields.rate, "120"))]);
        var rRamp = fields.rateRamp ? fields.rateRamp.value.trim() : "";
        if (rRamp !== "") {
          groups.push(["-rate-ramp", shellQuote(rRamp)]);
        }
        groups.push(["-until", shellQuote(cleanVal(fields.rateUntil, "60s"))]);
        var rVus = fields.rateVus ? fields.rateVus.value.trim() : "";
        if (rVus !== "") {
          groups.push(["-vus", shellQuote(rVus)]);
        }
      } else if (state.mode === "capacity") {
        groups.push(["-capacity-start", shellQuote(cleanVal(fields.capStart, "1"))]);
        groups.push(["-capacity-max", shellQuote(cleanVal(fields.capMax, "64"))]);
        groups.push(["-capacity-level", shellQuote(cleanVal(fields.capLevel, "20s"))]);
        groups.push(["-p95-budget", shellQuote(cleanVal(fields.capP95, "500ms"))]);
        groups.push(["-max-failure-rate", shellQuote(cleanVal(fields.capFail, "0.01"))]);
        var capTerrains = parseInt(cleanVal(fields.capTerrains, "1"), 10);
        if (!isNaN(capTerrains) && capTerrains > 1) {
          groups.push(["-terrain", String(capTerrains)]);
        }
      }

      if (checks.plan && checks.plan.checked) {
        groups.push([
          "-plan",
          shellQuote(cleanVal(fields.planFile, PROTOCOL_PLAN_DEFAULTS[state.protocol] || "plan.yaml"))
        ]);
      }

      if (checks.tls13 && checks.tls13.checked) {
        groups.push(["-tls-min-version", "1.3"]);
      }

      if (checks.mtls && checks.mtls.checked) {
        groups.push(["-tls-cert", shellQuote(cleanVal(fields.tlsCert, "~/.config/lemmings/client.crt"))]);
        groups.push(["-tls-key", shellQuote(cleanVal(fields.tlsKey, "~/.config/lemmings/client.key"))]);
        var caPath = fields.tlsCa ? fields.tlsCa.value.trim() : "";
        if (caPath !== "") {
          groups.push(["-tls-ca-file", shellQuote(caPath)]);
        }
      }

      if (checks.bearer && checks.bearer.checked) {
        groups.push([
          "-auth-bearer-file",
          shellQuote(cleanVal(fields.bearerFile, "~/.config/lemmings/bearer.token"))
        ]);
      }

      if (checks.lb && checks.lb.checked) {
        groups.push(["-lb-header", shellQuote(cleanVal(fields.lbHeader, "X-Served-By"))]);
      }

      if (checks.fresh && checks.fresh.checked) {
        groups.push(["-conn-mode", "fresh"]);
      }

      if (checks.dryrun && checks.dryrun.checked) {
        groups.push(["-dry-run"]);
      }

      return groups;
    }

    function formatCommand(groups, multiLine) {
      if (!multiLine || groups.length <= 2) {
        return groups.map(function (g) { return g.join(" "); }).join(" ");
      }
      var lines = [groups[0].join(" ") + " \\"];
      for (var i = 1; i < groups.length; i++) {
        var suffix = i < groups.length - 1 ? " \\" : "";
        lines.push("  " + groups[i].join(" ") + suffix);
      }
      return lines.join("\n");
    }

    function appendSummaryPill(text, className) {
      var pill = document.createElement("span");
      pill.className = className ? "summary-pill " + className : "summary-pill";
      pill.textContent = text;
      summaryEl.appendChild(pill);
    }

    function renderSummary() {
      while (summaryEl.firstChild) {
        summaryEl.removeChild(summaryEl.firstChild);
      }
      var modeLabels = {
        swarm: "mode: swarm (-vus)",
        terrains: "mode: terrains (-terrain/-pack)",
        rate: "mode: open-model (-rate)",
        capacity: "mode: capacity search",
        import: "mode: import plan"
      };
      appendSummaryPill(modeLabels[state.mode] || state.mode, "accent-cyan");

      if (state.mode === "import") {
        appendSummaryPill("source: " + cleanVal(fields.importSource, "curl"), "accent-pink");
        return;
      }

      appendSummaryPill("protocol: " + state.protocol, "accent-pink");
      if (checks.tls13 && checks.tls13.checked) {
        appendSummaryPill("TLS 1.3 strict", "accent-orange");
      }
      if (checks.mtls && checks.mtls.checked) {
        appendSummaryPill("mTLS 0600 key", "accent-orange");
      }
      if (checks.bearer && checks.bearer.checked) {
        appendSummaryPill("bearer file (0600)", "");
      }
      if (checks.lb && checks.lb.checked) {
        appendSummaryPill("LB skew diagnostics", "");
      }
      if (checks.fresh && checks.fresh.checked) {
        appendSummaryPill("fresh TCP/TLS conns", "");
      }
      if (checks.plan && checks.plan.checked) {
        appendSummaryPill("YAML plan", "");
      }
      if (checks.dryrun && checks.dryrun.checked) {
        appendSummaryPill("pre-flight dry-run", "");
      }
    }

    function render() {
      updateExtraPathVisibility();
      var groups = buildCommandParts();
      outputEl.textContent = formatCommand(groups, state.multiLine);
      renderSummary();
    }

    function resetAll() {
      state.targetEdited = false;
      state.planEdited = false;
      state.importInEdited = false;
      fields.vus.value = "24";
      fields.swarmUntil.value = "60s";
      fields.swarmRamp.value = "10s";
      fields.terrain.value = "4";
      fields.pack.value = "10";
      fields.limit.value = "40";
      fields.terrainsUntil.value = "60s";
      fields.terrainsRamp.value = "10s";
      fields.rate.value = "120";
      fields.rateRamp.value = "15s";
      fields.rateUntil.value = "60s";
      fields.rateVus.value = "200";
      fields.capStart.value = "1";
      fields.capMax.value = "64";
      fields.capLevel.value = "20s";
      fields.capP95.value = "500ms";
      fields.capFail.value = "0.01";
      fields.capTerrains.value = "1";
      fields.importSource.value = "curl";
      fields.importIn.value = IMPORT_DEFAULTS.curl.input;
      fields.importOut.value = IMPORT_DEFAULTS.curl.output;
      fields.tlsCert.value = "~/.config/lemmings/client.crt";
      fields.tlsKey.value = "~/.config/lemmings/client.key";
      fields.tlsCa.value = "~/.config/lemmings/ca.pem";
      fields.bearerFile.value = "~/.config/lemmings/bearer.token";
      fields.lbHeader.value = "X-Served-By";
      Object.keys(checks).forEach(function (k) {
        if (checks[k]) {
          checks[k].checked = false;
        }
      });
      setProtocol("auto", true);
      setMode("swarm");
    }

    function applyPreset(name) {
      resetAll();
      if (name === "mcp-capacity") {
        setProtocol("mcp", true);
        setMode("capacity");
        fields.capStart.value = "1";
        fields.capMax.value = "64";
        fields.capLevel.value = "20s";
        fields.capP95.value = "500ms";
        fields.capFail.value = "0.01";
        checks.tls13.checked = true;
        checks.bearer.checked = true;
        checks.lb.checked = true;
      } else if (name === "grpc-mtls") {
        setProtocol("grpc", true);
        setMode("swarm");
        fields.vus.value = "32";
        fields.swarmUntil.value = "60s";
        fields.swarmRamp.value = "10s";
        checks.tls13.checked = true;
        checks.mtls.checked = true;
        checks.plan.checked = true;
      } else if (name === "open-rate") {
        setProtocol("http", true);
        setMode("rate");
        fields.rate.value = "250";
        fields.rateRamp.value = "20s";
        fields.rateUntil.value = "120s";
        fields.rateVus.value = "300";
        checks.tls13.checked = true;
        checks.lb.checked = true;
      } else if (name === "terrain-lb") {
        setProtocol("jsonrpc", true);
        setMode("terrains");
        fields.terrain.value = "4";
        fields.pack.value = "8";
        fields.limit.value = "32";
        fields.terrainsUntil.value = "45s";
        fields.terrainsRamp.value = "5s";
        checks.lb.checked = true;
        checks.fresh.checked = true;
        checks.plan.checked = true;
      } else if (name === "import-openapi") {
        setMode("import");
        fields.importSource.value = "openapi";
        fields.importIn.value = IMPORT_DEFAULTS.openapi.input;
        fields.importOut.value = "api-plan.yaml";
      }
      render();
    }

    modeButtons.forEach(function (btn) {
      btn.addEventListener("click", function () {
        setMode(btn.getAttribute("data-mode"));
      });
    });

    protoButtons.forEach(function (btn) {
      btn.addEventListener("click", function () {
        setProtocol(btn.getAttribute("data-protocol"), false);
      });
    });

    presetButtons.forEach(function (btn) {
      btn.addEventListener("click", function () {
        applyPreset(btn.getAttribute("data-preset"));
      });
    });

    if (fields.target) {
      fields.target.addEventListener("input", function () {
        state.targetEdited = true;
        render();
      });
    }

    if (fields.planFile) {
      fields.planFile.addEventListener("input", function () {
        state.planEdited = true;
        render();
      });
    }

    if (fields.importIn) {
      fields.importIn.addEventListener("input", function () {
        state.importInEdited = true;
        render();
      });
    }

    if (fields.importSource) {
      fields.importSource.addEventListener("change", function () {
        var src = fields.importSource.value;
        if (!state.importInEdited && IMPORT_DEFAULTS[src] && fields.importIn) {
          fields.importIn.value = IMPORT_DEFAULTS[src].input;
        }
        render();
      });
    }

    Object.keys(fields).forEach(function (k) {
      var el = fields[k];
      if (!el || el === fields.target || el === fields.planFile || el === fields.importIn || el === fields.importSource) {
        return;
      }
      el.addEventListener("input", render);
      el.addEventListener("change", render);
    });

    Object.keys(checks).forEach(function (k) {
      if (checks[k]) {
        checks[k].addEventListener("change", render);
      }
    });

    if (wrapToggleBtn) {
      wrapToggleBtn.addEventListener("click", function () {
        state.multiLine = !state.multiLine;
        wrapToggleBtn.setAttribute("aria-pressed", state.multiLine ? "true" : "false");
        wrapToggleBtn.textContent = state.multiLine ? "Multi-line" : "Single-line";
        render();
      });
    }

    if (resetBtn) {
      resetBtn.addEventListener("click", resetAll);
    }

    if (copyCmdBtn) {
      copyCmdBtn.addEventListener("click", function () {
        copyText(outputEl.textContent).then(function (ok) {
          flashCopied(copyCmdBtn, ok);
        });
      });
    }

    render();
  }

  document.addEventListener("DOMContentLoaded", function () {
    initTheme();
    initCopyButtons();
    initInstallTabs();
    initCommandBuilder();
  });
})();
