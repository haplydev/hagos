import type { Register } from 'claude-code'

// A prompt that names a picture in .agentctl/uploads/ gets the picture under
// it. The terminal reads only PNG, so sips makes a PNG copy first.

const uploadRe = /\.agentctl\/uploads\/([\w.-]+\.(?:jpe?g|png|gif|webp))/g

type Shot = { file: string; columns: number; rows: number }

export const register: Register = on => {
  // name -> the PNG copy and its size in cells; null when it cannot be shown
  const shots = new Map<string, Promise<Shot | null>>()

  on('ui.render', { component: 'UserMessage' }, async ($, e, next) => {
    const row = await next(e)

    if (e.surface !== 'terminal') {
      return row
    }

    const names = [...new Set([...e.props.text.matchAll(uploadRe)].map(m => m[1] ?? ""))]

    if (names.length === 0) {
      return row
    }

    const cwd = await $.session.cwd()

    const make = async (name: string): Promise<Shot | null> => {
      const dir = `${cwd}/.agentctl/uploads`
      const file = `${dir}/.shown/${name}.png`
      await $.process.run(['mkdir', '-p', `${dir}/.shown`])
      const made = await $.process.run(['sips', '-Z', '1200', '-s', 'format', 'png', `${dir}/${name}`, '--out', file])

      if (made.exitCode !== 0) {
        return null
      }

      const size = await $.process.run(['sips', '-g', 'pixelWidth', '-g', 'pixelHeight', file])
      const w = Number(/pixelWidth: (\d+)/.exec(size.stdout)?.[1])
      const h = Number(/pixelHeight: (\d+)/.exec(size.stdout)?.[1])

      if (!(w > 0 && h > 0)) {
        return null
      }

      // A cell is about twice as high as wide. At most 60 wide and 20 high.
      let columns = Math.min(60, Math.max(1, Math.round(w / 8)))
      let rows = Math.max(1, Math.round((columns * h) / w / 2))

      if (rows > 20) {
        rows = 20
        columns = Math.max(1, Math.round((rows * 2 * w) / h))
      }

      return { file, columns, rows }
    }

    const found: { name: string; shot: Shot }[] = []

    for (const name of names) {
      if (!shots.has(name)) {
        shots.set(name, make(name))
      }

      const shot = await shots.get(name)!

      if (shot) {
        found.push({ name, shot })
      }
    }

    if (found.length === 0) {
      return row
    }

    const { Box, Image } = $.ui.resolve(e)

    return (
      <Box flexDirection="column">
        {row}
        {found.map(({ name, shot }) => (
          <Image key={name} source={{ file: shot.file, format: 'png' }} columns={shot.columns} rows={shot.rows} alt={name} />
        ))}
      </Box>
    )
  })
}
