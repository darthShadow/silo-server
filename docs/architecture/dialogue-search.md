# Dialogue Search

`GET /api/v2/catalog/items/{id}/dialogue` finds the lines of one movie, show or episode where a
phrase is spoken, each with the moment it is spoken. It reads transcripts that `internal/dialogue`
builds from subtitle sources and keeps in `dialogue_transcripts`. Nothing runs until someone
searches, and nothing is written to a subtitle row, a kept track or a media file.

Dialogue search is off until the operator sets `SILO_DIALOGUE_ENABLED=true`. The variable
is read once per process with `envutil.BoolDefault`; it is not an `internal/config` setting, so it
is per node and not cluster-wide. While it is off, `getCatalogSearchCapabilities` leaves
`dialogue_search` out, the operation answers `409 capability_disabled`, and no builder, queue or
service exists. Every API server of a cluster should carry the same value.

## The Transcript

One row per `(media_file_id, language)`, where the language is a language key: the language, plus
the script when it is not the language's usual one, and never the region. `en`, `eng`, `en-US` and
`en-GB` are all `en`, so a title that mixes them has one English transcript per file; `zh-Hant`
and `zh-TW` are `zh-Hant`, apart from `zh` and `zh-Hans`. A requested or profile language is reduced
the same way, and the response names the key. The payload is one zstd frame holding three sections: the
normalized text of every run, joined, with one space between cues and one newline between runs; a
map from each non-empty cue to its offset in that text; and every cue's start and end in
milliseconds and its cleaned text. Cues are normalized once, when the row is built.
`payload_version` names the layout and the matching rules the row was built with. Cues are the
lines a player shows, cleaned by `subtitles.CleanCueText`, in start order. The row also holds what
it was built from and for:

- the media file's identity: hash, size and duration;
- `source`, the descriptor of the subtitle source read (`Source{Chosen, Skipped}`);
- `status`: `building` (a node holds the lease in `claimed_by` until `claim_expires_at`),
  `complete`, or `failed` (`failure_count`, `last_error`, `retry_after`).

The table is derived data. It is left out of backups, and deleting a media file deletes its
transcripts by cascade. An uncompressed payload is at most 64 MiB.

## Sources and Their Order

For a file and a language, `Lister.Candidates` lists the sources in rank order: embedded text
tracks, then text sidecars, then downloaded subtitles. A forced track, a commentary track, an image
track and a source with no language tag whose key is the language are not candidates. Within a kind a
regular track ranks before a hearing-impaired one, then the lowest stream index or row ID. Among
downloaded subtitles, one Silo's AI made (provider `transcribed` or `translated`) ranks after every
other one, from a subtitle provider or an upload, whatever its row ID or hearing-impaired flag;
the regular-first rule and the row ID then order each group.
`Describe` picks the first candidate that is not in the row's `Skipped` list; the builder and the
search both call it, so they cannot disagree about which source a transcript is read from.

A build reads the chosen source and falls to the next one in the same language when it fails. It
captures the descriptor before reading and stores that one, so a source that changes during the
read leaves a descriptor that no longer matches and the next search rebuilds.

## Freshness

A transcript answers only while the media file (hash, size, duration) and the chosen source are
unchanged. A source's version is: for an embedded track, its stream index, container track ID and
the file's modification time; for a sidecar, its path, size, modification time, content SHA-256 and
the timing row's ID and revision; for a downloaded subtitle, its row ID, content hash and revision.
A search builds the current descriptor of each file from the database and compares it with the
row's `source` without reading the payload. `Lister.Current` walks a file's sources in rank order
and stops at the first one not in the row's `Skipped`: it makes one `stat` for each sidecar it
passes on the way, so a file whose chosen source is an embedded track makes none, and one whose
chosen source is a sidecar makes one for it and one for each sidecar skipped before it.

A stat on a stalled network mount can block until the mount answers, so one search does not wait
for it. `Lister.Current` lists up to 64 files at once and ends all its stats 5 seconds after it
starts. A file whose stat has not answered by then is counted `failed` for that search, neither
read nor queued, and the next search asks again; the files that have no sidecar to stat, and the
files on mounts that answer, are not held up. When more files than the 64 at once are stalled
together, the files queued behind them that need a stat are counted `failed` too; a queued file
with no sidecar to stat is still answered.

A source that failed and has not changed since is kept in `Skipped`. A file whose preferred source
failed and whose fallback answered therefore stays current: the search does not read the failing
source again until it or the media file changes. A failed row stays failed until `retry_after`
(`mediaartifact.RetryDelay` of the failure count) or until a source or the file changes; a
build inside the backoff reads nothing and leaves the failure count alone. A retry that a stopped
node never finished leaves the row `building` with every source skipped; the next build, once the
lease ends, reads those sources again like any retry and records a failure only when a read fails. A build claims with the
descriptor search compares, skipped sources included, so a file another node already holds under a
live lease is left to that node.

### The "Missing" Rule

The search and the claim statement decide "missing" by one rule. `Store.Claim` is one conditional
upsert that writes only when the row is absent, or its identity or `source` differs from the
caller's, or it is `failed` with `retry_after` reached, or it is `building` with
`claim_expires_at` reached; every comparison uses Postgres's `now()`. `classify` in
`search.go` reads the same clauses from the other side, and `TestClassifyAgreesWithClaimDB` runs
both against every row state. A file the search queues is a file the claim takes.

For a file that still has a matching subtitle source, a row whose `payload_version` is above the
server's is never claimed and counts failed on that server, whatever its state. For the same
identity and source, a row whose `payload_version` is below the server's is missing unless it is
building under a live lease; a failed one is missing even inside its backoff. A server therefore
rebuilds the rows an older server wrote. After a rollback, the rows a newer server wrote stay
unsearchable on the older one until the newer version returns or an operator deletes them
(`DELETE FROM dialogue_transcripts WHERE payload_version > N`; the table is derived data). Changing
`Normalize`, the run rule or the stored layout bumps `PayloadVersion`;
`TestPayloadBytesArePinned` fails until the new version's bytes are pinned.

### Residuals

Two cases stay stale until the file changes again, in exchange for no scanner change and no
background reconcile: a sidecar edited without changing its size or modification time, and a media
replacement that keeps its size, modification time and both ends (the hash reads only the ends).
A claim also takes a row under a live lease when the caller's identity or source differs from the
row's, so a changed file can be built twice at once; only the build that holds the lease when it
finishes writes its result or its failure, and the other writes nothing.

## Building

Each node runs a queue of at most 512 files and 2 builds at a time. A full queue answers
`ErrBusy`. A build is claimed before it reads: the claim sets `building`, the holder and a lease of
`buildTimeout + 1 minute`, with `buildTimeout` 4 minutes, so a live build never loses its lease.
A node that dies leaves its lease to expire and any node takes the file at the next search.

Embedded tracks are read through the kept-track store when the playback side already holds the
track, otherwise through `keptsub.IndexReader` (2 reads per node, 500 ms slow-read threshold,
16 MiB cap, background priority). The index reader needs no kept-track store, so a server that has
none still builds. A sidecar read is at most 16 MiB and is cut off when the build's context ends,
so a stalled network mount never holds a worker past the build timeout; the read's own goroutine
outlives the build until the kernel returns the read. A downloaded subtitle is read as clients
receive it, with its timing correction.

## Matching

Query and cue text share one normalization: NFKC, case folding, combining marks removed after NFD
(Japanese voicing marks stay, so a voiced kana is not its plain kana), apostrophes inside a word
removed, every other punctuation and symbol rune turned into a space, spaces collapsed and
trimmed. Cherokee letters are mapped to their capitals after case folding, and the text is composed
again (NFC) after punctuation is removed, so normalizing a result again returns it unchanged. A
cue is normalized once, when the row is built, and a query once, when the request is validated.

Cues join into a run while the next cue starts at most 2 seconds after the previous cue ends,
computed from the stored milliseconds, over every cue, including cues that normalize to nothing. A
phrase may cross cues inside a run and never crosses a longer silence, so "get" at 00:01 and "out"
at 15:00 do not match "get out". The normalized query must appear in a run at word edges (a space
or an end of the run). A query of only Han, Hiragana and Katakana matches anywhere, and spaces do
not separate its characters. A hit maps to the cue where the phrase starts, and shows that cue
with the one before and the one after.

A query is at most 200 runes before normalization and holds at least 3 letters or digits, or 2 Han,
Hiragana or Katakana runes, after it. The prolonged sound mark (U+30FC) and the voicing marks
(U+3099, U+309A) count as kana, and the web page applies the same floor before it sends a query. Matching is a linear scan over the title's ready files: a file with no
match costs one decompression and one byte scan. The design estimates a 100-episode series at 0.9-2
MB of compressed payloads (an estimate, not a measurement).

## Access

`DetailService.DialogueFiles` is the one source of file IDs for search. It resolves the target with
`resolveDetailTarget`, so a missing or hidden item, a hidden presentation library and a synthetic
season ID answer not found. Only a movie, a series and an episode go on; any other authorized item
answers `ErrDialogueTargetUnsupported` (`422`) before a file is read. It reads the files (a
series' through its episodes), orders them by season, episode and file ID, drops a repeated file
ID, applies `FilterMediaFilesByAccess` once, and drops files whose probe was rejected. It adds no
other rule: episodes inherit their series' rating through `resolveDetailTarget`.

The search reads, builds, counts and pages only those files, so a restricted profile never causes
a read of a file it may not play. The library fallback of item reads applies unchanged: the plan is
made under `readViewerWithLibraryFallback`, which retries without `library_id` only on `404`, and
every later step uses the viewer that call ended with.

A hit carries only fields of those files: `file_id`, episode numbers and title, `version_name`
(only when the title lists more than one file for that movie or episode, built from the edition
label, resolution and HDR, never from a path or file name), the part index, times, up to three
lines and the profile's own `user_data`.

## One Request

1. Validate `q` and `language` (`422`).
2. Plan: authorize the title and list its files; choose the language (the one asked for, else the
   profile's `playback.subtitle_language` when the title has it, else the title's original
   language when it has it, else the language most files have).
3. Check cursor signing (`503` when unconfigured), then decode any cursor (`400` when invalid).
4. Search: one status read for every file; sort each file as ready, preparing, busy, no subtitles
   or failed; queue the missing ones; read payloads of ready files after the cursor, 50 at a time,
   in episode order; stop at the page size, at the 10 second deadline (checked between files, so
   every page scans at least one) or when the request ends.

The response counts files by state; a client asks again while `files.preparing` is above zero. The
web page asks the first page again every 3 seconds for at most 2 minutes while it has files
preparing, then stops reading and offers "Show more" with what the server has read. A later page's
counts are shown but not polled. A
title with nothing ready, nothing preparing and a full queue answers `503` with `Retry-After: 30`.
The cursor binds the operation, user, profile, the viewer's access policy digest, the playback
quality ceiling, the library the files are scoped to (only when `catalog.scope_versions_to_library`
narrows them), the title, the normalized query, the language and the page size. Its position is
the last scanned `(season, episode, file ID, cue index)`: the last hit's cue when a page fills, the
end of the last file scanned when the deadline stops it. A page may be empty and still carry a
cursor.

## Limits

| Limit | Value |
|---|---|
| Queue per node | 512 files, 2 builds at once |
| Build timeout and lease | 4 minutes, and the timeout plus 1 minute |
| Index reads per node | 2 |
| Sidecar read | 16 MiB |
| Payload batch | 50 files |
| Page | 20 by default, 50 at most |
| Query | 1-200 runes before normalization |
| Cue gap | 2 seconds |
| Search deadline | 10 seconds, checked between files |
| Sidecar stats of one search | 5 seconds in all, 64 files at once |
| Retry-After on `503` | 30 seconds |
| Uncompressed payload, on write and read | 64 MiB |
