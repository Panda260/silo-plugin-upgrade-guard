# Feasibility

Why the plugin asks Radarr and Sonarr instead of SABnzbd alone.

## SABnzbd alone

- The queue API returns name, category, status and `nzo_id`, but no TMDB, TVDB or IMDb ID.
- NZB files can carry metadata in their `<meta>` header, but in practice it holds no such ID.
- That leaves matching by release name. In a sample of Radarr's download history, about nine
  in ten releases matched the movie's title and year. Translated and shortened titles are
  what gets missed.

## With Radarr and Sonarr

- `downloadId` is SABnzbd's `nzo_id` or the torrent's info hash, and it belongs to a known
  movie or episode. No name matching is needed.
- SABnzbd now also uses UUIDs as `nzo_id`, so don't filter on `SABnzbd_nzo`.
- TMDB or TVDB ID and file name lead from the file in Silo to the instance that manages it,
  even when Silo and the instance mount the library at different paths.

## Silo

- `session.started`, `.paused`, `.resumed` and `.stopped` events carry a `content_id`, but no
  external IDs and no file. Those come from the admin API.
- Events can get lost or arrive out of order, so the plugin compares the live sessions
  regularly and uses events only to start a check sooner.
- Silo doesn't return saved Radarr and Sonarr API keys, neither through its API nor to
  plugins.

## Limits

- A SABnzbd job that is already in post-processing can't be paused any more.
- Radarr and Sonarr import finished downloads even when they are paused.
