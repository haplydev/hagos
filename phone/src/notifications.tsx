import { useEffect, useState } from 'react';
import { LuBell, LuBellOff } from 'react-icons/lu';

import { api, useAction } from './api';
import { bridge, useVisible } from './platform';
import { useUI } from './ui';

interface Push {
  paused?: string;
}
function pausedText(until: number) {
  const d = new Date(until);
  if (d.getFullYear() > 9000) {
    return 'Paused until you turn them on';
  }
  const time = d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  return d.toDateString() === new Date().toDateString()
    ? `Paused until ${time}`
    : `Paused until ${d.toLocaleDateString([], { weekday: 'long' })} ${time}`;
}

export function Bell() {
  const visible = useVisible();
  const [sub, setSub] = useState<PushSubscription | null>();
  const [until, setUntil] = useState(0);
  const { choose, toast, fail } = useUI();
  const action = useAction(fail);
  useEffect(() => {
    if (
      bridge ||
      !('serviceWorker' in navigator) ||
      !('PushManager' in window) ||
      !('Notification' in window)
    ) {
      return;
    }
    async function setup() {
      const reg = await navigator.serviceWorker.register('sw.js');
      const current = await reg.pushManager.getSubscription();
      if (current) {
        try {
          const r = await api<Push>('api/push', current.toJSON());
          setUntil(Date.parse(r.paused || '') || 0);
        } finally {
          setSub(current);
        }
      } else if (Notification.permission !== 'denied') {
        setSub(null);
      }
    }
    void setup().catch(() => {});
  }, []);
  useEffect(() => {
    if (!visible || !until || new Date(until).getFullYear() > 9000) {
      return;
    }
    const timer = setTimeout(
      () => setUntil(0),
      Math.max(0, until - Date.now()),
    );
    return () => clearTimeout(timer);
  }, [visible, until]);
  async function enable() {
    if ((await Notification.requestPermission()) !== 'granted') {
      setSub(undefined);
      fail('Notifications are off for this app. Turn them on in Settings.');
      return;
    }
    const { key } = await api<{ key: string }>('api/push');
    const raw = atob(key.replace(/-/g, '+').replace(/_/g, '/'));
    const reg = await navigator.serviceWorker.ready;
    const current = await reg.pushManager.subscribe({
      userVisibleOnly: true,
      applicationServerKey: Uint8Array.from(raw, (c) => c.charCodeAt(0)),
    });
    const r = await api<Push>('api/push', current.toJSON());
    setSub(current);
    setUntil(Date.parse(r.paused || '') || 0);
    toast('You’ll get a notification when an agent needs you');
  }
  const paused = until > Date.now();
  async function pause() {
    if (!sub) {
      return;
    }
    const morning = new Date();
    const tomorrow = morning.getHours() >= 8;
    if (tomorrow) {
      morning.setDate(morning.getDate() + 1);
    }
    morning.setHours(8, 0, 0, 0);
    const opts = [
      ['Pause for 1 hour', new Date(Date.now() + 3600000).toISOString()],
      [
        `Pause until ${tomorrow ? 'tomorrow ' : ''}08:00`,
        morning.toISOString(),
      ],
      ['Pause until I turn them on', '9999-01-01T00:00:00Z'],
    ];
    if (paused) {
      opts.unshift(['Turn on now', '']);
    }
    const id = await choose({
      title: 'Notifications',
      message: paused ? pausedText(until) : 'On for this device',
      actions: opts.map(([label], i) => ({ id: `${i}`, label })),
    });
    if (!id) {
      return;
    }
    const r = await api<Push>('api/push/pause', {
      endpoint: sub.endpoint,
      until: opts[Number(id)][1],
    });
    const date = Date.parse(r.paused || '') || 0;
    setUntil(date);
    toast(date > Date.now() ? pausedText(date) : 'Notifications are on');
  }
  if (sub === undefined) {
    return null;
  }
  return (
    <button
      id="bell"
      className={sub ? 'icon' : 'link'}
      aria-label={
        !sub ? 'Notify me' : paused ? pausedText(until) : 'Notifications are on'
      }
      disabled={action.busy}
      onClick={() => action.run(sub ? pause : enable)}
    >
      {paused ? <LuBellOff /> : <LuBell />}
      {!sub && 'Notify me'}
    </button>
  );
}
