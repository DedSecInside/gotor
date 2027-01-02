# GoTor HTTP API

The API is versioned under `/api/v1`. Requests and responses use JSON.

## Desktop authentication

The launcher generates a fresh random token for each bundled service process
and passes it in the child environment as `GOTOR_API_TOKEN`. Startup requires
a token. Send `Authorization: Bearer <token>` on every `/api/v1` request.
The readiness event contains the service URL. Both probes below are public.

## Health

`GET /_healthz` reports that the process is alive.

`GET /_readyz` reports that the HTTP service is ready to accept jobs.

## Inspect Tor configuration

`GET /api/v1/tor/status?host=127.0.0.1&port=9050`

GoTor checks the endpoint set by the operator's `-socks5-host` and
`-socks5-port` flags (default `127.0.0.1:9050`). Omit query parameters to use
that endpoint. Explicit host or port values must match. The diagnostic
checks whether the endpoint accepts TCP connections and
searches standard platform-specific `torrc` locations. `TORRC_PATH` takes
precedence when set.

```json
{
  "configured": true,
  "reachable": true,
  "host": "127.0.0.1",
  "port": 9050,
  "configPath": "/home/user/.config/tor/torrc",
  "socksPorts": ["127.0.0.1:9050"],
  "controlPorts": ["9051"],
  "dataDirectory": "/home/user/.local/share/tor",
  "torBinary": "/usr/bin/tor",
  "portMatches": true,
  "searchedPaths": [
    "/etc/tor/torrc",
    "/home/user/.config/tor/torrc"
  ],
  "checkedAt": "2026-07-17T12:00:00Z"
}
```

`configured` and `reachable` are intentionally separate. A remotely managed
Tor proxy may be reachable without a local `torrc`; a local config may also be
present while the Tor process is stopped. `portMatches` is omitted when the
configuration uses `auto` or a Unix socket.

## Start a job

`POST /api/v1/jobs`

```json
{
  "url": "https://example.com",
  "depth": 1,
  "useTor": true,
  "socks5Host": "127.0.0.1",
  "socks5Port": 9050,
  "workers": 16,
  "queueSize": 2048,
  "requestsPerSecond": 5,
  "burst": 5,
  "perHostParallel": 2,
  "perHostDelayMs": 0,
  "maxResponseBytes": 5242880,
  "allowNonHtml": false,
  "randomizeHeaders": true,
  "ignoreRobots": false
}
```

Only `url`, `depth`, and `useTor` normally need to be supplied. Proxy and
crawler controls use safe defaults. A successful request returns `202
Accepted` and a job snapshot.

SOCKS settings on Tor jobs must match the service endpoint. Private crawling
requires both `-allow-private` at service startup and `"allowPrivate": true`
in the job. Direct connections validate DNS addresses locally. SOCKS connections
use proxy-side DNS for onion and clearnet names. The proxy must enforce its
own policy for resolved addresses.

Jobs follow each site's `robots.txt` unless `ignoreRobots` is `true`.
Each `robots.txt` request counts towards the rate limit.

### Service limits

Two jobs can be active. A third receives HTTP 429 until one finishes.
Each job has up to 16 workers, 2,048 queue entries, 16 concurrent requests per
host, 60 seconds of per-host delay, 100 requests per second and a burst of 100.
The seed URL limit is 8,192 bytes and the response body limit is 5 MiB.
A job admits at most 1,024 unique pages and runs for at most ten minutes.
The service retains up to 16 finished jobs for 15 minutes from completion,
evicting the oldest on overflow. A report exceeding its 8 MiB JSON budget
fails the job. A partial report is available if it fits. Expired or evicted
job IDs return HTTP 404.

## Inspect a job

`GET /api/v1/jobs/{id}`

Statuses are `queued`, `running`, `completed`, `failed`, and `cancelled`.
Completed and cancelled jobs include the available crawl report:

```json
{
  "id": "4e6a...",
  "status": "completed",
  "report": {
    "schemaVersion": 1,
    "engine": "gotor",
    "target": "https://example.com",
    "maxDepth": 1,
    "usesTor": false,
    "startedAt": "2026-07-17T12:00:00Z",
    "durationMs": 245,
    "pages": [
      {
        "depth": 0,
        "links": ["https://www.iana.org/help/example-domains"],
        "metadata": {
          "url": "https://example.com",
          "title": "Example Domain",
          "status": 200,
          "contentType": "text/html"
        }
      }
    ],
    "errors": []
  }
}
```

Each page includes its `parentUrl`, crawl depth, discovered links, metadata,
email addresses, phone numbers, and the addresses of wallet payment links
(`cryptoAddresses`, keyed by scheme: `bitcoin`, `litecoin`, `monero`,
`ethereum`, `nano`) when available. Wallet addresses are taken from page links
and are not verified: no checksum or per-currency format is checked, so a listed
value may not be a real address. Skipped binary or oversized content includes
`skippedReason`. Fetch failures appear in `report.errors`.

Pages ruled out by `robots.txt` have status `0` and one of these reasons:
`disallowed by robots.txt`, or `robots.txt is unavailable` when the site answers
with a 5xx status. The reason starts with `redirect target: ` when the page
redirected to such a URL.

## Cancel a job

`POST /api/v1/jobs/{id}/cancel`

Cancellation propagates to in-flight HTTP requests. The terminal job snapshot
retains any pages collected before cancellation.

## Error responses

Errors use the following shape:

```json
{"error":"depth must be between 0 and 10"}
```

Invalid input returns `400`. Missing or invalid credentials return `401`. Unknown job IDs return `404`. Active job saturation returns `429`.

> **Note:** `cryptoAddresses` values are copied verbatim from the onion service descriptor and are not verified. GoTor does not check that an address belongs to the service operator or that it is well-formed, so do not send funds to an address from this field without confirming it through a trusted channel.
