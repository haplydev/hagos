import type { EngineInterface, Register, ResolveInput } from 'claude-code'

import { isReviewPath, parseReview, type Severity } from './parse'

// The prompt agentctl sends the coder when a review is done (defaultFixPrompt in review.go).
const handover = /^A reviewer looked at your changes\./

const color: Record<Severity, string> = {
  high: 'error',
  medium: 'warning',
  low: 'suggestion',
  unknown: 'inactive',
}

const reviewer = 'planMode'

const label: Record<Severity, string> = {
  high: ' HIGH ',
  medium: ' MED ',
  low: ' LOW ',
  unknown: ' ? ',
}

type ReadOutput = { type?: string; file?: { filePath?: string; content?: string } } | undefined

// reviewOf returns the review text of a finished Read of a review file, else undefined.
function reviewOf(output: unknown): { path: string; content: string } | undefined {
  const out = output as ReadOutput
  const path = out?.file?.filePath
  const content = out?.file?.content
  if (out?.type !== 'text' || !isReviewPath(path) || !content) return undefined
  return { path: path!, content }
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
  // A Read of the review on its own row: draw the card in place of "Read N lines".
  on('ui.render', { component: 'ToolResult' }, ($, e, next) => {
    if (e.props.tool !== 'Read' || e.props.isExpanded || e.props.isErrored) return next(e)
    const r = reviewOf(e.props.output)
    return r ? card($, e, r.path, r.content, 'review') : next(e)
  })

  // Reads folded into "Read 3 files": keep the line and draw a card under it per review read.
  on('ui.render', { component: 'ToolGroup' }, async ($, e, next) => {
    if (e.props.isExpanded) return next(e)
    const reviews = e.props.calls
      .filter(c => c.tool === 'Read' && !c.isRunning && !c.isErrored)
      .map(c => ({ id: c.tool_use_id ?? '', r: reviewOf(c.output) }))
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

  // agentctl's handover prompt: a short labelled row instead of the raw instruction.
  on('ui.render', { component: 'UserMessage' }, ($, e, next) => {
    if (e.props.isExpanded || !handover.test(e.props.text)) return next(e)
    const { Box, Text } = $.ui.resolve(e)
    return (
      <Box gap={1}>
        <Text inverse bold color="claude">
          {' REVIEW '}
        </Text>
        <Text>The reviewer is done. Fixing the findings.</Text>
      </Box>
    )
  })
}
