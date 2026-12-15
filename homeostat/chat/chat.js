// The chat panel's script: post a message, read the answer off the
// server-sent events of the response, show each tool call as one quiet
// line, and load a proposal's card from the web package. Idempotent, so
// it may run inline in the fragment and again from /chat/chat.js.
(function () {
  "use strict";

  function init(root) {
    if (!root || root.dataset.ready) return;
    var form = root.querySelector("form.chat-form");
    if (!form) return;
    root.dataset.ready = "1";
    var log = root.querySelector(".chat-log");
    var input = form.querySelector("textarea");
    var status = root.querySelector(".chat-status");
    var busy = false;

    function scroll() { log.scrollTop = log.scrollHeight; }
    function add(kind, text) {
      var el = document.createElement("div");
      el.className = "chat-" + kind;
      el.textContent = text;
      log.appendChild(el);
      scroll();
      return el;
    }
    function loadCard(el) {
      fetch(el.dataset.card, { credentials: "same-origin" })
        .then(function (r) { return r.ok ? r.text() : Promise.reject(r.status); })
        .then(function (html) {
          el.innerHTML = html;
          if (window.htmx) window.htmx.process(el);
          scroll();
        })
        .catch(function () { el.textContent = "A proposal is waiting under Decisions."; });
    }
    log.querySelectorAll("[data-card]").forEach(loadCard);

    async function send() {
      var text = input.value.trim();
      if (!text || busy) return;
      busy = true;
      input.value = "";
      status.textContent = "Writing…";
      add("user", text);
      var bubble = null;
      var bubbles = [];

      function handle(block) {
        var name = "message", data = "";
        block.split("\n").forEach(function (l) {
          if (l.indexOf("event:") === 0) name = l.slice(6).trim();
          else if (l.indexOf("data:") === 0) data += l.slice(5).trim();
        });
        var d = {};
        try { d = data ? JSON.parse(data) : {}; } catch (e) { return; }
        switch (name) {
          case "delta":
            if (!bubble) { bubble = add("assistant", ""); bubbles.push(bubble); }
            bubble.textContent += d.text;
            scroll();
            break;
          case "tool":
            add("tool", d.line);
            bubble = null;
            break;
          case "handoff":
            bubbles.forEach(function (b) { b.remove(); });
            bubbles = [];
            bubble = null;
            break;
          case "proposal":
            var el = add("card", "Loading the proposal…");
            el.dataset.card = d.card;
            loadCard(el);
            bubble = null;
            break;
          case "error":
            add("error", d.text);
            break;
        }
      }

      try {
        var resp = await fetch("/chat/send", {
          method: "POST",
          credentials: "same-origin",
          headers: { "Content-Type": "application/x-www-form-urlencoded" },
          body: new URLSearchParams({ text: text }),
        });
        if (!resp.ok) {
          add("error", (await resp.text()).trim() || "Refused (" + resp.status + ").");
          return;
        }
        var reader = resp.body.getReader(), dec = new TextDecoder(), buf = "";
        for (;;) {
          var r = await reader.read();
          if (r.done) break;
          buf += dec.decode(r.value, { stream: true });
          var i;
          while ((i = buf.indexOf("\n\n")) >= 0) {
            handle(buf.slice(0, i));
            buf = buf.slice(i + 2);
          }
        }
      } catch (e) {
        add("error", "The connection dropped.");
      } finally {
        busy = false;
        status.textContent = "";
      }
    }

    form.addEventListener("submit", function (ev) { ev.preventDefault(); send(); });
    input.addEventListener("keydown", function (ev) {
      if (ev.key === "Enter" && !ev.shiftKey) { ev.preventDefault(); send(); }
    });
    root.querySelector(".chat-reset").addEventListener("click", function () {
      if (busy) return;
      fetch("/chat/reset", { method: "POST", credentials: "same-origin" }).then(function (r) {
        if (r.ok) log.textContent = "";
        else status.textContent = "Could not clear (" + r.status + ").";
      });
    });
  }

  init(document.getElementById("chat-panel"));
  // The layout may swap the panel in after load (htmx).
  document.addEventListener("htmx:afterSettle", function () {
    init(document.getElementById("chat-panel"));
  });
})();
