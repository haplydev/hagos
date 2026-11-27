// Parses the PR comments agentctl writes to .agentctl/pr-feedback-<hash>.md (renderFeedback in feedback.go):
//
//   # Comments on <pr url>
//   Write your replies into ... (see the prompt). ...
//   ## 1. file:line (reply to 11)          a review thread
//   ## 2. Review by @bob, changes requested (reply to 41)
//   ## 3. Comment by @carol (reply to 51)
//   one paragraph per comment ("@who: text" in a thread)
//   <link to the comment>

export type Comment = {
  n: string
  title: string
  replyTo: string
  body: string
  url: string
}

export type Feedback = {
  pr: string
  comments: Comment[]
}

const top = /^#\s+Comments on\s+(\S+)/
const heading = /^##\s+(\d+)\.\s+(.*?)\s+\(reply to (\d+)\)\s*$/
const link = /^https?:\/\/\S+$/

export function parseFeedback(text: string): Feedback {
  const lines = text.replace(/\r\n/g, '\n').split('\n')
  let pr = ''
  const comments: Comment[] = []
  let cur: { n: string; title: string; replyTo: string; lines: string[] } | null = null

  const flush = () => {
    if (!cur) return
    const body = cur.lines.join('\n').trim().split('\n')
    const last = body[body.length - 1]?.trim() ?? ''
    const url = link.test(last) ? last : ''
    if (url) body.pop()
    comments.push({ n: cur.n, title: cur.title, replyTo: cur.replyTo, body: body.join('\n').trim(), url })
  }
  for (const line of lines) {
    const t = top.exec(line)
    if (t && !cur && !pr) {
      pr = t[1] ?? ''
      continue
    }
    const h = heading.exec(line)
    if (h) {
      flush()
      cur = { n: h[1] ?? '', title: h[2] ?? '', replyTo: h[3] ?? '', lines: [] }
      continue
    }
    cur?.lines.push(line)
  }
  flush()
  return { pr, comments }
}
