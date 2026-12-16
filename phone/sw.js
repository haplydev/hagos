// Shows the notifications the Mac sends with Web Push, also when the app is
// closed. Every push must show one: browsers stop the pushes of a page that
// gets them silently.
self.addEventListener("push", e => {
  let d = {};
  try { d = e.data?.json() ?? {}; } catch {}
  e.waitUntil(self.registration.showNotification(d.title || "Hagos", {
    body: d.body || "", icon: "icon-180.png", data: { url: d.url || "" },
  }));
});

// A tap opens the app, or brings it forward when it is open. A notification
// with a url (the morning summary) opens that page.
self.addEventListener("notificationclick", e => {
  e.notification.close();
  const url = new URL(e.notification.data?.url || "./", self.registration.scope).href;
  e.waitUntil((async () => {
    const open = await clients.matchAll({ type: "window", includeUncontrolled: true });
    if (open.length) {
      const w = await open[0].focus();
      if (url !== self.registration.scope) {
        await (w || open[0]).navigate(url).catch(() => clients.openWindow(url));
      }
      return;
    }
    return clients.openWindow(url);
  })());
});
