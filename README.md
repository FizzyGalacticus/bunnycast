# BunnyCast

BunnyCast gathers free, legal IPTV channels from many public sources into one
searchable catalog. You pick the channels you want in a web UI, and it
serves them as an **M3U playlist** and a matching **XMLTV guide** that
Jellyfin, Emby, Channels DVR, TiviMate and other players can load as Live TV.

It is a single static Go binary with the UI built in, and a ~12 MB
`FROM scratch` Docker image. An optional second image adds ffmpeg for
**on-demand transcoding** with an Intel GPU, so a media server on weak
hardware only has to remux.

## Features

- **~27,000 channels** from 40+ built-in sources (see below); add any M3U
  URL of your own.
- **Rich metadata on every channel.** Each one is cross-referenced with the
  [iptv-org database](https://github.com/iptv-org/database) by tvg-id, or by
  name within its country, to fill in country, **languages**, categories,
  network, logo, NSFW flag and **quality** (from stream data, feed formats or
  names like "HD"/"4K").
- **Search and filter** by name, language, quality, country, category,
  source, group or stream status. Language and quality are full-text
  searchable: `spanish news`, `fhd sports`, `4k` all work. Sort any column.
- **Stream checks.** Probe streams for liveness, latency, codecs and real
  resolution (read from HLS master playlists, which also upgrades the
  quality shown).
- **Automatic guide data.** Each channel's guide is found from the
  playlist's own `url-tvg`, from iptv-org's channel to guide mapping
  (epgshare01, i.mjh.nz), or by name, then filtered to just your lineup
  and renamed to match the playlist. No manual EPG mapping in Jellyfin.
  Lineup channels still without a guide are then looked up by name in
  [epgshare01](https://epgshare01.online/epgshare01/)'s guides for their
  country (US local stations by call sign, e.g. "KVVU FOX 5" matches
  `KVVU-DT`). Only the needed countries' files are downloaded, and only
  when something in the lineup is unmatched.
- **Lineup editing.** Drag to reorder; override number, name, group, logo,
  or guide per channel.
- **Stream modes.** Direct upstream URLs, redirects through the app (stable
  URLs even when sources change), or transcoding (all channels, or only the
  ones that aren't already H.264/AAC).
- **Logs view.** Recent log records, searchable and filterable by level,
  right in the UI. Routine records are kept for 6 hours and errors (such as
  a failed transcode, with ffmpeg's last messages) for 7 days; both are
  adjustable on the Logs page. Records are written in the background and
  dropped rather than ever slowing a stream if the disk falls behind.
- Stores everything in SQLite (pure Go, no CGO) with FTS5 search. Downloads
  are cached with conditional requests, and a failing source keeps its last
  good data.

## Sources

| Source | What | Default |
| --- | --- | --- |
| [iptv-org](https://github.com/iptv-org/iptv) | ~19k streams worldwide, richest metadata | on |
| [Free-TV](https://github.com/Free-TV/IPTV) | Curated free-to-air channels | on |
| Pluto TV | 14 regions | US on |
| Samsung TV Plus | 11 regions | US on |
| Plex | 8 regions | US on |
| The Roku Channel, Tubi | US | on |
| Xumo Play, Local Now, DistroTV, LG Channels, Vizio WatchFree+, TCL tv+, FreeLiveSports | | on |

FAST playlists come from community generators
([BuddyChewChew/app-m3u-generator](https://github.com/BuddyChewChew/app-m3u-generator),
[apsattv.com](https://www.apsattv.com/)); guides from
[i.mjh.nz](https://i.mjh.nz/), [epgshare01](https://epgshare01.online/) and
the playlists themselves. Sources can be toggled and refreshed in the UI.

## Quick start

```sh
docker run -d --name bunnycast -p 8080:8080 -v "$PWD/data:/data" \
  ghcr.io/fizzygalacticus/bunnycast:latest
```

or with the included [`docker-compose.yml`](docker-compose.yml). Open
`http://<host>:8080`. The first refresh takes a few seconds; then:

1. **Browse**: search and filter, then add channels to your lineup.
2. **Lineup**: reorder, rename, renumber, check streams, fix guide matches.
3. **Output**: copy the URLs into your media server.

### Jellyfin

- *Dashboard → Live TV → Tuner Devices → +* → **M3U Tuner**, URL
  `http://<host>:8080/playlist.m3u`.
- *Dashboard → Live TV → TV Guide Data Providers → +* → **XMLTV**, URL
  `http://<host>:8080/guide.xml`.

Channels and guide entries share IDs, so Jellyfin maps them automatically.
Use an address Jellyfin can reach (not `localhost` from another container);
set `BUNNYCAST_BASE_URL` if the playlist's guide link must differ from how
your browser reaches the app.

## Transcoding (optional)

Jellyfin runs ffmpeg for every M3U channel, but for H.264/AAC sources
(nearly all FAST channels) it only **remuxes**, which is cheap. It
re-encodes when the source is something the client can't play: HEVC,
MPEG-2, interlaced broadcasts, AC-3 audio, or a remote bitrate limit. Many
iptv-org broadcast streams are like that.

The `-vaapi` image can do that work on another machine with an Intel GPU:
it pulls the stream, decodes on the GPU (software fallback for codecs the
GPU lacks), deinterlaces, scales to at most 1080p, encodes H.264 with VA-API
and AAC audio, and serves MPEG-TS that Jellyfin just remuxes.

```sh
docker run -d --name bunnycast -p 8080:8080 -v "$PWD/data:/data" \
  --device /dev/dri --group-add "$(getent group render | cut -d: -f3)" \
  -e LIBVA_DRIVER_NAME=i965 \
  ghcr.io/fizzygalacticus/bunnycast:latest-vaapi
```

Transcoding is **off until you opt in**: playlists use direct upstream URLs
by default. There are three ways to opt in, so you can test streams both
ways first:

- **One channel at a time.** In *Lineup → Edit*, set *Transcoding* to
  *Always* or *Never*. The dialog also links the channel's direct and
  transcoded streams, which you can open in VLC to compare. Transcoded
  channels show a *transcoded* tag in the lineup.
- **A test tuner.** `/playlist.m3u?mode=transcode` (or `?mode=direct`)
  overrides the setting for that playlist only. Add it to Jellyfin as a
  second M3U tuner to compare playback side by side.
- **Everything.** In *Output → Stream URLs*, pick *Auto* (transcode only
  channels whose probed codecs aren't H.264/AAC; run *Check streams* on the
  lineup first) or *Transcode* (every channel).

A channel's own *Always*/*Never* wins over the playlist mode. Without
ffmpeg, the transcoding options are disabled and playlists always use
working direct URLs.

Every viewer of a channel shares one ffmpeg, which stops 10 seconds after
the last one disconnects. If a running stream stalls (no output for 15
seconds) or its source drops out, ffmpeg is restarted without dropping
viewers, and its timestamps continue where the old one stopped so players
see one unbroken stream. After three failed restarts in a row the stream
ends and the reason is logged (see *Logs*).

Check the GPU with `vainfo` on the host. Intel Gen 9 (Skylake) and older use
`LIBVA_DRIVER_NAME=i965`; newer chips use `iHD` (the default). Without a
GPU set `BUNNYCAST_TRANSCODE_HW=none` to use software x264.

## Configuration

Every flag has an environment variable: `-refresh-interval` is
`BUNNYCAST_REFRESH_INTERVAL`. Flags win.

| Flag | Default | |
| --- | --- | --- |
| `-addr` | `:8080` | Listen address |
| `-data-dir` | `data` (`/data` in Docker) | Database, download cache, guide |
| `-base-url` | from request | URL media servers use to reach the app |
| `-refresh-interval` | `12h` | How often sources refresh |
| `-guide-interval` | `6h` | How often guides are re-downloaded |
| `-guide-past` | `6h` | Past programming kept in the guide |
| `-guide-fallback` | `true` | Search epgshare01's guides for lineup channels no other guide covers |
| `-probe-concurrency` | `16` | Parallel stream checks |
| `-probe-timeout` | `10s` | Per-stream check timeout |
| `-user-agent` | desktop Chrome | For downloads |
| `-iptv-org-api` | iptv-org.github.io/api | Metadata API |
| `-ffmpeg` | `ffmpeg` | Transcoder binary |
| `-transcode-hw` | `none` (`vaapi` in -vaapi image) | `none` or `vaapi` |
| `-vaapi-device` | `/dev/dri/renderD128` | VA-API render node |
| `-transcode-max-height` | `1080` | Scale down taller video |
| `-transcode-bitrate` | `4000` | Video kbit/s |
| `-transcode-sessions` | `2` | Channels transcoding at once; every viewer of a channel shares one transcode |
| `-log-level` / `-log-format` | `info` / `text` | `debug…error` / `text`, `json` |
| `-log-retention` | `6h` | How long the Logs view keeps routine records, until changed in the UI |
| `-log-error-retention` | `168h` | How long it keeps errors, until changed in the UI |

## Endpoints

| Path | |
| --- | --- |
| `/playlist.m3u`, `/playlist.m3u8` | Lineup as M3U (tvg-id, tvg-chno, logo, group, country, language). `?mode=direct\|redirect\|transcode\|auto` overrides the stream mode for that playlist |
| `/guide.xml`, `/guide.xml.gz` | XMLTV guide for the lineup |
| `/stream/{id}` | Redirect to the channel's current upstream URL |
| `/transcode/{id}` | Live H.264/AAC MPEG-TS (needs ffmpeg) |
| `/api/...` | JSON API used by the UI: channels, facets, lineup, sources, refresh, check, settings, status, logs |
| `/healthz` | Health check |

## Development

Needs Go 1.26, Node (for UI tests) and [Task](https://taskfile.dev).

```sh
task dev          # run from source, data in ./data
task check        # golangci-lint, node --check, Go (race) and JS tests
task build        # static binary in bin/
task docker:build # scratch image; docker:build:vaapi for the ffmpeg one
```

Layout: `cmd/bunnycast` wires things together; `internal/` holds `m3u` and
`xmltv` (streaming parsers/writers), `fetch` (download cache), `sources`
(built-in sources, iptv-org enrichment), `catalog` (SQLite store and
search), `guide` (guide builder), `probe` (stream checks), `transcode`
(ffmpeg), `aggregator` (scheduling and outputs) and `web` (API and embedded
UI in `web/ui`).

CI (`.github/workflows/ci.yml`) lints and tests every push and PR, then
builds both images; pushes to the default branch and `v*` tags publish them
to GHCR as `latest`/`latest-vaapi`, semver and SHA tags.

## Notes

Channels are publicly available free streams listed by third parties;
availability varies by region, and some are geo-blocked. Channels iptv-org
lists as removed on request are never shown.
