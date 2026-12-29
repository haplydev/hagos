import { type ReactNode } from 'react';

import { Media, isAttachment, isMedia } from './media';
import { webURL } from './model';

// The Markdown the Chat tab shows: headings, `code`, **bold**, links,
// pictures, tables and code blocks. Anything else stays as the text it is.
// All of it becomes React nodes, so markup in a message stays text.

const inlineRe = new RegExp(
  [
    /^#{1,6} +(?<heading>[^\n]+)$/,
    /`(?<code>[^`\n]+)`/,
    /\*\*(?<bold>[^*\n]+)\*\*/,
    // A picture, also one that is a link.
    /(?:\[(?=!\[[^\]\n]*\]\([^\n]*\)\]\())?!\[(?<alt>[^\]\n]*)\]\((?<src>[^\s()]+)(?: "[^"\n]*")?\)(?:\]\([^\s()]+\))?/,
    // GitHub writes a picture you paste as a tag, in one line.
    /<(?:img|video)\b(?<tag>[^<>\n]*?\ssrc="https:\/\/[^"\s]+"[^<>\n]*)>(?:<\/video>)?/,
    /\[(?<label>[^\]\n]+)\]\((?<href>https?:\/\/[^\s()]+)\)/,
    /(?<url>https?:\/\/[^\s<>"'`]+[^\s<>"'`.,;:!?)\]])/,
  ]
    .map((re) => re.source)
    .join('|'),
  'gm',
);
const fenceRe = /```[^\n]*\n([\s\S]*?)(?:\n```|$)/g;
// A row with bars, the line under it, and the rows after.
const tableRe =
  /^ {0,3}(\|[^\n]*\|) *\n {0,3}\|(?: *:?-+:? *\|)+ *(?:\n {0,3}\|[^\n]*\| *$)*/gm;

const attr = (tag: string, name: string) =>
  new RegExp(`\\s${name}="([^"]*)"`).exec(tag)?.[1] ?? '';

function link(href: string, label: ReactNode, key: string) {
  return (
    <a key={key} href={href} target="_blank" rel="noopener noreferrer">
      {label}
    </a>
  );
}

function inline(text: string, key: string) {
  const out: ReactNode[] = [];
  let last = 0;

  for (const m of text.matchAll(inlineRe)) {
    if (m.index > last) {
      out.push(text.slice(last, m.index));
    }
    last = m.index + m[0].length;
    const k = `${key}.${m.index}`;
    const g = m.groups!;

    const strong = g.heading ?? g.bold;
    const src = g.tag ? attr(g.tag, 'src') : g.src;
    const url = webURL(g.url);
    if (strong !== undefined) {
      out.push(<strong key={k}>{strong}</strong>);
    } else if (g.code !== undefined) {
      out.push(<code key={k}>{g.code}</code>);
    } else if (src && isMedia(src)) {
      const alt = g.tag ? attr(g.tag, 'alt') : g.alt;
      const picture = !m[0].startsWith('<video');
      out.push(<Media key={k} src={src} alt={alt} picture={picture} />);
    } else if (g.href) {
      out.push(link(g.href, g.label, k));
    } else if (url && isAttachment(url)) {
      // GitHub shows a video you add as its bare link.
      out.push(<Media key={k} src={url} picture={false} />);
    } else if (url) {
      out.push(link(url, url, k));
    } else {
      out.push(m[0]);
    }
  }
  if (last < text.length) {
    out.push(text.slice(last));
  }
  return out;
}

// The cells of a row: `\|` is a bar in the text.
const cells = (row: string) =>
  row
    .trim()
    .slice(1, -1)
    .split(/(?<!\\)\|/)
    .map((c) => c.trim().replaceAll('\\|', '|'));

function table(text: string, key: string) {
  const [head, , ...rows] = text.split('\n').map(cells);
  return (
    <div className="table" key={key}>
      <table>
        <thead>
          <tr>
            {head.map((c, i) => (
              // oxlint-disable-next-line react/no-array-index-key -- The text of a message does not change.
              <th key={i}>{inline(c, `${key}.${i}`)}</th>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows.map((row, r) => (
            // oxlint-disable-next-line react/no-array-index-key -- As above.
            <tr key={r}>
              {head.map((_, i) => (
                // oxlint-disable-next-line react/no-array-index-key -- As above.
                <td key={i}>{inline(row[i] ?? '', `${key}.${r}.${i}`)}</td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

// Splits text at each match of re, and gives block the match. The rest goes
// to other. A block has its own margin, so the line breaks at it go.
function blocks(
  text: string,
  re: RegExp,
  block: (m: RegExpExecArray, at: number) => ReactNode,
  other: (text: string, at: number) => ReactNode[],
) {
  const out: ReactNode[] = [];
  let last = 0;

  for (const m of text.matchAll(re)) {
    out.push(
      ...other(text.slice(last, m.index).replace(/\n$/, ''), last),
      block(m, m.index),
    );
    last = m.index + m[0].length;
    if (text[last] === '\n') {
      last++;
    }
  }
  out.push(...other(text.slice(last), last));
  return out;
}

export function richText(text: string) {
  return blocks(
    text,
    fenceRe,
    (m, at) => (
      <pre key={`code${at}`}>
        <code>{m[1]}</code>
      </pre>
    ),
    (part, from) =>
      blocks(
        part,
        tableRe,
        (m, at) => table(m[0], `table${from + at}`),
        (rest, at) => inline(rest, `${from + at}`),
      ),
  );
}
