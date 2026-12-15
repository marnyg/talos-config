// Progressive enhancement, nothing more: every page works without it.
// - A form marked data-swap posts with fetch (HX-Request: true) and its
//   nearest [data-swap-target] is replaced by the fragment the server
//   answers; a refusal is shown as text under the form, never as HTML.
// - data-confirm on a form or its button asks first.
// - The chat panel, when the layout has one, is loaded into its aside,
//   and its script (/chat/chat.js) is loaded after it: a <script> set
//   with innerHTML does not run. A proposal card inside the panel is
//   web's own fragment, so its forms are handled by the submit listener
//   above like any other.
"use strict";

document.addEventListener("submit", async (e) => {
  const form = e.target;
  if (!(form instanceof HTMLFormElement)) return;
  const ask = (e.submitter && e.submitter.dataset.confirm) || form.dataset.confirm;
  if (ask && !window.confirm(ask)) {
    e.preventDefault();
    return;
  }
  if (!form.hasAttribute("data-swap")) return;
  const target = form.closest("[data-swap-target]");
  if (!target) return;
  e.preventDefault();
  const error = form.querySelector(".form-error");
  const show = (msg) => {
    if (error) {
      error.textContent = msg;
      error.hidden = false;
    } else {
      window.alert(msg);
    }
  };
  // The body is read BEFORE the buttons are disabled: a disabled
  // submitter is left out of FormData, and the button IS the answer
  // (name="choice"). Disabling first sent every decision with no choice.
  const body = new URLSearchParams(new FormData(form, e.submitter));
  const buttons = form.querySelectorAll("button");
  buttons.forEach((b) => (b.disabled = true));
  let res;
  try {
    res = await fetch(form.action, {
      method: "POST",
      body,
      headers: { "HX-Request": "true" },
      credentials: "same-origin",
    });
  } catch (_) {
    buttons.forEach((b) => (b.disabled = false));
    show("Could not reach the server. Nothing was changed.");
    return;
  }
  const text = await res.text();
  if (!res.ok) {
    buttons.forEach((b) => (b.disabled = false));
    show(text.trim() || "Refused (" + res.status + ").");
    return;
  }
  if (res.redirected || !text.trim()) {
    window.location.reload();
    return;
  }
  const t = document.createElement("template");
  t.innerHTML = text.trim();
  target.replaceWith(t.content);
});

const chat = document.querySelector("aside[data-src]");
if (chat) {
  fetch(chat.dataset.src, { credentials: "same-origin" })
    .then((r) => (r.ok ? r.text() : Promise.reject(r.status)))
    .then((html) => {
      chat.innerHTML = html;
      if (!chat.querySelector("form.chat-form")) return; // not signed in: nothing to run
      const s = document.createElement("script");
      s.src = "/chat/chat.js";
      s.defer = true;
      document.head.appendChild(s);
    })
    .catch(() => (chat.textContent = "The chat is not available right now."));
}
