# Upgrade Guard for Silo

A [Silo](https://github.com/Silo-Server/silo-server) plugin that holds back downloads that
would replace a movie or episode while someone is watching it. Works with Radarr, Sonarr,
SABnzbd and qBittorrent.

## What it does

- Silo reports the file being played. The plugin finds the Radarr or Sonarr instance that
  manages exactly that file (by TMDB or TVDB ID and file name) and pauses only that
  instance's downloads for the movie or episode. While someone watches the 1080p version,
  the 4K version keeps downloading.
- A season pack is paused when it contains the episode being watched.
- A paused player counts as watching. The waiting time (30 minutes by default) starts when
  playback ends. Silo itself ends a session that stays paused, after 15 minutes by default.
- Upgrades that show up during the waiting time are paused too.
- Downloads you paused yourself are never resumed. If you resume a download the plugin
  paused, it goes on during the current playback and is held back again when playback starts
  anew.
- The plugin's admin page shows what is held back and when it goes on. **Resume now** lets a
  download go on at once.
- Finished downloads are not touched, because Radarr and Sonarr import them anyway. Finished
  torrents keep seeding.
- If Silo can't be reached for 5 minutes (or for the waiting time, if that is longer),
  paused downloads are released.

## Setup

1. Download the file for your Silo server's system from the
   [releases](https://github.com/Panda260/silo-plugin-upgrade-guard/releases), for example
   `plugin-linux-amd64`, and upload it in Silo's admin area under Plugins. To build it
   yourself, run `make dist` and take it from `dist/`.
2. Create a Silo API key with the [permissions below](#silo-api-key-permissions) and enter
   it in the plugin's settings under **General**. Set the waiting time there as well.
3. Enter **SABnzbd**, **qBittorrent** or both in the plugin's settings. qBittorrent takes an
   API key (5.2 or later) or a user name and password.
4. Open **Upgrade Guard** in the admin sidebar and add your Radarr and Sonarr instances, as
   many as you like. Each connection is tested before it is saved.

Use addresses the Silo server can reach. If Silo runs in Docker, that is usually the host's
IP address and port rather than `localhost`.

Instances from Silo's Requests settings have to be added to Upgrade Guard as well, because
Silo doesn't share saved API keys with plugins.

### Silo API key permissions

The key does not need full access. Create it with an **administrator account** and select
only these two permissions, both read-only:

| Permission | Why the plugin needs it |
|---|---|
| `admin:monitor:read` | See the live playback sessions and which movie or episode each one plays |
| `admin:catalog:paths` | Read the name of the file being played, to find the Radarr or Sonarr instance that manages it |

Leave everything else off. In particular, `admin:sessions:control` is not needed: the plugin
pauses downloads, never playback. **Check Connection** in the plugin's settings tests both
permissions.

### Before you disable or remove it

Turn off **Hold downloads** under **General** and wait half a minute, so the plugin resumes
what it paused. Otherwise those downloads stay paused.

## Development

| Path | Contents |
|---|---|
| `main.go` | Startup, playback events, a check every 15 seconds |
| `internal/guard` | Decides what is paused and resumed |
| `internal/clients` | Silo, Radarr/Sonarr, SABnzbd and qBittorrent |
| `internal/instances` | The list of Radarr and Sonarr instances and its admin page |
| `internal/settings` | All other settings and the connection check |

`make check` runs the tests and linters, `make audit` scans for known vulnerabilities,
`make notices` updates the library licenses after a dependency update, `make dist` builds
every platform, and `make dev` serves the admin page locally. Why the
plugin needs Radarr and Sonarr: [docs/FEASIBILITY.md](docs/FEASIBILITY.md).

### Releases

Raise `version` in `manifest.json` in a commit on `main`, tag that commit `vX.Y.Z` and push
the tag. The release workflow builds and signs the binaries with Silo's shared plugin
workflow and writes the release notes from the commit subjects, so use
[Conventional Commits](https://www.conventionalcommits.org) (`feat:`, `fix:`, `deps:`,
`docs:`). With the optional secret `CATALOG_DISPATCH_TOKEN` it also tells the
[Panda260 plugin catalog](https://github.com/Panda260/silo-plugins) right away; otherwise
the catalog finds the release within the hour.

## License and trademarks

[MIT](LICENSE). The licenses of the included libraries are in
[THIRD_PARTY_NOTICES.txt](THIRD_PARTY_NOTICES.txt).

This is an unofficial community plugin for Silo. It is not affiliated with or endorsed by
Silo Media L.L.C. or the Silo project. Silo is a trademark of Silo Media L.L.C. Radarr,
Sonarr, SABnzbd and qBittorrent are separate projects that have no connection to this
plugin either.
