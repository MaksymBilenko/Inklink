# Install Inklink on MikroTik RouterOS

This guide uses a single-platform image archive. Download it on a workstation, then upload it over SFTP. The router needs neither a registry password nor a change to its global container registry. The archive method was tested on RouterOS 7.25.1 ARM64 with an Epson L3250.

## 1. Check the router

Run in the RouterOS terminal:

```routeros
/system/resource/print
/system/package/print where name="container"
/system/device-mode/print
/disk/print
/interface/bridge/print
```

You need RouterOS v7 with the matching `container` package installed and enabled, container mode allowed, and a mounted disk with space for the archive and extracted files. Prefer external storage. If not configured, follow the [MikroTik container prerequisites](https://manual.mikrotik.com/docs/containers/) first. Enabling container mode may require physical confirmation and a reboot.

Replace these **example** values throughout the guide:

| Setting | Example | Notes |
| --- | --- | --- |
| Router address | `192.168.1.1` | Management IP and LAN gateway |
| Inklink address | `192.168.1.50/24` | Unused static address on the trusted LAN, outside the DHCP pool |
| LAN bridge | `bridge` | Use the same LAN/VLAN as the iPhone, never the WAN |
| Container interface | `veth-inklink` | A dedicated virtual Ethernet interface |
| Disk | `usb1` | Mounted RouterOS storage |
| Optional printer | `192.168.1.40` | Use a DHCP reservation if setting a fixed address |

## 2. Get the image on your workstation

Choose `linux/arm64` for ARM64, `linux/arm/v7` for a supported 32-bit ARMv7 device, or `linux/amd64` for x86-64/CHR. Check your CPU before choosing ARMv7. Do not copy a workstation's native image to a different architecture.

```sh
IMAGE=ghcr.io/maksymbilenko/inklink:latest
PLATFORM=linux/arm64
podman pull --platform "$PLATFORM" "$IMAGE"
podman save --format docker-archive -o inklink.tar "$IMAGE"
```

If the package is private, [sign in on the workstation](../README.md#container-publishing) before pulling. Alternatively, build from the repository with Docker Buildx; this writes a single-platform Docker archive directly:

```sh
docker buildx build --platform linux/arm64 -t inklink:local \
  --output type=docker,dest=inklink.tar .
```

Upload `inklink.tar` to `usb1` using WinBox **Files** or SFTP. Use your own SSH username and router address:

```text
$ sftp admin@192.168.1.1
sftp> put inklink.tar /usb1/inklink.tar
sftp> bye
```

## 3. Connect the container to the LAN

Use RouterOS commands from here on. For a new installation on a simple untagged LAN:

```routeros
/interface/veth/add name=veth-inklink address=192.168.1.50/24 gateway=192.168.1.1
/interface/bridge/port/add bridge=bridge interface=veth-inklink
```

On a VLAN-filtering bridge, configure the port for the trusted client VLAN according to your network design. A NAT-only container subnet or TCP port forwarding alone will not carry Bonjour multicast. If reusing an existing container interface, **skip both commands** and stop the old container before starting Inklink. Never run two containers on the same virtual interface at once.

## 4. Import and start

Use a new, empty root directory. Inklink normally selects its single private IPv4 interface automatically.

```routeros
/container/add name=inklink file=usb1/inklink.tar interface=veth-inklink root-dir=usb1/inklink start-on-boot=yes logging=yes
/container/print where name="inklink"
```

Wait for extraction to finish and the container to show `S` (stopped), not `E` (extracting) or `F` (failed). If your printer doesn't advertise IPP reliably, optionally set its fixed address **before** starting:

```routeros
/container/set [find where name="inklink"] cmd="-printer=192.168.1.40"
```

This keeps discovery enabled for other printers. For a custom queue use `cmd="-printer=ipp://192.168.1.40:631/printers/Office"`. `cmd` replaces the complete argument list. For example, to also restrict dashboard access to one computer, use `cmd="-printer=192.168.1.40,-admin=192.168.1.20"` on RouterOS 7.25.

```routeros
/container/start [find where name="inklink"]
/container/print where name="inklink"
/log/print where message~"inklink"
```

Look for `R` (running). The image runs as UID/GID 65532 and contains no shell. No privileged mode or USB device passthrough is needed.

## 5. Verify

- Visit **http://192.168.1.50:8631/** (the **container** IP, not the gateway). The status API is `/api/status`.
- Confirm the printer is ready and shared. On an iPhone connected to the same LAN, open a document and choose **Share → Print → Printer**. Select the `(Inklink xxxx)` entry.
- If the dashboard works but the iPhone can't see the queue, check the bridge port, wireless isolation and UDP 5353 multicast. If the printer is missing, verify its IPP address and port (usually TCP 631). See [printer compatibility](../README.md#check-the-printer-first).
- After verification, the uploaded `inklink.tar` is not needed for normal starts. Keep a copy off the router for reinstallation. You can turn off container logging with `/container/set [find where name="inklink"] logging=no`.

Inklink uses plain HTTP and IPP. Do not expose TCP 8631 to the internet or guest networks. By default the dashboard is accessible to the selected subnet. Manual dashboard preferences are in memory unless `-state` points to a writable mounted directory. Fixed `-printer` arguments are kept by RouterOS across restarts.

## Upgrade or roll back

1. Download the new image to a **different** archive name, e.g. `inklink-next.tar`. Record the current interface, arguments and mounts. Back up any external state separately.
2. Import it under a new name and root directory with `start-on-boot=no`. Use the same LAN interface and arguments. Wait for extraction to complete.
3. When no jobs are active, stop the old container and wait for `S` before starting the new one. Check the dashboard and print a test page.
4. If verification fails, stop the new container, wait for `S` and restart the old one. Otherwise disable the old container's `start-on-boot` and enable it for the new container. Do not leave both enabled on the same interface.
5. Keep the stopped container until rollback is no longer needed. Removing a RouterOS container can delete its root directory. When migrating from CUPS, separately back up printer configuration and driver files before removing it.
