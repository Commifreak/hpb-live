# hpb-live

A live dashboard for the **Nextcloud Talk High Performance Backend** as shipped in the
Nextcloud AIO Talk container (`ghcr.io/nextcloud-releases/aio-talk`): signaling server,
Janus WebRTC gateway, eturnal (TURN) and NATS.

![hpb-live dashboard: alerts, participant and bitrate tiles, history charts](docs/screenshots/dashboard-light.png)

It runs as a small sidecar container next to the HPB and shows, updated every 5 seconds:

- **Participants**: signaling sessions, sessions in a call, active calls, per conversation
  (room ids are salted hashes, the Talk tokens are never shown)
- **Media streams** per participant (camera/microphone and screen): upload bitrate, codecs,
  packet loss, jitter, RTT, Janus link quality, number of receivers and the bitrate sent to
  them, connection type (direct / TURN relay, UDP / TCP, IPv4 / IPv6), connection duration
- **Every receiving connection** of a stream, and connections grouped by client address
  (≈ one device) with upload/download bitrate
- **Load**: CPU, memory, threads and **open file descriptors vs. limit** of Janus, signaling,
  eturnal and NATS; network traffic of the HPB container; TCP/UDP sockets; UDP buffer errors;
  host CPU, load, memory and kernel file handles
- **Signaling internals**: WebSocket RTT of clients, request rate/latency/errors towards
  Nextcloud, message rate, publishers/subscribers by type, Janus connection state
- **History** (15 minutes … 1 year) and **daily peaks** with the time they happened, stored in
  SQLite. Packet loss counts as the highest 1-minute average of the day, so that a few seconds
  of loss (e.g. while a client reconnects) do not stand for the whole day
- **Warnings** for an unreachable signaling server or Janus, file descriptor usage above
  80 %, connections with high packet loss, failed ICE, UDP receive buffer drops
- Optional **Prometheus** endpoint (off by default) and a **redacted debug bundle**
- **STUN/TURN server test** over UDP, TCP and TLS: STUN binding, TURN allocation, relay round trip
  and TLS certificate, every 15 minutes and on demand
- Optional: enables the Janus Admin API and a **TURN server for Janus** in the HPB container
  (needed since AIO v15.2.0 with an external TURN server and no published media ports)

Single static Go binary, ~20 MB image, no external dependencies, no CDN.

<details>
<summary>More screenshots</summary>

**Media streams** per participant, expanded to show every receiving connection:

![Media streams table with bitrate, loss, jitter, RTT, link quality and receivers](docs/screenshots/streams.png)

**TURN server test** over UDP, TCP and TLS:

![TURN server test with STUN binding, TURN allocation, relay round trip and TLS certificate per transport](docs/screenshots/turn.png)

**Processes and file descriptors**, network and signaling details:

![Process table with CPU, memory and file descriptors against their limit](docs/screenshots/processes.png)

**Dark mode** (follows the system setting, or switch with *Theme*):

![Dashboard in dark mode](docs/screenshots/dashboard-dark.png)

The screenshots come from a test setup with simulated clients (addresses from the documentation
range 192.0.2.0/24). They are regenerated with [`docs/screenshots/capture.js`](docs/screenshots/capture.js).

</details>

## How it works

| Data | Source | Notes |
|---|---|---|
| Rooms, sessions, calls, publishers, latencies | signaling server `/api/v1/stats` and `/metrics` | Only answers requests from localhost (the AIO image configures no `[stats] allowed_ips`) |
| Per-connection media statistics | Janus **Admin API** (`handle_info`) | Disabled in the AIO image; hpb-live can enable it (localhost only), or you mount a config file (see below) |
| CPU, memory, file descriptors per process | `/proc/<pid>` | Needs the HPB's PID namespace and the same UID (1000) |
| Network traffic, sockets, UDP errors | `/proc/net/*` | Needs the HPB's network namespace |
| Host CPU, load, memory, file handles | `/proc` | Host-wide values |

This is why hpb-live uses `network_mode: "service:hpb"` and `pid: "service:hpb"`: it shares
the network and process namespace of the HPB container and talks to `127.0.0.1` there.
Nothing in the HPB has to be exposed.

> The signaling server's own media metrics (bandwidth, RTT, jitter per stream) need the Janus
> WebSocket event handler, which the AIO image does not contain. hpb-live gets these values
> from the Janus Admin API instead.

## Setup

### 1. Enable the Janus Admin API

The AIO image ships Janus with the Admin API disabled. hpb-live needs it for the per-stream
statistics; everything else works without it. There are two ways to enable it. Both bind the
Admin API to `127.0.0.1:7188` and accept only requests from localhost, so it is **not
reachable from the Docker network or from outside**, only from processes inside the HPB
container's network namespace, which hpb-live joins.

**Option A: let hpb-live patch the config (simplest).** Set `JANUS_PATCH_CONFIG=true` for
hpb-live (as in the example below). On start, hpb-live edits
`/etc/janus/janus.transport.websockets.jcfg` inside the running HPB container (through
`/proc/<janus-pid>/root`, which works because it shares the PID namespace and runs as the
same UID and GID, 1000:122). It changes exactly three settings, `admin_ws`, `admin_ws_ip` and
`admin_ws_acl`, and adds a comment line at the top; everything else stays as it is.

By default hpb-live **restarts nothing**. Janus reads the file only at start, so the dashboard
then shows *“Janus config patched … restart pending”*. Restart when it suits you (running
calls are interrupted), first the HPB, then hpb-live, because hpb-live lives in the HPB's
network namespace (or let hpb-live restart only Janus while no call is active, see
`JANUS_AUTO_RESTART` in step 4):

```bash
docker restart nextcloud-hpb hpb-live
```

The patch survives restarts, but not a recreate of the HPB container (e.g. after an image
update): the file is then back to the image default, hpb-live patches it again and the
dashboard shows *restart pending* again. If you update the HPB often, use option B.

**Option B: mount the config.** Copy
[`deploy/janus.transport.websockets.jcfg`](deploy/janus.transport.websockets.jcfg) next to
your `docker-compose.yml` and mount it into the HPB container:

```yaml
services:
  hpb:
    # ... your existing configuration ...
    volumes:
      - ./janus.transport.websockets.jcfg:/etc/janus/janus.transport.websockets.jcfg:ro
```

The file is the Janus 1.4 sample with the same changes (all marked `hpb-live`), and the
Janus API stays bound to `127.0.0.1` as in the AIO image. If a future image ships a newer
Janus with new options in this file, the mounted copy hides them; option A always edits the
image's own file.

### 2. Add hpb-live to the same compose file

```yaml
services:
  hpb:
    image: ghcr.io/nextcloud-releases/aio-talk:latest
    container_name: nextcloud-hpb
    # ... unchanged (plus the volume, if you chose option B in step 1) ...

  hpb-live:
    image: ghcr.io/commifreak/hpb-live:latest
    container_name: hpb-live
    restart: unless-stopped
    network_mode: "service:hpb"
    pid: "service:hpb"
    user: "1000:122"   # UID:GID of the HPB processes, see below
    depends_on:
      - hpb
    environment:
      - AUTH_USERNAME=admin
      - AUTH_PASSWORD=choose-a-long-password
      - TZ=Europe/Berlin
      - JANUS_PATCH_CONFIG=true   # option A from step 1
    volumes:
      - hpb-live-data:/data

volumes:
  hpb-live-data:
```

`user` must match **both** UID and GID of the HPB processes: the kernel lets hpb-live
read `/proc/<pid>/root` (config patching) and `/proc/<pid>/environ` (TURN defaults) only
then. The AIO talk image runs as user and group `eturnal`, i.e. `1000:122`; check yours
with `docker exec nextcloud-hpb id`. With a wrong GID (e.g. `1000:1000`) file descriptors
are still readable, but patching fails with “permission denied”; the dashboard then shows
the exact `user:` value to use.

A complete example is in [`docker-compose.example.yml`](docker-compose.example.yml).

Then `docker compose up -d`. Compose recreates `hpb-live` whenever `hpb` is recreated (for
example after an image update), because it lives in the HPB's namespaces. If you ever
recreate the HPB container on its own, run `docker compose up -d --force-recreate hpb-live`
afterwards.

**Restarting the HPB stops hpb-live.** hpb-live shares the HPB's PID namespace, so the
kernel kills it when the HPB's init process exits (exit code 137; some Docker versions show
127). Docker's restart policy then tries to start it once, usually while the HPB is still
down, which fails ("cannot join network namespace of a non running container"), and Docker
does not try again. Restart both together, or start hpb-live afterwards:

```sh
docker restart nextcloud-hpb hpb-live   # or, after the HPB is up again: docker start hpb-live
```

If something else restarts the HPB (e.g. a nightly job), a cron entry on the host brings
hpb-live back within a minute:

```sh
* * * * * docker inspect -f '{{.State.Running}}' hpb-live | grep -q true || docker start hpb-live >/dev/null 2>&1
```

### 3. Reverse proxy (e.g. Nginx Proxy Manager)

The dashboard listens on port `8090` **inside the HPB container's network namespace**, so it
is reached through the HPB container's name. The proxy must be in the same Docker network
as the HPB container (connect it if it lives in another stack: `docker network connect
<hpb-network> <npm-container>`).

Nginx Proxy Manager proxy host:

- Domain: e.g. `hpb-live.example.com`
- Scheme `http`, forward hostname `nextcloud-hpb` (the HPB's `container_name`), port `8090`
- SSL: request a certificate, enable *Force SSL*
- WebSocket support is not needed. Live updates use Server-Sent Events; hpb-live sends
  `X-Accel-Buffering: no`, so nginx does not buffer them.

hpb-live works under a sub-path as well (all links and redirects are relative), e.g. as
`https://cloud.example.com/live/` in an existing nginx server block:

```nginx
location /live/ {
    proxy_pass http://nextcloud-hpb:8090/;   # trailing slash: strips /live/
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_buffering off;                     # live view (Server-Sent Events)
    proxy_read_timeout 1h;

    # Optional: only private networks
    allow 127.0.0.1;
    allow ::1;
    allow 10.0.0.0/8;
    allow 172.16.0.0/12;
    allow 192.168.0.0/16;
    allow fc00::/7;
    deny  all;
}
```

The `allow` rules check `$remote_addr`. Behind another proxy or CDN that is the proxy's
address (set up `real_ip_header`/`set_real_ip_from` first), and with Docker's userland
proxy it can be the Docker gateway (172.x) for every client, which would let everyone in.

Do not publish port 8090 to the internet without a proxy. Note that every container in the
HPB's Docker network can reach port 8090, which is why the login is mandatory.

### 4. Optional: let Janus relay through your TURN server

Janus runs inside the HPB container with a container-internal address only. If no media
ports of the HPB are published, clients and their TURN server cannot reach Janus directly;
Janus must then get relay candidates from a TURN server itself, opening the connection from
inside the container (outgoing traffic and its replies pass Docker's NAT).

AIO v13.0.0 to v15.1.x configured this automatically from `TURN_DOMAIN`, `TALK_PORT` and
`TURN_SECRET`. AIO v15.2.0 removed that again ([nextcloud/all-in-one#9088](https://github.com/nextcloud/all-in-one/pull/9088)),
so a setup with an external TURN server (e.g. coturn) and no published HPB media ports
connects signaling but no audio or video after the update.

hpb-live can write these settings into the Janus core configuration (`/etc/janus/janus.jcfg`,
the file given to Janus with `--config`):

```yaml
  hpb-live:
    environment:
      - JANUS_TURN=true
      - JANUS_AUTO_RESTART=true   # recommended, see below
      # Defaults come from the HPB container itself (TURN_DOMAIN, TALK_PORT, TURN_SECRET),
      # as AIO did before v15.2.0. Override them if your TURN server differs:
      # - JANUS_TURN_SERVER=turn.example.com
      # - JANUS_TURN_PORT=443
      # - JANUS_TURN_TYPE=udp     # udp, tcp or tls (= TLS over TCP, turns:)
      # - JANUS_TURN_SECRET=...   # coturn static-auth-secret (use-auth-secret)
```

- hpb-live sets `turn_server`, `turn_port`, `turn_type`, `turn_user`, `turn_pwd` and
  `ignore_unreachable_ice_server = true` in the `nat` block (each line marked `# hpb-live`);
  the rest of the file stays as it is. A TURN server or TURN REST API configured by someone
  else is left alone.
- `JANUS_TURN_TYPE` only selects how Janus talks to the TURN server: `udp` (plain UDP,
  usually port 3478), `tcp` (plain TCP, same port) or `tls` (TLS over TCP, i.e. `turns:`,
  usually port 5349 or 443; DTLS over UDP is not supported by Janus). It has to match a
  listener of the TURN server on `JANUS_TURN_PORT`. Either way the relay address the TURN
  server allocates for Janus is UDP; clients reach the TURN server with their own transport.
- The credentials are time-limited TURN REST credentials derived from the shared secret
  (`<expiry>:hpb-live-janus` / `base64(HMAC-SHA1(secret, user))`), valid for
  `JANUS_TURN_TTL` (90 days). hpb-live renews them 14 days before they expire. The secret
  itself is not written to the file.
- Values for `TURN_DOMAIN`, `TALK_PORT` and `TURN_SECRET` are read from the Janus process
  environment (`/proc/<pid>/environ`); no other variables are read.
- `udp` is what AIO used. `tls` (TURN over TLS, e.g. port 443) works with Janus as well, but
  relays media over TCP between Janus and the TURN server.

Janus reads its configuration only at start. With **`JANUS_AUTO_RESTART=true`** hpb-live
restarts Janus itself (not the container) once no call is active: it stops the Janus
process, dinit in the AIO image starts it again within a second, and the signaling server
reconnects. This matters for TURN: after an HPB image update the file is back to the image
default, Janus starts without TURN, and calls have no media until Janus is restarted with
the settings. With auto restart that happens a few seconds after the container starts.
hpb-live never restarts Janus while a call is active and at most once in 10 minutes.
Without auto restart the dashboard shows a warning until you restart
(`docker restart nextcloud-hpb hpb-live`).

To check a call: in Firefox `about:webrtc` (or `chrome://webrtc-internals`) the remote side
should list a `relay` candidate of Janus, and the TURN server logs allocations for the user
`<expiry>:hpb-live-janus`.

### 5. STUN/TURN server test

hpb-live tests the TURN server from inside the HPB's network namespace, i.e. on the same
path Janus uses, every `TURN_TEST_INTERVAL` (15 minutes) and when you click *Test now* in
the *TURN server* section. For each target (by default UDP, TCP and TLS on the configured
port; set `TURN_TEST_TARGETS=udp:3478,tcp:3478,tls:443` for other listeners) it checks:

| Step | What it shows |
|---|---|
| Connect | TCP/TLS connection to the listener |
| STUN binding | The server answers; shows this host's address as the server sees it (a private address means the TURN server is in the same network, without NAT in between) |
| TURN allocation | Credentials derived from the secret are accepted; shows the relay address |
| Relay round trip | A packet from a second socket of this host reaches the relay address and the answer comes back (as a client sending media to a relay candidate of Janus) |
| TLS certificate | Version, name and expiry; whether browsers would trust it (`turns:`) |

Server, port and secret are the same as for step 4 (`JANUS_TURN_SERVER`, `JANUS_TURN_PORT`,
`JANUS_TURN_SECRET`, or `TURN_DOMAIN`, `TALK_PORT`, `TURN_SECRET` of the HPB container);
the test does not need `JANUS_TURN=true`. Without a secret only STUN is tested. The test
uses its own credentials (`<expiry>:hpb-live-test`, valid for one hour) and releases its
allocations right away.

The relay round trip sends from this host to the relay address. If the TURN server and the
HPB are in the same network behind a NAT router, the announced relay address is public
(coturn `external-ip=<public>/<private>`) and only reachable from inside with hairpin NAT.
The check then retries on the TURN server's own address with the same relay port; if that
works it passes and says so: external clients use the public address, clients in the same
network reach Janus through the TURN server's own address (unless the TURN server denies
private peers, e.g. coturn `denied-peer-ip`). Failed checks show up as warnings (for the transport
Janus uses) or notes, an untrusted or soon expiring certificate as a warning.

## Configuration

All settings are environment variables.

| Variable | Default | Description |
|---|---|---|
| `AUTH_USERNAME` | `admin` | Login user name |
| `AUTH_PASSWORD` | – | Login password (**required** unless `AUTH_DISABLED=true`) |
| `AUTH_DISABLED` | `false` | Disable the login (only behind a proxy that authenticates) |
| `LISTEN` | `:8090` | Listen address |
| `TZ` | `UTC` | Time zone (used for daily peaks) |
| `POLL_INTERVAL` | `5s` | Poll interval of signaling server and `/proc` |
| `HTTP_TIMEOUT` | `4s` | Timeout of requests to the signaling server |
| `JANUS_ENABLED` | `true` | Use the Janus Admin API |
| `JANUS_ADMIN_URL` | `ws://127.0.0.1:7188` | Janus Admin API WebSocket URL |
| `JANUS_ADMIN_SECRET` | `janusoverlord` | Admin secret (Janus default from the image's `janus.jcfg`) |
| `JANUS_PATCH_CONFIG` | `false` | Enable the Admin API in the HPB's Janus config if it is disabled (step 1, option A) |
| `JANUS_AUTO_RESTART` | `false` | Restart Janus (not the container) after a config change, only while no call is active |
| `JANUS_TURN` | `false` | Configure a TURN server for Janus' own relay candidates (step 4) |
| `JANUS_TURN_SERVER` | HPB's `TURN_DOMAIN` | TURN host name or IPv4 address |
| `JANUS_TURN_PORT` | HPB's `TALK_PORT`, else `3478` | TURN port |
| `JANUS_TURN_TYPE` | `udp` | Transport from Janus to the TURN server: `udp`, `tcp` or `tls` (TLS over TCP, `turns:`) |
| `JANUS_TURN_SECRET` | HPB's `TURN_SECRET` | Shared secret of the TURN server (coturn `static-auth-secret`) |
| `JANUS_TURN_TTL` | `90d` | Validity of the generated TURN credentials (renewed 14 days before expiry) |
| `TURN_TEST_INTERVAL` | `15m` | Interval of the STUN/TURN server test (step 5); `0` = only on demand |
| `TURN_TEST_TARGETS` | `udp:<port>,tcp:<port>,tls:<port>` | Listeners to test, `transport:port` separated by commas |
| `JANUS_POLL_INTERVAL` | `POLL_INTERVAL` | Poll interval of the Admin API (one request per connection) |
| `JANUS_CONCURRENCY` | `16` | Parallel Admin API requests |
| `SIGNALING_URL` | `http://127.0.0.1:8081` | Signaling server base URL |
| `DATA_DIR` | `/data` | Database directory |
| `RETENTION_RAW` | `48h` | Keep 5-second samples |
| `RETENTION_MINUTE` | `30d` | Keep per-minute averages/maxima |
| `RETENTION_HOUR` | `365d` | Keep per-hour averages/maxima (daily peaks are kept forever) |
| `METRICS_ENABLED` | `false` | Serve Prometheus metrics at `/metrics` |
| `METRICS_TOKEN` | – | Bearer token for `/metrics`; without it the dashboard login (basic auth) is required |
| `FD_WARN_PERCENT` | `80` | Warn when a process uses this share of its file descriptor limit |
| `LOSS_WARN_PERCENT` | `5` | Warn when the average packet loss exceeds this |
| `NET_INTERFACES` | all except `lo` | Comma-separated interfaces counted as HPB traffic |
| `DEBUG` | `false` | Verbose logging |
| `PROC_ROOT` | `/proc` | Path of the proc file system (for tests) |

## Privacy

- The database contains **only aggregated numbers** (counts, bitrates, percentages). No IP
  addresses, user names, room tokens or session ids are stored.
- Client IP addresses are shown live in the dashboard only.
- Room ids and participant ids are salted hashes (the salt is random per installation and
  kept in the database), so they are stable but cannot be traced back to Talk tokens or users.
- hpb-live has no access to user or display names; it does not read the NATS message bus.

## Debugging

- `DEBUG=true` logs every poll (counts, durations, errors) to `docker logs hpb-live`.
- **Debug bundle**: the *Debug bundle* button in the header (or `GET /api/debug`) downloads a
  JSON file with the configuration (secrets masked), the last raw answers of the signaling
  server and Janus, the visible processes and the recent log lines. IP addresses, host names,
  room tokens, session ids, SDPs, DTLS fingerprints, ICE credentials and secrets are replaced
  by placeholders (consistently, so `<ip4-public#1>` is the same address everywhere in one
  bundle). It is meant to be attached to issues.

## Prometheus

With `METRICS_ENABLED=true`, `/metrics` exports all dashboard values as `hpb_live_*` gauges,
plus `hpb_live_up{source=...}` and per-process `hpb_live_process_fds`,
`hpb_live_process_fd_limit`, `hpb_live_process_cpu_percent` and `hpb_live_process_rss_bytes`.
The TURN test adds `hpb_live_turn_check_ok{transport,port}`, `hpb_live_turn_allocate_ms` and
`hpb_live_turn_test_timestamp_seconds`.

## Troubleshooting

| Symptom | Cause |
|---|---|
| `HTTP 403` from the signaling server | hpb-live does not share the HPB's network namespace (`network_mode: "service:hpb"` missing) |
| “Janus config patched … restart pending” | Expected after option A: restart the HPB, then hpb-live (`docker restart nextcloud-hpb hpb-live`) |
| “The Janus Admin API is disabled in the HPB container” | Neither option from step 1 is set up |
| `Janus Admin API: connect … connection refused` | The config file from step 1 is not mounted, or the HPB was not restarted afterwards |
| “cannot read/write janus.transport.websockets.jcfg … permission denied” or “cannot read the HPB container's environment” | hpb-live does not run with the UID **and** GID of the HPB processes: use the `user:` value from the message (AIO talk: `"1000:122"`) |
| “… read-only file system” | The file is mounted (option B); edit the mounted file, or remove the mount to use option A |
| Signaling `connection refused` after an HPB restart | hpb-live still holds the old network namespace: restart hpb-live too |
| hpb-live exited (137 or 127) after an HPB restart | Expected, Docker does not restart it while the HPB is down: `docker start hpb-live`, see step 2 |
| “TURN server … written to janus.jcfg; Janus uses it only after a restart” | Expected after enabling `JANUS_TURN` or after an HPB update: restart, or set `JANUS_AUTO_RESTART=true` |
| “janus.jcfg already configures a TURN server” | The TURN settings come from elsewhere (e.g. a mounted janus.jcfg); hpb-live does not change them |
| TURN test: `401 Unauthorized` | The secret does not match the TURN server's `static-auth-secret` |
| TURN test: STUN `no response (timeout)` on UDP | Firewall or no UDP listener on that port; TCP/TLS may still work |
| TURN test: certificate “not trusted” | Browsers reject this `turns:` listener; Janus does not check certificates |
| Janus has a TURN server, but calls still have no media | Check that the TURN server accepts the secret (TURN server log: `401`/`403` for user `…:hpb-live-janus`), that `JANUS_TURN_TYPE` matches a listener of the TURN server, and that the TURN server's relay ports are reachable from the clients |
| `janus error 403: Unauthorized request` | `JANUS_ADMIN_SECRET` does not match `admin_secret` in the image's `janus.jcfg` |
| “HPB processes not visible” | `pid: "service:hpb"` missing |
| “Cannot read file descriptors” | hpb-live does not run with the UID of the HPB processes: use the `user:` value from the message (AIO talk: `"1000:122"`) |
| Dashboard unreachable after an HPB update | `docker compose up -d --force-recreate hpb-live` |
| Header shows “polling” instead of “live” | The live stream (`/api/live`, Server-Sent Events) delivers nothing, so the dashboard polls every few seconds instead and reconnects the stream with backoff. Usually a proxy buffers or compresses it: `proxy_buffering off;` and no `gzip` for `text/event-stream`; antivirus or corporate web filters on the client can do the same |
| High packet loss in the daily peaks, but calls were fine | The daily peak is the worst minute of the day; hover the value or look at the time next to it, then at the *Packet loss* chart (range 24h, the tooltip shows the maximum) around that time. A single peak while someone joined, left or reconnected is harmless; loss that lasts for minutes is not |
| Header shows “no updates for …” | Neither the stream nor polling gets data: hpb-live is not running or not reachable (e.g. stopped after an HPB restart, see step 2) |

Almost all media connections show as **TURN** relayed: this is expected with the AIO
container, because Janus only has container-internal addresses and clients reach it through
a TURN server, either the bundled eturnal or an external one such as coturn. The client
address is then taken from the client's ICE candidates.

If you use an external TURN server (e.g. coturn), eturnal still runs inside the AIO container
but stays idle; it is listed in the process table anyway. hpb-live does not query the TURN
server itself; relayed connections are visible through Janus.

## Building

```bash
go test ./...
go run golang.org/x/vuln/cmd/govulncheck@latest ./...   # known vulnerabilities
docker build -t hpb-live .
```

CI runs `govulncheck` on every push and pull request and once a week on `main`. The image is
built with the newest Go 1.26 patch release; Go security fixes reach `:edge` with the next
push to `main`.

### Images and tags

GitHub Actions builds images for `linux/amd64` and `linux/arm64` and publishes them to
`ghcr.io/commifreak/hpb-live`:

| Tag | Follows |
|---|---|
| `latest` | the newest release (a `vX.Y.Z` tag; pre-releases such as `v1.2.0-rc1` excluded) |
| `X.Y.Z`, `X.Y`, `X` | the matching release (`X` only from 1.0 on) |
| `edge` | every commit on `main`: newest changes, may break |
| `sha-<commit>` | one exact build, for pinning |

Use `latest` (or a version) in production and `edge` to try changes before a release. The
dashboard shows the running version in the top bar (`edge-<commit>` for edge builds).

A release is a tag:

```bash
git tag v1.0.0
```

```bash
git push origin v1.0.0
```
