# JustWatch plugin for HolyArrs

Adds a **Where to watch** section to movie and show pages in HolyArrs. It lists the services where the title can be streamed, rented or bought in your country, using [JustWatch](https://www.justwatch.com), and links each row to the title's JustWatch page.

## Settings

| Setting | Default | What it does |
|---|---|---|
| Country | `US` | Two-letter country code used for availability, such as `US`, `GB` or `SE`. |
| Show streaming | on | Shows subscription, free and ad-supported streaming options. |
| Show rent | on | Shows services where the title can be rented. |
| Show buy | on | Shows services where the title can be bought. |

No secrets or API keys are needed.

## Permissions and network access

- `pages.title-section` – adds the section to title pages.
- `library.read` – reads the title's name, year and kind so it can be matched on JustWatch.
- Hosts: `apis.justwatch.com` for lookups and `www.justwatch.com` for links.

The plugin has no folder access beyond its own data folder, which holds a small JSON cache.

## How it works and limitations

- JustWatch has no official public API, so the plugin uses its GraphQL endpoint at `apis.justwatch.com/graphql`. Availability and the endpoint itself can change without notice.
- Title sections only appear on titles in your Library. HolyArrs asks plugins for title-page sections only when a title has a Library record, so titles opened from Explore that are not in the Library show no section yet.
- Title sections have a 2-second budget. Results are cached for up to 12 hours in the plugin data folder; the first view of an uncached title may be skipped if JustWatch is slow. A stale cached result is shown while a refresh fails.
- Offers are grouped by provider, with the offer types and prices on the line below it.
- Each row links to the title's JustWatch page, not directly to a provider, because row links may only go to hosts the owner approved.
- Sections are text-only; HolyArrs does not currently render provider logos or custom tables in title sections.

## Build and test

Tools and tasks are configured in `mise.toml` (Go version pinned there):

```sh
mise install
mise run check   # gofmt check, go vet and go test
mise run build   # linux-amd64, linux-arm64 and linux-armv7 into build/
mise run run     # run locally with /tmp/plugin-data
```

Or run Go directly:

```sh
go vet ./...
go test ./...
mkdir -p /tmp/plugin-data
HOLYARRS_PLUGIN_DATA=/tmp/plugin-data go run .
```

Build all supported CPU types by hand:

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -mod=readonly -o build/amd64/plugin .
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -mod=readonly -o build/arm64/plugin .
CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 go build -trimpath -mod=readonly -o build/armv7/plugin .
```

## Trying it in HolyArrs developer mode

Build for your server's CPU type, then copy `holyarrs-plugin.json` and the `plugin` binary into `<config folder>/plugins/_dev/justwatch/`, turn on developer mode on the Plugins page, and install it from the folder.

## Licence

MIT — see [LICENSE](LICENSE).
