# Orbit, the homepage film

Use a Mac with Git, Node 22 or newer, pnpm, Chrome, ffmpeg with libx264, and ffprobe. From the repository root, install xterm.js for the renderer and build the film.

```sh
pnpm --dir assets/site-video install --frozen-lockfile
make site-video
```

Like `make social`, this uses a local demo hub and headless Chrome. The 1,440 frames take a few GB of temporary space. The site serves only `site/tour.mp4` and `site/tour.webp`. Commit both.

The original instrumental score lives in the MP4. The renderer copies the AAC track from the previous cut without re-encoding. If you need to restore the film first, run `git restore --source=HEAD -- site/tour.mp4`. To use another 48-second AAC track, run `make site-video SCORE=/path/to/score.m4a`.

## Editing the film

- `orbit.mjs` supplies the fictional workstream, agents and pull requests. Three agents share `orbit-api` on the cloud VM and two share `orbit-web` on the Mac, each in its own worktree. The satellite, time of the pass and orbit paths are illustrative.
- `scene.html` and `scene.js` stage the action. Herdr and the Mac menu bar use the homepage illustrations. The `hagos ws` output comes from `workstreamStart` in `cmd/hagos/workstream.go`. The expanded menu follows `mac/Sources/Hagos/WorkstreamView.swift`.
- `terminal.mjs` runs the preview in the Oslo worktree of a temporary Git repo. It supplies the time in the agent's reply and the Git diff on iPad.
- From 24.5 to 30 seconds, `console.js` plays a scripted conversation in xterm.js inside the Herdr illustration. The user types “Ship it” in the Codex tab. The agent runs `hagos ship` and reports that PR #128 is ready. Rendering never contacts an agent or opens a PR.
- `render.mjs` captures the real phone app at iPhone and landscape iPad sizes. The preview in the pull request is frame 45 seconds into the film. The poster is a separate composition at 48 seconds.
- `globe.js` projects points sampled from `land.svg`. The mask uses [Natural Earth land polygons at 1:110m](https://github.com/nvkelso/natural-earth-vector/blob/master/geojson/ne_110m_land.geojson), [public domain](https://www.naturalearthdata.com/about/terms-of-use/). The SVG stores longitude and latitude in hundredths of a degree.

Watch the new cut with sound. Check the taps on Go, Diff and both merge buttons. The Mac pointer should select `oslo`, the agent's PR number should match the iPad, and the time should match the globe. If the app layout changes, adjust the camera and tap positions in `scene.js`. Keep the transcript and duration in `site/index.html` in sync.
