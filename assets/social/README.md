# Posts for social media

Pictures and short videos of Hagos, one feature in each, with a text to post. Some also have details, for a long post or a thread. Make them with:

```sh
make social                      # all of them, about 2 minutes
make social ONLY="review night"  # only these
open assets/social/out/index.html
```

The page has each picture or video with its post, details, reply and alt text, and a button to copy each. The files are in `assets/social/out/`, which is not in Git. It needs Node 22 or newer, Chrome, `ffmpeg` (`brew install ffmpeg`), and a Mac for the iPhone's font.

All are 1080 × 1350 (4:5): it takes the most room in a feed, and X, LinkedIn, Instagram, Threads and Bluesky take it. The videos are 14 to 22 seconds, with no sound, and their first frame works as a still.

## How it works

| File | What it is |
|---|---|
| `posts.mjs` | The posts in the order to post them: texts, and which pictures of the phone app they need |
| `scenes/<name>.html` | What you see in each post |
| `stage/` | The shared look, and the clock that moves a video (`stage.js`) |
| `phones.mjs` | More steps of the real phone app, with the made-up hub from `assets/phone-shots/` |
| `render.mjs` | Takes the pictures and builds the gallery |
| `frames.mjs` | Draws video frames and puts them together with ffmpeg. The [homepage film](../site-video/) uses it too |
| `gallery.mjs` | The page to post from |

A scene says what moves and when. `render.mjs` asks for one frame after the other, so you get the same video each time, also on a slow machine.

To add a post, add it to `posts.mjs`, make its scene, and run `make social ONLY=<name>`.

## Keep it true

- Lines that Hagos prints are copied from the code, as on the site. `TestSocialDemoOutput` checks those that start like `Opened` or `Queued`. `TestSocialClaims` checks the reasons in the merge logs, the alerts, the links to hagos.dev, the config in the pictures, and numbers like ports, plugins and days. Check the rest by hand when you change a post.
- The phone app is the real one. The element picker looks like `internal/proxy/pick.js`.
- The app `myapp`, its tasks and its prices are made up. Do not write as if they are a real customer.
- The number of pull requests in `itself` is counted in Git when you make it. Run `git fetch` and make it again before you post it.
