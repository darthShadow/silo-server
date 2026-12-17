# Understory Lab Walkthrough

This branch is a proof of concept for searching and understanding dialogue in your own
library. It is not a release, it is not on any roadmap, and it has no upgrade path: use a
fresh, separate database and delete it when you are done. The English text in the lab screens
is plain and untranslated.

The branch is the [Find a line](docs/architecture/dialogue-search.md) feature plus one commit of
lab code. The lab commit adds:

- **Find a line** on a title page, and a search across titles at `/dialogue` (the **Understory**
  link in the sidebar)
- **Describe**: find a scene by describing it in your own words, and **More like this**
- **Two lines**: an exploratory tab
- **Story sheet** in the player, with **Recap**, **Just said** and **Ask**
- **Catch Me Up** on a series page
- **Quotes**: quotes Wikiquote lists for a title that its subtitles confirm

Everything except Find a line is for administrators only.

## What Costs Money or Leaves Your Machine

Read this before the OpenRouter steps. Step 1 below spends nothing and needs no key.

- With an AI provider set, **an administrator who plays an episode starts a paid Recap request
  without clicking anything**. The Story chip's recap loads in the first 90 seconds of play, or
  when paused after 30 seconds (`useRecap` in
  [LabDialogueOverlays.tsx](web/src/player/components/LabDialogueOverlays.tsx)). One recap reads
  up to six earlier episodes, so the first one for an episode can make several chat calls. The
  server keeps results in memory only, so a restart repeats them.
- **Ask**, the so-far part of **Recap**, **Catch Me Up** and **Describe** also call the
  provider when you use them.
- **Quotes** has no AI cost, but opening it sends requests to `www.wikidata.org` and
  `en.wikiquote.org`. The title needs an IMDb, TMDB or TVDB ID. Wikiquote text is CC BY-SA 4.0,
  and the panel links the source page.
- `dialogue-lab scenes` embeds subtitle text through the provider. Run its `-dry-run` first.

Use a key with a spending cap. Delete the key when you finish.

## Prerequisites

Follow [DEVELOPMENT.md](DEVELOPMENT.md#prerequisites) for Go, Node.js, pnpm, Docker, FFmpeg
(`ffprobe` beside `ffmpeg`) and the C toolchain. This guide adds nothing to them.

You also need:

- one movie file with a text subtitle sidecar, for example
  `Example Film (2020)/Example Film (2020).mkv` beside `Example Film (2020).en.srt`. The
  language tag in the name is required. Embedded text tracks work too; image subtitles do not.
- for the later steps, one short series with text subtitles on every episode
- a scratch folder outside this checkout for the env file, ID list and media

## Disposable Setup

The compose project name `silo-lab` and the ports below keep this stack apart from any
`silo-dev` stack you already run.

```sh
POSTGRES_PORT=55432 REDIS_PORT=56379 \
  docker compose -p silo-lab -f dev/compose.yml up -d postgres redis
```

Create a separate env file. `.env.*` is gitignored.

```sh
cp .env.example .env.lab
chmod 600 .env.lab
printf '\nSECRET_KEY=%s\nDATABASE_URL=%s\nREDIS_URL=%s\nSILO_DIALOGUE_ENABLED=true\n' \
  "$(openssl rand -base64 48)" \
  'postgres://silo:silo@localhost:55432/silo?sslmode=disable' \
  'redis://localhost:56379' >> .env.lab
```

`SILO_DIALOGUE_ENABLED=true` turns dialogue search on. It is read once at startup. The lab
screens do not check it, so with it unset the sidebar link, Catch Me Up and the Story sheet
still show, and the player's recap requests fail with 404. Always start the server with it set.

If port 8080 is taken, add `PORT=<free port>` to `.env.lab` and use that port in every
`localhost:8080` URL below.

Build the server, then start it. It stays in the foreground, so run it in its own terminal.
`env -i` keeps variables exported in your shell (`DATABASE_URL`, `REDIS_URL`, `SECRET_KEY` and
their `_FILE` forms) from overriding `.env.lab`, so this server never migrates a database you
did not mean:

```sh
make build
env -i HOME="$HOME" PATH="$PATH" ./silo -env .env.lab
```

Open <http://localhost:8080>, finish onboarding (the first account is the administrator), and
add a Movies library that points at the folder holding your one movie. The web build uses the
committed `.silo-translations` pin; no translation step is needed.

### Teardown

```sh
docker compose -p silo-lab -f dev/compose.yml down -v
rm .env.lab
```

`down -v` deletes the database and Redis volumes. Do not point this branch at a database that
belongs to another build: it carries the Find a line migration, and Silo refuses to restore a
backup that holds a migration it does not know.

## Step 1: Find a Line With No AI Key

1. The scan is done when the movie shows in the Movies library. Open its page.
2. In the **Understory** section, stay on **Find a line**, type a phrase you know is in the
   `.srt`, and search. The first search builds the movie's transcript from the sidecar. It may
   say the transcript is still being built and show nothing; search again after a few seconds.
3. Press the play pill on a result. Playback starts at the line.

This path uses only the server, the database and your subtitles. If it fails, nothing later
works; check that the sidecar name carries `.en.` and that the file is not an image track.

## Step 2: Set Up OpenRouter

Do this only after reading the cost section. The lab code works with OpenRouter only: it sends
OpenRouter model names and stores 1024-wide vectors.

- **Embeddings:** `voyageai/voyage-4-large`. Check its availability and price on OpenRouter first.
- **Chat:** `openai/gpt-6-luna`, fixed in the code (`RecapModel` in
  [digest.go](internal/dialoguelab/digest.go)). There is no setting for it.

In the admin settings, open **AI Services**, choose **Add provider**, and add OpenRouter with
your key. Then open **Recommendations**, choose that provider for embeddings, and set **Model**
to `voyageai/voyage-4-large`. Silo's own Recommendations feature reads the same embedding
setting, so keep the library small.

**Restart the server.** The lab routes read the provider once at startup, so settings saved
in the UI take effect only after a restart:

```sh
env -i HOME="$HOME" PATH="$PATH" ./silo -env .env.lab
```

## Step 3: Build Transcripts and Pick Titles

The `dialogue-lab` command reads the database directly and reads media through the file paths
the database stores. Run it on the machine where those paths resolve, with `ffmpeg` and
`ffprobe` on `PATH`. A server inside a container stores container paths, which the host cannot
open.

```sh
export SILO_LAB_DATABASE_URL='postgres://silo:silo@localhost:55432/silo?sslmode=disable'
go run ./cmd/dialogue-lab ensure-all
```

`ensure-all` builds a transcript for every file in the catalog, so keep this library small.
For one series, add `-series <content_id>`.

List the files that have a complete transcript, and pick the ones to embed:

```sh
docker compose -p silo-lab -f dev/compose.yml exec postgres psql -U silo -d silo -c "
SELECT t.media_file_id, COALESCE(s.title, m.title) AS title,
       mf.season_number, mf.episode_number, t.language
FROM dialogue_transcripts t
JOIN media_files mf ON mf.id = t.media_file_id
LEFT JOIN episodes e ON e.content_id = mf.episode_id
LEFT JOIN media_items s ON s.content_id = e.series_id
LEFT JOIN media_items m ON m.content_id = mf.content_id
WHERE t.status = 'complete'
ORDER BY title, mf.season_number, mf.episode_number"
```

Put the `media_file_id` values you choose in `ids.txt`, one per line (`#` starts a comment).
Count the windows and the estimated cost first. The estimate uses a price read from
OpenRouter's models API on 2026-12-13, so compare it with the current price.

```sh
go run ./cmd/dialogue-lab scenes -list ids.txt -dry-run
```

`scenes` creates the `lab_dialogue_scenes` table if it is missing, even on a dry run. When the
estimate is acceptable, embed the listed files only. Create an API key on the admin API keys
page and export it; if the household uses profile limits, also export a profile ID:

```sh
export SILO_LAB_TOKEN='<administrator access token or API key>'
export SILO_LAB_PROFILE_ID='<profile id, only if needed>'
go run ./cmd/dialogue-lab scenes -list ids.txt -instance http://localhost:8080
```

A rerun skips files that are already current.

## Step 4: Try the Features

- **Describe** on a title page, and **Search all titles** (the `/dialogue` page lists only
  titles you embedded).
- **More like this** under a Describe result.
- **Story** in the player: **Recap** needs complete transcripts for the earlier episodes of the
  series. **Ask** and **Just said** work on any transcribed file.
- **Catch Me Up** beside the next episode on a series page.
- **Quotes**, collapsed at the bottom of the Understory section.
- **Two lines** is exploratory and may be rough.

## Other Commands

`dialogue-lab` also has `sizes`, `recap`, `quotes` and `still` subcommands from the original
measurements. Run `go run ./cmd/dialogue-lab` with no arguments for the list. They are not
needed for this walkthrough.
