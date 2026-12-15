// scanner.js — drives the /scan page: the EAN-13 camera scanner
// (html5-qrcode), the typed-ISBN field and the "Skannet nå" log. Loaded
// only on that page, after htmx.org and html5-qrcode.
//
// The camera never pauses: every new code gets its own row in the log
// (newest first) that fills in when its lookup answers, so the user can
// keep scanning while earlier books are still being looked up — and a row
// waiting for input (a not-found form, a "Legg til" button) is never wiped
// by the next scan. A short overlay on the camera says what was just found.
(function () {
  "use strict";

  var READER_ID = "reader";
  var MODE_KEY = "hyllis.scan.mode"; // localStorage: "auto" | "confirm"
  var LOG_KEY = "hyllis.scan.log"; // sessionStorage: the log's HTML

  // A code the camera keeps seeing is ignored until it has been out of view
  // this long, so holding a book in front of the camera adds it once.
  var SAME_CODE_COOLDOWN_MS = 4000;
  var FLASH_MS = 2500;

  var log = document.getElementById("scan-log");
  var flash = document.getElementById("scan-flash");
  var counter = document.getElementById("scan-count");
  var empty = document.getElementById("scan-empty");
  var clearBtn = document.getElementById("scan-clear");

  var html5Qrcode = null;
  var running = false;
  var lastSeen = {}; // code -> ms timestamp of the latest camera read
  var flashTimer = null;

  // --- feedback -------------------------------------------------------

  function vibrate(pattern) {
    if (window.navigator && typeof window.navigator.vibrate === "function") {
      window.navigator.vibrate(pattern);
    }
  }

  var audioCtx = null;

  // beep plays a short tone (haptics are unsupported on iOS Safari).
  // Best-effort: any failure (no WebAudio, autoplay policy) is ignored.
  function beep(freq) {
    try {
      var Ctx = window.AudioContext || window.webkitAudioContext;
      if (!Ctx) {
        return;
      }
      audioCtx = audioCtx || new Ctx();
      var osc = audioCtx.createOscillator();
      var gain = audioCtx.createGain();
      osc.type = "sine";
      osc.frequency.value = freq || 880;
      gain.gain.value = 0.08;
      osc.connect(gain);
      gain.connect(audioCtx.destination);
      osc.start();
      osc.stop(audioCtx.currentTime + 0.12);
    } catch (err) {
      // ignore
    }
  }

  // showFlash puts a one-line message over the camera for a moment. kind
  // is "added", "attention" or "" (neutral).
  function showFlash(text, kind) {
    if (!flash) {
      return;
    }
    flash.textContent = text;
    flash.className = "scan-flash" + (kind ? " scan-flash--" + kind : "");
    flash.hidden = false;
    // Restart the entry animation for back-to-back scans.
    void flash.offsetWidth;
    window.clearTimeout(flashTimer);
    flashTimer = window.setTimeout(function () {
      flash.hidden = true;
    }, FLASH_MS);
  }

  // flashForRow summarizes a finished row on the camera overlay.
  function flashForRow(row) {
    var body = row.querySelector(".scan-item__body");
    if (!body) {
      return;
    }
    var title = body.getAttribute("data-title") || body.getAttribute("data-isbn") || "";
    switch (body.getAttribute("data-state")) {
      case "added":
        showFlash("✓ Lagt til: " + title, "added");
        break;
      case "owned":
        showFlash("Har du fra før: " + title, "");
        break;
      case "preview":
        showFlash("Funnet: " + title + " – trykk «Legg til»", "attention");
        break;
      case "not_found":
        showFlash("Fant ikke " + title + " – fyll inn under", "attention");
        break;
      case "error":
        showFlash("Noe gikk galt – prøv igjen under", "attention");
        break;
    }
  }

  // --- mode -----------------------------------------------------------

  function currentMode() {
    var checked = document.querySelector('input[name="scan-mode"]:checked');
    return checked ? checked.value : "auto";
  }

  function setupMode() {
    var saved = null;
    try {
      saved = window.localStorage.getItem(MODE_KEY);
    } catch (err) {
      // storage blocked: keep the default
    }
    var radios = document.querySelectorAll('input[name="scan-mode"]');
    Array.prototype.forEach.call(radios, function (radio) {
      if (saved && radio.value === saved) {
        radio.checked = true;
      }
      radio.addEventListener("change", function () {
        try {
          window.localStorage.setItem(MODE_KEY, currentMode());
        } catch (err) {
          // ignore
        }
      });
    });
  }

  // --- log ------------------------------------------------------------

  function escapeHTML(s) {
    return String(s).replace(/[&<>"']/g, function (c) {
      return { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c];
    });
  }

  function rowFor(code) {
    if (!log) {
      return null;
    }
    var rows = log.querySelectorAll(".scan-item");
    for (var i = 0; i < rows.length; i++) {
      if (rows[i].getAttribute("data-isbn") === code) {
        return rows[i];
      }
    }
    return null;
  }

  function pendingHTML(code) {
    return (
      '<div class="scan-item__body scan-item--pending" data-state="pending" data-isbn="' +
      escapeHTML(code) +
      '">' +
      '<div class="scan-item__cover scan-item__cover--empty" aria-hidden="true">…</div>' +
      '<div class="scan-item__info"><p class="scan-item__badge">Slår opp …</p>' +
      '<p class="scan-item__meta">ISBN ' +
      escapeHTML(code) +
      "</p></div><div></div></div>"
    );
  }

  function failedHTML(code) {
    return (
      '<div class="scan-item__body scan-item--error" data-state="error" data-isbn="' +
      escapeHTML(code) +
      '">' +
      '<div class="scan-item__cover scan-item__cover--empty" aria-hidden="true">!</div>' +
      '<div class="scan-item__info"><p class="scan-item__badge">Noe gikk galt</p>' +
      '<p class="scan-item__meta">ISBN ' +
      escapeHTML(code) +
      '</p><p class="scan-item__error">Fikk ikke svar fra serveren.</p></div>' +
      '<div class="scan-item__actions"><button type="button" class="btn btn-secondary btn-small" data-scan-retry="' +
      escapeHTML(code) +
      '">Prøv igjen</button></div></div>'
    );
  }

  function highlight(row) {
    row.classList.remove("scan-item--highlight");
    void row.offsetWidth;
    row.classList.add("scan-item--highlight");
  }

  // refresh updates the counter, empty text and clear button, and saves
  // the finished rows so the log survives a visit to another page.
  function refresh() {
    if (!log) {
      return;
    }
    var added = log.querySelectorAll('[data-state="added"]').length;
    var total = log.querySelectorAll(".scan-item").length;
    if (counter) {
      counter.textContent = added ? "· " + added + " lagt til" : "";
    }
    if (empty) {
      empty.hidden = total > 0;
    }
    if (clearBtn) {
      clearBtn.hidden = total === 0;
    }
    save();
  }

  function save() {
    try {
      var copy = log.cloneNode(true);
      // A lookup still in flight cannot be resumed after a reload.
      Array.prototype.forEach.call(copy.querySelectorAll('[data-state="pending"]'), function (body) {
        var row = body.closest(".scan-item");
        if (row) {
          row.remove();
        }
      });
      window.sessionStorage.setItem(LOG_KEY, copy.innerHTML);
    } catch (err) {
      // ignore
    }
  }

  function restore() {
    var html = null;
    try {
      html = window.sessionStorage.getItem(LOG_KEY);
    } catch (err) {
      return;
    }
    if (!html || !log) {
      return;
    }
    log.innerHTML = html;
    if (window.htmx) {
      window.htmx.process(log);
    }
  }

  // lookup (re)runs the scan request for code, filling row (or a new row
  // at the top of the log).
  function lookup(code, source, row) {
    if (!row) {
      row = document.createElement("li");
      row.className = "scan-item";
      row.setAttribute("data-isbn", code);
      log.insertBefore(row, log.firstChild);
    }
    row.innerHTML = pendingHTML(code);
    refresh();

    if (typeof window.htmx === "undefined") {
      row.innerHTML = failedHTML(code);
      refresh();
      return;
    }

    var done = function () {
      var body = row.querySelector(".scan-item__body");
      if (body && body.getAttribute("data-state") === "pending") {
        // Error status or no connection: htmx did not swap anything in.
        row.innerHTML = failedHTML(code);
      }
      flashForRow(row);
      refresh();
    };

    window.htmx
      .ajax("POST", "/books/scan", {
        // The row is also the source: htmx syncs requests per source
        // element, and with the default (body) a second scan in flight
        // would be queued and the first dropped.
        source: row,
        target: row,
        swap: "innerHTML",
        values: { isbn: code, source: source, auto: currentMode() === "auto" ? "true" : "" },
      })
      .then(done, done);
  }

  // handleCode is the single entry for a scanned or typed code.
  function handleCode(code, source) {
    var existing = rowFor(code);
    if (existing) {
      // Scanned earlier in this session: point at that row instead of
      // looking it up again. A failed or undone one is looked up anew.
      var body = existing.querySelector(".scan-item__body");
      var state = body ? body.getAttribute("data-state") : "";
      if (state === "error" || state === "removed") {
        log.insertBefore(existing, log.firstChild);
        lookup(code, source, existing);
        return;
      }
      highlight(existing);
      var title = (body && body.getAttribute("data-title")) || code;
      showFlash("Allerede skannet: " + title, "");
      vibrate([60, 60, 60]);
      return;
    }
    vibrate(150);
    beep(880);
    lookup(code, source, null);
  }

  // --- camera ---------------------------------------------------------

  function onScanSuccess(code) {
    if (!running) {
      return;
    }
    var now = Date.now();
    var seen = lastSeen[code];
    lastSeen[code] = now;
    if (seen && now - seen < SAME_CODE_COOLDOWN_MS) {
      return;
    }
    handleCode(code, "camera");
  }

  // cameraErrorMessage turns a camera start failure into an actionable
  // message. Every message points at the ISBN field, which always works.
  function cameraErrorMessage(err) {
    var name = err && err.name ? err.name : "";
    var text = String(err || "");
    var manual = " Du kan fortsatt skrive inn ISBN under.";

    if (!window.isSecureContext) {
      return "Kameraet krever en sikker (HTTPS) tilkobling." + manual;
    }
    if (name === "NotAllowedError" || name === "SecurityError" || /NotAllowed|permission|denied/i.test(text)) {
      return "Kameraet er blokkert. Tillat kamera for siden i nettleseren og last siden på nytt." + manual;
    }
    if (name === "NotFoundError" || name === "OverconstrainedError" || /no camera|not found/i.test(text)) {
      return "Fant ikke noe kamera på denne enheten." + manual;
    }
    if (name === "NotReadableError" || name === "AbortError") {
      return "Kameraet er i bruk av en annen app. Lukk den og last siden på nytt." + manual;
    }
    return "Kunne ikke starte kameraet." + manual;
  }

  function showCameraError(message) {
    var reader = document.getElementById(READER_ID);
    if (!reader) {
      return;
    }
    reader.classList.add("scan-camera__error");
    reader.innerHTML = '<p role="alert">' + escapeHTML(message) + "</p>";
  }

  function setupTorchButton() {
    var torchBtn = document.getElementById("torch-toggle");
    if (!torchBtn || !html5Qrcode || typeof html5Qrcode.getRunningTrackCameraCapabilities !== "function") {
      return;
    }
    var torchFeature;
    try {
      var capabilities = html5Qrcode.getRunningTrackCameraCapabilities();
      torchFeature = capabilities && capabilities.torchFeature && capabilities.torchFeature();
    } catch (err) {
      return;
    }
    if (!torchFeature || !torchFeature.isSupported || !torchFeature.isSupported()) {
      return; // e.g. iOS Safari: keep the button hidden
    }

    var torchOn = false;
    torchBtn.hidden = false;
    torchBtn.addEventListener("click", function () {
      torchOn = !torchOn;
      torchFeature
        .apply(torchOn)
        .then(function () {
          torchBtn.setAttribute("aria-pressed", String(torchOn));
        })
        .catch(function () {
          torchOn = !torchOn;
        });
    });
  }

  function startScanner() {
    if (typeof window.Html5Qrcode === "undefined") {
      showCameraError("Kunne ikke laste skannerbiblioteket. Du kan fortsatt skrive inn ISBN under.");
      return;
    }

    html5Qrcode = new window.Html5Qrcode(READER_ID, {
      formatsToSupport: [window.Html5QrcodeSupportedFormats.EAN_13],
      verbose: false,
    });

    html5Qrcode
      .start({ facingMode: "environment" }, { fps: 10, qrbox: { width: 260, height: 140 } }, onScanSuccess)
      .then(function () {
        running = true;
        setupTorchButton();
      })
      .catch(function (err) {
        showCameraError(cameraErrorMessage(err));
      });
  }

  // --- wiring ---------------------------------------------------------

  function setupIsbnForm() {
    var form = document.getElementById("isbn-form");
    var input = document.getElementById("isbn-input");
    if (!form || !input) {
      return;
    }
    form.addEventListener("submit", function (event) {
      event.preventDefault();
      var code = input.value.replace(/\D/g, "");
      if (code.length !== 13) {
        input.setCustomValidity("ISBN må være 13 siffer.");
        input.reportValidity();
        return;
      }
      input.setCustomValidity("");
      input.value = "";
      handleCode(code, "manual");
    });
    input.addEventListener("input", function () {
      input.setCustomValidity("");
    });
  }

  function init() {
    if (!log) {
      return;
    }
    setupMode();
    setupIsbnForm();
    restore();
    refresh();

    // Retry buttons (server- and client-rendered error rows).
    log.addEventListener("click", function (event) {
      var btn = event.target.closest("[data-scan-retry]");
      if (btn) {
        var row = btn.closest(".scan-item");
        lookup(btn.getAttribute("data-scan-retry"), "manual", row);
      }
    });

    // Follow-ups inside a row ("Legg til", manual form, "Angre").
    document.body.addEventListener("htmx:afterSettle", function (event) {
      var target = event.detail && event.detail.target;
      if (target && target.closest && target.closest("#scan-log")) {
        refresh();
      }
    });

    if (clearBtn) {
      clearBtn.addEventListener("click", function () {
        log.innerHTML = "";
        lastSeen = {};
        refresh();
      });
    }

    if (document.getElementById(READER_ID)) {
      startScanner();
    }
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", init);
  } else {
    init();
  }

  // Coming back via the back button restores a page whose camera was
  // stopped on pagehide: reload to start it again.
  window.addEventListener("pageshow", function (event) {
    if (event.persisted) {
      window.location.reload();
    }
  });

  window.addEventListener("pagehide", function () {
    if (html5Qrcode && running) {
      running = false;
      html5Qrcode.stop().catch(function () {});
    }
  });
})();
