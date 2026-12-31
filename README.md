# Syncharr

Syncharr syncs subtitles with their video, as [Bazarr](https://github.com/morpheus65535/bazarr) asks after downloading them, using [ffsubsync](https://github.com/smacke/ffsubsync). It syncs one at a time, in the order asked, tells you on [Telegram](https://telegram.org/) how each sync went, or once a day how they all did, and shows them on its web page.

## How it works

1. Bazarr downloads subtitles, then runs its post-processing command, which asks syncharr to sync them with their video.
2. Syncharr queues the request, and syncs one subtitle file at a time with ffsubsync: against a text subtitle stream of the video when it has one with all the lines, which gives the most exact timing, or else against the speech in its audio. Forced subtitles, with only a handful of lines, don't count: nothing would fit them.
3. When ffsubsync finds a timing it can vouch for, the synced subtitles replace the downloaded ones. When it can't, or the subtitles were in sync already, they are left as they are.
4. Telegram is told how it went:

   > ✅ **Synced** · pt-BR HI<br>
   > Night Shift (2026)<br>
   > 3.16 s earlier · against the video's subtitles · in 38 s

   Or, if you'd rather, about all of them once a day, in a single silent message:

   > 📝 **syncharr**: 9 synced, 1 failed<br>
   > <br>
   > ❌ Silent Film (1927) · pt · *No speech was found in the video's audio, to sync against*<br>
   > ✅ Some Series (2026) S01E01–E08 · pt<br>
   > ✅ Night Shift (2026) · pt-BR HI

5. The web page lists every sync, newest first: how each went, the one running and how far it got, and what ffsubsync logged. A sync can be canceled, or run again.

Also:

- **Nothing is overwritten blindly.** ffsubsync exits as if all went well when it can't read the subtitles, or finds no speech to sync against, and writes useless subtitles then. Syncharr reads what it reports, and only replaces subtitles with a result it can trust. The result is written next to them first, and replaces them in a single rename, keeping their permissions; if Bazarr replaced them meanwhile, they are left alone.
- **One sync at a time.** Syncing reads the whole audio of a video, which can take half an hour for a long 4K movie on a NAS: syncs never compete with each other, and a container of their own can be given a lower CPU priority than Bazarr.
- **Restarts lose nothing.** The queue is kept in a database: a sync cut short by a restart runs again on the next start, and Bazarr's requests during a restart are retried by its command.
- **Small and locked down.** A single Go binary, web page and SQLite database included, next to ffsubsync and ffmpeg, in an Alpine image that runs as non-root, on a read-only file system, and checks its own health.

> [!IMPORTANT]
> The web page has no authentication: it is meant for your local network. To reach it away from home, connect through a VPN rather than exposing it to the internet.

## Getting started

### What you need

- Bazarr 1.6.2 or later, and its media mounted in syncharr's container **at the same paths** as in Bazarr's, since Bazarr passes their paths.
- Optionally, a Telegram bot: [@BotFather](https://t.me/BotFather) creates it and gives you its token.

### Docker Compose

```yaml
services:
  syncharr:
    image: rrvieir4/syncharr:latest
    container_name: syncharr
    restart: unless-stopped
    user: "1000:1000"
    ports:
      - "6766:6766"
    environment:
      - TZ=Europe/Lisbon
    volumes:
      - ./syncharr:/data
      - /path/to/media:/media
    read_only: true
    # ffsubsync extracts the subtitles of videos into temporary files.
    tmpfs:
      - /tmp:size=64m
    cap_drop:
      - ALL
    security_opt:
      - no-new-privileges:true
```

Put it on the same Docker network as Bazarr, so that Bazarr reaches it as `http://syncharr:6766`. The `user` must be able to write to `./syncharr`, which holds the database, and to the media folders, where the synced subtitles are written: as a rule, the same user as Bazarr's.

### Docker CLI

```console
docker run -d --name syncharr --user 1000:1000 -p 6766:6766 -e TZ=Europe/Lisbon \
  -v ./syncharr:/data -v /path/to/media:/media \
  --read-only --tmpfs /tmp:size=64m --cap-drop ALL --security-opt no-new-privileges:true \
  rrvieir4/syncharr:latest
```

### Bazarr

In Bazarr, go to **Settings › Subtitles › Custom Post-Processing**, turn it on, and set its command to:

```sh
sh -c 'curl -sS --fail-with-body --max-time 60 --retry 5 --retry-connrefused --data-urlencode "subtitles=$1" --data-urlencode "video=$2" http://syncharr:6766/api/syncs' sh {{subtitles}} {{episode}}
```

Syncharr's settings page shows it too, with a copy button. Since 1.6.2, Bazarr runs the command without a shell, and only replaces the placeholders that are arguments of their own: `sh` takes them as `$1` and `$2`, and curl sends them. `{{episode}}` is the video, for movies too.

Bazarr's log shows syncharr's reply for each download. When syncharr refuses a request, because a path isn't one it can see, say, Bazarr's log only has curl's error: syncharr's own log tells why.

### Settings

The settings page sets:

- **Telegram:** the bot token, the chat, and optionally a topic of it, where the reports go, whether to only tell about the syncs that fail, and whether to tell about them in one silent summary a day, and at what time, rather than as each ends. A summary missed, as syncharr or Telegram was down, is sent once it can be. **Send a test message** checks them. Without a token and a chat, nothing is told.
- **The address of the page**, which the reports link to.
- **How far subtitles may be shifted**, either way: 60 seconds by default, as ffsubsync's.

They are kept in the database. Only how the container runs is set with environment variables:

| Variable        | Default        | What                                                                     |
| --------------- | -------------- | ------------------------------------------------------------------------ |
| `TZ`            | UTC            | The time zone of the daily summary, and of the times in the log.         |
| `DATABASE_PATH` | `syncharr.db`  | The SQLite database. The image sets `/data/syncharr.db`.                 |
| `LOG_LEVEL`     | `info`         | `debug`, `info`, `warn` or `error`.                                      |

## API

Bazarr only needs `POST /api/syncs`. The web page uses the rest.

- `POST /api/syncs` queues a sync of the subtitles at `subtitles` with the video at `video`, sent as a form (as `curl --data-urlencode` does) or as JSON. It answers `201` with the sync, or `200` with the one queued already for the same subtitles, or `422` with what is wrong with the paths.
- `GET /api/syncs` lists the syncs, newest first, 50 at a time: `?before=<id>` gives the next ones, `?status=failed` only those failed, and `?q=` those whose paths contain a text.
- `GET /api/syncs/{id}` gives a sync with what ffsubsync logged. `POST /api/syncs/{id}/cancel` cancels it, and stops it if it runs. `POST /api/syncs/{id}/retry` runs a finished one again.
- `GET /api/status` tells which sync runs and how far it got, how many are queued, and the version of ffsubsync.

## Upgrading from 1.x

Syncharr 2 is a rewrite in Go. The Python version stays on the [`v1`](https://github.com/rrvieira/syncharr/tree/v1) branch, tagged [`v1.0`](https://github.com/rrvieira/syncharr/tree/v1.0), and its image is `rrvieir4/syncharr:1.0`.

- **Bazarr's command changes**, to the one above. Bazarr 1.6.2 broke the old one, which put the placeholders inside arguments: it has sent them unreplaced since, so nothing was synced. Syncharr 2 answers the old API, `GET /sync-request`, with `410 Gone`, and logs that the command needs updating.
- **Only ffsubsync syncs.** sc0ty/subsync has been archived since 2024. `SYNC_TOOLS`, and `SYNC_VERBOSE_SETTING`, which only subsync used, are ignored, with a warning in the log.
- **Settings on the web page.** On the first start, `TELEGRAM_USER_TOKEN`, `TELEGRAM_CHAT_ID` and `SYNC_WINDOW_SIZE_SETTING` are imported as the settings. From then on, they are ignored, with a warning in the log until they are removed.
- **The data moves to `/data`**, from `/syncharr-data`. The queue of 1.x and its log are not imported, and their files can be deleted.
- **`PUID`/`PGID` are replaced by Docker's `user`**, which must be able to write to `/data` and to the media folders. 1.x ran as root.
- **A read-only container needs a tmpfs at `/tmp`**, or ffsubsync can't read the subtitles of videos and syncs against their audio, less exactly. Syncharr warns about it in its log and on its page.

## Development

It needs Go and Node, and ffsubsync and ffmpeg in the PATH to sync (`pipx install ffsubsync`, `brew install ffmpeg`). `make` lists the tasks:

```console
make run                                       # build and run at http://localhost:6766, configured by .env (see .env.example)
make dev                                       # the same, with a live-reloading UI at http://localhost:5173
make check                                     # the Go tests, go vet, gofmt, golangci-lint, and the UI's type check and lint
make image                                     # the Docker image, into the local Docker
make lock                                      # pin ffsubsync and its dependencies, from requirements.in into requirements.txt
go test -v -run TestEndToEnd ./cmd/syncharr    # the whole app, with a fake ffsubsync and Telegram
```

The tests never run the real ffsubsync: a fake one, the test binary run again, plays what the real one wrote in each case recorded in `internal/ffsubsync/testdata`.

### Layout

| Path                  | Role                                                                                    |
| --------------------- | --------------------------------------------------------------------------------------- |
| `cmd/syncharr`        | Entry point: wires everything, again whenever the settings change, and runs until stopped |
| `internal/job`        | What a sync is, what came of it, and how it is named for people                         |
| `internal/queue`      | The queue that runs the syncs one at a time, and replaces the subtitles with the result |
| `internal/ffsubsync`  | Runs ffsubsync, and reads what it reports to tell whether its result can be used         |
| `internal/summary`    | When the daily summary is due, and which syncs it tells about                           |
| `internal/store`      | SQLite record of the syncs, their logs, and the settings                                |
| `internal/telegram`   | The Telegram reports, a sync's and a day's                                              |
| `internal/server`     | The JSON API, and the web page itself                                                   |
| `internal/settings`   | The settings of the web page: defaults, checks, and what they configure                 |
| `internal/config`     | Configuration from environment variables, and the import of 1.x's                       |
| `web`                 | The web page (React, TypeScript, Vite), embedded in the binary                          |

## License

[MIT](LICENSE)
