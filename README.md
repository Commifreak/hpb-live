# hpb-live

A live dashboard for the **Nextcloud Talk High Performance Backend** as shipped in the
Nextcloud AIO Talk container (`ghcr.io/nextcloud-releases/aio-talk`): signaling server,
Janus WebRTC gateway, eturnal (TURN) and NATS.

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
- **History** (15 minutes … 1 year) and **daily peaks**, stored in SQLite
- **Warnings** for an unreachable signaling server or Janus, file descriptor usage above
  80 %, connections with high packet loss, failed ICE, UDP receive buffer drops
- Optional **Prometheus** endpoint (off by default) and a **redacted debug bundle**

Single static Go binary, ~20 MB image, no external dependencies, no CDN.

## How it works

| Data | Source | Notes |
|---|---|---|
| Rooms, sessions, calls, publishers, latencies | signaling server `/api/v1/stats` and `/metrics` | Only answers requests from localhost (the AIO image configures no `[stats] allowed_ips`) |
| Per-connection media statistics | Janus **Admin API** (`handle_info`) | Disabled in the AIO image, enabled with one mounted config file (see below) |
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

Copy [`deploy/janus.transport.websockets.jcfg`](deploy/janus.transport.websockets.jcfg) next to
your `docker-compose.yml` and mount it into the HPB container:

```yaml
services:
  hpb:
    # ... your existing configuration ...
    volumes:
      - ./janus.transport.websockets.jcfg:/etc/janus/janus.transport.websockets.jcfg:ro
```

The file is the stock Janus sample with three changes (all marked `hpb-live`): the Janus API
stays bound to `127.0.0.1` (as in the AIO image), and the Admin API is enabled on
`127.0.0.1:7188`, accepting only requests from localhost. It is **not reachable from the
Docker network or from outside**, only from processes inside the HPB container's network
namespace, which hpb-live joins. Without this file hpb-live still works, but shows no
per-stream statistics.

### 2. Add hpb-live to the same compose file

```yaml
services:
  hpb:
    image: ghcr.io/nextcloud-releases/aio-talk:latest
    container_name: nextcloud-hpb
    # ... unchanged, plus the volume from step 1 ...

  hpb-live:
    image: ghcr.io/commifreak/hpb-live:latest
    container_name: hpb-live
    restart: unless-stopped
    network_mode: "service:hpb"
    pid: "service:hpb"
    user: "1000:1000"
    depends_on:
      - hpb
    environment:
      - AUTH_USERNAME=admin
      - AUTH_PASSWORD=choose-a-long-password
      - TZ=Europe/Berlin
    volumes:
      - hpb-live-data:/data

volumes:
  hpb-live-data:
```

A complete example is in [`docker-compose.example.yml`](docker-compose.example.yml).

Then `docker compose up -d`. Compose recreates `hpb-live` whenever `hpb` is recreated (for
example after an image update), because it lives in the HPB's namespaces. If you ever
recreate the HPB container on its own, run `docker compose up -d --force-recreate hpb-live`
afterwards.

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

hpb-live works under a sub-path as well (all links are relative).

Do not publish port 8090 to the internet without a proxy. Note that every container in the
HPB's Docker network can reach port 8090, which is why the login is mandatory.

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
| `JANUS_ENABLED` | `true` | Use the Janus Admin API |
| `JANUS_ADMIN_URL` | `ws://127.0.0.1:7188` | Janus Admin API WebSocket URL |
| `JANUS_ADMIN_SECRET` | `janusoverlord` | Admin secret (Janus default from the image's `janus.jcfg`) |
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

## Troubleshooting

| Symptom | Cause |
|---|---|
| `HTTP 403` from the signaling server | hpb-live does not share the HPB's network namespace (`network_mode: "service:hpb"` missing) |
| `Janus Admin API: connect … connection refused` | The config file from step 1 is not mounted, or the HPB was not restarted after mounting it |
| `janus error 403: Unauthorized request` | `JANUS_ADMIN_SECRET` does not match `admin_secret` in the image's `janus.jcfg` |
| “HPB processes not visible” | `pid: "service:hpb"` missing |
| “Cannot read file descriptors” | hpb-live does not run as UID 1000 (`user: "1000:1000"`) |
| Dashboard unreachable after an HPB update | `docker compose up -d --force-recreate hpb-live` |
| Live view stalls behind a proxy | The proxy buffers responses; disable buffering for `/api/live` |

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
docker build -t hpb-live .
```

Images for `linux/amd64` and `linux/arm64` are built by GitHub Actions and published to
`ghcr.io/commifreak/hpb-live` (`latest` from `main`, version tags from `v*` tags).
