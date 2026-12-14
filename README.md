# Inklink

[![Container images](https://github.com/MaksymBilenko/Inklink/actions/workflows/images.yml/badge.svg)](https://github.com/MaksymBilenko/Inklink/actions/workflows/images.yml)

Print from an iPhone or iPad to a compatible network printer, even if it doesn't advertise AirPrint. Inklink discovers IPP printers, publishes them over Bonjour, and streams print jobs to them. Its web dashboard shows printer status, paper and supplies.

One static Go binary. The `scratch` container is about 7–8 MB and needs no CUPS, Avahi, shell, printer drivers or external web assets.

**Install:** [Linux Docker](#linux-docker) · [MikroTik RouterOS](docs/routeros.md) · [Static Linux binary](#static-binary) · [Build from source](#build-from-source)

**Image:** `ghcr.io/maksymbilenko/inklink:latest` · Linux `amd64`, `arm64` and `arm/v7`

**Network:** use a trusted private IPv4 LAN. Printing and the dashboard use plain HTTP/IPP. Never expose the service to the internet.

## Check the printer first

Inklink is a **driverless bridge**, not a universal printer driver. Check the device URI in your existing CUPS setup. `ipp://...` is promising; `usb://`, `socket://`, `lpd://` and `smb://` are not direct substitutes.

| Printer input | What happens |
| --- | --- |
| IPP with `image/urf` (Apple Raster) | Streams the document unchanged. The printer may already support AirPrint. |
| IPP with compatible `image/pwg-raster` | Offers Apple Raster and converts its headers as the job streams. Requires `sgray_8` and an advertised square DPI resolution. Color also requires `srgb_8`. No page bitmap or disk spool. |
| IPP with PDF but neither of the above | Advertises PDF and `URF=none`. Only works if the client sends a supported format. Some iOS versions/apps may not list or print to the queue. |
| USB, raw TCP/9100, LPD, SMB, IPPS-only, authenticated queues or vendor-specific drivers | Not directly supported. An existing IPP print server with a suitable driver can be the upstream printer instead. |

There is no PDF renderer, resampling, color conversion, or conversion to PCL/PostScript. Raster conversion supports 8-bit sGray and 24-bit sRGB with no outer IPP compression. The printer must accept chunked HTTP uploads for converted jobs. Paper handling, finishing and job scheduling are up to the printer.

## Installation

Put Inklink and the iPhone on the same trusted IPv4 subnet. Allow UDP 5353 multicast and TCP 8631 on that LAN only. Inklink needs to reach the printer's IPP port (usually TCP 631). Wi-Fi client isolation and multicast filtering can block discovery.

For MikroTik, follow the [RouterOS installation and upgrade guide](docs/routeros.md). The following commands are for **Linux Docker**.

### Linux Docker

Find your LAN interface with `ip -br -4 addr`. Replace `br-lan` below with its name, for example `eth0`. Do not choose the WAN or a Docker virtual bridge.

```sh
docker pull ghcr.io/maksymbilenko/inklink:latest
docker run -d --name inklink --restart unless-stopped \
  --network host --read-only --cap-drop ALL \
  --security-opt no-new-privileges \
  ghcr.io/maksymbilenko/inklink:latest -iface br-lan
docker logs inklink
```

Open `http://<LAN-IP>:8631/` using the address in the logs. [Print your first page](#connect-and-print). The example needs no writable storage. Add `-printer 192.168.1.40` after the interface to always check a fixed printer in addition to discovery. See [configuration](#configuration) for access controls and persistent settings.

To update, pull the new image, run `docker stop inklink && docker rm inklink`, then repeat `docker run` with the same options and volume. Without `-state`, manual preferences are lost on restart.

The runtime user is **65532:65532**. No privileged mode or USB access is required. Ordinary Docker port publishing on a NAT bridge doesn't carry Bonjour. On platforms without Linux host networking, give the container its own LAN address using macvlan or a bridged virtual Ethernet interface, and select the interface name **inside** the container (often `eth0`).

### Static binary

With Go 1.26+ and Make on your build machine:

```sh
git clone https://github.com/MaksymBilenko/Inklink.git
cd Inklink
make build ARCH=arm64      # or ARCH=amd64, or ARCH=arm GOARM=7
# Copy dist/inklink-linux-arm64 to the router, then run as an unprivileged user:
./inklink-linux-arm64 -iface br-lan
```

### Build from source

From the cloned repository run `docker build -t inklink:local .` and use `inklink:local` instead of the GHCR image in the run command above. To build for an ARM64 Linux router and transfer only the final image:

```sh
# On the build machine (use linux/arm/v7 for 32-bit ARMv7 or linux/amd64 for x86-64)
docker buildx build --platform linux/arm64 --load -t inklink:local .
docker save inklink:local | gzip > inklink.tar.gz
# Copy the archive to the router, then on the router:
docker load -i inklink.tar.gz
# Run the docker run command above; no build tools needed on the router.
```

## Connect and print

1. Open `http://<router-LAN-IP>:8631/` using the numeric address printed at startup. The dashboard is embedded and needs no internet connection.
2. Inklink browses `_ipp._tcp.local.` on startup and every minute. It checks each queue with IPP Get-Printer-Attributes and shares compatible ones automatically. If discovery is unavailable, choose **Add printer** and enter `192.168.1.40` or a full queue such as `ipp://192.168.1.40:631/printers/Office`. Enter the printer's IP, not its web admin URL.
3. On the iPhone choose **Share → Print → Printer** and select the name ending in `(Inklink xxxx)`. Print one test page before retiring the old container. A printer already offering AirPrint may appear twice; use **Stop sharing** for unnecessary duplicates.
4. **Recent activity** reports upstream acceptance or failure, not whether paper came out. Devices that fail the periodic IPP probe are withdrawn until the next successful check. **Rescan** retries immediately.

### Paper, supplies and specifications

The printer card displays **Loaded paper** and **Ink & supplies**. Open **Printer details** to see printer-reported resolution, rated speed, queue depth, tray capacities, default paper and supported media. Readings refresh with the existing one-minute IPP probe. Use **Rescan** to refresh after refilling a tray or replacing a cartridge. The API exposes the same data in `printers[].details` at `/api/status`.

- Loaded paper comes from `media-col-ready` (per tray when available), falling back to `media-ready`. This can be the tray setting on the printer, not a physical sensor reading. The printer's default size and supported sizes are never used as proof of what is loaded.
- Ink and toner percentages come from `printer-supply` or CUPS `marker-*` attributes. Waste containers show **percent full**, not remaining ink. Unknown readings are not treated as zero. Warnings such as low supplies, paper jams and open covers come from IPP printer-state reasons.
- If a value is missing, the printer or intermediate queue may not expose it over IPP. Inklink doesn't query SNMP or scrape device web pages. It doesn't override print settings or force a paper size on the iPhone. AirPrint clients still get the printer's original media attributes.

### Configuration

| Flag | Default | Purpose |
| --- | --- | --- |
| `-iface br-lan` | auto if unambiguous | Select the interface's first private IPv4 address. Explicit `-iface lo` is local testing only, without mDNS. |
| `-port 8631` | `8631` | Shared TCP port for the dashboard and IPP queues. |
| `-auto=false` | auto-share on | Discover and probe, but wait for manual approval to publish newly discovered queues. |
| `-printer 192.168.1.40` | none | Repeatable fixed IPP endpoint. Defaults to `:631/ipp/print`. Only this flag may target another routed private subnet or loopback. |
| `-admin 192.168.1.20` | entire selected subnet | Restrict the dashboard and its API to one LAN client. Does not restrict printing. |
| `-state /data/printers.json` | memory only | Save manual addresses and sharing preferences across restarts. The parent directory must exist and be writable. |

For persistent settings, add `-v /path/on/router:/data` **before** the image name and `-state /data/printers.json` **after** it. Make the mounted directory writable by UID 65532. Settings are written by atomic rename; mount a directory, not just a file. No documents or job names are saved. The last 12 submission results live in memory only. Use DHCP reservations: printer identity and preferences use the queue IP, port and path.

**Security:** plain IPP and HTTP, no TLS or user authentication. Anyone on the selected subnet can submit, query or cancel jobs. By default they can also change settings. Use a trusted LAN, `-admin` and firewall rules, not public port forwarding. Discovery trusts LAN announcements; `-auto=false` is useful when you want to check each destination first. The bridge doesn't follow HTTP redirects or accept IPP administrative or URL-fetch operations.

## Verify and troubleshoot

```sh
curl http://192.168.1.1:8631/api/status
# From a Linux client on the same LAN, if Avahi tools are installed:
avahi-browse -rt _ipp._tcp
# With CUPS test tools, substitute the ID from /api/status:
ipptool -tv ipp://192.168.1.1:8631/ipp/QUEUE_ID get-printer-attributes.test
```

If the original CUPS container is still running, use a distinct TCP port. If mDNS can't bind, check for exclusive users of UDP 5353 or give Inklink a dedicated LAN IP. Discovery is IPv4, single-interface, not a multicast reflector or subnet scanner. Manual additions are limited to literal IPv4 addresses on the selected subnet. Up to 32 printers and six concurrent IPP requests are supported. Jobs are not retried automatically, to avoid duplicate pages.

## Container publishing

The [image workflow](.github/workflows/images.yml) runs `go mod verify`, `go vet`, race-enabled tests and a JavaScript syntax check. Pull requests also build all three platforms without signing in to GHCR or pushing images.

After checks pass, GitHub Actions uses its built-in `GITHUB_TOKEN` to publish a single multi-platform image at [ghcr.io/maksymbilenko/inklink](https://github.com/MaksymBilenko/Inklink/pkgs/container/inklink):

| Git event | Image tags |
| --- | --- |
| Push to `main` or manual run on `main` | `latest`, `sha-<full commit SHA>` |
| Push a version tag, e.g. `v1.2.3` | `v1.2.3`, `sha-<full commit SHA>` |

For a reproducible installation, use a specific image digest instead of `latest`. Inspect the platforms and digest with `docker buildx imagetools inspect ghcr.io/maksymbilenko/inklink:latest`.

**First publication:** GitHub may create the package as private even for a public repository. To allow anonymous pulls, the package owner must select **Package settings → Change visibility → Public**. Otherwise use `docker login ghcr.io` or `podman login ghcr.io` with a GitHub account that has package access and a classic personal access token with `read:packages`. Never include the token in an image, router command or repository file.

## Development checks

```sh
make test       # vet, race detector, simulated IPP exchange, raster and DNS tests
make test-lan   # Linux: unshare, iproute2, sysctl, unprivileged user namespaces
```

`test-lan` uses a private network namespace and a virtual Ethernet pair. It exercises multicast browsing, an actual HTTP printer probe, AirPrint subtype publication, a client query and a goodbye packet without contacting real printers. The test binary and cross-compiled releases go under `dist/`. See `THIRD_PARTY_NOTICES` for dependency licenses.
