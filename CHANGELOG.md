# Changelog

## 2.1.1 - 2026-12-26

### Added

- `SIGHUP` loads the database files again, so files replaced from outside with `-u 0` need no restart. The README says how to replace them: overwriting a file in place can end the process.

### Changed

- The map on the page is loaded on request. OpenStreetMap used to see every visitor's address and location without being asked for.
- The updater sends back the date MaxMind gave a database rather than the time of its last check, and keeps that date in a `.last-modified` file beside the database. A build dated before a check and published after it was skipped until the next one. The first check after the upgrade downloads both databases once.
- The addresses in `2001::/23` that IANA does not list as globally reachable, such as `2001:10::/28`, are no longer public.
- The curl command on the page names the scheme, so it works on an HTTPS port other than 443 and does not start with plain HTTP.
- The Content Security Policy no longer allows connections or images from the service itself, which the page does not use.
- A version tag no longer moves the `latest` image, only `main` does. An image from `main` reports the last version and its commit instead of `latest`.
- `docker-compose.yml` limits the container log to three files of 10 MB.
- `nginx.conf` counts IPv6 callers per `/64` and limits `/health`.
- 6to4 and Teredo addresses are judged by the IPv4 address they carry, like NAT64 ones, so `2002:a00:1::1` is no longer public. `192.88.99.0/24`, the deprecated 6to4 relay prefix, is not public either.
- maxminddb-golang is updated to 2.10.0.
- The page title separates the host name with a plain hyphen.

### Fixed

- The page for an address from `?ip=` no longer calls it "Your IP address", and its preview no longer shows that address after the field was emptied.
- The preview of `/json` leaves out the user agent, which is the browser's and not the one curl sends. An IPv6 address in another spelling is recognised as the one the page shows.
- Enter in the address field opens the request. When the browser refuses the clipboard, the command is selected, so Ctrl+C copies it.
- A long hostname no longer widens the page on a narrow screen, and the border of the address field has enough contrast.
- `Accept` is read across all its header lines.
- A shutdown during a database check is no longer logged as an error.
- `-T` matches a link-local proxy. Its address carries a zone, such as `fe80::1%eth0`, and its headers were ignored without a message.
- The curl command on the page is quoted, so zsh no longer refuses one with `?ip=`.
- A database that fails to download no longer keeps the other one from being fetched. A failing ASN download used to leave the city database out as well.
- A new database is loaded even when syncing its directory to disk fails. It used to wait unloaded until the next rebuild or a restart, because MaxMind answers the next check with `304`.

## 2.1.0 - 2026-12-18

### Breaking

- `-P` and everything it switched on: the pprof handlers below `/debug/pprof/`, `GET /debug/cache/` and `POST /debug/cache/resize`. They were unauthenticated, `/debug/pprof/heap` handed out memory that holds the MaxMind credentials, and the resize endpoint let anyone switch the cache off or lift its limit until the memory ran out. Every path the service serves is now meant for the public. The `invalid-capacity` problem type is gone with the endpoint. A command line that still passes `-P` is refused at start, the image never set it.
- A negative `-C` is refused at start, like a negative `-u`. It used to switch the cache off without a word, which `-C 0` does.
- `make geoip-download` is gone. The service downloads and refreshes the databases itself.

### Added

- With `-C`, the cache writes its size, capacity and the evictions since the last line to the log once an hour, instead of serving them on `/debug/cache/`.

### Changed

- `-T` without `-H` is reported at start, since it has no effect.
- A second SIGINT or SIGTERM ends the process while it waits for running requests. A signal during the first download ends the start instead of opening the listener.
- What `net/http` reports itself, such as a failed accept, goes to the log in the same `key=value` format.
- `make run` listens on loopback only, since it trusts `X-Real-IP` from any peer.
- The page shows the address on one line, an IPv6 address in a smaller font. The details table no longer repeats it.
- The packages live under `internal/`. They were never meant to be imported by other modules.
- The image is about a third smaller. The binary is built without its symbol table and debug data, stack traces still name functions and lines.
- The image is built without the HTTP/2 code of `net/http`. The server only spoke HTTP/1.1 without TLS anyway, so only the MaxMind download now uses HTTP/1.1 instead of HTTP/2.
- The GeoIP databases are read with maxminddb-golang directly, which geoip2-golang only wrapped. Only the fields the service answers with are decoded. A database of the wrong type, such as the ASN file given to `-c`, is refused when it is opened and reported at start, and with `-u` downloaded again over the wrong file. Every lookup in it used to fail.

### Fixed

- A query with an `ip` pair that `net/url` cannot read, such as `?ip=8.8.8.8;x`, `?x=1;ip=8.8.8.8` or a broken `%` escape, is refused with `400`. The pair was dropped, so the caller got their own address.
- `-u` out of range and leftover arguments are refused with the reason above the usage. Only the usage was printed.
- A reverse lookup that failed, such as a resolver timeout, is no longer cached as an address without a name. Only an answer that the name does not exist is.
- IPv6 addresses outside `2000::/3`, such as the deprecated site-local `fec0::/10` and the IPv4-compatible `::/96`, are no longer public. A NAT64 address in `64:ff9b::/96` is judged by the IPv4 address it carries.
- On a narrow screen the page no longer runs past its right edge, and the error page wraps a long value instead of letting it run out of its card.
- A reload that failed after a download is tried again on the next check. MaxMind answers that one with `304`, so the new file used to wait unloaded until the next rebuild or a restart.

## 2.0.7 - 2026-12-15

### Security

- Go 1.27.5 in `go.mod` and the Dockerfile. 1.27.4 carried GO-2026-7052 in the HTTP/2 code, GO-2026-7051, GO-2026-7049 and GO-2026-7037 in `net/http`, GO-2026-7039 in `mime/multipart` and GO-2026-7038 in `encoding/json`, all reachable from this code.
- `make geoip-download` hands the credentials to curl on stdin, so they no longer show in the process list. `.env`, where the README puts them, is ignored by git and left out of the Docker build context.
- `make vulncheck` runs a pinned govulncheck.

### Fixed

- A response looked up while the databases were reloaded is no longer cached after the reload, where it kept the old data until it was evicted.
- An error that quotes a long value cuts it at a character boundary, so a text answer stays valid UTF-8. The README counts the limit in bytes.
- `-u` above 2562047 hours is refused. It overflowed and turned the updater off without a message.
- `make geoip-download` no longer gives up after 30 seconds. It aborts a transfer that stalls for a minute.
- `make docker-test` and `make docker-run` run the container as the calling user, so with rootful Docker the updater can write to `./data`.
- The README no longer says `-l 0.0.0.0:8080` is IPv4 only. Go listens on IPv6 as well there. It also says that a database file that no longer opens is downloaded again on the next start. `SECURITY.md` says what `latest` is built from.

## 2.0.6 - 2026-11-15

### Security

- Go 1.27.4 in `go.mod` and the Dockerfile. 1.27.1 carried GO-2026-6809 in `crypto/x509`, GO-2026-6617 in the HTTP/2 server and GO-2026-6859 in the HTTP/1 server, all reachable from this code.
- With `-T`, `X-Forwarded-For` is read from the right: the first entry outside `-T` is the client, so a client can no longer pick its address by sending the header through a proxy that appends. List every proxy of the chain in `-T`, one that is missing is reported as the client. An entry that is no address is refused with `400`. Without `-T` the first entry is still taken.
- Reverse lookups are capped at 64 in flight. A request over the cap is answered without the hostname instead of waiting, and that answer is not cached.
- CI checks for known vulnerabilities every week, not only on a push. Its jobs get read-only permissions, timeouts and no persisted checkout credentials. A scheduled run never pushes the image.
- `make docker-login` reads the password from stdin.
- `SECURITY.md` says how to report a vulnerability.

### Fixed

- A database file that is there and does not open is downloaded again at start, without `If-Modified-Since`. It used to stay broken for as long as MaxMind answered `304`. With `-u 0` it is left alone.
- The downloaded database and its directory are synced around the rename, so a crash cannot leave an empty file with a fresh modification time.
- The cache is cleared after every reload, also when a database is still missing. Answers from before a partial reload used to stay.
- `make docker-test` fails when the service does not answer on `/health`. It waits for the start and always stops the container. It used to pass whatever the service did.

### Changed

- The server listens right away when every database opens and checks stale ones in the background. It used to wait for the download. A missing or broken database is still downloaded before listening.
- A download removes the temporary files an interrupted one left behind. An archive over 513 MiB is refused.
- `maxmind.Updater` gains `Invalidate`. `Run` checks stale databases at once unless the last `Update` failed.
- CI tests with the race detector, `make test-race` runs the same. Superseded pull request runs are cancelled.
- The image build uses `-trimpath` and caches the module download. geoip2-golang 2.5.0, docker/login-action 4.8.0.

## 2.0.5 - 2026-09-23

### Changed

- The field endpoints skip the reverse lookup, which they never report. With `-r` their answers stay out of the cache, so the next `/json` or page still gets the hostname.
- `Retry-After` on the `503` from a field endpoint names the seconds until the updater's next attempt. It used to name a fixed 15 minutes. With `-u 0` and while a check is running, the header is left out.
- A failed database check is retried twice, 30 minutes apart, and then waits for the refresh interval. It used to be retried every 15 minutes until it succeeded.
- `geo.Database` and `server.GeoReader` name `HasCity` and `HasASN` `CityLoaded` and `ASNLoaded`. `server.Config.NextCheck` feeds `Retry-After`. `maxmind.Updater` gains `NextCheck` and `Scheduled`, holds an atomic value and is passed by pointer.

## 2.0.4 - 2026-09-23

### Breaking

- The log is written by `log/slog` as `key=value` lines with a level. The `echoip: ` prefix and the source file are gone.
- A failure comes in the format a success on the same request would have come in: problem details after RFC 9457 from `/json`, one line of text starting with `error:` from `/ip` and the field endpoints, an error page for browsers. `type` names the kind of failure from a fixed list in the README. The `error` field is gone.
- The field endpoints answer `503` with `Retry-After` while their database is configured and not loaded. They used to answer `404`.
- `/` picks JSON, text or the page by the weights in `Accept`. `text/html, application/json;q=0.5` gets the page, it used to get JSON.
- `ip_decimal` is gone from the response and the page, and `iputil.ToDecimal` with it. An IPv6 address does not fit the number type most JSON parsers use.

### Added

- A path that exists answers other methods with `405` and `OPTIONS` with `204`, both with an `Allow` header. Both used to get `404`. The `405` comes in the format of the route.
- A panic in a handler answers `500` and logs the stack. After the handler has written, the connection is dropped.
- A refused request is logged with the address a trusted proxy reported, beside the peer address.

### Changed

- Every response carries `Cache-Control: no-store` and `Vary: Accept, User-Agent`.
- A weight in `Accept` counts only in the form RFC 9110 allows. An entry with any other weight is ignored.
- The text endpoints name `text/plain; charset=utf-8`, also for `HEAD`.
- `latitude` and `longitude` are left out only when the location is unknown. A coordinate of exactly 0 used to be left out as well.
- A reverse lookup stops when the client leaves, and its answer is not cached.
- The page offers buttons only for the field endpoints the server registered. While a database is not loaded, the preview says so.
- `/debug/cache/resize` refuses a body with anything besides the number, and a body longer than 32 bytes.
- An address that is refused as not public is named without its zone, so the text error stays one line. A value refused as no address is bounded after quoting.
- `server.GeoReader` replaces `geo.Reader`. `iputil.LookupAddr` and `server.Config.LookupAddr` take a context. The router, `AppError` and the cache methods other than `Clear` are unexported.

## 2.0.3 - 2026-09-22

### Added

- The page footer names when MaxMind built each database.
- `/asn-org` answers with the AS organization.

### Changed

- CI pins every action to a commit.
- An address in `?ip=` or a trusted header may carry a port, which is dropped. It used to be answered with 400.
- The `http` package is `server`.
- A broken page template stops the server at startup, instead of serving a page whose script and style the browser refuses to run.

### Fixed

- `iputil.Public` classifies an IPv4-mapped address like the address it carries. Eight special-purpose ranges slipped through in the mapped form.
- A database that downloaded is put to use even when the other one failed in the same check. It used to wait on disk until a check brought both, up to 15 minutes.

### Documentation

- The default branch is `main`.
- The request header limit is stated as the 12 KiB a request is refused at. `net/http` reads 4 KiB beyond `MaxHeaderBytes` for its buffer.

## 2.0.2 - 2026-09-21

### Breaking

- Downloads use the current MaxMind endpoint, which authenticates with HTTP basic auth. `MAXMIND_ACCOUNT_ID` is required beside `GEOIP_LICENSE_KEY`.
- `-u` counts whole hours instead of taking a Go duration. `-u 24h` is now `-u 24`. MaxMind limits downloads per day, so nothing below an hour is useful.
- `metro_code` is gone from the response and the page. MaxMind deprecated the field.

### Changed

- The MaxMind credentials are required only when a database is configured and `-u` is not `0`.
- What a caller can send is bounded: 8 KiB of request headers, 32 bytes of body on `POST /debug/cache/resize`, 128 characters of any error message.
- The response cache evicts the entry that was read longest ago instead of the one inserted first, so a client that keeps asking stays cached. A read takes the write lock now.
- CI runs `setup-go` v7 and `metadata-action` v6.

### Fixed

- `/coordinates` answers with nothing when the address has no location, instead of `0.000000,0.000000`.
- A failed GeoIP lookup is logged. An address the database does not hold returns no error, so a failure means an unreadable file, and it passed without a trace.
- The browser page is rendered into a buffer before it is written, so a template failure cannot leave a truncated page that the 500 no longer reaches.
- `country_eu` follows the country of the address alone. A block registered in the EU and used elsewhere reported `true`.

### Documentation

- `nginx.conf` and `screenshot.png` are in the repository root. The nginx example is a file nginx can read, with its text in the comments.
- The README states that 2.0.1 and 2.0.2 carry breaking changes despite being minor releases.

## 2.0.1 - 2026-09-20

### Breaking

- `-t` is gone. The browser page is embedded in the binary, so the image no longer carries an `html/` directory and the templates moved to `http/html`.
- `-version` is `-V`, the spelling curl, ssh and grep use, which leaves `-v` free of a verbose reading.
- An address supplied through `?ip=` or a trusted header has to be globally reachable. Anything else is answered with 400. The peer address is unaffected, so a private caller is still answered for its own address.
- `-T` refuses a network with host bits set instead of masking it off, and refuses an IPv4-mapped prefix, which never matched an address the server had unmapped. `-T 10.1.2.3/8` now exits and names `10.0.0.0/8`.
- `country_eu` is reported only when a country was found. A `*bool` pointing at false is not dropped by `omitempty`, so it was the one geo field that showed up for an address the database does not know.

### Added

- Every refused or failed request is logged with the time, the peer address, the method, the target and the reason. The target and the reason are quoted and cut at 128 characters, so a newline in `?ip=` cannot forge a line. Successful requests stay out of the log, which the proxy records.

### Changed

- `HEAD` reaches the handlers registered for `GET`, so monitoring that uses it on `/health` no longer sees a 404.
- The MaxMind client refuses a redirect that changes the scheme of the first request. The license key is a query parameter, which a redirect carries to whoever answers.
- Building needs Go 1.27.1, the version the image is built with, so a local check evaluates the standard library that ships.

### Fixed

- The request line on the page keeps `?ip=` when the page was opened for another address. It was built from the input field alone, which starts empty.

### Documentation

- The README follows the structure it documents: what it is, how to run it, how to configure it, known limitations. The nginx configuration moved to `doc/nginx.md`, the endpoints are a table, and the explanations of how the refresh and the address check work are gone from it.

## 2.0.0 - 2026-09-19

Changes since the fork of [leafcloudhq/echoip](https://github.com/leafcloudhq/echoip).

### Breaking

- The port check is gone, with it the `/port` endpoints, the `-p` flag and the port field on the page. It was the only place where the service opened a connection to an address a caller supplied.
- `GEOIP_LICENSE_KEY` is required when `-c` or `-a` is set. The server exits on start without it.
- The module path is `github.com/ccharon/echoip`.
- The GeoLite2 databases are no longer part of the image. They are downloaded into a volume under `data/` on first start.
- The default refresh interval (`-u`) is 24 hours instead of two weeks.

### Added

- `-T` limits the headers from `-H` to peers inside the given networks. Without it, the headers are believed from any caller, as before.
- `-version` prints the version, which CI and the Makefile stamp in through `ldflags`.
- Reverse lookup (`-r`) and the response cache are enabled by default.
- Security headers and a CSP that allows inline script and style by SHA-256 hash, taken from the page rendered at startup.
- Downloads are verified against the SHA-256 checksum MaxMind publishes beside the archive.
- Tests for `cmd/echoip`, `maxmind`, `iputil/geo`, `http/request`, `http/security` and `http/server`.

### Changed

- Database updates use `If-Modified-Since`, so a check costs nothing while the edition is unchanged. Only a real download triggers a reload and clears the cache.
- The refresh is timed from the age of the databases, not from process start.
- A missing or damaged database no longer stops the server. `/country`, `/country-iso`, `/city` and `/coordinates` answer 404 until the file is in place, `/asn` likewise, and both start answering without a restart.
- `Reload` swaps the city and ASN databases separately, so one broken file keeps the other in use.
- The `Accept` header is parsed with `mime.ParseMediaType` instead of compared for equality, which fixes clients sending `application/json, text/plain, */*`.
- Addresses are carried as `netip.Addr`, which removes the cache's own hashing and the 4 versus 16 byte mismatch.
- The listener has read, write and idle timeouts and shuts down on `SIGTERM` or `SIGINT`, giving running requests 10 seconds.
- The reverse lookup runs against a two second deadline.
- `http.go` is split into `server.go`, `handler.go`, `response.go`, `request.go` and `security.go`. Options live in `http.Config`.
- The browser page was rebuilt. It carries its own CSS, loads nothing from a CDN except the map, and its script is a strict-mode IIFE bound through `addEventListener`.
- The container runs as UID 65532 with a read-only root filesystem and no capabilities.
- The image cross compiles instead of building the arm64 half under QEMU.
- CI runs `make lint test` and `make vulncheck` before building, and no longer pushes on a pull request.
- The nginx configuration in the README was rewritten: HTTP/2, HSTS, timeouts, a rate limit on the lookup path and a default server answering 444.

### Fixed

- Cache races on `Resize` and `Set`, a key that was evicted although the cache did not grow, and entries that outlived a `Resize`.
- The index template is executed by name, so a file added to `html/` cannot take over the page.

### Documentation

- The fork's copyright line sits beside the original in `LICENSE`, and the README names both upstream repositories and the GeoLite2 attribution.
