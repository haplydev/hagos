import {
  useCallback,
  useLayoutEffect,
  useRef,
  useState,
  type ClipboardEvent,
} from 'react';
import { LuImages, LuX, LuLoaderCircle } from 'react-icons/lu';

import { photoBody } from './api';
import { useUI } from './ui';

async function shrink(file: File) {
  const url = URL.createObjectURL(file);
  try {
    const img = new Image();
    img.src = url;
    await img.decode();
    const k = Math.min(1, 2000 / Math.max(img.naturalWidth, img.naturalHeight));
    const c = document.createElement('canvas');
    c.width = Math.max(1, Math.round(img.naturalWidth * k));
    c.height = Math.max(1, Math.round(img.naturalHeight * k));
    const g = c.getContext('2d')!;
    g.fillStyle = '#fff';
    g.fillRect(0, 0, c.width, c.height);
    g.drawImage(img, 0, 0, c.width, c.height);
    const data = c.toDataURL('image/jpeg', 0.85);
    if (!data.startsWith('data:image/jpeg;base64,')) {
      throw new Error('No JPEG');
    }
    return data;
  } finally {
    URL.revokeObjectURL(url);
  }
}

// Photos are scoped to the composer. An issue must never inherit the
// pictures set aside for another task in that repo.
interface Photo {
  id: number;
  data: string;
}
const maxPhotos = 6;
export const tooManyPhotos = `At most ${maxPhotos} photos at a time`;
let nextPhotoId = 0;
const retained = new Map<string, Photo[]>();
export function hasRetainedPhotos(key: string) {
  return (retained.get(key)?.length || 0) > 0;
}

export function usePhotos(id: string, disabled: boolean, retainKey?: string) {
  const [list, setList] = useState<Photo[]>(
    () => (retainKey && retained.get(retainKey)) || [],
  );
  const [busy, setBusy] = useState(false);
  const reading = useRef(false);
  const input = useRef<HTMLInputElement>(null);
  const { fail } = useUI();
  // The newest list, also before React has drawn it.
  const current = useRef(list);
  function change(next: Photo[]) {
    current.current = next;
    if (retainKey) {
      if (next.length) {
        retained.set(retainKey, next);
      } else {
        retained.delete(retainKey);
      }
    }
    setList(next);
  }

  async function add(files: File[]) {
    if (disabled || reading.current) {
      return;
    }
    reading.current = true;
    setBusy(true);
    const added: Photo[] = [];

    // The list can get photos back (put) while we read.
    const room = () => maxPhotos - current.current.length;
    let full = false;

    for (const f of files) {
      if (added.length >= room()) {
        full = true;
        break;
      }
      try {
        added.push({ id: nextPhotoId++, data: await shrink(f) });
      } catch {
        fail('Could not read that photo');
      }
    }
    if (full || added.length > room()) {
      fail(tooManyPhotos);
    }
    change([...current.current, ...added.slice(0, room())]);
    reading.current = false;
    setBusy(false);
  }

  function paste(e: ClipboardEvent) {
    const files = [...e.clipboardData.files].filter((f) =>
      f.type.startsWith('image/'),
    );
    if (files.length) {
      e.preventDefault();
      void add(files);
    }
  }
  const picker = (
    <>
      <button
        type="button"
        className="icon"
        id={`${id}Pick`}
        aria-label="Add photos"
        disabled={disabled || busy}
        onClick={() => input.current?.click()}
      >
        {busy ? <LuLoaderCircle className="spin" /> : <LuImages />}
      </button>
      <input
        type="file"
        ref={input}
        id={`${id}File`}
        hidden
        accept="image/*"
        multiple
        onChange={(e) => {
          void add([...(e.target.files || [])]);
          e.target.value = '';
        }}
      />
    </>
  );
  const strip = list.length > 0 && (
    <div id={`${id}Photos`} className="photos">
      {list.map((photo, i) => (
        <button
          type="button"
          disabled={disabled || busy}
          key={photo.id}
          aria-label={`Remove photo ${i + 1}`}
          onClick={() => change(list.filter((item) => item !== photo))}
        >
          <img src={photo.data} alt="" />
          <LuX />
        </button>
      ))}
    </div>
  );
  return {
    count: list.length,
    busy,
    picker,
    strip,
    paste,
    clear: () => change([]),
    // Empties the list and gives what was in it, as data URLs.
    take: () => {
      const taken = current.current.map(({ data }) => data);
      change([]);
      return taken;
    },
    // Puts photos back. False when there is no room for them.
    put: (photos: string[]) => {
      if (current.current.length + photos.length > maxPhotos) {
        return false;
      }
      change([
        ...current.current,
        ...photos.map((data) => ({ id: nextPhotoId++, data })),
      ]);
      return true;
    },
    body: () => photoBody(list.map(({ data }) => data)),
  };
}

// A text box as high as its text. It can come after the component: a sheet
// draws what is in it a moment later. So attach is its ref, and box has it.
export function useTextarea(text: string) {
  const box = useRef<HTMLTextAreaElement>(null);
  const [el, setEl] = useState<HTMLTextAreaElement | null>(null);
  const attach = useCallback((node: HTMLTextAreaElement | null) => {
    box.current = node;
    setEl(node);
  }, []);

  useLayoutEffect(() => {
    if (!el) {
      return;
    }
    const fit = () => {
      el.style.height = 'auto';
      el.style.height = `${el.scrollHeight}px`;
    };
    fit();
    window.addEventListener('resize', fit);
    return () => window.removeEventListener('resize', fit);
  }, [el, text]);

  return { box, attach };
}
