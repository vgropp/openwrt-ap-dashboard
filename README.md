# OpenWRT AP Dashboard

A unified dashboard to monitor and manage WiFi clients across multiple OpenWRT routers and access points in your network.

## Features

- **Multi-Router Support**: Monitor clients across multiple OpenWRT devices simultaneously
- **Live Client List**: Real-time display of all connected WiFi clients
- **Signal Strength Visualization**: See signal quality with visual indicators
- **Client Information**: 
  - MAC address
  - IP address (with DNS resolution)
  - Connected interface/SSID
  - Signal strength and noise levels
  - TX/RX rates and packet statistics
- **Client Management**: Disconnect wireless clients remotely
- **Device Tracking**: See which device/router each client is connected to
- **Home Assistant Presence Detection**: Track configured MAC addresses across all access points and publish `home`/`not_home` states to Home Assistant via MQTT, with MQTT discovery and a configurable offline delay
- **Responsive UI**: Web-based dashboard that works on desktop and mobile
- **Themes**: Oldschool, Classic and Modern, the last two in light and dark

## Architecture

```mermaid
%%{init: {"look": "classic"}}%%
flowchart LR
    subgraph Dashboard["OPENWRT AP DASHBOARD"]
        direction TB
        Backend("<b>Backend</b><br/>Go · ubus polling · ARP/DNS<br/>WebSocket API · optional MQTT")
        Frontend("<b>Web UI</b><br/>React · TypeScript · Vite")
    end

    Routers1("<b>OpenWRT 1</b><br/>Required router / access point")
    Routers2("<b>OpenWRT 2</b><br/>Optional router / access point")
    Routers3("<b>OpenWRT 3</b><br/>Optional router / access point")
    Browser("<b>Browser</b><br/>Live client dashboard")
    MQTT("<b>MQTT Broker</b>")
    HA("<b>Home Assistant</b><br/>Presence device trackers")

    Backend <-->|"ubus · HTTP"| Routers1
    Backend <-.->|"ubus · HTTP"| Routers2
    Backend <-.->|"ubus · HTTP"| Routers3
    Browser <-->|"HTTP · WebSocket"| Frontend
    Backend -. "optional presence" .-> MQTT
    MQTT -. "discovery · state" .-> HA

    linkStyle 0 stroke:#0f766e,stroke-width:2px
    linkStyle 1,2 stroke:#7c3aed,stroke-width:2px,stroke-dasharray:5 5
    linkStyle 3 stroke:#2563eb,stroke-width:2px
    linkStyle 4,5 stroke:#c2410c,stroke-width:2px,stroke-dasharray:5 5
```

OpenWRT 1 is shown as the primary router; OpenWRT 2 and 3 are optional. The
MQTT broker and Home Assistant are also optional; the dashboard works without
presence tracking enabled.

## Requirements

### Host System
- Docker and Docker Compose
- Access to your OpenWRT devices via ubus
- Network connectivity to all routers

### OpenWRT Devices
- OpenWRT with ubus service running (standard)
- ubus accessible on HTTP (port 80, standard)
- Credentials (username/password) for ubus authentication
- `/proc/net/arp` readable (for IP resolution fallback)

## Quick Start

### 1. Clone and Setup

```bash
git clone <repo>
cd openwrt-ap-dashboard
```

### 2. Configure stations.yaml

Create `stations.yaml` with your router details:

```yaml
poll_interval: 10  # seconds between polling

stations:
  - id: "main-office"
    host: "192.168.1.1"
    port: 80
    username: "root"
    password: "your-password"
    ifaces:
      - "wlan0"
      - "wlan1"
    name: "Main Office"

  - id: "warehouse"
    host: "192.168.2.1"
    port: 80
    username: "root"
    password: "your-password"
    ifaces:
      - "wlan0"
    name: "Warehouse"

  - id: "guest-network"
    host: "192.168.3.1"
    port: 80
    username: "root"
    password: "your-password"
    ifaces:
      - "wlan0"
      - "wlan1"
    name: "Guest Network"

presence:
  not_home_delay_seconds: 30
  devices:
    - name: "Alice phone"
      mac: "00:11:22:33:44:55"
    - name: "Bob phone"
      mac: "aa:bb:cc:dd:ee:ff"

mqtt:
  broker: "tcp://homeassistant.local:1883"
  username: "mqtt-user"
  password: "your-mqtt-password"
  client_id: "openwrt-ap-dashboard"
  discovery_id_prefix: "openwrt_ap_dashboard"
  topic_prefix: "openwrt/presence"
  discovery_prefix: "homeassistant"
```

When `presence.devices` is configured, the backend publishes retained `home` and
`not_home` states over MQTT and registers each device through Home Assistant MQTT
discovery. All tracked entities share one Home Assistant device named
`OpenWrt AP Dashboard Presence`, grouped by a shared discovery identifier.
The `mqtt.discovery_id_prefix` setting is independent from `mqtt.client_id` and
defaults to `openwrt_ap_dashboard`. Keep it stable after setup so Home Assistant
continues to recognize the same device and entities.

Presence is based on association with any configured wireless interface:

- `home` is published as soon as one interface lists the device.
- `not_home` is published once every reachable interface has confirmed, at least
  `presence.not_home_delay_seconds` after the last sighting, that the device is gone.
- An interface that has not answered for `presence.station_timeout_seconds` is
  ignored until it answers again. Until then its last result still counts, so
  `not_home` can be delayed by that time when an access point fails.
- When no interface answers at all, the last state is kept.

The current state is sent again every `presence.republish_interval_seconds`, and
together with the discovery data after every reconnect to the broker. Repeating
an unchanged state adds no history entries in Home Assistant. The dashboard also
starts and keeps running while the broker is unavailable. MQTT is optional when
no presence devices are configured. Station IDs must be unique when presence
devices are configured.

`stations.yaml` is only read at startup. `docker compose up -d` does not notice
changes to it, so run `docker compose restart` after editing the file.

### 3. Docker Setup

Update `docker-compose.yml` if needed (defaults work for most setups):

```yaml
services:
  openwrt-dash:
    build: .
    container_name: openwrt-dash
    environment:
      - BACKEND_PORT=8189
      # Optional: listen on one address only, e.g. behind a reverse proxy on
      # the same host (IPv6 without brackets, e.g. ::1). Empty or unset: all
      # addresses.
      # - BACKEND_HOST=127.0.0.1
    ports:
      - "8189:8189"
    volumes:
      - ./stations.yaml:/stations.yaml:ro
    network_mode: host  # Required for local ARP lookup
    restart: unless-stopped
```

With `network_mode: host` the `ports` mapping has no effect; the address the
backend listens on is set with `BACKEND_HOST`. With `127.0.0.1` only processes
on the host reach it, not containers.

The API has no login, and `POST /api/clients/{mac}/disconnect` kicks a client
off its AP. Keep the full listener local (or behind a proxy with a login) and,
if other containers only need the client list, give them the read-only
listener: `BACKEND_READONLY_HOST` (port `BACKEND_READONLY_PORT`, default
`BACKEND_PORT`) serves `GET /api/clients` and nothing else. With the address of
Docker's bridge (`docker0`, often `172.17.0.1`) containers reach it through
`host.docker.internal`; other machines reach it only if that bridge is routed
to them.

To let such a tool disconnect clients too, set `BACKEND_API_TOKEN` (at least 16
characters, for example from `openssl rand -hex 32`) or name a file with
`BACKEND_API_TOKEN_FILE`. The second listener then also serves
`POST /api/clients/{mac}/disconnect` for requests with
`Authorization: Bearer <token>`. The client list there still needs no token, and
the main listener does not change. A disconnected client may reconnect at once:
it is not blocked.

If either address cannot be bound (for example the bridge is not up yet), the
backend exits; `restart: unless-stopped` starts it again.

### 4. Run with Docker

```bash
docker-compose up -d
```

Then open: **http://localhost:8189**

### 5. Local Development

Without Docker:

```bash
# Terminal 1: Backend
cd backend
go build
./backend -config ../stations.yaml

# Terminal 2: Frontend
cd frontend
npm install
npm run dev

# Open http://localhost:5173
```

The dev server proxies `/api` to `http://localhost:8189`. To use a backend on
another host, set `API_PROXY_TARGET`, either in the environment or in
`frontend/.env.local` (ignored by git):

```bash
API_PROXY_TARGET=http://192.0.2.10:8189 npm run dev
```

Tests and checks: `npm test` (single run), `npm run test:watch`, `npm run lint`,
`npm run typecheck`. CI runs all of them and fails on any error.

## Configuration Details

### stations.yaml

- **poll_interval**: How often (in seconds) to query routers. Default: 15
- **id**: Unique identifier for this router (used internally)
- **host**: IP or hostname of the OpenWRT device
- **port**: ubus port (usually 80)
- **username/password**: ubus authentication credentials (typically root)
- **ifaces**: List of wireless interfaces to monitor (e.g., wlan0, wlan1, wlan2)
- **name**: Display name in the dashboard
- **presence.devices**: Devices to track, each with a Home Assistant display name and MAC address
- **presence.not_home_delay_seconds**: How many seconds a device must remain absent before publishing `not_home`. Default: 30
- **presence.station_timeout_seconds**: How many seconds an interface may stay unreachable before presence detection ignores it. Default: 300, at least three poll intervals
- **presence.republish_interval_seconds**: How often (in seconds) the current state is sent again. Default: 60
- **mqtt.broker**: MQTT broker URL (required when presence devices are configured)
- **mqtt.username/password**: Optional broker credentials
- **mqtt.client_id**: MQTT client ID. Default: `openwrt-ap-dashboard`
- **mqtt.discovery_id_prefix**: Stable prefix for Home Assistant discovery entity and device identifiers. Default: `openwrt_ap_dashboard`
- **mqtt.topic_prefix**: State topic prefix. Default: `openwrt/presence`
- **mqtt.discovery_prefix**: Home Assistant discovery prefix. Default: `homeassistant`

## IP Resolution Strategy

The dashboard uses a multi-step approach to resolve client IPs:

1. **getHostHints** (from OpenWRT): Cached host information
2. **DNS Resolution**: Reverse DNS lookup on known IPs
3. **mDNS Discovery**: Local service discovery (ESPHome, Shelly, Matter, etc.)
4. **ARP Table (Remote)**: Read `/proc/net/arp` from router via ubus
5. **ARP Table (Local)**: Fallback to container's local ARP table (requires `network_mode: host`)

This ensures maximum coverage even if some methods fail.

## API & WebSocket

### HTTP Endpoints

- `GET /` - Main dashboard UI
- `GET /api/clients` - Get all clients (JSON)
- `POST /api/clients/{mac}/disconnect` - Disconnect a client; on the second listener only with `BACKEND_API_TOKEN`

### WebSocket

The backend pushes client updates via WebSocket at `/ws`. Frontend automatically connects and receives real-time updates.

## Docker Network Mode

**Important**: The container uses `network_mode: host` for two critical features:

1. **Local ARP Fallback**: Direct access to `/proc/net/arp` on the host for IP resolution when remote ARP fails
2. **mDNS Discovery**: Multicast traffic (224.0.0.251:5353) for discovering devices like ESPHome, Shelly, Matter, etc.

Docker bridge networks don't forward multicast traffic and can't mount `/proc` filesystems, so `network_mode: host` is required.

**Implications:**
- Container shares the host's network interface
- Can access `/proc/net/arp` directly
- Can receive mDNS multicast packets
- Ports are not isolated (use firewall rules if needed)

**Without host mode:**
- ❌ mDNS Discovery will not work
- ❌ Local ARP fallback will not work
- ✅ Remote ARP from routers still works (if properly configured)

If you need to change this, update `docker-compose.yml`.

## Troubleshooting

### Clients showing without IP addresses
- Check ARP table: `cat /proc/net/arp` on your host
- Check router connectivity: Can you SSH to the routers?
- Check logs: `docker logs openwrt-dash`

### Can't connect to routers
- Verify `stations.yaml` has correct IPs, usernames, passwords
- Test ubus manually: `curl -X POST http://192.168.1.1:80/ubus -d '{"jsonrpc":"2.0","method":"call","params":["00000000000000000000000000000000","session","login",{"username":"user","password":"your-pwd"}],"id":1}'`
- Check firewall rules and ubus port accessibility

### Home Assistant shows the wrong presence state
- Check logs for `[presence]` and `poll ... failed` messages: `docker logs openwrt-dash`
- After editing `stations.yaml`, restart the container: `docker compose restart`

### Docker container won't start
- Ensure `network_mode: host` is set
- Check for port conflicts (default 8189)
- Review logs: `docker-compose logs -f`

## OpenWRT Requirements

**Luci is required** - This dashboard works with Luci (which is standard on OpenWRT). Luci provides uhttpd with proper RPC support.

If uhttpd is not properly serving `/ubus` calls, install:

```bash
opkg install luci-mod-rpc
# or
opkg install uhttpd-mod-rpcd
/etc/init.d/uhttpd restart
```

## OpenWRT rpcd Configuration

Configure `/etc/config/rpcd` to allow the dashboard credentials to access ubus:

```
config rpcd
        option socket '/var/run/ubus/ubus.sock'
        option timeout '30'

config login
        option username 'user'
        option password '$p$user'
        list read '*'
        list write '*'
```

Apply with:

```bash
uci commit rpcd
/etc/init.d/rpcd restart
```

This configuration allows the `user` user full read/write access to ubus (used in `stations.yaml`).

## OpenWRT ACL Configuration (Optional)

If you want remote ARP table access on OpenWRT to work without the local fallback, configure ubus ACLs:

```bash
# On your OpenWRT router:
cat <<EOF > /etc/acl_arp.json
{
    "arp_access": {
        "description": "ARP table access",
        "read": {
            "file": [ "/proc/net/arp" ]
        }
    }
}
EOF

cat <<EOF > /etc/uci-defaults/99-arp-link
#!/bin/sh
ln -sf /etc/acl_arp.json /usr/share/rpcd/acl.d/arp.json
/etc/init.d/rpcd restart
exit 0
EOF

chmod +x /etc/uci-defaults/99-arp-link
sh /etc/uci-defaults/99-arp-link

uci add_list rpcd.@login[0].acl='arp_access'
uci commit rpcd
/etc/init.d/rpcd restart
```

**Note**: This is optional if you're using `network_mode: host` in Docker.

## Development

### Backend
- Go
- Dependencies: zeroconf, go-cache, standard library
- Compile: `cd backend && go build`

### Frontend  
- Node.js
- React, TypeScript, Vite
- Install: `cd frontend && npm install`
- Dev server: `npm run dev` (backend target: `API_PROXY_TARGET`, default `http://localhost:8189`)
- Build: `npm run build`
- Test: `npm test`, lint: `npm run lint`, type check: `npm run typecheck`

## License

MIT
