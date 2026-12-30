# Changelog

## [v2.0.0] - 2026-12-31
### Added
- A Registry page to browse and install the themes, auto-tagger models, plugins, rule sets and site profiles that users share; installing into monbooru needs monbooru v2.0.0. ([#44](https://github.com/monbooru/monloader/issues/44), thanks @IkariDevGIT for the suggestion)
- A rule set is a list of tag rules someone shared: you can add one from the Registry page, turn off or edit single rules in it, and share your own rules or a site profile from monloader. ([#47](https://github.com/monbooru/monloader/issues/47), thanks @IkariDevGIT for the suggestion)
  - A set can carry tagger rules, which monbooru applies; needs monbooru v2.0.0.
- A `drop category` rule can be for one site, and has an `every category` choice to drop all the tags of a site. ([#62](https://github.com/monbooru/monloader/issues/62), thanks @victorhobdev for the code, @CeareDelafont for the suggestion)
- `.m4v` videos are downloaded and sent to monbooru; some need monbooru v2.0.0. ([#69](https://github.com/monbooru/monloader/pull/69), thanks @IkariDevGIT for the code)
- API: `GET /api/v1/` answers `monbooru_url` and `monloader_url`, the addresses of both apps. ([monbooru#190](https://github.com/monbooru/monbooru/issues/190), thanks @IkariDevGIT for the suggestion)
- Rules can be put in named groups, to turn off or share together.
- Your tagger rules (what monbooru does with an auto-tagger's tags) show on the Rules page and can go in groups; needs monbooru v2.0.0.
- Settings shows a preview of each theme and can remove an installed one.

### Changed
- A queue row that cannot link to monbooru shows `set web url`, which opens the setting. ([#51](https://github.com/monbooru/monloader/issues/51), thanks @vivalaunravel for the suggestion)
- A tag rule that names a category keeps its tag even when that category is dropped: `*_(va)` to `va:*` works with `va` dropped. ([#61](https://github.com/monbooru/monloader/issues/61), thanks @CeareDelafont for the suggestion)
- Rules and Sites have their own pages, out of Settings. All your rules are in one list with a search, and the lookup order is set in the Sites table.
- Site profiles now come from the registry: monloader fetches them at the first start of a new version.
- Unpacking an update over the old folder keeps the settings: the archives carry a `monloader.portable` file in place of an empty `monloader.toml`.
- The Linux archives are now `.tar.xz` instead of `.tar.gz`.
- Saving in Settings no longer reloads the page, and leaving with unsaved edits asks first.
- Bundled gallery-dl updated to 1.32.23.

### Fixed
- With gallery-dl 1.32.23, Rule34 downloads no longer stop on a Cloudflare challenge. They no longer carry translation notes, which are only on the blocked page. ([#36](https://github.com/monbooru/monloader/issues/36), thanks @spry-key for the report)
- After a cancel, the queue row only offers Retry, which starts again from the canceled posts; Get next and Get all skipped them. ([#80](https://github.com/monbooru/monloader/issues/80), thanks @GideonLovecraft for the report)
- A password saved before switching a site to an API key is no longer sent in place of the key, which Danbooru refused. ([#82](https://github.com/monbooru/monloader/issues/82), thanks @ScrammedEggs for the report)
- A long Gelbooru search or watch no longer downloads again the posts it already had.
- A pool with missing pages ends as partial and lists them, instead of looking complete.
- When some posts of a job fail, each one shows its own reason.
- Civitai downloads no longer fail with `403 Forbidden`.

### Internal
- The code shared with monbooru and monworker lives in two modules, [moncore](https://github.com/monbooru/moncore) and [monwire](https://github.com/monbooru/monwire). ([monbooru#303](https://github.com/monbooru/monbooru/issues/303))
- Building from source needs Go 1.27.5 or newer.

Co-authored-by: IkariDevGIT <90197782+IkariDevGIT@users.noreply.github.com>
Co-authored-by: victorhobdev <214196026+victorhobdev@users.noreply.github.com>

## [v1.15.1] - 2026-12-06
### Changed
- A file link from a site gallery-dl knows takes that site's name, gallery and folder, even when the site has no monloader profile.
- The folder tree opens on a click in the folder field, instead of from `[browse]`. (shared with monbooru)
- Bundled gallery-dl updated to 1.32.22.

### Fixed
- monsender correctly report e621 as a booru. ([#52](https://github.com/monbooru/monloader/issues/52), thanks @cobalt-technicals for the report)
- Posts from Twitter, DeviantArt and Weasyl link to the post itself instead of the account or the gallery they came from. ([#57](https://github.com/monbooru/monloader/issues/57), thanks @IkariDevGIT for the report)
- A Gelbooru search or watch goes past 1,200 posts instead of failing with `JSONDecodeError`. ([#59](https://github.com/monbooru/monloader/issues/59), thanks @LuxF3rre for the report)
- A lookup that finds a Pixiv post names the source `pixiv`, (like a download) instead of `pixiv.net`. ([#60](https://github.com/monbooru/monloader/issues/60), thanks @Mar2ck for the report)
- A lookup or a replace says how many tags it sent and which were held back, like a download.
- The PTR page says the index is opening while it opens, instead of showing the PTR as off.

### Removed
- The legacy-dark and legacy-light themes are no longer bundled: copy the `themes/legacy-dark` or `themes/legacy-light` folder of [monbooru-plugins](https://github.com/monbooru/monbooru-plugins) into the themes folder to bring it back.

## [v1.15.0] - 2026-11-28
### Added
- The add bar takes a pasted list of URLs or MD5s and queues one job each. ([#39](https://github.com/monbooru/monloader/issues/39), thanks @spry-key for the suggestion)
- The gallery-dl install field takes `nightly`, or a nightly's date, to install a nightly build. ([#42](https://github.com/monbooru/monloader/issues/42), thanks @IkariDevGIT for the code)
- A tag rule can match by pattern: its key takes one `*`, which the target can reuse, as in `*_(va)` to `va:*`. ([#46](https://github.com/monbooru/monloader/issues/46), thanks @CeareDelafont for the suggestion)
  - Settings -> Rules has a list of tag rules for all sites; a site's own rule for the same tag wins.
  - API: a site of `GET /api/v1/rules` carries `rule_key`, `rule_list`, `renamed_from_global` and `blacklist_condition`.
- A watch can carry tags that every post it downloads gets; the tag suggestions need monbooru v1.25.0. ([#48](https://github.com/monbooru/monloader/issues/48), thanks @IkariDevGIT for the code)
- A site can have its own folder, and the folder fields open a folder tree with suggestions; the tree needs monbooru v1.25.0. ([#50](https://github.com/monbooru/monloader/issues/50), thanks @IkariDevGIT for the code)
  - API: `GET /api/v1/galleries`, `GET /api/v1/folders` and `GET /api/v1/folders/search` list monbooru's galleries and folders, and `GET /api/v1/defaults` says where a send lands.
- With no monbooru paired, monloader asks monbooru to pair by itself when it starts.

### Changed
- A bare file link takes the gallery and folder of the site its page is on.
- A full history drops the rows with nothing to act on first, so failed jobs stay.
- Links to monbooru work with no web URL set when both apps run on the same machine.
- On a phone, queue jobs and watches stack into blocks and Settings fits the screen better.
- Bundled gallery-dl updated to 1.32.21.

### Fixed
- Settings -> Stats updates when a gallery-dl install finishes.

### Removed
- The e6ai site profile, which gallery-dl no longer supports.

Thanks to @IkariDevGIT for the folder picker moved into the shared webui (https://github.com/monbooru/monloader/pull/54).

Co-authored-by: IkariDevGIT <90197782+IkariDevGIT@users.noreply.github.com>

## [v1.14.1] - 2026-11-15
### Added
- Every token under API Tokens now has a Revoke button; revoking a paired one removes its pairing. ([#45](https://github.com/monbooru/monloader/issues/45))
- The Apps panel in Settings -> Pairing links monsender in the Firefox and Chrome stores.

### Changed
- The Monsender block in Settings -> Pairing is now called Apps, and names each app paired or asking to pair.
- The Desktop section saves without reloading the page.
- The lookup chain is reordered by its grip or the arrow keys, instead of `[^]` and `[v]`. (shared with monbooru)

### Fixed
- A tag rule key with a `*` is refused instead of saved as a different tag.
- Pages no longer flash white before a dark theme loads, and their styles are cached between pages.
- Saving Settings no longer waits while the PTR index opens or closes.
- The add-site search in Settings -> Sites keeps each name in its column correctly.
- A dialog's `[x]` stays in its title bar when the title wraps on a phone.

### Internal
- Building from source needs Go 1.27.4 or newer.

Thanks to @IkariDevGIT for the suggestion (https://github.com/monbooru/monloader/issues/45).

## [v1.14.0] - 2026-11-08
### Added
- Blacklist rules, global or per site, to skip a matching post before download. ([#33](https://github.com/monbooru/monloader/issues/33))
- You can drop whole tag categories so their tags do not reach monbooru. ([#35](https://github.com/monbooru/monloader/issues/35))
- Category maps and tag rules can target monbooru's custom categories. ([#37](https://github.com/monbooru/monloader/issues/37))
- A site's user agent can be set in its dialog, as text or a gallery-dl preset. ([#36](https://github.com/monbooru/monloader/issues/36))
- Settings -> Trace a post shows what each rule does to a post without downloading it; its gallery column needs monbooru v1.24.0 or later.
- The Rules section shows the tag flow, each step with its scope and timing.
- The PTR is now a row in Settings -> Sites, so you can set its own mappings and blacklist.
- A finished item says how many tags it sent and which ones were held back.
- Bluesky hashtags map to tags.
- The AppImage can update in place with AppImageUpdate.
- API: `/api/v1/rules` answers what each site and the PTR do with a tag, and a send can carry `client_tags`.

### Changed
- Some wording changes across the queue, Settings, the PTR page and the site dialog.
- Queue rows name outcomes and failures in words, with the error code in the tooltip.
- Raw gallery-dl options stay hidden in Settings until revealed.
- A `.zip` a site serves is sent to monbooru instead of skipped.
- The PTR asks for 90 GB free by default, since the index is now about 80 GB.
- Better layouts on phones for the add bar, the watches table and the site dialog.
- Bundled gallery-dl updated to 1.32.19.

### Fixed
- Bluesky feed and likes URLs resolve to each post's own page. ([#34](https://github.com/monbooru/monloader/issues/34))
- Danbooru with a user ID sends the user agent Danbooru asks of API clients, file links included. ([#36](https://github.com/monbooru/monloader/issues/36))
- Watching a search on a manga site lands only the galleries not downloaded yet. ([#38](https://github.com/monbooru/monloader/issues/38))
- With monbooru v1.24.0, tags a rule drops or a sender adds are no longer flagged stale on a refetch.
- Posts a watch check downloaded but never sent are fetched again by the next check.
- Two files with the same name in one job both land.
- A retry keeps the job's client tags, commentary and source.
- A job that fails after sending some items reports them in its summary.
- A post with only flat tags from a categorizing site fails instead of landing them all as general.
- A desktop install no longer merges a personal gallery-dl config under the managed one.
- A network bind refuses public host names outside the API.
- PTR: alias chains resolve from any spelling, and a failing sync backs off instead of refetching every 30 s.
- A refused site save keeps what was typed and says why inside the dialog.

Thanks to @hypentilation for the suggestion (https://github.com/monbooru/monloader/issues/33).
Thanks to @sflavelle for the report (https://github.com/monbooru/monloader/issues/34).
Thanks to @CeareDelafont for the suggestions (https://github.com/monbooru/monloader/issues/35, https://github.com/monbooru/monloader/issues/37).
Thanks to @maulana-md for the report (https://github.com/monbooru/monloader/issues/36).
Thanks to @spry-key for the report (https://github.com/monbooru/monloader/issues/38).

## [v1.13.4] - 2026-10-30
### Fixed
- Fix the Windows build CI.

## [v1.13.3] - 2026-10-30
### Added
- Update theme and logo.
- A waiting browser-extension pairing request shows in the header of every page.

### Changed
- Action messages show as a status line above the footer.
- Dialogs have a title bar with an [x] close, a block shadow and a short opening animation.
- Checkboxes, sliders and focus rings follow the theme's colors.
- The monospace font ships with the app, so phones and Windows draw JetBrains Mono.
- On a phone, Settings and PTR tables stack each row, and the add bar and footer are compact.
- The queue colors enriched, matched and replaced counts as successes, as monsender does.

### Fixed
- A push with no folder of its own lands in monbooru's received-files folder, not a downloads folder.
- A replace monbooru refuses displays monbooru's own error message.
- Rescinding a PTR add not yet in the synced index sends its removal petition.
- A PTR ban's reason now shows on the PTR page and in a refused send.
- A send that cannot reach the PTR fails as `ptr_unavailable`, not as a missing account.
- Contribution summaries count alias and implication petitions right, labeled `->` and `=>` as in monbooru.
- A cleared watch check queued by hand no longer comes back after a restart.

## [v1.13.2] - 2026-10-23
### Added
- Theme selector in settings from the themes folder, with a built-in light theme.
- monbooru's keyboard shortcuts on every page; `?` lists them.
- Logging in returns to the page that asked for it.
- An unknown key in `monloader.toml` is named in a warning at startup.

### Changed
- The web UI is closer to monbooru's layout, tables, colors and wording.
- Failed logins back off per client, and the refusal says how long to wait.
- A failed job shows its reason under the code, from gallery-dl's last error line.
- JSON API bodies over 1 MiB answer 413 `file_too_large`; the API version moves to 2.
- Bundled gallery-dl updated to 1.32.17.

### Fixed
- Canceling a job stops every process gallery-dl started, Windows included.
- A pool with a long name no longer fails every page.
- API enqueues count text limits in characters, so CJK text is not refused early.
- Chapter .cbz pages follow gallery-dl's page order.
- A post with no ID records its permalink as source, not the listing URL.
- Site options no longer overwrite a profile's nested options in the managed gallery-dl config.
- A second gallery-dl install or revert can no longer start while one is running.
- Refused refresh and replace jobs report monbooru's refusal instead of a misleading code.
- Re-pairing monbooru clears a pause left on the old link.
- Re-pairing the browser extension replaces its token, and an approved request reads as waiting.
- Item links render as plain text instead of pointing at `api_url` when `web_url` is blank.
- A watch on a single post says there is nothing to watch.
- Setting the first password keeps you logged in.
- The session cookie is Secure over HTTPS.
- Outside a container, scratch files go under the user's cache folder, not `/tmp`.

### Removed
- `server.custom_css` and `server.logo`; put them in a theme folder instead.

## [v1.13.1] - 2026-10-16
### Added
- Set custom iqdb and SauceNAO endpoints in the config.
- The connection light now flags a monbooru whose API contract does not match.

### Changed
- The Flatpak no longer sees home or removable media.

### Fixed
- Long non-Latin commentary is no longer cut short on push.
- The browser extension reads the desktop first-run refusal instead of reporting monloader unreachable.
- Upgrade jobs read "upgrade" in the queue instead of "replace".
- Linux menu and autostart entries can launch from paths with special characters.

## [v1.13.0] - 2026-10-11
### Added
- Save search and schedule them in the Watched tab. ([#28](https://github.com/monbooru/monloader/issues/28))
- Choose result limits for searches and watches.
- Pause PTR sync across restarts while complete indexes keep answering lookups. ([#32](https://github.com/monbooru/monloader/issues/32))
- Add profiles for Fantia, Fur Affinity, Newgrounds, Booruvar, and Leftybooru.
- Download AVIF and JPEG XL files to monbooru. ([monbooru#132](https://github.com/monbooru/monbooru/issues/132))
- Rename monbooru galleries through the API without losing configured download targets.
- Reconnect to monbooru without unpairing first.

### Changed
- Bundled gallery-dl updated to 1.32.15.

### Fixed
- Pixiv and Civitai imports preserve per-post links, tags, IDs, and image ratings. Reset any custom Pixiv or Civitai profile if you're using custom settings. ([#30](https://github.com/monbooru/monloader/issues/30), [#29](https://github.com/monbooru/monloader/issues/29))
- CBZ filenames are safe for monbooru's filesystem, including Windows-backed galleries. ([#31](https://github.com/monbooru/monloader/issues/31))
- Long gallery-dl output no longer leaves downloads stuck.
- Changing the UI password signs out all other browser sessions.
- Switching PTR repositories requires deleting and rebuilding the local index.
- One job's failure no longer marks an unrelated lookup on the same image as failed.
- Paheal and Rule34.us posts map to explicit ratings.
- Shutdown settles pending jobs before draining HTTP requests.

### Removed
- The 3dbooru profile; bundled gallery-dl no longer ships its extractor.

### Internal
- Downloading AVIF and JPEG XL to monbooru requires monbooru v1.22.0 or newer.

Thanks to @ivabus for the suggestion (https://github.com/monbooru/monloader/issues/28).
Thanks to @ElectricTea for the suggestion (https://github.com/monbooru/monloader/issues/32).
Thanks to @drunkenpeleg for the report (https://github.com/monbooru/monloader/issues/29).
Thanks to @283375 for the report (https://github.com/monbooru/monloader/issues/30).
Thanks to @abau2002 for the fix (https://github.com/monbooru/monloader/issues/31).

Co-authored-by: abau2002 <147750789+abau2002@users.noreply.github.com>

## [v1.12.1] - 2026-09-05
### Fixed
- Fix the AUR build CI.

## [v1.12.0] - 2026-09-05
### Added
- Re-run a finished item through gallery-dl with debug logging, from its row in the queue. ([#27](https://github.com/monbooru/monloader/issues/27))
- API queued item can carry tags, commentary, a source label and a via from the client. ([#26](https://github.com/monbooru/monloader/issues/26))
- An AppImage and an AUR package, plus a `SHA256SUMS` file beside the release artifacts. ([monbooru#114](https://github.com/monbooru/monbooru/issues/114))

### Changed
- The tarball and zip are portable: unpacking one keeps its config and data in the folder.
- Backend for pushes that carry the artist's original commentary beside the translation, both with the source's markup. ([monbooru#89](https://github.com/monbooru/monbooru/issues/89))
- The API's site test names the missing credential, like the settings button already did.

### Fixed
- A refused settings save keeps what was typed and shows the refusal where it happened.
- A site save is refused whole instead of leaving a rejected mapping profile on disk.
- Resetting a site's mapping profile asks for confirmation first.
- Canceling the lookup chain dialog puts the order back instead of keeping it.
- Setting a PTR data path that does not exist is refused while the sync is running too.
- The queue page says when the queue is paused.
- monbooru reads as unconfigured, not unreachable, when no address was entered.
- The queue add bar and the API key table fit in a narrow window.
- Running outside a container no longer creates `/work` at the filesystem root.
- A managed gallery-dl install names the bundled version it can revert to.
- The queue's destructive confirms say what they affect.
- The pairing hints point at monbooru's plugins settings, where the approval now lives.
- On Windows, `-version`, `-hash-password` and `healthcheck` print their output instead of nothing.

### Removed
- The separate desktop and server archives; one portable build replaces both (`-desktop=false` restores the server profile).

Thanks to @Toaaa for the suggestion (https://github.com/monbooru/monloader/issues/27).
Thanks to @seli-32 for the suggestion (https://github.com/monbooru/monloader/issues/26).
Thanks to @gary-host-laptop for the suggestion (https://github.com/monbooru/monbooru/issues/89).
Thanks to @PROP65 for the suggestion (https://github.com/monbooru/monbooru/issues/114).

## [v1.11.1] - 2026-08-29
### Fixed
- Fix the Flatpak bundle build CI.

## [v1.11.0] - 2026-08-29
### Added
- Add Windows installer, Flatpak, and binary tarballs. ([monbooru#114](https://github.com/monbooru/monbooru/issues/114))
- A desktop install adds a first-run setup page to set monbooru's address and who can reach monloader, opens a browser, adds a tray icon (on supported systems), can start at login, adds buttons to restart/stop monloader, adds buttons to open its folders. ([monbooru#114](https://github.com/monbooru/monbooru/issues/114))

### Changed
- monloader now serves port 8456 by default, beside monbooru's 8455; (you may need to update your compose if you didn't define the port via MONLOADER_SERVER_BIND_ADDRESS).
- Installing a gallery-dl release takes upstream's one-file build, needing no Python.
- Enabling the PTR sync refuses a data path that does not exist.
- Bundled gallery-dl updated to 1.32.10.

### Fixed
- A pushed note keeps its inline formatting only, not the rest of the source's markup.
- The pairing approval row names the scopes the approval actually grants.
- A lookup note says when the PTR half was skipped.
- Setting a PTR data path starts the sync without a restart.
- An API enqueue with a bad folder is refused instead of failing after the download.

Thanks to @gary-host-laptop for the suggestion (https://github.com/monbooru/monbooru/issues/114).

## [v1.10.0] - 2026-08-20
### Added
- Backend for PTR tag search: required so monbooru can find which spellings the index holds for a tag. ([monbooru#82](https://github.com/monbooru/monbooru/issues/82))
- A tag contribution preview flags a tag the PTR does not hold at all. ([monbooru#82](https://github.com/monbooru/monbooru/issues/82))
- Pushes carry the source post's dimensions, byte size and extension, so monbooru can spot upgradable files. ([monbooru#80](https://github.com/monbooru/monbooru/issues/80))
- Notes carry the source's own formatting beside the flattened text. ([monbooru#84](https://github.com/monbooru/monbooru/issues/84))

### Changed
- Canceling pending jobs leaves canceled rows to re-read or retry instead of dropping them.

### Fixed
- Get all on a manga title advances through its chapters instead of re-importing the first ones.
- A pool that re-resolves short is marked partial, so continue works instead of refusing.
- A PTR tag lookup no longer misses a spelling that mixes an underscore with a space.
- A lookup or a refetch records the tags monbooru refused, like a fresh push does.
- The PTR page shows and deletes the index the engine opened, not the edited path.
- Force download on a series says when it re-queued nothing.
- A job id is never handed out twice after clearing the history or a restart.
- A batch lookup row counts each image once, not once per time it was asked.
- A hash lookup names the post it resolved instead of still showing the hash.
- Installing a gallery-dl release gives up on a stalled PyPI instead of hanging the settings page.
- Rescinding a contribution that already started sending says so instead of looking successful.
- A bulk queue action answers on the page you are reading, not page 1.
- A queued job's API record omits its start and finish times instead of sending a zero date.

Thanks to @CeareDelafont for the suggestion (https://github.com/monbooru/monbooru/issues/82).
Thanks to @gary-host-laptop for the suggestions (https://github.com/monbooru/monbooru/issues/80, https://github.com/monbooru/monbooru/issues/84).

## [v1.9.0] - 2026-08-13
### Added
- User can install or roll back a gallery-dl release from Settings, without waiting for a new image. ([#24](https://github.com/monbooru/monloader/issues/24))
- Successful downloads clear from the history sooner (3 days by default). ([#23](https://github.com/monbooru/monloader/issues/23))
- Add a "clear succeeded" button on the queue. ([#23](https://github.com/monbooru/monloader/issues/23))
- The container image now runs on arm64 as well as amd64.

### Changed
- The default full-history window is now 14 days, up from 7. (So by default succeeded downloads disappear after 3 days, and failed ones after 14 days)
- Each settings field's hint includes its built-in default.
- Some perf improvement for PTR tag batch.
- Bundled gallery-dl updated to 1.32.9.

### Fixed
- monloader builds on Windows again, with the PTR free-space check working there. ([#22](https://github.com/monbooru/monloader/issues/22))
- A manga gallery that re-resolves short is no longer pushed as a complete `.cbz`.
- A job canceled at shutdown stays canceled instead of running again on the next start.
- The add bar and the API accept an upper-case `md5:` prefix and a padded URL.
- Saving a site clears an emptied credential and leaves fields the form omitted alone.
- The iqdb chain row names whichever danbooru credential is missing, username or api key.
- Clicking connect twice in the extension no longer creates two pairings.

Thanks to @gary-host-laptop for the suggestion (https://github.com/monbooru/monloader/issues/24).
Thanks to @CeareDelafont for the suggestion (https://github.com/monbooru/monloader/issues/23).
Thanks to @QiE2035 for the fix (https://github.com/monbooru/monloader/issues/22).

Co-authored-by: 企鹅2035 <qie2035@qq.com>

## [v1.8.0] - 2026-08-10
### Added
- Backend for scheduled lookups: monbooru can check up to 100 hashes against the PTR index in one call, scheduled lookups run behind any active lookups, daily budget for scheduled lookups (25 images by default). ([monbooru#65](https://github.com/monbooru/monbooru/issues/65))
- A batch PTR lookup files one history row with its asked and matched counts.

### Changed
- The queue orders rows by when each last changed, matching the timestamp it shows.

### Fixed
- Canceling a lookup, refetch or replace tells monbooru instead of leaving it waiting.
- A complete PTR index answers lookups right after a restart instead of refusing them.
- The sites API no longer lists gallery-dl base extractors that name no site.

Thanks to @gary-host-laptop for the suggestion (https://github.com/monbooru/monbooru/issues/65).

## [v1.7.0] - 2026-07-31
### Added
- Add any of gallery-dl's ~300 sites from Settings, not just the shipped profiles. ([#21](https://github.com/monbooru/monloader/issues/21))
- Edit a site's mapping profile in Settings: family, rating map, tag categories, templates. ([#21](https://github.com/monbooru/monloader/issues/21))
- Per-site tag rules suppress a tag, rename it, or retarget its category. ([#21](https://github.com/monbooru/monloader/issues/21))
- Paste a browser cookies export into the site dialog instead of placing a file yourself. ([#16](https://github.com/monbooru/monloader/issues/16))
- Per-site gallery-dl options.
- Choose the source label a site's pushes carry, per site or per host. ([monsender#3](https://github.com/monbooru/monsender/issues/3))
- Export a site's profile as a shareable file; `/config/profiles/` overrides a shipped mapping.
- Add a PTR contributions chart for daily contribution activity.
- The sites API reports each site's display name, kind, and configured state.

### Changed
- Settings lists only the sites you customized, grouped into boorus, manga and other.
- A push from a site's CDN or mirror host records the site, not the bare host.

### Fixed
- Pausing the monbooru link also holds retry, force download, and get next / get all.
- The queue table stays readable on a narrow window instead of breaking the url apart. ([#18](https://github.com/monbooru/monloader/issues/18))
- An API enqueue with no monbooru configured is refused instead of accepted and failed.
- The monbooru URLs and the default folder are validated instead of saved as typed.
- A job still running at shutdown settles interrupted, so its requeue survives the restart.
- PTR enable, disable and delete no longer overlap when clicked in quick succession.
- PTR sync bounds a manifest entry by size, so a big update stops spiking memory.
- A crash during a settings save can no longer leave the config file truncated.

Thanks to @gary-host-laptop for the suggestions (https://github.com/monbooru/monbooru/issues/73, https://github.com/monbooru/monloader/issues/21) and the report (https://github.com/monbooru/monsender/issues/3).
Thanks to @JustRoxy for the suggestion (https://github.com/monbooru/monloader/issues/16).
Thanks to @CeareDelafont for the report (https://github.com/monbooru/monloader/issues/18).

## [v1.6.0] - 2026-07-26
### Added
- Replace jobs download a post's file and push it over an existing monbooru image.
- API enqueues can pass a `page_url` recorded as a direct file link's source.
- Click the footer light to pause the monbooru link; new URLs are refused until resumed.
- PTR sync can be turned off from Settings and resumed later without deleting the index.
- The PTR page shows when the last update was applied.
- Docs include a link to download a pre-synced PTR database. ([#17](https://github.com/monbooru/monloader/issues/17))

### Changed
- PTR lookups wait for a caught-up index instead of answering a partial tag set.
- The queue's clear and cancel-pending buttons show only when they have work to act on.
- The PTR free-space floor now defaults to 70 GB.
- Bundled gallery-dl updated to 1.32.8.

### Fixed
- Force download on a collapsed search re-fetches the whole series, not just the newest window.
- Cancelling a job that never started keeps a canceled row instead of deleting it.
- A rejected raw gallery-dl config returns for editing instead of being wiped.
- Cleared or malformed download settings are refused instead of reporting saved over the old values.
- The contributions card refreshes after account creation and while a send is in flight.
- A rebuilt PTR index reads as provisional again until its first sync catches up.
- Booru lookups and metadata refetches link their queue row at the exact image they enriched.
- The site probe rejects non-http(s) URLs instead of passing them to gallery-dl.
- Contribution previews no longer repeat hundreds of index queries per submitted tag.
- A stranded pairing attempt can be canceled or reset from Settings.
- A cancel landing mid-resolve or mid-enrich labels the item canceled instead of failed.
- PTR sync progress resumes from the cursor after a restart instead of restarting at zero. ([#7](https://github.com/monbooru/monloader/issues/7))
- Sites without a profile record the extractor's permalink as the pushed source.
- A similarity match records the post's md5, so later hash lookups find the image.

## [v1.5.0] - 2026-07-21
### Added
- Contribute tags, aliases, and implications back to the hydrus PTR from monbooru. ([#11](https://github.com/monbooru/monloader/issues/11))
- The PTR page creates a personal contribution account and logs every contribution sent. ([#11](https://github.com/monbooru/monloader/issues/11))
- Queue rows link out to the source post and to the monbooru image. ([#14](https://github.com/monbooru/monloader/issues/14))
- The queue and its history survive a restart; an interrupted job comes back with a requeue.
- Cancel every pending job at once from the queue toolbar.

### Changed
- PTR sync progress tracks the work actually left, with separate download and index speeds.  ([#7](https://github.com/monbooru/monloader/issues/7))
- Queue rows gain a type column, one aligned line per item, and only non-zero counts.
- e621 and PTR species tags land in monbooru's species category instead of general.
- monbooru and monsender pairing share one Settings section.

### Fixed
- PTR sync no longer stalls for good on the large manifest entries the repository serves. ([#7](https://github.com/monbooru/monloader/issues/7))
- Long URLs no longer push the queue's actions column off-screen. ([#12](https://github.com/monbooru/monloader/issues/12))
- Accented and CJK tags now reach monbooru instead of being dropped.
- PTR lookups no longer import bookkeeping namespaces as opaque general tags.
- PTR tag suggestions no longer offer implications the repository never declared.
- Retrying a canceled or interrupted job no longer skips posts that never reached monbooru.
- Cancel on a queue row no longer deletes the history of a job that just finished.
- A lookup's view link opens the image it enriched, whichever gallery holds it.
- A pool that resolves exactly at the item cap no longer finishes as "no posts matched".
- A download that fails partway pushes the files that landed instead of failing them all.

### Internal
- Contributing to the PTR requires monbooru v1.15.0 or newer.

## [v1.4.1] - 2026-07-14
### Added
- Queue rows show how long a job has been in its current status.
- Finished jobs age out of history after `downloader.history_retention_days` (default 7).

### Changed
- Displayed timestamps follow the TZ timezone instead of always showing UTC.
- User documentation moved.

### Fixed
- A fully-synced PTR index no longer holds ~500 MB resident while sitting idle.

## [v1.4.0] - 2026-07-13
### Added
- A new PTR page syncs the hydrus Public Tag Repository to a local hash-and-tag index. ([#7](https://github.com/monbooru/monloader/issues/7))
- Imported posts now record their original artist source and link derivatives to their parent post. ([#8](https://github.com/monbooru/monloader/issues/8))
- Look up a post by its md5 hash to import it or enrich an existing image. 
- Reverse-image lookup finds candidate posts on iqdb and SauceNAO when no hash matches.
- Order the lookup sources into a chain and test each one from Settings.

### Changed
- Bundled gallery-dl updated to 1.32.6.

### Fixed
- Bottom bar is always visible ([#10](https://github.com/monbooru/monloader/issues/10))
- Manga imports no longer split multi-word artist or group names into separate tags.
- Imported commentary and notes no longer drop text or leave stray HTML markup.
- Confirming a queue action no longer silently fails when the queue list refreshes.

## [v1.3.0] - 2026-07-04
### Added
- Queue rows show batch progress next to the item count. ([#3](https://github.com/monbooru/monloader/issues/3))
- Pause and resume downloads from the topbar. ([#4](https://github.com/monbooru/monloader/issues/4))
- Re-submit a post to refresh its metadata, merging new tags into the existing image. ([#6](https://github.com/monbooru/monloader/issues/6))
- Imported posts now carry artist commentary and notes from boorus that provide them.

### Fixed
- Manga and comic imports no longer put CBZ pages out of order on some sites.
- The footer connection light no longer flickers to "checking" on every page load.

### Internal
- Metadata refresh and commentary/notes import require monbooru v1.13.0 or newer.

## [v1.2.0] - 2026-07-01
This update include a breaking change with the monbooru and monsender pairing mechanism. Update monbooru to >v1.12.0 and monsender to >v1.2.0 and use the pairing mechanism.

### Added
- Named, scoped API tokens: create, name, and set per-token privileges in Settings.
- One-click pairing to connect and disconnect your monbooru instance.
- Approve or deny browser-extension pairing requests from Settings.

### Changed
- Every API endpoint now requires a scoped bearer token.
- Settings reorganized with a section nav sidebar and monbooru-matched layout.

### Fixed
- Authenticated danbooru/e621-family downloads work again instead of returning nothing.
- Wide queue and sites tables no longer scroll the whole page sideways.

### Removed
- The `auth.api_token` config value and `MONLOADER_AUTH_API_TOKEN` env; create a named token instead.
- The manual monbooru API-token field in Settings; pair instead (env override still works).

## [v1.1.2] - 2026-06-23
### Changed
- Links to your monbooru instance open in the same tab instead of a new one.
- Topbar logo, spacing, and labels restyled to match monbooru.
- Bundled gallery-dl updated to 1.32.4.

## [v1.1.1] - 2026-06-13
### Added
- Settings warns when the default gallery is unset or not found on monbooru.

### Changed
- DNS or unreachable-host failures now report as `network_unreachable` instead of a generic download failure.
- API rejects non-http(s) URLs and unknown status filters with a 400 instead of accepting them.

### Fixed
- Imports now use monbooru's active gallery instead of requiring one named "default".
- A plain 403 no longer mislabels a download failure as needing credentials.
- Testing the monbooru connection no longer clears the token you just typed.
- Queue rows show live counts while a job runs instead of zeros until it finishes.
- A per-job destination folder now applies to manga/CBZ imports instead of being ignored.
- Continuing a capped search no longer re-fetches windows an earlier continuation already took.

## [v1.1.0] - 2026-06-11
### Added
- Topbar and landing-page links to your monbooru instance.
- The footer connection indicator shows the connected monbooru's version.
- "Get all" action fetches a capped search to the end, continuing automatically.
- `monloader healthcheck` subcommand, so the container healthcheck no longer needs curl.
- API: queue jobs expose their continuation-series root and a continue-all endpoint.

### Changed
- Long job item lists fold into a "+N more" toggle.
- A capped search and its continuation windows now show as one queue row.
- Retry and force-download actions appear only when they would do something.
- Destructive actions confirm through an in-page dialog instead of the browser popup.
- UI nav, contrast, and settings cards restyled to match monbooru.
- Container image rebased on Debian 13 (Python 3.13).

### Fixed
- Retrying or re-adding a URL that failed to import re-downloads it instead of being skipped.
- Very long URLs or sources are trimmed to monbooru's limits instead of failing the import.
- Queue "view" links no longer open the wrong image after a deletion in monbooru.
- The politeness delay now throttles each file download, so a multi-file fetch no longer bursts.

## [v1.0.1] - 2026-06-07
### Added
- Import a manga or comic title as one CBZ per chapter.

### Changed
- Queue and history items now show as compact, aligned one-line rows.

### Fixed
- Forum threads and dispatcher pages with off-site images now download instead of silently matching nothing.
- Media monbooru cannot ingest (audio, SVG, AVIF) is skipped or declined instead of failing the job.

## [v1.0.0] - 2026-06-06
### Added
- Initial release.
