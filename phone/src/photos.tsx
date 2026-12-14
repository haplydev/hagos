import { useLayoutEffect, useRef, useState, type ClipboardEvent } from "react";
import { LuImages, LuX, LuLoaderCircle } from "react-icons/lu";
import { useUI } from "./ui";

async function shrink(file: File) {
  const url = URL.createObjectURL(file);
  try {
    const img = new Image();
    img.src = url;
    await img.decode();
    const k = Math.min(1, 2000 / Math.max(img.naturalWidth, img.naturalHeight));
    const c = document.createElement("canvas");
    c.width = Math.max(1, Math.round(img.naturalWidth * k));
    c.height = Math.max(1, Math.round(img.naturalHeight * k));
    const g = c.getContext("2d")!;
    g.fillStyle = "#fff";
    g.fillRect(0, 0, c.width, c.height);
    g.drawImage(img, 0, 0, c.width, c.height);
    const data = c.toDataURL("image/jpeg", 0.85);
    if (!data.startsWith("data:image/jpeg;base64,")) throw new Error("No JPEG");
    return data;
  } finally {
    URL.revokeObjectURL(url);
  }
}

// Photos are scoped to the composer. An issue must never inherit the
// pictures set aside for another task in that repo.
const retained = new Map<string, string[]>();
export function usePhotos(id: string, disabled: boolean, retainKey?: string) {
  const [list, setList] = useState<string[]>(() => (retainKey && retained.get(retainKey)) || []);
  const [busy, setBusy] = useState(false);
  const reading = useRef(false);
  const input = useRef<HTMLInputElement>(null);
  const { fail } = useUI();
  function change(next: string[]) {
    if (retainKey) {
      if (next.length) retained.set(retainKey, next);
      else retained.delete(retainKey);
    }
    setList(next);
  }
  async function add(files: File[]) {
    if (disabled || reading.current) return;
    reading.current = true;
    setBusy(true);
    const next = [...list];
    for (const f of files) {
      if (next.length >= 6) {
        fail("At most 6 photos at a time");
        break;
      }
      try {
        next.push(await shrink(f));
      } catch {
        fail("Could not read that photo");
      }
    }
    change(next);
    reading.current = false;
    setBusy(false);
  }
  function paste(e: ClipboardEvent) {
    const files = [...e.clipboardData.files].filter((f) => f.type.startsWith("image/"));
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
        id={id + "Pick"}
        aria-label="Add photos"
        disabled={disabled || busy}
        onClick={() => input.current?.click()}
      >
        {busy ? <LuLoaderCircle className="spin" /> : <LuImages />}
      </button>
      <input
        type="file"
        ref={input}
        id={id + "File"}
        hidden
        accept="image/*"
        multiple
        onChange={(e) => {
          void add([...(e.target.files || [])]);
          e.target.value = "";
        }}
      />
    </>
  );
  const strip = list.length > 0 && (
    <div id={id + "Photos"} className="photos">
      {list.map((img, i) => (
        <button
          type="button"
          disabled={disabled || busy}
          key={i}
          aria-label={"Remove photo " + (i + 1)}
          onClick={() => change(list.filter((_, n) => n !== i))}
        >
          <img src={img} alt="" />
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
    body: () =>
      list.length ? { photos: list.map((data) => ({ data: data.slice(data.indexOf(",") + 1) })) } : {},
  };
}

export function useTextarea(text: string) {
  const ref = useRef<HTMLTextAreaElement>(null);
  useLayoutEffect(() => {
    const el = ref.current!;
    const fit = () => {
      el.style.height = "auto";
      el.style.height = el.scrollHeight + "px";
    };
    fit();
    window.addEventListener("resize", fit);
    return () => window.removeEventListener("resize", fit);
  }, [text]);
  return ref;
}
