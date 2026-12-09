# go-myip

A small "what is my IP address" service. It shows your public IP address, user
agent, and optionally the location and network (ASN) of the address, using
MaxMind GeoLite2. A lookup page finds the location of up to 100 addresses at
once.

**Try it at <https://ip.suspiciousbytes.com>**, a
[suspiciousbytes.com](https://suspiciousbytes.com) project.

Built with Go's standard library and [Pico CSS](https://picocss.com/). The
templates and stylesheets are built into the binary, so nothing is loaded from
a CDN.

## Endpoints

| Method | Path       | Description |
|--------|------------|-------------|
| GET    | `/`        | Your IP address. The format depends on the `Accept` header, see below. |
| GET    | `/json`    | Your IP address and details as JSON. |
| GET    | `/lookup`  | Page to look up the location of up to 100 IP addresses. |
| GET    | `/healthz` | Health check, returns `ok`. `/health` works too. |

### Command line

Command line tools that don't ask for a format get just the address:

```console
$ curl https://ip.suspiciousbytes.com
81.2.69.160
```

JSON, with `/json` or `Accept: application/json`:

```console
$ curl https://ip.suspiciousbytes.com/json
{
  "ip": "81.2.69.160",
  "ip_public": true,
  "user_agent": "curl/8.12.1",
  "city": "London",
  "country": "United Kingdom",
  "country_code": "GB",
  "continent": "Europe",
  "continent_code": "EU",
  "asn": 20712,
  "organization": "Andrews & Arnold Ltd"
}
```

Fields without data are left out. For a private or reserved address, `note`
explains why there is no location.

Plain text with all details:

```console
$ curl -H "Accept: text/plain" https://ip.suspiciousbytes.com
IP: 81.2.69.160
User-Agent: curl/8.12.1
City: London
...
```

PowerShell:

```powershell
Invoke-RestMethod https://ip.suspiciousbytes.com/json
```

Browsers get the HTML page.

## Running with Docker

```bash
cp .env.example .env   # adjust as needed
docker compose up -d
```

The Compose file only listens on `127.0.0.1:8080`, for a reverse proxy on the
same machine. The image has a `HEALTHCHECK` that calls `/healthz`.

The GeoLite2 databases are stored in the `geoip-data` volume. After a restart
the site uses the stored copy right away, while new ones download in the
background.

## Running from source

Requires Go 1.26 or newer.

```bash
cp .env.example .env
go run .
```

Then open <http://localhost:8080>.

## Configuration

Settings are read from environment variables, or from a `.env` file in the
working directory.

| Variable | Default | Description |
|----------|---------|-------------|
| `SITE_TITLE` | `What is my IP?` | Title in the page header and tab. |
| `SITE_URL` | (empty) | Public address, like `https://ip.suspiciousbytes.com`. Used for the canonical link and the examples. Without it, the examples use the address in the request. |
| `PORT` | `8080` | Port the server listens on. |
| `TRUST_PROXY` | `false` | Set to `true` behind a reverse proxy. The visitor's address then comes from the last entry in `X-Forwarded-For` (or `X-Real-IP`). |
| `TRUST_CLOUDFLARE` | `false` | Set to `true` when the server is only reachable through Cloudflare, to use `CF-Connecting-IP`. |
| `TINYLYTICS_SITE` | (empty) | [Tinylytics](https://tinylytics.app) site ID. Adds the script and allows `tinylytics.app` in the Content-Security-Policy. The old name `TINYLYTICS` still works. |
| `GEOIP_ENABLED` | `false` | Download and use the MaxMind GeoLite2 City and ASN databases. |
| `MAXMIND_ACCOUNT_ID` | (empty) | MaxMind account ID. Required with GeoIP. |
| `MAXMIND_LICENSE_KEY` | (empty) | MaxMind license key. Required with GeoIP. The old `MAXMIND_LICENSE_ID` still works, with the old download address. |
| `GEOIP_REFRESH_INTERVAL_HOURS` | `72` | How often to download new databases. |
| `GEOIP_DIR` | `geoip` | Where the databases are stored. |
| `RATE_LIMIT_PER_MINUTE` | `10` | Lookups per minute for each visitor on the lookup page. `0` turns the limit off. |
| `RATE_LIMIT_BURST` | `5` | Lookups a visitor can do at once before the limit applies. |
| `LOG_LEVEL` | `info` | Set to `debug` for more logging. |

Get a free MaxMind account and license key at
<https://www.maxmind.com/en/geolite2/signup>.

## Running behind a reverse proxy

Set `TRUST_PROXY=true`, or the site shows the proxy's address to everyone.
Only do this when the app can't be reached directly: anyone who can connect
to it directly can fake their address with `X-Forwarded-For`.

The app sends its own security headers, including a strict
Content-Security-Policy, so don't add a second CSP in the proxy. The proxy
should handle TLS, redirect HTTP to HTTPS, and pass `X-Forwarded-Proto` and
`X-Forwarded-For`.

## Releases

Every push to `main` runs the tests and publishes the `latest` image to the
GitHub Container Registry. Pushing a version tag also publishes a versioned
image:

```bash
git tag v1.0.0
git push origin v1.0.0
```

Dependabot keeps Go modules, the Docker base image and GitHub Actions up to
date.

## License

MIT
