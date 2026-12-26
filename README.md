# echoip
![Build Status](https://github.com/ccharon/echoip/workflows/ci/badge.svg)
[![Docker pulls](https://img.shields.io/docker/pulls/ccharon/echoip.svg?label=docker+pulls)](https://hub.docker.com/r/ccharon/echoip)
[![Docker stars](https://img.shields.io/docker/stars/ccharon/echoip.svg?label=docker+stars)](https://hub.docker.com/r/ccharon/echoip)

HTTP service that returns the caller's IP address, enriched with location and
ASN data from the MaxMind GeoLite2 databases. The response format follows the
`Accept` header and the user agent: plain text for CLI clients, JSON when
`Accept` weights `application/json` highest, an HTML page for browsers.

Source: [ccharon/echoip](https://github.com/ccharon/echoip), a fork of
[leafcloudhq/echoip](https://github.com/leafcloudhq/echoip), which is a fork of
[mpolden/echoip](https://github.com/mpolden/echoip).

Breaking changes between versions are listed in
[CHANGELOG.md](https://github.com/ccharon/echoip/blob/main/CHANGELOG.md).

![Screenshot](https://raw.githubusercontent.com/ccharon/echoip/main/screenshot.png)

## Run

The container downloads the GeoLite2 databases on first start and checks for
new ones once a day. They live in a mounted volume, which keeps them across
restarts and out of the image. This needs a MaxMind account, free after
registration at [maxmind.com](https://www.maxmind.com). Both the account ID and
a license key are required, because the download authenticates with them.

Put them in a `.env` file next to `docker-compose.yml`:

```
MAXMIND_ACCOUNT_ID=your-account-id
GEOIP_LICENSE_KEY=your-key
```

```bash
docker compose up -d
```

The first start downloads the databases, about 60 MB unpacked, before the
server accepts requests. The server also runs without a database. It answers
`/`, `/ip` and `/json` without geo data, and the field endpoints answer `503`
until their database is loaded.

```yaml
services:
  echoip:
    # Pinned to a minor, so a pull cannot cross a major version.
    image: ccharon/echoip:2.1
    ports:
      - "127.0.0.1:8082:8080"
    environment:
      MAXMIND_ACCOUNT_ID: ${MAXMIND_ACCOUNT_ID:?set MAXMIND_ACCOUNT_ID in .env}
      GEOIP_LICENSE_KEY: ${GEOIP_LICENSE_KEY:?set GEOIP_LICENSE_KEY in .env}
    deploy:
      resources:
        limits:
          cpus: "0.10"
          memory: 256M
        reservations:
          cpus: "0.05"
          memory: 128M
    container_name: echoip
    restart: unless-stopped
    # The default never rotates.
    logging:
      driver: json-file
      options:
        max-size: "10m"
        max-file: "3"
    read_only: true
    cap_drop:
      - ALL
    security_opt:
      - no-new-privileges:true
    volumes:
      - geodata:/opt/echoip/data
    networks:
      - internal

volumes:
  geodata: {}

networks:
  internal: {}
```

The service speaks plain HTTP and belongs behind a proxy that terminates TLS,
sets the trusted header and limits the request rate. A working configuration is
in [nginx.conf](https://raw.githubusercontent.com/ccharon/echoip/main/nginx.conf).

## Tags

| Tag | Image |
| --- | --- |
| `2.1.1` | one release, never moves |
| `2.1` | the newest `2.1.x` |
| `latest` | the newest build of `main` |
| `sha-<commit>` | the build of one commit |

Images are built for `linux/amd64` and `linux/arm64`.

## Endpoints

| Path | Answer |
| --- | --- |
| `/` | the address for a CLI client, the browser page otherwise |
| `/ip` | the address |
| `/json` | every field, also served on `/` for `Accept: application/json` |
| `/country`, `/country-iso` | country name, ISO code |
| `/city`, `/coordinates` | city, latitude and longitude |
| `/asn`, `/asn-org` | AS number, AS organization |
| `/health` | `{"status":"OK"}` |

```
$ curl https://echoip.example.com/country
Elbonia
```

```
$ curl https://echoip.example.com/json
{
  "ip": "203.0.113.9",
  "country": "Elbonia",
  "country_iso": "EB",
  "city": "Bornyasherk",
  "asn": "AS59795",
  "asn_org": "Hosting4Real"
}
```

`?ip=` answers for another address, which has to be a public one. Pass `-4` or
`-6` to the client to pick the address family.

A path that exists answers other methods with `405` and `OPTIONS` with `204`,
both with an `Allow` header.

## Errors

A failure comes in the format of a success on the same request. `/json` and
`/health` answer with problem details after RFC 9457. `/ip` and the field
endpoints answer with one line of text. `/` and unknown paths answer with JSON
when `Accept` prefers it, with text for a CLI client or `text/plain`, and with
the error page otherwise.

```
$ curl "https://echoip.example.com/country?ip=10.0.0.5"
error: 10.0.0.5 is not a public address and is not looked up.
```

```
$ curl "https://echoip.example.com/json?ip=10.0.0.5"
{
  "type": "https://github.com/ccharon/echoip#not-public-address",
  "title": "Address is not public",
  "status": 400,
  "detail": "10.0.0.5 is not a public address and is not looked up."
}
```

`type` names the kind of failure and links to its entry below. `title` is fixed
per type, `detail` describes the case at hand.

### invalid-address

`400`. The address in `?ip=` or in a trusted header is not an IP address.

### not-public-address

`400`. The address is private, reserved or loopback, and is not looked up.

### not-found

`404`. No endpoint answers at the path. The field endpoints of a database that
is not configured with `-c` or `-a` are absent as well.

### method-not-allowed

`405`. The path exists for other methods, which `Allow` names.

### database-unavailable

`503`. The database the endpoint needs is configured and not loaded yet.
`Retry-After` names the seconds until the updater tries again. It is left
out with `-u 0`, where no updater runs, and while a check is running.

### internal

`500`. The request could not be completed. The cause is in the log only.

## Configure

| Name | Type | Default | Effect |
| --- | --- | --- | --- |
| `MAXMIND_ACCOUNT_ID` | environment | none | MaxMind account ID. Required when a database is configured and `-u` is not `0`, otherwise the server exits on start. |
| `GEOIP_LICENSE_KEY` | environment | none | MaxMind license key. Required alongside the account ID. |
| `-a` | string | none | Path to the GeoIP ASN database |
| `-c` | string | none | Path to the GeoIP city database |
| `-u` | int | `24` | Hours between checks for new databases. `0` disables checking, and then no credentials are needed. |
| `-l` | string | `:8080` | Listening address. An empty host, `0.0.0.0` and `[::]` all listen on every interface, IPv4 and IPv6. `127.0.0.1:8080` is loopback only. To keep the service off IPv6, name an IPv4 address of the host or use a firewall. |
| `-H` | string, repeatable | none | Header to trust for the remote IP, e.g. `X-Real-IP` |
| `-T` | string, repeatable | any peer | Networks whose requests may set the headers from `-H`, e.g. `10.0.0.0/8` or a single address |
| `-r` | bool | `false` | Perform reverse hostname lookups |
| `-C` | int | `0` | Number of responses to cache. The entry read longest ago is dropped when it is full. `0` disables caching. Its size and evictions go to the log once an hour. |

`-V` prints the version and exits. The image sets `-c`, `-a`, `-r`, `-C 1000`
and `-H X-Real-IP` in its `ENTRYPOINT`, so the table describes the binary.

`-c` and `-a` also tell the updater where to write. The credentials are read
from the environment, because flags are visible in the process list. They are
sent as HTTP basic auth, so no URL carries them.

`-u` counts whole hours. MaxMind rebuilds GeoLite2 twice a week and limits
downloads per day, so an interval below `24` rarely brings new data.

`-u 0` leaves the database files to whoever put them there, such as a volume
filled from outside. Two rules apply then:

- Replace a file by moving the new one over it, within the same file system.
  The service maps the files into memory, so writing into one that is in use,
  as `cp` does, can end the process.
- Send `SIGHUP` afterwards, for example `docker kill -s HUP echoip`. The
  service loads the files again, also one that was missing at the start. A file
  that does not open leaves the loaded database in use.

```bash
cp new.mmdb data/GeoLite2-City.mmdb.new
mv data/GeoLite2-City.mmdb.new data/GeoLite2-City.mmdb
docker kill -s HUP echoip
```

Beside each database the updater keeps a `.last-modified` file with the date
MaxMind gave it, which the next check sends back. Without it the next check
downloads the database again.

`-T` takes CIDR notation or a single address. A network with host bits set is
refused, so `-T 10.1.2.3/8` exits and names `10.0.0.0/8`.
The zone of a link-local address is ignored, so it matches on every interface.

`X-Forwarded-For` lists one address per hop, each proxy appending on the
right. With `-T` it is read from the right, across all its header lines, and
the first entry outside `-T` is the client. An entry that is not an address is
refused with `400`. When every entry is inside `-T` the header counts as
absent. Without `-T` the first entry is taken. Other headers are read as one
address.

## Security

The service answers unauthenticated requests from anyone.

| Measure | Effect |
| --- | --- |
| A caller cannot aim the service at an address | It answers from the GeoIP databases and connects to nothing a caller names. With `-r` it asks its own resolver for the hostname, and the updater only reaches MaxMind. |
| Only public addresses are looked up | An address from `?ip=` or from a trusted header is refused with `400` unless it is globally reachable. The address the connection came from is always answered for. |
| Security headers on every answer of the service | `Content-Security-Policy`, `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, `X-Frame-Options: DENY`, `Cache-Control: no-store`. A request that Go's HTTP server refuses itself, such as one with oversized headers (`431`) or without `Host` (`400`), gets a bare answer. |
| Content Security Policy by hash | Inline script and style are allowed by their SHA-256 hash. |
| Database downloads are verified | Each archive is checked against the SHA-256 checksum MaxMind publishes for it. |
| Requests are bounded | Headers are refused at 12 KiB, and an error quotes at most 128 bytes of what the caller sent. |
| The map waits for a click | The page contacts no third party by itself. OpenStreetMap sees the visitor's address and the location only after "Load map". |
| Reverse lookups are bounded | With `-r`, at most 64 run at once, each for at most two seconds. A request over that is answered without the hostname, which is not cached. |
| The container runs as an unprivileged user | UID 65532, with a read-only root filesystem, no capabilities and `no-new-privileges`. |
| The credentials never reach a log | They are read from the environment and sent in an `Authorization` header, and errors are stripped of the request URL. |
| Refused requests are logged | Every 4xx and 5xx of the service, though not those of Go's HTTP server itself, is written as a `key=value` line with the peer address, the address a trusted proxy reported, the method, the target and the reason. Values are quoted where needed and cut at 128 bytes. |

Without `-T`, set `-H` only for headers the proxy overwrites, otherwise a
caller picks the address they are shown data for. With `-T`, only peers in
those networks are believed, and `-H X-Forwarded-For` is also safe behind a
proxy that appends to the header, as long as every proxy in the chain is listed
in `-T`. A proxy missing from `-T` is reported as the client.

The service has no debug or admin endpoints. The cache statistics go to the
log.

## Limitations

- The refresh runs in process. A container that is restarted more often than
  the refresh interval downloads the databases again whenever the volume is
  empty.
- A failed check is logged and retried twice, 30 minutes apart. After that
  the next check follows the refresh interval. The databases on disk
  stay in use.
- A database that is damaged after it was written and keeps its size is not
  downloaded again, because the conditional request still answers `304`. Every
  failed lookup is logged, so delete the file to force a download. A file that
  does not open is downloaded again on the next start with `-u` above
  `0`.
- `SIGTERM` and `SIGINT` stop the listener and give running requests up to 10
  seconds to finish.
- The image carries the CA bundle of the build stage. A root that expires or a
  certificate chain that changes after the build breaks the MaxMind download
  until the image is rebuilt.

## Development

```bash
make lint test
make vulncheck
make run              # needs MAXMIND_ACCOUNT_ID and GEOIP_LICENSE_KEY
make docker-build docker-test   # same credentials, starts the image and asks /health
```

## Release

```bash
git tag -a v2.1.1 -m "v2.1.1"
git push origin v2.1.1
```

CI builds the image for the tag and publishes it as `2.1.1`, `2.1` and
`sha-<commit>`. Only a push to `main` publishes `latest` and copies this README
to the Docker Hub overview. Tag the commit on `main`, because that is what the
image is built from.

## License

BSD 3-Clause, see [LICENSE](https://raw.githubusercontent.com/ccharon/echoip/main/LICENSE). Copyright is held by Martin Polden for the
original work and by Christian Charon for the changes in this fork.

This product includes GeoLite2 data created by MaxMind, available from
[maxmind.com](https://www.maxmind.com). The databases are subject to the
[GeoLite2 End User License Agreement](https://www.maxmind.com/en/geolite2/eula)
and are not distributed with this repository or its image.
