import type { Register } from 'claude-code'

// A prompt that names a picture in .agentctl/uploads/ gets the picture under
// it. The terminal reads only PNG, so sips makes a PNG copy first, in
// ~/.cache/agentctl/shown/.

const uploadRe = /\.agentctl\/uploads\/([\w.-]+\.(?:jpe?g|png|gif|webp))/g

// hash tells the worktrees apart in the names of the copies.
const hash = (text: string) => {
  let h = 5381

  for (let i = 0; i < text.length; i++) {
    h = (h * 33 + text.charCodeAt(i)) >>> 0
  }

  return h.toString(36)
}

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
      // The worktree is the agent's. Only a real file in its uploads folder is
      // read, not a link out of it, and the copy is written outside it. The
      // check is best effort: it runs before and after sips reads the file,
      // but an agent that swaps the file in between at the right time gets
      // through. All it wins is a picture of another picture in the terminal.
      const root = await $.fs.stat(cwd, { resolve: true }).catch(() => undefined)
      const src = await $.fs.stat(`${cwd}/.agentctl/uploads/${name}`, { resolve: true }).catch(() => undefined)

      if (!root?.realPath || src?.kind !== 'file' || src.realPath !== `${root.realPath}/.agentctl/uploads/${name}`) {
        return null
      }

      const cache = await $.process.run(['sh', '-c', 'd="$HOME/.cache/agentctl/shown" && mkdir -p "$d" && cd "$d" && pwd -P'])

      if (cache.exitCode !== 0) {
        return null
      }

      const file = `${cache.stdout.trim()}/${hash(root.realPath)}-${name}.png`
      const made = await $.process.run(['sips', '-Z', '1200', '-s', 'format', 'png', src.realPath, '--out', file])

      const after = await $.fs.stat(`${cwd}/.agentctl/uploads/${name}`, { resolve: true }).catch(() => undefined)

      if (after?.kind !== 'file' || after.realPath !== src.realPath) {
        await $.process.run(['rm', '-f', file])

        return null
      }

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
