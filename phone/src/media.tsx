import {
  createContext,
  useContext,
  useEffect,
  useState,
  type ReactNode,
} from 'react';
import { LuImage, LuPlay } from 'react-icons/lu';

import { agentPath, webURL } from './model';
import { type Picture } from './reader';

// Pictures, video and sound in the Chat tab. What a message links to is
// untrusted. The hub sends files in the worktree and on GitHub, and only
// real media. A file on another site loads after a tap: else a link to it
// in a comment could tell that site what the agent knows, just by being on
// your screen.

export const MediaContext = createContext<{
  pane: string;
  zoom: (picture: Picture) => void;
}>({ pane: '', zoom: () => {} });

const attachment =
  /^https:\/\/github\.com\/user-attachments\/assets\/[0-9a-f-]+$/i;
const repoFile =
  /^https:\/\/(?:github\.com\/[\w.-]+\/[\w.-]+\/(?:blob|raw)|raw\.githubusercontent\.com\/[\w.-]+\/[\w.-]+)\/[^?#]+(?:\?raw=true)?$/;
// Where GitHub keeps what people add to a comment. Not all of its hosts:
// camo.githubusercontent.com gets pictures from any other site.
const github = /^https:\/\/(?:private-)?user-images\.githubusercontent\.com\//;
const playable = /\.(?:mp4|m4v|mov|webm|mp3|wav)(?:\?[^#]*)?$/i;
const mediaFile = /\.(?:png|jpe?g|gif|webp|mp4|m4v|mov|webm|mp3|wav)$/i;

export const isAttachment = (url: string) => attachment.test(url);

// Whether a Markdown picture can be one: a web link, or a file by its name.
export const isMedia = (src: string) =>
  !!webURL(src) || (mediaFile.test(src) && !/^[a-z][a-z\d+.-]*:/i.test(src));

// A file from the hub, or undefined for one the hub does not fetch.
function hubPath(pane: string, src: string) {
  return !webURL(src) || attachment.test(src) || repoFile.test(src)
    ? `${agentPath(pane)}/media?src=${encodeURIComponent(src)}`
    : undefined;
}

function hostOf(src: string) {
  try {
    return new URL(src).host;
  } catch {
    return '';
  }
}

function Player({
  src,
  type,
  failed,
}: {
  src: string;
  type: string;
  failed: () => void;
}) {
  if (type.startsWith('audio/')) {
    // oxlint-disable-next-line jsx-a11y/media-has-caption -- Nobody wrote captions for these.
    return <audio controls src={src} onError={failed} />;
  }
  // oxlint-disable-next-line jsx-a11y/media-has-caption -- Nobody wrote captions for these.
  return <video controls playsInline src={src} onError={failed} />;
}

// What a failed file shows: its name, as a link when it is on the web.
function Missing({ src, alt }: { src: string; alt: string }) {
  const href = webURL(src);
  return (
    <span className="noMedia">
      Can’t show{' '}
      {href ? (
        <a href={href} target="_blank" rel="noopener noreferrer">
          {alt || href}
        </a>
      ) : (
        alt || src
      )}
    </span>
  );
}

function Image({ src, alt, failed }: Picture & { failed: () => void }) {
  const { zoom } = useContext(MediaContext);
  return (
    <button
      className="media"
      aria-label={`View ${alt || 'image'}`}
      onClick={() => zoom({ src, alt })}
    >
      <img
        alt={alt}
        loading="lazy"
        referrerPolicy="no-referrer"
        src={src}
        onError={failed}
      />
    </button>
  );
}

// A file whose kind only the hub knows (an attachment has no extension), or
// one to play. It is fetched whole after a tap: Safari plays a video only
// from a server that sends parts of it, which other machines can not.
function Fetched({
  path,
  alt,
  failed,
}: {
  path: string;
  alt: string;
  failed: () => void;
}) {
  const [loading, setLoading] = useState(false);
  const [file, setFile] = useState<{ url: string; type: string }>();
  useEffect(() => () => URL.revokeObjectURL(file?.url ?? ''), [file]);

  async function load() {
    setLoading(true);
    try {
      const r = await fetch(path, { signal: AbortSignal.timeout(120_000) });
      if (!r.ok) {
        throw new Error(r.statusText);
      }
      const blob = await r.blob();
      setFile({ url: URL.createObjectURL(blob), type: blob.type });
    } catch {
      failed();
    }
  }

  if (!file) {
    return (
      <button
        className="showMedia"
        disabled={loading}
        onClick={() => void load()}
      >
        <LuPlay />
        {loading ? 'Loading…' : `Show ${alt || 'attachment'}`}
      </button>
    );
  }
  return file.type.startsWith('image/') ? (
    <Image src={file.url} alt={alt} failed={failed} />
  ) : (
    <Player src={file.url} type={file.type} failed={failed} />
  );
}

export function Media({
  src,
  alt = '',
  picture = true,
}: {
  src: string;
  alt?: string;
  // False for a bare link to an attachment: most often a video.
  picture?: boolean;
}): ReactNode {
  const { pane } = useContext(MediaContext);
  const path = hubPath(pane, src);
  // From the hub, or from the web: at once, after a tap, or not at all.
  const [from, setFrom] = useState<'hub' | 'ask' | 'web' | 'none'>(
    path ? 'hub' : github.test(src) ? 'web' : 'ask',
  );
  const plays = playable.test(src);

  if (from === 'hub') {
    // The hub only gets files of the agent's own repo. Another repo's may
    // be public.
    const failed = () => setFrom(repoFile.test(src) ? 'ask' : 'none');
    return plays || !picture ? (
      <Fetched path={path!} alt={alt} failed={failed} />
    ) : (
      <Image src={path!} alt={alt} failed={failed} />
    );
  }
  if (from === 'ask') {
    return (
      <button className="showMedia" onClick={() => setFrom('web')}>
        {plays ? <LuPlay /> : <LuImage />}
        Show {alt || (plays ? 'video' : 'image')} from {hostOf(src)}
      </button>
    );
  }
  if (from === 'none') {
    return <Missing src={src} alt={alt} />;
  }

  // GitHub answers /blob/ with a page about the file.
  const file = repoFile.test(src) ? src.replace('/blob/', '/raw/') : src;
  const failed = () => setFrom('none');
  return plays ? (
    <Player
      src={file}
      type={/\.(?:mp3|wav)/i.test(src) ? 'audio/' : 'video/'}
      failed={failed}
    />
  ) : (
    <Image src={file} alt={alt} failed={failed} />
  );
}
