# monloader

Download images from the web into [monbooru](https://github.com/monbooru/monbooru), and find tags for the files already in it.

Paste a URL from a booru, a gallery, [any site gallery-dl supports](https://github.com/mikf/gallery-dl/blob/master/docs/supportedsites.md), or a direct image link: monloader fetches the files with their tags, rating and source, and pushes them into a monbooru gallery. For a file monbooru already holds, it looks up tags online, by exact match or image similarity, or in an optional local copy of the [Hydrus Public Tag Repository](https://hydrusnetwork.github.io/hydrus/PTR.html).

monloader never touches your files directly: everything goes through monbooru's API. It can add images and tags and, for an upgrade monbooru asks for, swap in a better file.

**[Documentation](https://docs.monbooru.com/addons/monloader/index.html)** · **[Install](#install)** · **[Releases](https://github.com/monbooru/monloader/releases)** · **[Changelog](CHANGELOG.md)**

<table>
  <tr>
    <td><img src=".github/assets/add.webp" width="400"/></td>
    <td><img src=".github/assets/queue.webp" width="400"/></td>
  </tr>
  <tr>
    <td><img src=".github/assets/sites.webp" width="400"/></td>
    <td><img src=".github/assets/rules.webp" width="400"/></td>
  </tr>
  <tr>
    <td><img src=".github/assets/ptr.webp" width="400"/></td>
    <td><img src=".github/assets/registry.webp" width="400"/></td>
  </tr>
</table>

## Features

- **Download** a booru post, pool, tag search or artist page, or a direct image link
- **Pools and manga**: a booru pool imports as an ordered collection; a manga or comic gallery becomes one `.cbz` for monbooru's reader
- **Tags mapped to monbooru**: tags by category (artist, character, copyright, meta...), rating and source, normalized across booru families
- **Rules**: rename, move or drop tags as they come in, for one site or all; put them in groups, and add rule sets made by the community
- **50+ site profiles** for boorus and manga/comic sites; every other gallery-dl site works through a generic fallback
- **Update gallery-dl** from the app, or roll it back, when a site fix lands, without waiting for a monloader release
- **Queue** that shows whether each item was added, already in your library, skipped, or failed
- **Watched searches**: save a tag search or an artist page and monloader checks it on a schedule, fetching only new posts
- **Reverse lookup**: find the tags of a file you already have, by exact match on the boorus, by similarity on IQDB and SauceNAO for re-encoded copies, or offline in an optional local copy of the Hydrus PTR (needs about 80 GB of disk)
- **Registry**: browse and install the themes, taggers, plugins, rule sets and site profiles that users share

## Related applications

monloader is a companion downloader for monbooru. It fetches images from the web and pushes them into your library:

```mermaid
---
config:
  layout: dagre
  flowchart:
    wrappingWidth: 200
---
flowchart LR
    web["`- Any booru or gallery supported by gallery-dl
- Direct image URL`"]
    ptr["`Hydrus
Public Tag Repository`"]
    sender["`**monsender**
browser extension`"]
    loader(["`**monloader**
downloader`"])
    booru["`**monbooru**
Your self-hosted booru`"]
    worker["`**monworker**
Machine Learning worker`"]

    web -->|browse| sender
    sender -->|send URL| loader
    web -->|paste URL| loader
    loader -->|push images, tags, source| booru

    booru -.->|lookup by hash| loader
    loader -.->|reverse lookup: md5 + similarity| web
    ptr <-.->|"`sync: sha256 tags + aliases + implications
contribute back`"| loader
    worker <-.->|handle auto-tagging| booru

    classDef hub  fill:#5c6bc0,stroke:#9fa8da,stroke-width:3px,color:#ffffff;
    classDef tool fill:#16161c,stroke:#5c6bc0,stroke-width:1.5px,color:#e2e2e8;
    classDef src  fill:#16161c,stroke:#8888a0,stroke-width:1px,color:#8888a0;

    class loader hub;
    class sender,booru,worker tool;
    class web,ptr src;
```

- **[monbooru](https://github.com/monbooru/monbooru)**: self-hosted booru; organizes, tags, and serves your collection.
- **monloader**: this application; fetches files and per-post metadata (via gallery-dl) and pushes them into a monbooru gallery over the REST API; also answers monbooru's reverse lookups (boorus, IQDB/SauceNAO, Hydrus PTR) and source refetches.
- **[monsender](https://github.com/monbooru/monsender)**: browser extension; sends the URL of the page you're browsing to monloader.
- **[monworker](https://github.com/monbooru/monworker)**: Machine Learning worker; runs the auto-tagging models for monbooru and the models its plugins ask for, on the same machine or on another one.
- **[monbooru registry](https://github.com/monbooru/registry)**: plugins, themes, taggers, rule sets, site profiles and apps shared by the community.

## Install

monloader runs on Linux (x86_64, arm64) and Windows (x86_64), and needs a running monbooru. Once started, it's at `http://localhost:8456`.

### Docker

monbooru's [`docker-compose.yml`](https://github.com/monbooru/monbooru/blob/main/docker/docker-compose.yml) already includes monloader:

```bash
docker compose up -d monloader
```

### Download

Download a build for your system from the [releases](https://github.com/monbooru/monloader/releases), unpack it, and run it.

- **lite** expects gallery-dl to be installed.
- **bundled** brings its own gallery-dl.

Beside the portable archives, Windows builds also ship as an installer, Linux bundled builds as an AppImage and as a Flatpak.

### Pair it with monbooru

1. In monloader's **Settings**, check the **API URL** under **Monbooru**. The default, `http://monbooru:8455`, is right when both run from monbooru's compose file.
2. Under **Pairing**, click **Connect to monbooru**, then approve the request in monbooru under **Settings > Plugins**.
3. Back in monloader, pick the **Default gallery** and save.

Then paste a URL into the add bar on the home page.

## Warning

> **Intended for trusted local network use.** Monloader is not designed to be exposed directly to the public internet. If you need remote access, use an appropriately secured private network.


## License

[AGPL-3.0](LICENSE).

## Acknowledgements

See [monbooru's acknowledgements](https://github.com/monbooru/monbooru#acknowledgements).
