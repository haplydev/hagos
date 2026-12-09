import type { EngineInterface, Register, ResolveInput } from 'claude-code'

import { parseFeedback } from './feedback'
import { isReviewPath, parseReview, type Severity } from './parse'

// The prompt Hagos sends the coder when a review is done (defaultFixPrompt in review.go):
// it names a copy of the review (review-<hash>.md), or review.md from older Hagos.
const handover = /^A reviewer looked at your changes\. The findings are in (\.(?:hagos|agentctl)\/review(?:-[0-9a-f]+)?\.md)\./

// The short prompt Hagos types when the task is too long to type (promptFile in main.go).
const taskPrompt = /^Your task is in (\.(?:hagos|agentctl)\/prompt-[\w.-]+\.md)\. Read it and do what it says\.$/

// The prompt Hagos sends when people left comments on the PR (defaultFeedbackPrompt in
// feedback.go). It names a copy (pr-feedback-<hash>.md), or pr-feedback.md from older
// Hagos. The merge conflict prompt can come before it, in its own paragraph.
const feedbackPrompt = /(?:^|\n\n)People left comments on your pull request (\S+?)\. They are in (\.(?:hagos|agentctl)\/pr-feedback(?:-[0-9a-f]+)?\.md)\./

// What each prompt row showed first, by row, so a file written again later does not change it.
const shown = new Map<string, string>()

// readOnce reads the file a prompt row names, once per row.
async function readOnce($: EngineInterface, requestId: string, path: string): Promise<string> {
  let text = shown.get(requestId)
  if (text === undefined) {
    text = await $.fs.read(path).catch(() => '')
    if (text) shown.set(requestId, text)
  }
  return text
}

const color: Record<Severity, string> = {
  high: 'error',
  medium: 'warning',
  low: 'suggestion',
  unknown: 'inactive',
}

const reviewer = 'planMode'
const commenter = 'permission'

const label: Record<Severity, string> = {
  high: ' HIGH ',
  medium: ' MED ',
  low: ' LOW ',
  unknown: ' ? ',
}

type ReadOutput = { type?: string; file?: { filePath?: string; content?: string } } | undefined
type BashOutput = { stdout?: string; stderr?: string } | undefined

// catReview matches a shell command that only prints a review: `cat .hagos/review.md`.
const catReview = /^\s*cat\s+['"]?(\S*\.(?:hagos|agentctl)\/(?:review\.md|reviews\/[^\s'"/]+\.md))['"]?\s*$/

// reviewOf returns the review a finished call printed: a Read of a review file, or a
// shell `cat` of one (command is undefined where the row does not carry the input).
function reviewOf(tool: string, output: unknown, command?: unknown): { path: string; content: string } | undefined {
  if (tool === 'Read') {
    const out = output as ReadOutput
    const path = out?.file?.filePath
    const content = out?.file?.content
    if (out?.type !== 'text' || !isReviewPath(path) || !content) return undefined
    return { path: path!, content }
  }
  if (tool === 'Bash') {
    const m = typeof command === 'string' ? catReview.exec(command) : null
    const content = (output as BashOutput)?.stdout ?? ''
    if ((command !== undefined && !m) || !/^# Review\b/.test(content)) return undefined
    return { path: m?.[1] ?? '', content }
  }
  return undefined
}

// card draws one review in a box of the reviewer's own colour.
function card($: EngineInterface, e: ResolveInput & { viewport?: { columns?: number } }, path: string, content: string, key: string) {
  const review = parseReview(content)
  const worst = (['high', 'medium', 'low'] as const).find(s => review.findings.some(f => f.severity === s))
  const count = review.findings.length
  const isOld = /\/reviews\//.test(path)
  const width = Math.min(e.viewport?.columns ?? 100, 110) - 4
  const { Box, Text, Markdown } = $.ui.resolve(e)

  return (
    <Box key={key} flexDirection="column" borderStyle="double" borderColor={reviewer} paddingX={1} width={width} marginLeft={2} marginTop={1}>
      <Box gap={1}>
        <Text inverse bold color={reviewer}>
          {' REVIEWER '}
        </Text>
        <Text bold>{review.title}</Text>
        <Text bold color={worst ? color[worst] : 'success'}>
          · {count === 0 ? '✓ no findings' : `${count} finding${count === 1 ? '' : 's'}`}
        </Text>
        {isOld ? <Text dimColor>· earlier review</Text> : null}
      </Box>
      {review.verdict ? (
        <Box marginTop={1}>
          <Markdown text={review.verdict} />
        </Box>
      ) : null}
      {review.findings.map(f => (
        <Box
          key={`${key}-f${f.n}`}
          flexDirection="column"
          marginTop={1}
          paddingLeft={1}
          borderStyle="quote"
          borderColor={color[f.severity]}
        >
          <Box gap={1}>
            <Text inverse bold color={color[f.severity]}>
              {label[f.severity]}
            </Text>
            <Text bold>
              {f.n}. {f.title}
            </Text>
          </Box>
          {f.where ? <Text color="suggestion">{f.where}</Text> : null}
          {f.body ? <Markdown text={f.body} /> : null}
        </Box>
      ))}
    </Box>
  )
}

export const register: Register = on => {
  // A Read or `cat` of the review on its own row: draw the card in place of its output.
  on('ui.render', { component: 'ToolResult' }, ($, e, next) => {
    if (e.props.isExpanded || e.props.isErrored) return next(e)
    const r = reviewOf(e.props.tool, e.props.output)
    return r ? card($, e, r.path, r.content, 'review') : next(e)
  })

  // Calls folded into "Read 3 files": keep the line and draw a card under it per review read.
  on('ui.render', { component: 'ToolGroup' }, async ($, e, next) => {
    if (e.props.isExpanded) return next(e)
    const reviews = e.props.calls
      .filter(c => !c.isRunning && !c.isErrored)
      .map(c => ({ id: c.tool_use_id ?? '', r: reviewOf(c.tool, c.output, (c.input as { command?: unknown }).command ?? '') }))
      .filter(x => x.r !== undefined)
    if (reviews.length === 0) return next(e)
    const { Box } = $.ui.resolve(e)
    return (
      <Box flexDirection="column">
        {await next(e)}
        {reviews.map((x, i) => card($, e, x.r!.path, x.r!.content, `review-${x.id || i}`))}
      </Box>
    )
  })

  // Hagos' handover prompt: the review itself, so it shows however the agent reads it.
  on('ui.render', { component: 'UserMessage' }, async ($, e, next) => {
    const m = handover.exec(e.props.text.trim())
    if (e.props.isExpanded || !m) return next(e)
    const path = m[1] ?? ''
    const review = await readOnce($, e.requestId, path)
    return review ? card($, e, path, review, 'handover') : next(e)
  })

  // Hagos' "Your task is in .hagos/prompt-x.md" prompt: show the task itself.
  on('ui.render', { component: 'UserMessage' }, async ($, e, next) => {
    const m = taskPrompt.exec(e.props.text.trim())
    if (e.props.isExpanded || !m) return next(e)
    const path = m[1] ?? ''
    const task = await readOnce($, e.requestId, path)
    if (!task) return next(e)
    const width = Math.min(e.viewport?.columns ?? 100, 110) - 2
    const { Box, Text, Markdown } = $.ui.resolve(e)
    return (
      <Box flexDirection="column" borderStyle="round" borderColor="claude" paddingX={1} width={width}>
        <Box gap={1}>
          <Text inverse bold color="claude">
            {' TASK '}
          </Text>
          <Text dimColor>{path}</Text>
        </Box>
        <Box marginTop={1}>
          <Markdown text={task.trim()} />
        </Box>
      </Box>
    )
  })
  // Hagos' "People left comments on your pull request" prompt: show the comments.
  on('ui.render', { component: 'UserMessage' }, async ($, e, next) => {
    const text = e.props.text.trim()
    const m = feedbackPrompt.exec(text)
    if (e.props.isExpanded || !m) return next(e)
    const path = m[2] ?? ''
    const fb = parseFeedback(await readOnce($, e.requestId, path))
    if (fb.comments.length === 0) return next(e)
    const before = text.slice(0, m.index).trim()
    const pr = fb.pr || m[1] || ''
    const count = fb.comments.length
    const width = Math.min(e.viewport?.columns ?? 100, 110) - 2
    const { Box, Text, Markdown } = $.ui.resolve(e)
    return (
      <Box flexDirection="column">
        {before ? (
          <Box marginBottom={1}>
            <Markdown text={before} />
          </Box>
        ) : null}
        <Box flexDirection="column" borderStyle="round" borderColor={commenter} paddingX={1} width={width}>
          <Box gap={1}>
            <Text inverse bold color={commenter}>
              {' PR COMMENTS '}
            </Text>
            <Text bold>{`${count} comment${count === 1 ? '' : 's'}`}</Text>
            <Text dimColor>· {pr}</Text>
          </Box>
          {fb.comments.map(c => (
            <Box key={`c${c.n}`} flexDirection="column" marginTop={1} paddingLeft={1} borderStyle="quote" borderColor={commenter}>
              <Box gap={1}>
                <Text bold>
                  {c.n}. {c.title}
                </Text>
                <Text dimColor>reply to {c.replyTo}</Text>
              </Box>
              {c.body ? <Markdown text={c.body} /> : null}
              {c.url ? <Text dimColor>{c.url}</Text> : null}
            </Box>
          ))}
        </Box>
      </Box>
    )
  })
}
