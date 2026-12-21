// hamr dev — live reload client.
// Injected into HTML responses by the dev proxy.

(function() {
    "use strict";

    var MIN_DELAY = 1000;
    var MAX_DELAY = 30000;
    var delay = MIN_DELAY;

    // --- State ---

    var widget = null;
    var panel = null;
    var panelOpen = false;
    var config = null;        // {rules:[], daemons:[]}
    var buildingRules = {};   // name -> true while building
    var ruleErrors = {};      // name -> {output: "..."} for failed builds
    var ruleOk = {};          // name -> true after successful build
    var ruleOkTimers = {};    // name -> timeout id to clear ok state
    var connectionState = "disconnected";
    var dockerStatus = {};    // compose name -> [{service, state, health, status}]
    var dockerPollTimer = null;
    var closeMenusListener = null;  // stored to avoid leak on re-render
    var darkOn = false;       // dark comfort filter state (server-owned)
    var appActions = [];      // actions from /__hamr/app/actions (empty when unavailable)
    var appAccounts = [];     // test accounts from the same endpoint
    var appMe = null;         // {email,label,phone} from /__hamr/app/whoami, null when logged out/unsupported
    var actionRunning = {};   // action name -> true while its POST is in flight
    var actionForms = {};     // action name -> {inputIdx: value} kept across panel re-renders
    var openForm = "";        // name of the action whose inline form is open
    var actionMsg = null;     // {ok, text} last action result
    var actionMsgTimer = null;
    var loginMsg = "";        // "Open the login page first" hint
    var loginMsgTimer = null;
    var loginTarget = null;   // {form, email, pass} when a login form is on the page
    var detectTimer = null;

    // --- Logs State ---

    var logLines = [];           // accumulated {rule, text} entries
    var logOverlay = null;       // overlay DOM element
    var LOG_VISIBLE = 20;        // visible lines (controls window height)
    var BUFFER_MAX = 5000;       // max stored lines (internal cap)
    var LOG_LINE_H = 16.5;       // line height in px (11px * 1.5)
    var STORAGE_KEY = "__hamr_logs";
    var STORAGE_KEY_CAP = "__hamr_logs_cap";
    var STORAGE_KEY_TAB = "__hamr_logs_tab";
    var STORAGE_KEY_TUCK = "__hamr_tucked";
    var activeLogTab = "hamr";   // "hamr" or "docker"

    // Restore saved settings.
    try {
        var savedCap = parseInt(localStorage.getItem(STORAGE_KEY_CAP), 10);
        if (savedCap > 0) LOG_VISIBLE = savedCap;
        var savedTab = localStorage.getItem(STORAGE_KEY_TAB);
        if (savedTab === "docker") activeLogTab = "docker";
    } catch(e) {}

    // --- ANSI to HTML ---

    var ANSI_COLORS = {
        "30": "#4B5563", "31": "#F87171", "32": "#4ADE80", "33": "#FCD34D",
        "34": "#60A5FA", "35": "#C084FC", "36": "#67E8F9", "37": "#E8E8E8",
        "90": "#6B7280", "91": "#FCA5A5", "92": "#86EFAC", "93": "#FDE68A",
        "94": "#93C5FD", "95": "#D8B4FE", "96": "#A5F3FC", "97": "#FFFFFF"
    };

    // --- Docker log colors ---

    var DOCKER_CONTAINER_COLORS = [
        "#67E8F9", "#FCD34D", "#C084FC", "#4ADE80",
        "#60A5FA", "#F97316", "#FB7185", "#A78BFA"
    ];
    var dockerColorMap = {};
    var dockerColorIdx = 0;
    var DOCKER_ERROR_RE = /\b(error|err|fatal|panic|exception|crit)\b/i;

    function getContainerColor(name) {
        if (!dockerColorMap[name]) {
            dockerColorMap[name] = DOCKER_CONTAINER_COLORS[dockerColorIdx % DOCKER_CONTAINER_COLORS.length];
            dockerColorIdx++;
        }
        return dockerColorMap[name];
    }

    function ansiToHtml(s) {
        var result = "";
        var open = false;
        var i = 0;
        while (i < s.length) {
            if (s.charCodeAt(i) === 0x1B && i + 1 < s.length && s[i + 1] === "[") {
                var j = i + 2;
                while (j < s.length && s[j] !== "m") j++;
                if (j < s.length) {
                    var codes = s.substring(i + 2, j).split(";");
                    if (open) { result += "</span>"; open = false; }
                    var styles = [];
                    for (var c = 0; c < codes.length; c++) {
                        var code = codes[c];
                        if (code === "1") {
                            styles.push("font-weight:bold");
                        } else if (ANSI_COLORS[code]) {
                            styles.push("color:" + ANSI_COLORS[code]);
                        }
                        // "0" or "" = reset, just close span (already done above)
                    }
                    if (styles.length > 0) {
                        result += '<span style="' + styles.join(";") + '">';
                        open = true;
                    }
                    i = j + 1;
                    continue;
                }
            }
            var ch = s[i];
            if (ch === "<") result += "&lt;";
            else if (ch === ">") result += "&gt;";
            else if (ch === "&") result += "&amp;";
            else if (ch === '"') result += "&quot;";
            else result += ch;
            i++;
        }
        if (open) result += "</span>";
        return result;
    }

    // --- Dark Comfort Filter ---

    function setDark(on) {
        darkOn = !!on;
        document.documentElement.classList.toggle("__hamr-dark", darkOn);
        if (panel) {
            var cb = panel.querySelector(".hp-dark-toggle");
            if (cb) cb.checked = darkOn;
        }
    }

    // --- Status Widget ---

    function createWidget() {
        var style = document.createElement("style");
        style.textContent =
            "@keyframes __hamr-pulse{0%,100%{opacity:1}50%{opacity:0.4}}" +
            "@keyframes __hamr-spin{0%{transform:rotate(0deg)}100%{transform:rotate(360deg)}}" +
            "#__hamr-status{position:fixed;bottom:16px;left:16px;z-index:99999;" +
            "width:60px;height:60px;border-radius:12px;border:3px solid #FFB347;" +
            "background:#1F2326;display:flex;align-items:center;justify-content:center;" +
            "cursor:pointer;opacity:0.6;transition:opacity 0.2s,border-color 0.3s;" +
            "box-shadow:0 2px 8px rgba(0,0,0,0.3);overflow:hidden;}" +
            "#__hamr-status:hover{opacity:1}" +
            "#__hamr-status[data-tucked]{left:0;width:14px;border-left:0;border-radius:0 8px 8px 0}" +
            "#__hamr-status[data-tucked] img{display:none !important}" +
            "#__hamr-status.disconnected{border-color:#C92E0A;opacity:1;animation:__hamr-pulse 1.5s ease-in-out infinite}" +
            "#__hamr-status.error{border-color:#EF4444;opacity:1}" +
            "#__hamr-status.reloading{border-color:#FF8C32;opacity:1}" +
            "#__hamr-status.reloading img{animation:__hamr-spin 1s ease-out infinite}" +




            // Panel styles — opens upward above the widget
            "#__hamr-panel{position:fixed;bottom:86px;left:16px;z-index:100001;" +
            "width:320px;max-height:calc(100vh - 102px);overflow-y:auto;background:#1F2326;border:1px solid #3A3F45;border-radius:10px;" +
            "box-shadow:0 4px 20px rgba(0,0,0,0.5);font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,sans-serif;" +
            "font-size:13px;color:#D4D4D4;overflow-x:hidden;" +
            "transform:translateY(8px);opacity:0;transition:transform 0.15s ease-out,opacity 0.15s ease-out;pointer-events:none;}" +
            "#__hamr-panel.open{transform:translateY(0);opacity:1;pointer-events:auto;}" +
            "#__hamr-panel *{box-sizing:border-box;}" +

            // Header
            "#__hamr-panel .hp-header{display:flex;align-items:center;justify-content:space-between;" +
            "padding:12px 14px;border-bottom:1px solid #3A3F45;}" +
            "#__hamr-panel .hp-title{font-weight:600;font-size:14px;color:#E8E8E8;}" +
            "#__hamr-panel .hp-dot{width:8px;height:8px;border-radius:50%;flex-shrink:0;}" +
            "#__hamr-panel .hp-dot.connected{background:#4ADE80;}" +
            "#__hamr-panel .hp-dot.disconnected{background:#C92E0A;animation:__hamr-pulse 1.5s ease-in-out infinite;}" +

            // Section
            "#__hamr-panel .hp-section{padding:10px 14px;}" +
            "#__hamr-panel .hp-section+.hp-section{border-top:1px solid #2E3338;}" +
            "#__hamr-panel .hp-label{font-size:10px;text-transform:uppercase;letter-spacing:0.05em;" +
            "color:#8B8B8B;margin-bottom:8px;font-weight:600;}" +

            // Rule row
            "#__hamr-panel .hp-rule{display:flex;align-items:center;gap:8px;padding:4px 0;}" +
            "#__hamr-panel .hp-rule-dot{width:6px;height:6px;border-radius:50%;flex-shrink:0;background:#4B5563;}" +
            "#__hamr-panel .hp-rule-dot.building{background:#FF8C32;animation:__hamr-pulse 1s ease-in-out infinite;}" +
            "#__hamr-panel .hp-rule-name{font-weight:500;color:#E8E8E8;}" +
            "#__hamr-panel .hp-rule-detail{color:#6B7280;font-size:11px;margin-left:auto;white-space:nowrap;" +
            "overflow:hidden;text-overflow:ellipsis;max-width:160px;}" +

            // Action buttons
            "#__hamr-panel .hp-action-btn{background:none;border:1px solid #3A3F45;border-radius:4px;" +
            "color:#6B7280;font-size:11px;padding:2px 6px;cursor:pointer;line-height:1.3;" +
            "transition:color 0.15s,border-color 0.15s;}" +
            "#__hamr-panel .hp-action-btn:hover{color:#E8E8E8;border-color:#6B7280;}" +
            "#__hamr-panel .hp-run-btn{background:none;border:none;color:#6B7280;font-size:13px;" +
            "cursor:pointer;padding:0 4px;line-height:1;flex-shrink:0;transition:color 0.15s;}" +
            "#__hamr-panel .hp-run-btn:hover{color:#4ADE80;}" +

            // Docker section
            "#__hamr-panel .hp-docker-svc{display:flex;align-items:center;gap:8px;padding:4px 0;}" +
            "#__hamr-panel .hp-docker-dot{width:6px;height:6px;border-radius:50%;flex-shrink:0;background:#4B5563;}" +
            "#__hamr-panel .hp-docker-dot.running{background:#4ADE80;}" +
            "#__hamr-panel .hp-docker-dot.exited{background:#EF4444;}" +
            "#__hamr-panel .hp-docker-dot.restarting{background:#FCD34D;animation:__hamr-pulse 1s ease-in-out infinite;}" +
            "#__hamr-panel .hp-docker-dot.paused{background:#FCD34D;}" +
            "#__hamr-panel .hp-docker-dot.dead{background:#EF4444;}" +
            "#__hamr-panel .hp-docker-dot.created{background:#6B7280;}" +
            "#__hamr-panel .hp-docker-svc-name{font-weight:500;color:#E8E8E8;}" +
            "#__hamr-panel .hp-docker-svc-file{color:#6B7280;font-size:11px;margin-left:auto;white-space:nowrap;" +
            "overflow:hidden;text-overflow:ellipsis;max-width:140px;}" +
            "#__hamr-panel .hp-docker-cog{position:relative;flex-shrink:0;}" +
            "#__hamr-panel .hp-docker-cog-btn{background:none;border:none;color:#4B5563;font-size:14px;" +
            "cursor:pointer;padding:0 2px;line-height:1;transition:color 0.15s;}" +
            "#__hamr-panel .hp-docker-cog-btn:hover{color:#E8E8E8;}" +
            "#__hamr-panel .hp-docker-menu{display:none;position:absolute;right:0;bottom:100%;z-index:100002;" +
            "background:#2A2E33;border:1px solid #3A3F45;border-radius:6px;box-shadow:0 4px 12px rgba(0,0,0,0.4);" +
            "min-width:90px;overflow:hidden;}" +
            "#__hamr-panel .hp-docker-menu.open{display:block;}" +
            "#__hamr-panel .hp-docker-menu-item{display:block;width:100%;background:none;border:none;" +
            "color:#D4D4D4;font-size:12px;padding:6px 12px;cursor:pointer;text-align:left;}" +
            "#__hamr-panel .hp-docker-menu-item:hover{background:#3A3F45;color:#E8E8E8;}" +
            "#__hamr-panel .hp-docker-menu-item.danger{color:#F87171;}" +
            "#__hamr-panel .hp-docker-menu-item.danger:hover{background:#3A2020;color:#FCA5A5;}" +

            // Daemon row
            "#__hamr-panel .hp-daemon{display:flex;align-items:center;gap:8px;padding:4px 0;}" +
            "#__hamr-panel .hp-daemon-dot{width:6px;height:6px;border-radius:50%;flex-shrink:0;background:#4ADE80;}" +
            "#__hamr-panel .hp-daemon-dot.error{background:#EF4444;}" +
            "#__hamr-panel .hp-daemon-name{font-weight:500;color:#E8E8E8;}" +
            "#__hamr-panel .hp-daemon-cmd{color:#6B7280;font-size:11px;margin-left:auto;white-space:nowrap;" +
            "overflow:hidden;text-overflow:ellipsis;max-width:160px;}" +

            // Error section
            "#__hamr-panel .hp-error-label{color:#EF4444;}" +
            "#__hamr-panel .hp-error-rule{font-weight:600;color:#E8E8E8;margin-bottom:4px;}" +
            "#__hamr-panel .hp-error-output{background:#18181B;border:1px solid #3A3F45;border-radius:6px;" +
            "padding:8px;font-family:'SF Mono',Monaco,Consolas,monospace;font-size:11px;color:#F87171;" +
            "max-height:200px;overflow-y:auto;white-space:pre-wrap;word-break:break-all;margin-bottom:8px;}" +

            // Status dots
            "#__hamr-panel .hp-rule-dot.ok{background:#4ADE80;}" +
            "#__hamr-panel .hp-rule-dot.error{background:#EF4444;}" +

            // Footer toggle
            "#__hamr-panel .hp-footer{padding:10px 14px;border-top:1px solid #2E3338;display:flex;flex-direction:column;align-items:stretch;gap:8px;}" +
            "#__hamr-panel .hp-footer label{display:flex;align-items:center;gap:6px;font-size:12px;color:#6B7280;cursor:pointer;}" +
            "#__hamr-panel .hp-footer label:hover{color:#D4D4D4;}" +
            "#__hamr-panel .hp-footer input[type=checkbox]{accent-color:#FFB347;cursor:pointer;}" +
            "#__hamr-panel .hp-mail-btn{display:flex;align-items:center;gap:6px;font-size:12px;color:#6B7280;" +
            "text-decoration:none;padding:6px 8px;border:1px solid #3A3F45;border-radius:6px;" +
            "background:#2A2E33;transition:color 0.15s,border-color 0.15s,background 0.15s;}" +
            "#__hamr-panel .hp-mail-btn:hover{color:#E8E8E8;border-color:#FFB347;background:#2F3438;}" +
            "#__hamr-panel .hp-mail-btn svg{flex-shrink:0;}" +

            // Dev actions, test accounts, login badge
            "#__hamr-status .hp-badge{position:absolute;top:2px;right:2px;min-width:16px;height:16px;" +
            "padding:0 4px;border-radius:8px;background:#FFB347;color:#1F2326;font:700 10px/16px sans-serif;" +
            "text-align:center;pointer-events:none;display:none;}" +
            "#__hamr-panel .hp-app-btn{display:flex;align-items:center;justify-content:space-between;gap:8px;" +
            "width:100%;margin:0 0 6px;padding:6px 8px;background:#2A2E33;border:1px solid #3A3F45;" +
            "border-radius:6px;color:#E8E8E8;font-size:12px;text-align:left;cursor:pointer;" +
            "transition:border-color 0.15s,background 0.15s;}" +
            "#__hamr-panel .hp-app-btn:hover{border-color:#FFB347;background:#2F3438;}" +
            "#__hamr-panel .hp-app-btn:disabled{opacity:0.5;cursor:default;}" +
            "#__hamr-panel .hp-app-btn.danger{color:#F87171;border-color:#7F1D1D;}" +
            "#__hamr-panel .hp-app-btn.danger:hover{border-color:#EF4444;background:#3A2020;}" +
            "#__hamr-panel .hp-app-sub{color:#6B7280;font-size:11px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;}" +
            "#__hamr-panel .hp-app-form{margin:0 0 8px;padding:8px;background:#18181B;border:1px solid #3A3F45;border-radius:6px;}" +
            "#__hamr-panel .hp-app-form label{display:block;margin-bottom:6px;font-size:11px;color:#8B8B8B;}" +
            "#__hamr-panel .hp-app-form input[type=text],#__hamr-panel .hp-app-form input[type=number]," +
            "#__hamr-panel .hp-app-form select{display:block;width:100%;margin-top:2px;padding:4px 6px;" +
            "background:#2A2E33;border:1px solid #3A3F45;border-radius:4px;color:#E8E8E8;font-size:12px;}" +
            "#__hamr-panel .hp-app-form input[type=checkbox]{margin-right:6px;accent-color:#FFB347;}" +
            "#__hamr-panel .hp-app-msg{font-size:11px;color:#4ADE80;word-break:break-word;}" +
            "#__hamr-panel .hp-app-msg.err{color:#F87171;}" +

            // Dark comfort filter: invert the whole document, then re-invert
            // media and hamr's own overlay so photos and the panel stay true.
            // Inline <svg> is deliberately left inverted — icons should flip
            // with the text they sit next to.
            // ponytail: the filter makes <html> a containing block, so a site's
            // position:fixed elements anchor to it; rare layout shift, accepted.
            "html.__hamr-dark{filter:invert(1) hue-rotate(180deg);}" +
            "html.__hamr-dark img,html.__hamr-dark video,html.__hamr-dark canvas," +
            "html.__hamr-dark picture,html.__hamr-dark iframe,html.__hamr-dark #__hamr-status," +
            "html.__hamr-dark #__hamr-panel,html.__hamr-dark #__hamr-logs" +
            "{filter:invert(1) hue-rotate(180deg);}" +

            // Logs overlay — to the right of the widget, fills remaining width
            "#__hamr-logs{position:fixed;bottom:16px;left:86px;right:16px;z-index:100000;" +
            "background:#1A1D20;border:1px solid #3A3F45;border-radius:10px;" +
            "box-shadow:0 4px 24px rgba(0,0,0,0.6);font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,sans-serif;" +
            "font-size:13px;color:#D4D4D4;overflow:hidden;}" +
            "#__hamr-logs *{box-sizing:border-box;}" +
            "#__hamr-logs .hl-header{display:flex;align-items:center;" +
            "padding:0 14px 0 0;border-bottom:1px solid #3A3F45;flex-shrink:0;}" +
            "#__hamr-logs .hl-tabs{display:flex;gap:0;}" +
            "#__hamr-logs .hl-tab{padding:10px 14px;font-weight:600;font-size:13px;color:#6B7280;" +
            "cursor:pointer;border-bottom:2px solid transparent;transition:color 0.15s,border-color 0.15s;" +
            "background:none;border-top:none;border-left:none;border-right:none;}" +
            "#__hamr-logs .hl-tab:hover{color:#D4D4D4;}" +
            "#__hamr-logs .hl-tab.active{color:#E8E8E8;border-bottom-color:#FFB347;}" +
            "#__hamr-logs .hl-close{background:none;border:none;color:#6B7280;font-size:18px;" +
            "cursor:pointer;padding:0 4px;line-height:1;margin-left:auto;}" +
            "#__hamr-logs .hl-close:hover{color:#E8E8E8;}" +
            "#__hamr-logs .hl-cap{display:flex;align-items:center;gap:0;margin-left:auto;margin-right:12px;" +
            "font-size:11px;color:#6B7280;background:#2A2E33;border:1px solid #3A3F45;border-radius:5px;" +
            "padding:3px 8px 3px 8px;}" +
            "#__hamr-logs .hl-cap span{margin-right:6px;}" +
            "#__hamr-logs .hl-cap input{width:48px;background:transparent;border:none;" +
            "color:#D4D4D4;font-size:11px;font-family:'SF Mono',Monaco,Consolas,monospace;text-align:right;padding:0;" +
            "-moz-appearance:textfield;}" +
            "#__hamr-logs .hl-cap input::-webkit-outer-spin-button," +
            "#__hamr-logs .hl-cap input::-webkit-inner-spin-button{-webkit-appearance:none;margin:0;}" +
            "#__hamr-logs .hl-cap input:focus{outline:none;color:#FFB347;}" +
            "#__hamr-logs .hl-body{overflow-y:auto;padding:8px 12px;" +
            "font-family:'SF Mono',Monaco,Consolas,monospace;font-size:11px;" +
            "line-height:1.5;white-space:pre-wrap;word-break:break-all;}" +
            "#__hamr-logs .hl-line{}" +
            "#__hamr-logs .hl-rule{color:#6B7280;}" +
            "#__hamr-logs .hl-docker-body{overflow-y:auto;padding:8px 12px;" +
            "font-family:'SF Mono',Monaco,Consolas,monospace;font-size:11px;" +
            "line-height:1.5;white-space:pre-wrap;word-break:break-all;}";
        document.head.appendChild(style);

        widget = document.createElement("div");
        widget.id = "__hamr-status";
        widget.title = "hamr: connecting...";
        widget.innerHTML = '<img src="/__hamr/logo.png" width="48" height="48" alt="hamr" style="display:block;pointer-events:none"><span class="hp-badge"></span>';
        try { if (localStorage.getItem(STORAGE_KEY_TUCK) === "1") widget.dataset.tucked = ""; } catch(e) {}
        widget.addEventListener("click", function(e) {
            e.stopPropagation();
            togglePanel();
        });
        document.body.appendChild(widget);

        // Restore logs overlay from localStorage.
        try {
            if (localStorage.getItem(STORAGE_KEY) === "1") {
                openLogOverlay();
            }
        } catch(e) {}

        loadApp();
        detectLogin();
        scheduleDetect();
        document.addEventListener("htmx:afterSwap", scheduleDetect);
        document.addEventListener("htmx:load", scheduleDetect);
        new MutationObserver(scheduleDetect).observe(document.body, {childList: true, subtree: true});

        // Close panel on outside click.
        document.addEventListener("click", function(e) {
            if (panelOpen && panel && !panel.contains(e.target) && !widget.contains(e.target)) {
                closePanel();
            }
        });
    }

    function stripAnsi(s) {
        return s.replace(/\x1B\[[0-9;]*[A-Za-z]/g, "");
    }

    function hasErrors() {
        for (var k in ruleErrors) {
            if (ruleErrors.hasOwnProperty(k)) return true;
        }
        return false;
    }

    function updateWidgetState() {
        if (!widget) return;
        if (hasErrors()) {
            setWidgetClass("error", "hamr: build errors");
        } else {
            var anyBuilding = false;
            for (var k in buildingRules) {
                if (buildingRules.hasOwnProperty(k)) { anyBuilding = true; break; }
            }
            if (anyBuilding) {
                setWidgetClass("reloading", "hamr: building...");
            } else {
                setWidgetClass("", "hamr: connected");
            }
        }
        updatePanelStatus();
    }

    function setWidgetClass(cls, title) {
        if (!widget) return;
        widget.className = cls;
        widget.title = title;
    }

    function setState(state) {
        if (connectionState === state) return;
        connectionState = state;
        if (!widget) return;
        if (state === "connected") {
            updateWidgetState();
        } else if (state === "disconnected") {
            widget.className = "disconnected";
            widget.title = "hamr: disconnected";
        } else if (state === "reloading") {
            widget.className = "reloading";
            widget.title = "hamr: reloading...";
        }
        updatePanelStatus();
    }

    // A sandboxed frame has an opaque origin: /__hamr/* is cross-origin from
    // there, so the widget could only fail. Same-origin frames (IDE preview
    // panes) keep it.
    function ensureWidget() {
        if (!widget && document.body && self.origin !== "null") {
            createWidget();
        }
    }

    // --- Popup Panel ---

    function togglePanel() {
        if (panelOpen) {
            closePanel();
        } else {
            openPanel();
        }
    }

    function openPanel() {
        if (!config) return;
        ensurePanel();
        loadApp();
        pollDockerStatus();
        renderPanel();
        panelOpen = true;
        // Trigger reflow then add class for animation.
        panel.offsetHeight; // eslint-disable-line no-unused-expressions
        panel.classList.add("open");
        startDockerPoll();
    }

    function closePanel() {
        panelOpen = false;
        if (panel) {
            panel.classList.remove("open");
        }
        stopDockerPoll();
    }

    // --- Docker Status Polling ---

    function pollDockerStatus() {
        if (!config || !config.docker_compose) return;
        for (var i = 0; i < config.docker_compose.length; i++) {
            (function(dc) {
                fetch("/__hamr/docker/" + encodeURIComponent(dc.name) + "/status")
                    .then(function(resp) { return resp.json(); })
                    .then(function(data) {
                        if (Array.isArray(data)) {
                            dockerStatus[dc.name] = data;
                            if (panelOpen) renderPanel();
                        }
                    })
                    .catch(function() {});
            })(config.docker_compose[i]);
        }
    }

    function startDockerPoll() {
        stopDockerPoll();
        if (!config || !config.docker_compose || config.docker_compose.length === 0) return;
        dockerPollTimer = setInterval(pollDockerStatus, 5000);
    }

    function stopDockerPoll() {
        if (dockerPollTimer) {
            clearInterval(dockerPollTimer);
            dockerPollTimer = null;
        }
    }

    function ensurePanel() {
        if (panel) return;
        panel = document.createElement("div");
        panel.id = "__hamr-panel";
        document.body.appendChild(panel);
    }

    function renderPanel() {
        if (!panel || !config) return;
        var dotClass = (connectionState === "connected") ? "connected" : "disconnected";
        var html = '<div class="hp-header">' +
            '<span class="hp-title">hamr dev</span>' +
            '<span class="hp-dot ' + dotClass + '"></span>' +
            '</div>';

        // Who the app says is logged in, with their own inboxes.
        html += meHtml();

        // Test accounts lead when a login form is on the page.
        var acctHtml = accountsHtml();
        var loginFirst = hasLogin();
        if (loginFirst) html += acctHtml;

        // Watch rules section.
        if (config.rules && config.rules.length > 0) {
            html += '<div class="hp-section"><div class="hp-label">Watching</div>';
            for (var i = 0; i < config.rules.length; i++) {
                var r = config.rules[i];
                var isBuilding = buildingRules[r.name];
                var isError = ruleErrors[r.name];
                var isOk = ruleOk[r.name];
                var dotCls = isError ? "error" : (isBuilding ? "building" : (isOk ? "ok" : ""));
                var detail = r.cmd || r.run || "";
                html += '<div class="hp-rule">' +
                    '<span class="hp-rule-dot ' + dotCls + '"></span>' +
                    '<span class="hp-rule-name">' + esc(r.name) + '</span>' +
                    '<span class="hp-rule-detail" title="' + esc(detail) + '">' + esc(detail) + '</span>' +
                    '<button class="hp-run-btn" data-rule="' + esc(r.name) + '" title="Run build">\u25B6</button>' +
                    '</div>';
            }
            html += '</div>';
        }

        // Errors section.
        if (hasErrors()) {
            html += '<div class="hp-section"><div class="hp-label hp-error-label">Errors</div>';
            for (var ek in ruleErrors) {
                if (!ruleErrors.hasOwnProperty(ek)) continue;
                var errInfo = ruleErrors[ek];
                var cleaned = stripAnsi(errInfo.output || "");
                var lines = cleaned.split("\n");
                if (lines.length > 50) {
                    lines = lines.slice(lines.length - 50);
                }
                html += '<div class="hp-error-rule">' + esc(ek) + '</div>' +
                    '<pre class="hp-error-output">' + esc(lines.join("\n")) + '</pre>';
            }
            html += '</div>';
        }

        // Daemons section.
        if (config.daemons && config.daemons.length > 0) {
            html += '<div class="hp-section"><div class="hp-label">Daemons</div>';
            for (var j = 0; j < config.daemons.length; j++) {
                var d = config.daemons[j];
                var daemonErr = ruleErrors[d.name];
                var daemonDotCls = daemonErr ? "error" : "";
                html += '<div class="hp-daemon">' +
                    '<span class="hp-daemon-dot ' + daemonDotCls + '"></span>' +
                    '<span class="hp-daemon-name">' + esc(d.name) + '</span>' +
                    '<span class="hp-daemon-cmd" title="' + esc(d.cmd) + '">' + esc(d.cmd) + '</span>' +
                    '</div>';
            }
            html += '</div>';
        }

        // Docker compose section — list each service with health LED and cog menu.
        if (config.docker_compose && config.docker_compose.length > 0) {
            html += '<div class="hp-section"><div class="hp-label">Docker</div>';
            for (var di = 0; di < config.docker_compose.length; di++) {
                var dc = config.docker_compose[di];
                var statuses = dockerStatus[dc.name] || [];
                // Build a set of known services from config or from live status.
                var svcs = (dc.services && dc.services.length > 0) ? dc.services.slice() : [];
                if (svcs.length === 0 && statuses.length > 0) {
                    for (var si = 0; si < statuses.length; si++) svcs.push(statuses[si].service);
                }
                // Render each service as its own row with cog menu.
                for (var sj = 0; sj < svcs.length; sj++) {
                    var svcName = svcs[sj];
                    var svcState = "";
                    for (var sk = 0; sk < statuses.length; sk++) {
                        if (statuses[sk].service === svcName) { svcState = statuses[sk].state; break; }
                    }
                    html += '<div class="hp-docker-svc">' +
                        '<span class="hp-docker-dot ' + esc(svcState) + '"></span>' +
                        '<span class="hp-docker-svc-name">' + esc(svcName) + '</span>' +
                        '<span class="hp-docker-svc-file" title="' + esc(dc.file) + '">' + esc(dc.file) + '</span>' +
                        '<span class="hp-docker-cog">' +
                        '<button class="hp-docker-cog-btn" data-docker="' + esc(dc.name) + '" data-svc="' + esc(svcName) + '">' +
                        '\u2699</button>' +
                        '<div class="hp-docker-menu">' +
                        '<button class="hp-docker-menu-item" data-docker="' + esc(dc.name) + '" data-svc="' + esc(svcName) + '" data-action="restart">Restart</button>' +
                        '<button class="hp-docker-menu-item danger" data-docker="' + esc(dc.name) + '" data-svc="' + esc(svcName) + '" data-action="wipe">Wipe &amp; Recreate</button>' +
                        '</div></span></div>';
                }
                // If no services known yet, show compose name as placeholder.
                if (svcs.length === 0) {
                    html += '<div class="hp-docker-svc">' +
                        '<span class="hp-docker-dot"></span>' +
                        '<span class="hp-docker-svc-name">' + esc(dc.name) + '</span>' +
                        '<span class="hp-docker-svc-file" title="' + esc(dc.file) + '">' + esc(dc.file) + '</span>' +
                        '</div>';
                }
            }
            html += '</div>';
        }

        if (!loginFirst) html += acctHtml;
        html += actionsHtml();

        // Logs toggle + optional mail-inbox shortcut.
        var logsChecked = isLogOverlayOpen();
        html += '<div class="hp-footer">' +
            '<label><input type="checkbox" class="hp-logs-toggle"' + (logsChecked ? " checked" : "") + '> Show logs</label>' +
            '<label><input type="checkbox" class="hp-dark-toggle"' + (darkOn ? " checked" : "") + '> Dark filter</label>' +
            '<label title="Shrink the widget to a slim tab on the left edge, clear of the page\'s own corner controls"><input type="checkbox" class="hp-tuck-toggle"' + (widget.hasAttribute("data-tucked") ? " checked" : "") + '> Tuck widget</label>';
        if (config.mail_mock) {
            html += '<a class="hp-mail-btn" href="/__hamr/mail" target="_blank" rel="noopener" title="Open captured email inbox in a new tab">' +
                '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">' +
                '<rect x="2" y="4" width="20" height="16" rx="2"/><path d="m22 7-10 5L2 7"/></svg>' +
                'Open mail inbox</a>';
        }
        if (config.sms_mock) {
            html += '<a class="hp-mail-btn" href="/__hamr/sms" target="_blank" rel="noopener" title="Open captured SMS inbox in a new tab">' +
                '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">' +
                '<path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z"/></svg>' +
                'Open SMS inbox</a>';
        }
        if (config.stripe_mock) {
            html += '<a class="hp-mail-btn" href="/__hamr/stripe" target="_blank" rel="noopener" title="Open Stripe mock dashboard in a new tab">' +
                '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">' +
                '<rect x="2" y="5" width="20" height="14" rx="2"/><line x1="2" y1="10" x2="22" y2="10"/></svg>' +
                'Open Stripe mock</a>';
        }
        html += '</div>';

        panel.innerHTML = html;
        wireApp();

        // Wire up logs toggle.
        var logsToggle = panel.querySelector(".hp-logs-toggle");
        if (logsToggle) {
            logsToggle.addEventListener("change", function() {
                if (logsToggle.checked) {
                    openLogOverlay();
                    try { localStorage.setItem(STORAGE_KEY, "1"); } catch(e) {}
                } else {
                    closeLogOverlay();
                    try { localStorage.setItem(STORAGE_KEY, "0"); } catch(e) {}
                }
            });
        }

        var tuckToggle = panel.querySelector(".hp-tuck-toggle");
        if (tuckToggle) {
            tuckToggle.addEventListener("change", function() {
                widget.toggleAttribute("data-tucked", tuckToggle.checked);
                try { localStorage.setItem(STORAGE_KEY_TUCK, tuckToggle.checked ? "1" : "0"); } catch(e) {}
            });
        }

        // Wire up dark-filter toggle. The state is owned by the hamr dev
        // process: POST the flip and let the "dark_filter" event apply it,
        // so every open tab stays in sync.
        var darkToggle = panel.querySelector(".hp-dark-toggle");
        if (darkToggle) {
            darkToggle.addEventListener("change", function() {
                darkToggle.checked = darkOn;  // The server decides, not the click
                fetch("/__hamr/dark", {method: "POST"})
                    .catch(function(err) { console.warn("[hamr] dark filter toggle failed", err); });
            });
        }

        // Wire up run buttons for watch rules.
        var runBtns = panel.querySelectorAll(".hp-run-btn");
        for (var ri = 0; ri < runBtns.length; ri++) {
            (function(btn) {
                btn.addEventListener("click", function(e) {
                    e.stopPropagation();
                    var name = btn.getAttribute("data-rule");
                    fetch("/__hamr/rule/" + encodeURIComponent(name) + "/run", {method: "POST"})
                        .catch(function(err) { console.warn("[hamr] run rule failed", err); });
                });
            })(runBtns[ri]);
        }

        // Wire up docker cog menus.
        var cogBtns = panel.querySelectorAll(".hp-docker-cog-btn");
        for (var ci = 0; ci < cogBtns.length; ci++) {
            (function(btn) {
                btn.addEventListener("click", function(e) {
                    e.stopPropagation();
                    var menu = btn.nextElementSibling;
                    // Close all other menus first.
                    var allMenus = panel.querySelectorAll(".hp-docker-menu.open");
                    for (var mi = 0; mi < allMenus.length; mi++) {
                        if (allMenus[mi] !== menu) allMenus[mi].classList.remove("open");
                    }
                    menu.classList.toggle("open");
                });
            })(cogBtns[ci]);
        }
        // Wire up menu items.
        var menuItems = panel.querySelectorAll(".hp-docker-menu-item");
        for (var mii = 0; mii < menuItems.length; mii++) {
            (function(item) {
                item.addEventListener("click", function(e) {
                    e.stopPropagation();
                    var name = item.getAttribute("data-docker");
                    var svc = item.getAttribute("data-svc");
                    var action = item.getAttribute("data-action");
                    // Close menu.
                    item.parentElement.classList.remove("open");
                    if (action === "wipe" && !confirm("Wipe and recreate " + svc + "?")) return;
                    var url = "/__hamr/docker/" + encodeURIComponent(name) + "/" + action + "?service=" + encodeURIComponent(svc);
                    fetch(url, {method: "POST"})
                        .catch(function(err) { console.warn("[hamr] docker " + action + " failed", err); });
                });
            })(menuItems[mii]);
        }
        // Close menus on outside click (remove previous listener to avoid leak).
        if (closeMenusListener) {
            document.removeEventListener("click", closeMenusListener);
        }
        closeMenusListener = function() {
            var openMenus = panel.querySelectorAll(".hp-docker-menu.open");
            for (var omi = 0; omi < openMenus.length; omi++) openMenus[omi].classList.remove("open");
        };
        document.addEventListener("click", closeMenusListener);
    }

    function updatePanelStatus() {
        if (!panelOpen || !panel) return;
        renderPanel();
    }

    function esc(s) {
        var d = document.createElement("div");
        d.textContent = s;
        return d.innerHTML;
    }


    // --- App Actions & Test Logins ---

    function escA(s) {
        return esc(s).replace(/"/g, "&quot;").replace(/'/g, "&#39;");
    }

    // A 404 (actions not configured), 502 or any non-2xx drops the sections
    // silently; a network error keeps whatever was loaded before.
    function loadApp() {
        // The app resolves its own session cookie; hamr just forwards it.
        fetch("/__hamr/app/whoami")
            .then(function(resp) { return resp.ok ? resp.json() : null; })
            .then(function(d) {
                appMe = (d && d.account && d.account.email) ? d.account : null;
                if (panelOpen) renderPanel();
            })
            .catch(function() {});
        fetch("/__hamr/app/actions")
            .then(function(resp) { return resp.ok ? resp.json() : null; })
            .then(function(d) {
                appActions = (d && Array.isArray(d.actions)) ? d.actions : [];
                appAccounts = (d && Array.isArray(d.accounts)) ? d.accounts : [];
                updateBadge();
                if (panelOpen) renderPanel();
            })
            .catch(function() {});
    }

    function hasLogin() {
        return !!loginTarget && appAccounts.length > 0;
    }

    function updateBadge() {
        if (!widget) return;
        var b = widget.querySelector(".hp-badge");
        if (!b) return;
        var show = hasLogin();
        b.textContent = show ? String(appAccounts.length) : "";
        b.style.display = show ? "block" : "none";
    }

    function scheduleDetect() {
        if (detectTimer) clearTimeout(detectTimer);
        detectTimer = setTimeout(detectLogin, 200);
    }

    function findLoginForm() {
        var forms = document.forms;
        for (var i = 0; i < forms.length; i++) {
            var f = forms[i];
            var pass = null;
            var pws = f.querySelectorAll("input[type=password]");
            for (var p = 0; p < pws.length; p++) {
                if ((pws[p].getAttribute("autocomplete") || "").toLowerCase() !== "new-password") { pass = pws[p]; break; }
            }
            if (!pass) continue;
            var email = null;
            var ins = f.querySelectorAll("input");
            for (var j = 0; j < ins.length && !email; j++) {
                var t = (ins[j].getAttribute("type") || "text").toLowerCase();
                var ac = (ins[j].getAttribute("autocomplete") || "").toLowerCase();
                if (t === "email" || ac === "username" || ac === "email") email = ins[j];
            }
            for (var k = 0; k < ins.length && !email; k++) {
                var t2 = (ins[k].getAttribute("type") || "text").toLowerCase();
                if ((t2 === "text" || t2 === "tel") && /email|user|login/i.test((ins[k].name || "") + " " + (ins[k].id || ""))) email = ins[k];
            }
            if (email) return {form: f, email: email, pass: pass};
        }
        return null;
    }

    // Only re-renders when presence flips, so our own DOM changes (which
    // retrigger the observer) cannot loop.
    function detectLogin() {
        var had = hasLogin();
        loginTarget = findLoginForm();
        updateBadge();
        if (had !== hasLogin() && panelOpen) renderPanel();
    }

    function setNative(el, v) {
        var d = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value");
        d.set.call(el, v);
        el.dispatchEvent(new Event("input", {bubbles: true}));
        el.dispatchEvent(new Event("change", {bubbles: true}));
    }

    function loginAs(i) {
        var a = appAccounts[i];
        loginTarget = findLoginForm();
        if (!a) return;
        if (!loginTarget) {
            loginMsg = "Open the login page first";
            if (loginMsgTimer) clearTimeout(loginMsgTimer);
            loginMsgTimer = setTimeout(function() { loginMsg = ""; if (panelOpen) renderPanel(); }, 4000);
            renderPanel();
            return;
        }
        setNative(loginTarget.email, a.email || "");
        setNative(loginTarget.pass, a.password || "");
        closePanel();
        if (loginTarget.form.requestSubmit) loginTarget.form.requestSubmit();
        else loginTarget.form.submit();
    }

    // "Logged in as Jack" plus links to the inboxes filtered to Jack, so a
    // tester sees only what that user would have received.
    function meHtml() {
        if (!appMe) return "";
        var name = appMe.label || appMe.email;
        var h = '<div class="hp-section"><div class="hp-label">Logged in as</div>' +
            '<div class="hp-app-btn" style="cursor:default"><span>' + esc(name) + '</span>' +
            '<span class="hp-app-sub">' + esc(appMe.email) + '</span></div>';
        if (config.mail_mock) {
            h += '<a class="hp-mail-btn" href="/__hamr/mail?to=' + encodeURIComponent(appMe.email) +
                '" target="_blank" rel="noopener">Open their mail</a>';
        }
        if (config.sms_mock && appMe.phone) {
            h += '<a class="hp-mail-btn" href="/__hamr/sms?to=' + encodeURIComponent(appMe.phone) +
                '" target="_blank" rel="noopener">Open their texts</a>';
        }
        return h + '</div>';
    }

    function accountsHtml() {
        if (appAccounts.length === 0) return "";
        var h = '<div class="hp-section"><div class="hp-label">Test accounts</div>';
        for (var i = 0; i < appAccounts.length; i++) {
            var a = appAccounts[i];
            h += '<button class="hp-app-btn hp-acct" data-acct="' + i + '">' +
                '<span>' + esc(a.label || a.email || "") + '</span>' +
                '<span class="hp-app-sub">' + esc(a.email || "") + '</span></button>';
        }
        if (loginMsg) h += '<div class="hp-app-msg err">' + esc(loginMsg) + '</div>';
        return h + '</div>';
    }

    function actionFormHtml(a, ai) {
        var vals = actionForms[a.name] || {};
        var h = '<form class="hp-app-form" data-form="' + ai + '" novalidate>';
        var ins = a.inputs || [];
        for (var i = 0; i < ins.length; i++) {
            var inp = ins[i];
            var v = vals[i] !== undefined ? vals[i] : (inp.default || "");
            var lbl = esc(inp.label || inp.name) + (inp.required ? " *" : "");
            var req = inp.required ? " required" : "";
            if (inp.type === "bool") {
                h += '<label><input type="checkbox" data-in="' + i + '"' + (v === "true" ? " checked" : "") + '>' + lbl + '</label>';
            } else if (inp.type === "select") {
                h += '<label>' + lbl + '<select data-in="' + i + '"' + req + '>';
                var opts = inp.options || [];
                for (var o = 0; o < opts.length; o++) {
                    h += '<option value="' + escA(opts[o]) + '"' + (opts[o] === v ? " selected" : "") + '>' + esc(opts[o]) + '</option>';
                }
                h += '</select></label>';
            } else {
                h += '<label>' + lbl + '<input type="' + (inp.type === "number" ? "number" : "text") +
                    '" data-in="' + i + '" value="' + escA(v) + '"' + req + '></label>';
            }
        }
        return h + '<button type="submit" class="hp-app-btn' + (a.dangerous ? " danger" : "") + '"' +
            (actionRunning[a.name] ? " disabled" : "") + '>Run</button></form>';
    }

    function actionsHtml() {
        if (appActions.length === 0) return "";
        var h = '<div class="hp-section"><div class="hp-label">Actions</div>';
        for (var i = 0; i < appActions.length; i++) {
            var a = appActions[i];
            h += '<button class="hp-app-btn hp-act' + (a.dangerous ? " danger" : "") + '" data-act="' + i + '"' +
                (actionRunning[a.name] ? " disabled" : "") + ' title="' + escA(a.description || "") + '">' +
                '<span>' + esc(a.label || a.name) + '</span></button>';
            if (openForm === a.name && a.inputs && a.inputs.length > 0) h += actionFormHtml(a, i);
        }
        if (actionMsg) h += '<div class="hp-app-msg' + (actionMsg.ok ? "" : " err") + '">' + esc(actionMsg.text) + '</div>';
        return h + '</div>';
    }

    function setActionMsg(ok, text) {
        actionMsg = {ok: ok, text: text};
        if (actionMsgTimer) clearTimeout(actionMsgTimer);
        actionMsgTimer = setTimeout(function() { actionMsg = null; if (panelOpen) renderPanel(); }, 6000);
    }

    function runAction(a, inputs) {
        if (actionRunning[a.name]) return;
        if (a.dangerous && !window.confirm((a.label || a.name) + ": this cannot be undone. Continue?")) return;
        actionRunning[a.name] = true;
        renderPanel();
        var status = 0;
        fetch("/__hamr/app/actions/" + encodeURIComponent(a.name), {
            method: "POST",
            headers: {"Content-Type": "application/json"},
            body: JSON.stringify({inputs: inputs, confirm: !!a.dangerous})
        }).then(function(resp) {
            status = resp.status;
            return resp.json().catch(function() { return {}; });
        }).then(function(d) {
            if (status >= 200 && status < 300) setActionMsg(true, d.message || "Done");
            else setActionMsg(false, d.error || ("Failed (HTTP " + status + ")"));
        }).catch(function() {
            setActionMsg(false, "Request failed");
        }).then(function() {
            delete actionRunning[a.name];
            if (panelOpen) renderPanel();
        });
    }

    function collectInputs(a, form) {
        var out = {};
        var ins = a.inputs || [];
        for (var i = 0; i < ins.length; i++) {
            var el = form.querySelector('[data-in="' + i + '"]');
            if (!el) continue;
            out[ins[i].name] = ins[i].type === "bool" ? (el.checked ? "true" : "false") : el.value;
        }
        return out;
    }

    function wireApp() {
        var i;
        var accts = panel.querySelectorAll(".hp-acct");
        for (i = 0; i < accts.length; i++) {
            (function(btn) {
                btn.addEventListener("click", function(e) {
                    e.stopPropagation();
                    loginAs(parseInt(btn.getAttribute("data-acct"), 10));
                });
            })(accts[i]);
        }
        var acts = panel.querySelectorAll(".hp-act");
        for (i = 0; i < acts.length; i++) {
            (function(btn) {
                btn.addEventListener("click", function(e) {
                    e.stopPropagation();
                    var a = appActions[parseInt(btn.getAttribute("data-act"), 10)];
                    if (!a) return;
                    if (a.inputs && a.inputs.length > 0) {
                        openForm = (openForm === a.name) ? "" : a.name;
                        renderPanel();
                    } else {
                        runAction(a, {});
                    }
                });
            })(acts[i]);
        }
        var forms = panel.querySelectorAll(".hp-app-form");
        for (i = 0; i < forms.length; i++) {
            (function(form) {
                var a = appActions[parseInt(form.getAttribute("data-form"), 10)];
                if (!a) return;
                var keep = function(e) {
                    var idx = e.target.getAttribute("data-in");
                    if (idx === null) return;
                    if (!actionForms[a.name]) actionForms[a.name] = {};
                    actionForms[a.name][idx] = e.target.type === "checkbox" ? (e.target.checked ? "true" : "false") : e.target.value;
                };
                form.addEventListener("input", keep);
                form.addEventListener("change", keep);
                form.addEventListener("click", function(e) { e.stopPropagation(); });
                form.addEventListener("submit", function(e) {
                    e.preventDefault();
                    e.stopPropagation();
                    if (!form.reportValidity()) return;
                    runAction(a, collectInputs(a, form));
                });
            })(forms[i]);
        }
    }

    // --- Logs Overlay ---

    function isLogOverlayOpen() {
        return logOverlay !== null;
    }

    function openLogOverlay() {
        if (isLogOverlayOpen()) return;

        logOverlay = document.createElement("div");
        logOverlay.id = "__hamr-logs";

        var headerHTML = '<div class="hl-header">' +
            '<div class="hl-tabs">' +
            '<button class="hl-tab' + (activeLogTab === "hamr" ? " active" : "") + '" data-tab="hamr">Hamr</button>' +
            '<button class="hl-tab' + (activeLogTab === "docker" ? " active" : "") + '" data-tab="docker">Docker</button>' +
            '</div>' +
            '<div class="hl-cap"><span>Max lines</span><input type="number" min="10" max="10000" step="10" value="' + LOG_VISIBLE + '"></div>' +
            '<button class="hl-close">&times;</button>' +
            '</div>' +
            '<div class="hl-body"' + (activeLogTab !== "hamr" ? ' style="display:none"' : "") + '></div>' +
            '<div class="hl-docker-body"' + (activeLogTab !== "docker" ? ' style="display:none"' : "") + '></div>';

        logOverlay.innerHTML = headerHTML;
        document.body.appendChild(logOverlay);

        // Set body heights based on visible lines.
        var body = logOverlay.querySelector(".hl-body");
        var dockerBody = logOverlay.querySelector(".hl-docker-body");
        var h = (LOG_VISIBLE * LOG_LINE_H) + "px";
        body.style.height = h;
        dockerBody.style.height = h;

        // Tab switching.
        var tabs = logOverlay.querySelectorAll(".hl-tab");
        for (var ti = 0; ti < tabs.length; ti++) {
            (function(tab) {
                tab.addEventListener("click", function() {
                    activeLogTab = tab.getAttribute("data-tab");
                    try { localStorage.setItem(STORAGE_KEY_TAB, activeLogTab); } catch(e) {}
                    for (var tj = 0; tj < tabs.length; tj++) {
                        tabs[tj].classList.toggle("active", tabs[tj].getAttribute("data-tab") === activeLogTab);
                    }
                    body.style.display = activeLogTab === "hamr" ? "" : "none";
                    dockerBody.style.display = activeLogTab === "docker" ? "" : "none";
                    if (activeLogTab === "docker") fetchDockerLogs();
                });
            })(tabs[ti]);
        }

        var capInput = logOverlay.querySelector(".hl-cap input");
        capInput.addEventListener("change", function() {
            var val = parseInt(capInput.value, 10);
            if (val >= 10 && val <= 10000) {
                LOG_VISIBLE = val;
                try { localStorage.setItem(STORAGE_KEY_CAP, String(val)); } catch(e) {}
                var newH = (LOG_VISIBLE * LOG_LINE_H) + "px";
                body.style.height = newH;
                dockerBody.style.height = newH;
            }
        });

        logOverlay.querySelector(".hl-close").addEventListener("click", function() {
            closeLogOverlay();
            try { localStorage.setItem(STORAGE_KEY, "0"); } catch(e) {}
        });

        // Fetch hamr log history.
        fetch("/__hamr/logs").then(function(resp) {
            return resp.json();
        }).then(function(lines) {
            logLines = lines;
            body.innerHTML = "";
            for (var i = 0; i < logLines.length; i++) {
                body.appendChild(renderLogLine(logLines[i]));
            }
            body.scrollTop = body.scrollHeight;
        }).catch(function() {
            body.innerHTML = "";
            for (var i = 0; i < logLines.length; i++) {
                body.appendChild(renderLogLine(logLines[i]));
            }
            body.scrollTop = body.scrollHeight;
        });

        // If docker tab is active, fetch docker logs.
        if (activeLogTab === "docker") fetchDockerLogs();
    }

    function fetchDockerLogs() {
        if (!isLogOverlayOpen() || !config || !config.docker_compose) return;
        var dockerBody = logOverlay.querySelector(".hl-docker-body");
        if (!dockerBody) return;
        dockerBody.textContent = "Loading...";
        dockerColorMap = {};
        dockerColorIdx = 0;

        // Fetch logs from all compose entries and concat.
        var pending = config.docker_compose.length;
        var allOutput = [];
        for (var i = 0; i < config.docker_compose.length; i++) {
            (function(idx, dc) {
                fetch("/__hamr/docker/" + encodeURIComponent(dc.name) + "/logs")
                    .then(function(resp) { return resp.json(); })
                    .then(function(data) {
                        allOutput[idx] = data.output || data.error || "";
                        pending--;
                        if (pending <= 0) renderDockerLogs(allOutput);
                    })
                    .catch(function() {
                        allOutput[idx] = "";
                        pending--;
                        if (pending <= 0) renderDockerLogs(allOutput);
                    });
            })(i, config.docker_compose[i]);
        }
    }

    function renderDockerLogs(outputs) {
        if (!isLogOverlayOpen()) return;
        var dockerBody = logOverlay.querySelector(".hl-docker-body");
        if (!dockerBody) return;
        var combined = outputs.join("");
        if (!combined) {
            dockerBody.innerHTML = '<span style="color:#6B7280">No docker logs available</span>';
            return;
        }
        var lines = combined.split("\n");
        var html = "";
        for (var i = 0; i < lines.length; i++) {
            var raw = lines[i];
            if (!raw) continue;
            var pipeIdx = raw.indexOf(" | ");
            if (pipeIdx > 0) {
                var name = raw.substring(0, pipeIdx).replace(/\s+$/, "");
                var msg = raw.substring(pipeIdx + 3);
                var color = getContainerColor(name);
                var isErr = DOCKER_ERROR_RE.test(msg);
                var lineStyle = isErr ? ' style="color:#FCA5A5;background:rgba(239,68,68,0.15)"' : "";
                html += '<div class="hl-line"' + lineStyle + '>'
                    + '<span style="color:' + color + ';font-weight:bold">' + esc(name) + '</span>'
                    + ' <span style="color:#6B7280">|</span> '
                    + ansiToHtml(msg)
                    + '</div>';
            } else {
                var isErr = DOCKER_ERROR_RE.test(raw);
                var lineStyle = isErr ? ' style="color:#FCA5A5;background:rgba(239,68,68,0.15)"' : "";
                html += '<div class="hl-line"' + lineStyle + '>' + ansiToHtml(raw) + '</div>';
            }
        }
        dockerBody.innerHTML = html;
        dockerBody.scrollTop = dockerBody.scrollHeight;
    }

    function closeLogOverlay() {
        if (logOverlay) {
            logOverlay.remove();
            logOverlay = null;
        }
    }

    function appendLogLine(entry) {
        if (!isLogOverlayOpen()) return;
        var body = logOverlay.querySelector(".hl-body");
        if (!body) return;
        var atBottom = (body.scrollHeight - body.scrollTop - body.clientHeight) < 40;
        body.appendChild(renderLogLine(entry));
        // Cap DOM nodes at buffer max.
        while (body.childNodes.length > BUFFER_MAX) {
            body.removeChild(body.firstChild);
        }
        if (atBottom) {
            body.scrollTop = body.scrollHeight;
        }
    }

    function renderLogLine(entry) {
        var line = document.createElement("div");
        line.className = "hl-line";
        var ruleStyle = "";
        if (entry.color) {
            var m = entry.color.match(/\u001b\[(\d+)m/);
            if (m && ANSI_COLORS[m[1]]) {
                ruleStyle = ' style="color:' + ANSI_COLORS[m[1]] + '"';
            }
        }
        line.innerHTML = '<span class="hl-rule"' + ruleStyle + '>[' + esc(entry.rule) + ']</span> ' + ansiToHtml(entry.text);
        return line;
    }

    // --- Error Page Update ---

    function updateErrorPage() {
        if (!window.__hamr_error_page) return;
        var container = document.getElementById("__hamr-errors");
        if (!container) return;
        var html = "";
        var keys = [];
        for (var k in ruleErrors) {
            if (ruleErrors.hasOwnProperty(k)) keys.push(k);
        }
        keys.sort();
        for (var i = 0; i < keys.length; i++) {
            var rule = keys[i];
            var output = stripAnsi(ruleErrors[rule].output || "");
            html += '<div class="__hamr-err-card">' +
                '<div class="__hamr-err-card-header">' + esc(rule) + '</div>' +
                '<div class="__hamr-err-card-body"><pre>' + esc(output) + '</pre></div>' +
                '</div>';
        }
        container.innerHTML = html;
    }

    // A long-lived EventSource takes one of the browser's HTTP/1.1
    // connections per tab. Prefer WebSocket and keep SSE for blocked upgrades.
    function connect(useSSE) {
        ensureWidget();
        setState("disconnected");

        var source;
        if (!useSSE) {
            var scheme = location.protocol === "https:" ? "wss:" : "ws:";
            try {
                source = new WebSocket(scheme + "//" + location.host + "/__hamr/reload");
            } catch (err) {
                useSSE = true;
            }
        }
        if (useSSE) {
            source = new EventSource("/__hamr/reload");
            source.onerror = disconnected;
        } else {
            var opened = false;
            source.onopen = function() { opened = true; };
            source.onmessage = function(e) {
                var event = JSON.parse(e.data);
                source.dispatchEvent(new MessageEvent(event.Type, {data: event.Data}));
            };
            source.onclose = function() {
                if (!opened) connect(true);
                else disconnected();
            };
        }

        source.addEventListener("connected", function() {
            delay = MIN_DELAY;
            buildingRules = {};
            ruleErrors = {};
            // Server state may have reset (hamr dev restarted) — drop the
            // filter; a dark_filter "on" event follows in the same flush if
            // it is still on, so there is no visible flash.
            setDark(false);
            setState("connected");
            console.log("[hamr] live reload connected");
        });

        source.addEventListener("config", function(e) {
            try {
                config = JSON.parse(e.data);
                if (config && config.console_capture) {
                    startConsoleCapture();
                }
            } catch (err) {
                console.warn("[hamr] bad config payload", err);
            }
        });

        source.addEventListener("dark_filter", function(e) {
            setDark(e.data === "on");
        });

        source.addEventListener("output", function(e) {
            try {
                var entry = JSON.parse(e.data);
                logLines.push(entry);
                if (logLines.length > BUFFER_MAX) {
                    logLines = logLines.slice(-BUFFER_MAX);
                }
                appendLogLine(entry);
            } catch (err) {
                // ignore bad payload
            }
        });

        source.addEventListener("building", function(e) {
            var ruleName = e.data;
            if (ruleName) {
                buildingRules[ruleName] = true;
                delete ruleErrors[ruleName];
                delete ruleOk[ruleName];
                if (ruleOkTimers[ruleName]) {
                    clearTimeout(ruleOkTimers[ruleName]);
                    delete ruleOkTimers[ruleName];
                }
            }
            setState("reloading");
            updatePanelStatus();
            console.log("[hamr] building " + (ruleName || "..."));
        });

        source.addEventListener("build_error", function(e) {
            try {
                var payload = JSON.parse(e.data);
                ruleErrors[payload.rule] = {output: payload.output};
                delete buildingRules[payload.rule];
                delete ruleOk[payload.rule];
                updateWidgetState();
                if (window.__hamr_error_page) {
                    updateErrorPage();
                } else {
                    fetch(location.href, {headers: {"Accept": "text/html"}}).then(function(resp) {
                        if (resp.headers.get("X-Hamr-Waiting")) {
                            location.reload();
                            return null;
                        }
                        return resp.text();
                    }).then(function(html) {
                        if (html) swapBody(html);
                    }).catch(function() {
                        location.reload();
                    });
                }
                console.warn("[hamr] build error: " + payload.rule);
            } catch (err) {
                console.warn("[hamr] bad build_error payload", err);
            }
        });

        source.addEventListener("build_ok", function(e) {
            var ruleName = e.data;
            if (ruleName) {
                delete ruleErrors[ruleName];
                delete buildingRules[ruleName];
                ruleOk[ruleName] = true;
                if (ruleOkTimers[ruleName]) clearTimeout(ruleOkTimers[ruleName]);
                ruleOkTimers[ruleName] = setTimeout(function() {
                    delete ruleOk[ruleName];
                    delete ruleOkTimers[ruleName];
                    updateWidgetState();
                }, 3000);
            }
            updateWidgetState();
            if (window.__hamr_waiting_page) {
                location.reload();
                return;
            }
            if (window.__hamr_error_page) {
                if (!hasErrors()) {
                    location.reload();
                } else {
                    updateErrorPage();
                }
            }
        });

        source.addEventListener("reload", function(e) {
            var scope = e.data || "full";

            // Clear building and error state on reload.
            buildingRules = {};
            ruleErrors = {};

            if (scope === "css") {
                reloadCSS();
                setState("connected");
                updateWidgetState();
                return;
            }

            setState("reloading");

            // Full reload: fetch new page and swap DOM.
            fetch(location.href, {headers: {"Accept": "text/html"}}).then(function(resp) {
                if (resp.headers.get("X-Hamr-Waiting")) {
                    location.reload();
                    return null;
                }
                return resp.text();
            }).then(function(html) {
                if (!html) return;
                swapBody(html);
                setState("connected");
                updateWidgetState();
                console.log("[hamr] page swapped");
            }).catch(function() {
                location.reload();
            });
        });

        source.addEventListener("shutdown", function() {
            console.log("[hamr] dev server shutting down, will reconnect when available");
            delay = MIN_DELAY;
            disconnected();
        });

        function disconnected() {
            source.onclose = source.onerror = null;
            source.close();
            setState("disconnected");
            reconnect();
        }
    }

    function reconnect() {
        var wait = delay + Math.random() * 500;
        console.log("[hamr] reconnecting in " + Math.round(wait) + "ms");
        setTimeout(connect, wait);
        delay = Math.min(delay * 2, MAX_DELAY);
    }

    function reloadCSS() {
        var links = document.querySelectorAll('link[rel="stylesheet"]');
        for (var i = 0; i < links.length; i++) {
            var link = links[i];
            var href = link.getAttribute("href");
            if (href) {
                var url = new URL(href, location.href);
                url.searchParams.set("_hamr", Date.now());
                link.setAttribute("href", url.toString());
            }
        }
        console.log("[hamr] CSS reloaded");
    }

    function swapBody(html) {
        var parser = new DOMParser();
        var newDoc = parser.parseFromString(html, "text/html");

        // Update document title.
        var newTitle = newDoc.querySelector("title");
        if (newTitle) document.title = newTitle.textContent;

        // Remove all body children except hamr elements.
        var hamrIds = {"__hamr-status":1, "__hamr-panel":1, "__hamr-logs":1};
        var child = document.body.firstChild;
        while (child) {
            var next = child.nextSibling;
            if (child.nodeType === 1 && hamrIds[child.id]) {
                child = next;
                continue;
            }
            document.body.removeChild(child);
            child = next;
        }

        // Append new body content, skipping scripts (already loaded)
        // and any injected hamr elements.
        var newChild = newDoc.body.firstChild;
        while (newChild) {
            var nextNew = newChild.nextSibling;
            if (newChild.nodeType === 1) {
                if (newChild.tagName === "SCRIPT") { newChild = nextNew; continue; }
                if (hamrIds[newChild.id]) { newChild = nextNew; continue; }
            }
            document.body.insertBefore(document.adoptNode(newChild),
                document.getElementById("__hamr-status"));
            newChild = nextNew;
        }

        // Re-initialize htmx on new DOM.
        if (typeof htmx !== "undefined") htmx.process(document.body);
    }

    // --- Browser Console Transport ---
    //
    // Wrap window.console.* and listen for window error / unhandled rejection
    // / CSP violation events; pipe them up to /__hamr/console over a
    // WebSocket so the dev server logs them as [site:console] entries
    // alongside its own backend output.
    //
    // Gated by reload config: the "config" event carries a console_capture
    // flag (driven by [dev].hamr_console_capture in hamr.toml, default true).
    // Until the first config event arrives capture is dormant — no console
    // wrapping, no listeners, no WS. When the flag is false the init never
    // runs at all; zero overhead.
    //
    // Filtering of hamr's own [hamr] logs is server-side (controlled by
    // [dev].hamr_console_filter). The client sends everything.

    var consoleStarted = false;
    var consoleWS = null;
    var consoleQueue = [];
    var CONSOLE_QUEUE_MAX = 500;
    var CONSOLE_FLUSH_MS = 100;
    var consoleFlushTimer = null;
    var consoleDelay = MIN_DELAY;
    var ARG_MAX = 2048;

    function consoleEnqueue(frame) {
        consoleQueue.push(frame);
        if (consoleQueue.length > CONSOLE_QUEUE_MAX) {
            consoleQueue = consoleQueue.slice(-CONSOLE_QUEUE_MAX);
        }
        if (consoleFlushTimer === null) {
            consoleFlushTimer = setTimeout(function() {
                consoleFlushTimer = null;
                consoleFlush();
            }, CONSOLE_FLUSH_MS);
        }
    }

    function consoleFlush() {
        if (!consoleWS || consoleWS.readyState !== 1) return;
        if (consoleQueue.length === 0) return;
        try {
            consoleWS.send(JSON.stringify(consoleQueue));
            consoleQueue = [];
        } catch(e) {
            // Socket died mid-send; the close handler will run and we'll reconnect.
        }
    }

    function consoleConnect() {
        var scheme = location.protocol === "https:" ? "wss:" : "ws:";
        var url = scheme + "//" + location.host + "/__hamr/console";
        try {
            consoleWS = new WebSocket(url);
        } catch(e) {
            consoleReconnect();
            return;
        }
        consoleWS.onopen = function() {
            consoleDelay = MIN_DELAY;
            consoleFlush();
        };
        consoleWS.onclose = function() {
            consoleWS = null;
            consoleReconnect();
        };
        consoleWS.onerror = function() {
            try { consoleWS.close(); } catch(e) {}
        };
    }

    function consoleReconnect() {
        var wait = consoleDelay + Math.random() * 500;
        setTimeout(consoleConnect, wait);
        consoleDelay = Math.min(consoleDelay * 2, MAX_DELAY);
    }

    function serializeArg(arg) {
        if (typeof arg === "string") {
            return arg.length > ARG_MAX ? arg.slice(0, ARG_MAX) + "…" : arg;
        }
        if (arg === null || arg === undefined) return String(arg);
        if (typeof arg !== "object") return String(arg);
        var seen = [];
        try {
            var s = JSON.stringify(arg, function(_k, v) {
                if (typeof v === "object" && v !== null) {
                    if (seen.indexOf(v) >= 0) return "[Circular]";
                    seen.push(v);
                }
                return v;
            });
            if (s === undefined) s = String(arg);
            return s.length > ARG_MAX ? s.slice(0, ARG_MAX) + "…" : s;
        } catch(e) {
            try { return String(arg); } catch(e2) { return "[Unserializable]"; }
        }
    }

    function joinArgs(args) {
        var parts = [];
        for (var i = 0; i < args.length; i++) {
            parts.push(serializeArg(args[i]));
        }
        return parts.join(" ");
    }

    function patchConsole() {
        var levels = ["log", "info", "debug", "warn", "error"];
        for (var i = 0; i < levels.length; i++) {
            (function(level) {
                var orig = console[level];
                if (typeof orig !== "function") return;
                console[level] = function() {
                    try {
                        consoleEnqueue({level: level, msg: joinArgs(arguments)});
                    } catch(e) {}
                    return orig.apply(console, arguments);
                };
            })(levels[i]);
        }
    }

    function installEventCaptures() {
        // Capture phase so resource-load errors (<img>/<script>/<link> 404s)
        // bubble here — they don't bubble in the normal phase.
        window.addEventListener("error", function(e) {
            try {
                if (e.error || e.message) {
                    var msg = e.error && e.error.message ? e.error.message : String(e.message || "Error");
                    var src = "";
                    if (e.filename) src = e.filename + ":" + (e.lineno || 0) + ":" + (e.colno || 0);
                    consoleEnqueue({level: "error", msg: msg, src: src});
                } else if (e.target && e.target !== window && e.target.tagName) {
                    var t = e.target;
                    var url = t.src || t.href || "";
                    var tag = String(t.tagName).toLowerCase();
                    consoleEnqueue({level: "resource", msg: "Failed to load <" + tag + "> " + url});
                }
            } catch(err) {}
        }, true);

        window.addEventListener("unhandledrejection", function(e) {
            try {
                consoleEnqueue({level: "rejection", msg: "Unhandled rejection: " + serializeArg(e.reason)});
            } catch(err) {}
        });

        document.addEventListener("securitypolicyviolation", function(e) {
            try {
                var d = e.effectiveDirective || e.violatedDirective || "?";
                var b = e.blockedURI || "?";
                consoleEnqueue({level: "csp", msg: "CSP violation: " + d + " blocked " + b});
            } catch(err) {}
        });

        // Best-effort tail flush. WS frames may still drop during unload —
        // sendBeacon would be safer but isn't applicable to the WS
        // transport. Tail loss is accepted as a limitation.
        window.addEventListener("pagehide", function() {
            consoleFlush();
        });
    }

    function startConsoleCapture() {
        if (consoleStarted) return;
        consoleStarted = true;
        patchConsole();
        installEventCaptures();
        consoleConnect();
    }

    connect();
})();
