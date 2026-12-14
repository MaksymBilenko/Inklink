# Install Inklink on MikroTik RouterOS

RouterOS can download Inklink directly from GitHub Container Registry (GHCR). Run the commands below in the **RouterOS terminal**. You don't need Docker, a separate computer to download the image, or a GitHub login.

## 1. Check the router

```routeros
/system/resource/print
/system/package/print where name="container"
/system/device-mode/print
/disk/print
/interface/bridge/print
```

You need RouterOS v7 with the matching `container` package enabled, container mode allowed, and enough free RAM and disk space to download and extract the image. Prefer external storage. RouterOS selects the matching image for ARM64, ARMv7 or x86-64/CHR. Check the [MikroTik container prerequisites](https://manual.mikrotik.com/docs/containers/) if needed. Enabling container mode may require physical confirmation and a reboot.

Replace these **example** values throughout the guide:

| Setting | Example | Notes |
| --- | --- | --- |
| Router address | `192.168.1.1` | Management IP and LAN gateway |
| Inklink address | `192.168.1.50/24` | Unused static address on the trusted LAN, outside the DHCP pool |
| LAN bridge | `bridge` | Use the same LAN/VLAN as the iPhone, never the WAN |
| Container interface | `veth-inklink` | A dedicated virtual Ethernet interface |
| Disk | `usb1` | Mounted RouterOS storage |
| Optional printer | `192.168.1.40` | Use a DHCP reservation if setting a fixed address |

## 2. Connect the container to the LAN

For a new installation on a simple untagged LAN:

```routeros
/interface/veth/add name=veth-inklink address=192.168.1.50/24 gateway=192.168.1.1
/interface/bridge/port/add bridge=bridge interface=veth-inklink
```

On a VLAN-filtering bridge, configure the port for the trusted client VLAN according to your network design. A NAT-only container subnet or TCP port forwarding alone will not carry Bonjour multicast. If reusing an existing container interface, **skip both commands** and stop the old container before starting Inklink. Never run two containers on the same virtual interface at once.

## 3. Pull Inklink directly from GHCR

Check your [container registry settings](https://manual.mikrotik.com/docs/cli-reference/container/config/) first:

```routeros
/container/config/print
```

**These settings are router-wide.** Note the existing `registry-url` and `tmpdir` so you can restore them after the pull. Don't switch registries with another registry's credentials configured. The public Inklink image needs no username or password. Avoid updating other containers while GHCR is selected.

Set the registry and temporary extraction directory, then add Inklink with a new, empty root directory. If `tmpdir` already points to suitable external storage, omit that option.

```routeros
/container/config/set registry-url=https://ghcr.io tmpdir=usb1/pull
/container/add name=inklink remote-image=maksymbilenko/inklink:latest interface=veth-inklink root-dir=usb1/inklink start-on-boot=yes logging=yes
/container/print where name="inklink"
```

The registry hostname is already in `registry-url`, so `remote-image` contains only the repository and tag. Use `:latest` for the latest build from `main` or `:sha-<full commit SHA>` to pin a build.

Wait for `S` (stopped) before starting. `E` means the image is still downloading or extracting. For `F` (failed), check `/log/print where topics~"container"`, DNS, outbound HTTPS, the router clock and available storage. After a successful pull, restore the previous global settings if other containers use them. If `registry-url` was empty, restore it with `/container/config/set registry-url=""`.

## 4. Configure and start

Inklink discovers printers automatically. If your printer doesn't advertise IPP reliably, optionally set its fixed address **before** starting:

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
- After verification, you can turn off container logging with `/container/set [find where name="inklink"] logging=no`.

Inklink uses plain HTTP and IPP. Do not expose TCP 8631 to the internet or guest networks. By default the dashboard is accessible to the selected subnet. Manual dashboard preferences are in memory unless `-state` points to a writable mounted directory. Fixed `-printer` arguments are kept by RouterOS across restarts.

## Upgrade or roll back

Restarting the container does **not** fetch a newer image. For a registry installation, note the current working [image tag](../README.md#container-publishing) for rollback and back up any external state. Select GHCR again as in step 3. When no jobs are active, stop Inklink:

```routeros
/container/stop [find where name="inklink"]
/container/print where name="inklink"
```

Wait for `S`, then pull and extract the new image on the router:

```routeros
/container/repull [find where name="inklink"] remote-image=maksymbilenko/inklink:latest
/container/print where name="inklink"
```

Once the container returns to `S`, restore any previous registry settings, run `/container/start [find where name="inklink"]` and repeat step 5. To roll back, repeat the same procedure with the previous `:sha-<full commit SHA>` instead of `:latest`.

**Migrating an existing file-based installation?** Keep the old container for rollback. Follow step 3 with a different name, a new root directory, the existing virtual interface and `start-on-boot=no`. Reapply the old arguments and mounts. Stop the old container before starting the new one. After a successful test, disable autostart on the old container and enable it on the new one. If verification fails, stop the new container and restart the old one.
