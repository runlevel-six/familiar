// SPDX-License-Identifier: Apache-2.0
// GIDEON's service worker (ADR-0023 §6): phone notifications only. It caches
// nothing. A notice arrives with no content; what it shows is fetched from the
// front door after sign-in (counts only), so nothing from a conversation
// passes through a browser vendor's push service.
self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (ev) => ev.waitUntil(self.clients.claim()));

self.addEventListener("push", (ev) => {
  ev.waitUntil((async () => {
    let n = { title: "GIDEON", body: "Something changed. Open GIDEON to see.", url: "/app/#home" };
    try {
      const r = await fetch("/api/push/latest", { credentials: "same-origin", cache: "no-store" });
      if (r.ok) n = Object.assign(n, await r.json());
    } catch { /* signed out or offline: the plain notice */ }
    await self.registration.showNotification(n.title, { body: n.body, tag: "familiar", renotify: true, icon: "/app/icon-192.png", badge: "/app/icon-192.png", data: { url: n.url } });
  })());
});

self.addEventListener("notificationclick", (ev) => {
  ev.notification.close();
  const url = (ev.notification.data && ev.notification.data.url) || "/app/#home";
  ev.waitUntil((async () => {
    for (const c of await self.clients.matchAll({ type: "window", includeUncontrolled: true })) {
      if (c.url.includes("/app/")) { await c.focus(); return c.navigate(url).catch(() => {}); }
    }
    return self.clients.openWindow(url);
  })());
});
