// SPDX-License-Identifier: Apache-2.0
// The drafts page's only script: the Copy button. Loaded from 'self' (the
// CSP allows no inline script). It reads the textarea's value, which the
// browser holds as text, never as markup.
"use strict";
document.addEventListener("DOMContentLoaded", () => {
  const btn = document.getElementById("copy");
  if (!btn) return;
  btn.addEventListener("click", async () => {
    const src = document.getElementById(btn.dataset.target);
    try {
      await navigator.clipboard.writeText(src.value);
      btn.textContent = "Copied";
    } catch {
      btn.textContent = "Copy failed: use Download";
    }
    setTimeout(() => { btn.textContent = "Copy"; }, 2500);
  });
});
