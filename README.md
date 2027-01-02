# GoTor

GoTor is a concurrent web crawler with first-class Tor SOCKS5 support. It can
run as a human-friendly CLI, emit a versioned JSON crawl report, or expose a
local job-control HTTP API for applications such as TorBot App.

## Requirements

- Go 1.26 or newer
- A Tor SOCKS5 proxy on `127.0.0.1:9050` by default (optional)

## Quick start

```bash
go build -o bin/gotor ./cmd/main

# Crawl through Tor
./bin/gotor -url https://example.com -depth 1

# Crawl directly and emit the integration-safe JSON schema
./bin/gotor \
  -url https://example.com \
  -depth 1 \
  -disable-socks5 \
  -f json
```

Depth is inclusive: the root is depth `0`, so `-depth 1` fetches the root and
its direct links.

## HTTP API

Start the service:

```bash
export GOTOR_API_TOKEN="$(openssl rand -hex 32)"
./bin/gotor -s -server-host 127.0.0.1 -server-port 8081
```

Start and inspect a crawl job:

```bash
curl -sS -H "Authorization: Bearer $GOTOR_API_TOKEN" \
  -H 'content-type: application/json' \
  -d '{
    "url": "https://example.com",
    "depth": 1,
    "useTor": false,
    "randomizeHeaders": true
  }' \
  http://127.0.0.1:8081/api/v1/jobs

curl -sS -H "Authorization: Bearer $GOTOR_API_TOKEN" http://127.0.0.1:8081/api/v1/jobs/JOB_ID
curl -sS -H "Authorization: Bearer $GOTOR_API_TOKEN" -X POST http://127.0.0.1:8081/api/v1/jobs/JOB_ID/cancel
```

Health and readiness probes are available at `/_healthz` and `/_readyz`.
Tor configuration and proxy readiness are available at:

```bash
curl -sS -H "Authorization: Bearer $GOTOR_API_TOKEN" 'http://127.0.0.1:8081/api/v1/tor/status?host=127.0.0.1&port=9050'
```

The diagnostic reports whether the selected SOCKS endpoint is reachable, the
detected `torrc` path, configured SOCKS and control ports, Tor data directory,
and Tor executable. Set `TORRC_PATH` when Tor uses a non-standard
configuration location.

See [docs/API.md](docs/API.md) for the full request and response contract.

## Destination policy

GoTor accepts public HTTP(S) destinations by default. It checks seeds, discovered
destinations and each redirect. Direct connections validate every DNS answer and
connect to a validated IP. Onion names require SOCKS5. In SOCKS mode the proxy
resolves hostnames, so its operator must enforce the public-address policy on
clearnet DNS answers.

**Private lab crawling** requires `-allow-private`. In service mode each lab
job must also send `"allowPrivate": true`.

## Crawl controls

```text
-url URL                  Root URL to crawl
-depth N                  Maximum depth, 0-10 (default 1)
-workers N                Global worker count (default 16)
-queue N                  Frontier capacity (default 2048)
-rps N                    Global requests per second (default 5)
-burst N                  Global limiter burst (default 5)
-per-host-parallel N      Concurrent requests to one host (default 2)
-per-host-delay MS        Delay between requests to one host
-max-response-bytes N     Largest response parsed in memory (default 5 MiB)
-randomize-headers        Rotate browser user-agent headers
-ignore-robots            Crawl pages that robots.txt disallows
-sitemaps                 Also crawl pages listed in the site's sitemaps
-allow-private            Permit private-network crawling for a trusted lab
-allow-non-html           Attempt to parse non-HTML responses
-socks5-host HOST         Tor SOCKS5 host (default 127.0.0.1)
-socks5-port PORT         Tor SOCKS5 port (default 9050)
-disable-socks5           Use a direct connection
-f list|tree|json         CLI output format
-log-format text|json     Structured log format
-log-level LEVEL          debug, info, warn, or error
```

GoTor skips oversized and non-HTML bodies by default but records those pages
and the skip reason in the report. Per-page failures are also returned without
discarding successful results.

## robots.txt

GoTor follows each site's `robots.txt` by default, for clearnet and onion sites
alike. It obeys the rules for `gotor`, or for `*` when there are none, even with
`-randomize-headers`. Redirects are checked too.

- Disallowed pages are not fetched. They appear in the report with status `0`
  and a skip reason.
- A missing `robots.txt` (any 4xx status) allows the whole site. A server error
  (5xx) skips the site, as RFC 9309 requires.
- `Crawl-delay` is not applied. Use `-per-host-delay` instead.

Use `-ignore-robots`, or `"ignoreRobots": true` in an API job, when you are
authorized to crawl a site regardless.

## Sitemaps

With `-sitemaps`, or `"useSitemaps": true` in an API job, GoTor also starts from
the pages in the root site's sitemaps. It reads the sitemaps named in
`robots.txt`, or `/sitemap.xml` when there are none. Sitemap indexes and gzip
files are supported.

- Listed pages have depth `0`, like the root, so `-depth 0` fetches only the root
  and these pages.
- Only pages on the root's host are added, with or without `www.`.
- Sitemaps can fill up to half of `-queue`, which leaves room for links. API jobs
  add at most 512 pages.
- GoTor reads up to 50 sitemap files in one minute, each up to
  `-max-response-bytes`. Problems with a sitemap named by the site are listed in
  the report's errors.

## Container

The image is a multi-stage, non-root distroless build:

```bash
docker build -t gotor .
export GOTOR_API_TOKEN="$(openssl rand -hex 32)"
docker run --rm -e GOTOR_API_TOKEN -p 127.0.0.1:8081:8081 gotor
```

Each release tag also publishes a `linux/amd64` image to
`ghcr.io/dedsecinside/gotor`, tagged with the version and `latest`.

If the container needs a Tor proxy, attach it to the relevant network and pass
`-socks5-host` when overriding the image command.

## Development

```bash
go fmt ./...
go vet ./...
go test -race ./...
golangci-lint run
go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...
scripts/smoke-image.sh gotor   # after docker build -t gotor .
```

CI runs the same checks. Linting uses golangci-lint v2.16.0.

GoTor is licensed under the GNU General Public License. See [LICENSE](LICENSE).
