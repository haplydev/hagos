# Run hagos-connect

`cmd/hagos-connect` is the server from [connect-plan.md](connect-plan.md). We run one, on `connect.hagos.dev`. You do not need this to use Hagos.

It runs since 2027-01-01, only for some accounts until it [opens](#before-it-opens). Hubs log in with [`hagos connect`](plugins.md#mentions-of-hagos-bot-with-hagos-connect).

To try one on your own machine, start it there and run `HAGOS_CONNECT_URL=http://127.0.0.1:8080 hagos connect`. The address goes in the login, so later commands use it too. Without HTTPS only an address of the machine itself works.

## The two Apps on GitHub

**hagos-bot** gets the webhooks and answers. In its settings:

| Setting | Value |
|---|---|
| Webhook URL | `https://connect.hagos.dev/webhook`, Active on |
| Webhook secret | From `openssl rand -hex 32` |
| Repository permissions | Issues: read and write. Pull requests: read and write. Metadata: read (always on) |
| Events | Issues, Issue comment, Pull request review, Pull request review comment |
| Where it can be installed | Any account |

Make a private key at the bottom of the page. GitHub downloads it as a `.pem` file.

**The login App** only tells who a user is. Make a new App with no permissions, no webhook (Active off), **Enable Device Flow** on, and **Expire user authorization tokens** on. Install it nowhere. It needs no key and no client secret, only its client ID. Any account must be able to log in with it, so it must be public.

## Config

`connect.toml`, with paths from its own folder:

```toml
listen = ":8080"                       # default 127.0.0.1:8080
db = "connect.db"                      # the default; made when it is not there
key_file = "hagos-bot.pem"
webhook_secret_file = "webhook-secret"
login_client_id = "Iv23..."            # of the login App
accounts = ["my-user", "my-org"]       # users and orgs it works for; ["*"] is all
trusted_proxies = ["10.0.0.0/8"]       # who may set X-Forwarded-For, besides 127.0.0.1 and ::1

[app]
id = 123456
slug = "hagos-bot"
```

The key and the secret must be files that only the user it runs as can read (mode 0600). A new webhook secret also ends all tickets that hubs have, so they can't answer old events.

```sh
hagos-connect -config connect.toml -check   # looks at the config, the key and the database
hagos-connect -config connect.toml
```

There is a `Dockerfile` next to the code, with the build command on top. The image runs as user 65532, which must own `/data` and the files there. Run one instance only, and put it behind something that does HTTPS. That must let a request wait for 30 seconds, as hubs wait for events. Put the proxy's address in `trusted_proxies`. Else all requests seem to come from one address, and share its limits. Only a proxy that reaches it on `127.0.0.1` or `::1` needs no line. In a container, a proxy on the same machine mostly comes from Docker's bridge address, like `172.17.0.1`. The log warns when `X-Forwarded-For` comes from a private address that is not in the list.

When it stops, it first finishes the answers it is posting, which can take 40 seconds. Docker kills after 10, so give it more time: `docker stop -t 45`, or `stop_grace_period: 45s` in Compose. An answer that is cut off may never come.

## Before it opens

1. Release a Hagos that knows all fixed answers in `internal/ourapp/answers.go`. An older one starts nothing on an issue where the bot wrote an answer it does not know.
2. Keep `accounts` to your own users and orgs, and try real webhooks, answers from the bot (also in a repo that got a new name) and a webhook that failed. Also see that GitHub says `viewerDidAuthor` is true for the bot's own comments, when you ask with the App's token for the repo: without that it can post an answer twice. Tried so far (2027-01-01): a mention on an issue, which got 👀 and started an agent.
3. Try an answer to a question: ask `@hagos-bot should we do this?` on an issue, and then `@hagos-bot do it`. Hubs need a server with `/v1/answer` for it. With an older one you get the answer as a notification, so put the new server out before the Hagos release.
4. Then set `accounts = ["*"]`.

## Look after it

- `/healthz` says if it runs. `/readyz` fails when it has not looked at GitHub's list of failed webhooks for 20 minutes. Let an uptime monitor ask for `/readyz`.
- When it was down, it asks GitHub for the webhooks of the last 3 days that failed. It asks up to 9 times for each, and waits longer each time.
- The log has IDs of events, installations and users. An error from GitHub can also have the name of a repo or a user, and a webhook with a wrong signature the address it came from. The log has no tokens, and nothing people wrote.
- It takes at most 200 mentions an hour from each installation, and 40 from each person. It drops the rest, and says so in the log.
- One person can ask about 500 repos an hour (`hagos connect` and `hagos doctor` do). It keeps a list of where the App is for up to 25 minutes, so names it does not know cost almost nothing. An account with many thousand repos can take longer to list than one question may wait. Then ask again after a minute or two. Mentions work all the time.
- No backup is needed. When the database is lost, hubs come back by themselves, and the mentions that waited are gone.
