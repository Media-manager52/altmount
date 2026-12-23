# Media Manager build of AltMount

This branch (`media-manager`) is AltMount at upstream commit `5d331d9`
(`fix(stremio): match compact season and episode markers (#1097)`) plus the
fixes below. Media Manager installs the image built from it
(`ghcr.io/media-manager52/altmount`) and manages its Usenet servers from its
own settings page.

## Changes on top of AltMount

- **Wrong-article failover (pool):** when a provider serves a different post
  under a first article's message-ID, the article is refused and fetched from
  the next provider instead of being accepted. Corrected articles are kept in
  `corrected_articles.tsv` next to the database.
- **RAR volume following:** a reposted first volume with a clean release name
  is merged with its scene-named `.rNN` run (by volume size), so old-style
  volume following continues.
- **Parser:** single-file metadata names keep their extension; gzip NZBs are
  detected when retry staging renames them.
- **AES:** `Close` is safe while a `Read` is creating or reading the source.
- **FUSE:** a panic in one FUSE operation fails only that request; an optional
  read-only kernel mount (`fuse.read_only`).
- **Files:** moving a source that is already gone counts as success.
- **Metadata backups:** a file that is unchanged since the previous backup is
  shared with it through a hard link, so three backups take little more room
  than one. The content is compared every night, so a copy that was damaged on
  disk is replaced. A backup is built as `<time>.partial` and renamed when it
  is whole. When something could not be read it is kept as `<time>.incomplete`
  and removes no earlier backup. Folders with other names are left alone. On a
  file system without hard links every file is copied, as before.
- **Build:** `third_party/nntppool` is vendored (MIT, by Javier Blanco) with
  the pool changes above.
- **Media Manager preset:** with `ALTMOUNT_PRESET=media-manager`, the first
  start writes `docker/defaults/media-manager.yaml` to `/config/config.yaml`
  (no login, FUSE mount at `/mnt/altmount`, SABnzbd API on). An existing
  config is never changed. Media Manager runs this AltMount only on its
  private Docker network.
- **Settings managed by Media Manager:** with `managed_by: media-manager`
  (written by the preset, and added once to earlier Media Manager installs),
  the web interface shows only the settings Media Manager uses. Hidden: the
  WebDAV, SABnzbd, ARR, network and peer network pages; AltMount's own Stremio
  addon (search, scoring, display, manifest links); the updater; the rclone
  mount engines; the storage migration; the dashboard's indexer statistics.
  "Show all settings" brings everything back (kept in the browser). Without
  `managed_by` (for example an AltMount switched from the normal image) every
  setting is shown, as upstream.
- **Switching from the normal AltMount:** the same settings, database and
  files work with this image (no database changes on top of upstream), so an
  existing AltMount can swap its image for this one. On the first start of
  this image, before AltMount runs, the database and `config.yaml` are copied
  to `/config/before-media-manager-<time>/` (once; `/config/.media-manager-build`
  marks it). Swapping back to the normal image needs nothing else.
- **Version:** images built from an `mm-v<upstream version>-mm.<n>` tag report
  `v<upstream version>-mm.<n>` (for example `v0.4.0-mm.3`) as AltMount's version,
  which Media Manager reads.
- **Image build:** the image is built with `docker/Dockerfile.ci` after a
  frontend build (as upstream does), and carries the preset in `/defaults`.
- **CI:** the upstream image and release workflows (which publish to the
  AltMount project's own registries) are replaced by
  `.github/workflows/media-manager-image.yml`.

## License

MIT, as AltMount. See [LICENSE](LICENSE) and `third_party/nntppool/LICENSE`.
