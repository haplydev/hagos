// Parses the review Hagos' reviewer writes to .hagos/review.md:
//
//   # Review of <branch>
//   verdict
//   ## 1. Title
//   **Severity:** high · **Where:** `file:line`
//   body ... **Fix:** ...
//   ---

export type Severity = 'high' | 'medium' | 'low' | 'unknown'

export type Finding = {
  n: string
  title: string
  severity: Severity
  where: string
  body: string
}

export type Review = {
  title: string
  verdict: string
  findings: Finding[]
}

const heading = /^##\s+(\d+)\.\s+(.*)$/
const severityLine = /\*\*Severity:\*\*\s*(\w+)/i
const whereLine = /\*\*Where:\*\*\s*(.+)$/i

export function parseReview(text: string): Review {
  const lines = text.replace(/\r\n/g, '\n').split('\n')
  let title = 'Review'
  const head: string[] = []
  const findings: Finding[] = []
  let cur: { n: string; title: string; lines: string[] } | null = null

  const flush = () => {
    if (cur) findings.push(finding(cur.n, cur.title, cur.lines))
  }
  for (const line of lines) {
    const m = heading.exec(line)
    if (m) {
      flush()
      cur = { n: m[1] ?? "", title: (m[2] ?? "").trim(), lines: [] }
    } else if (cur) {
      cur.lines.push(line)
    } else if (/^#\s+/.test(line)) {
      title = line.replace(/^#\s+/, '').trim()
    } else {
      head.push(line)
    }
  }
  flush()
  return { title, verdict: tidy(head.join('\n')), findings }
}

function finding(n: string, title: string, lines: string[]): Finding {
  let severity: Severity = 'unknown'
  let where = ''
  const rest: string[] = []
  for (const line of lines) {
    const s = severityLine.exec(line)
    if (s && severity === 'unknown') {
      severity = toSeverity(s[1] ?? "")
      const w = whereLine.exec(line)
      if (w) where = (w[1] ?? "").replace(/`/g, "").trim()
      continue
    }
    rest.push(line)
  }
  return { n, title, severity, where, body: tidy(rest.join('\n')) }
}

function toSeverity(s: string): Severity {
  const v = s.toLowerCase()
  if (v.startsWith('h') || v === 'critical') return 'high'
  if (v.startsWith('m')) return 'medium'
  if (v.startsWith('l')) return 'low'
  return 'unknown'
}

// tidy drops leading/trailing blank lines and the --- separators between findings.
function tidy(s: string): string {
  return s
    .split('\n')
    .filter((l, i, all) => !(l.trim() === '---' && (i === all.length - 1 || all.slice(i + 1).every(x => x.trim() === ''))))
    .join('\n')
    .trim()
}

export function isReviewPath(path: unknown): boolean {
  return typeof path === 'string' && /\/\.(?:hagos|agentctl)\/(review\.md|reviews\/[^/]+\.md)$/.test(path)
}
