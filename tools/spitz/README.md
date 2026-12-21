# Rayhunter on the GL.iNet Spitz AX

This directory adds an LTE diagnostic recorder and an optional boot service for a GL-X3000NR with a Quectel RM520N-GL. It reads the stock USB diagnostic port on the router and writes QMDL files that Rayhunter can analyse. The reference installation pairs this recorder with EFF’s standalone Linux AArch64 `rayhunter-check` v0.13.0. [EFF release and checksums](https://github.com/EFForg/rayhunter/releases/tag/v0.13.0)

The recorder accepts plain DIAG logs and logs inside a single [eight-byte multi-radio header](https://github.com/lukejenkins/cellular/blob/main/diag-encapsulations-and-oracles.md#52-0x98--the-multi-radio-wrapper) (`0x98`). It checks the outer frame checksum before removing the header, validates the LTE record, then writes plain QMDL with a fresh checksum. Earlier builds counted wrapped messages as `other_frames` and could produce an empty file even on a registered modem.

## Automatic monitoring

The optional service uses stock OpenWrt `procd` on GL.iNet firmware 4.7.4. It waits for the USB port, records up to 60 seconds, restores the diagnostic settings and runs Rayhunter locally. Analysis starts fresh for each window. There are short gaps between windows and events spanning windows may be missed. This service opens no network listener, sends no notifications and makes no changes to the SIM, WAN or cellular data settings.

The installer needs root access. Put the verified recorder and checker in `/usr/local/lib/rayhunter-spitz` with mode 700 for that directory and both binaries. The supervisor checks both executable hashes on startup. Review and update the pins in `rayhunter-monitor` if you build different binaries. Install `rayhunter-monitor` as `/usr/local/lib/rayhunter-monitor` with mode 700 and `rayhunter.init` as `/etc/init.d/rayhunter` with mode 755. Keep all files owned by root.

```sh
/etc/init.d/rayhunter enable
/etc/init.d/rayhunter start
/etc/init.d/rayhunter status
/etc/init.d/rayhunter summary
```

The summary shows activity, the last completed window and any latest warning since boot. Timestamps are seconds since boot. Skipped messages are included in the total. Zero warnings cannot rule out surveillance. The working directory `/var/run/rayhunter` is private RAM. The service removes raw captures after processing and retains only the latest warning report as `warning.json`. Treat it as sensitive. Power loss clears these files.

The supervisor waits for 160 MiB of available memory and 32 MiB of free temporary space. If resources run low during a capture it discards that window. It retries ordinary device contention. Avoid forced kills.

If the summary says `needs-check`, stop the service. A marker blocks retries because the recorder could not confirm cleanup. With the diagnostic ports idle, have an operator verify the original LTE logging mask and serial port settings against the known baseline. Only after both match should the operator remove `/var/run/rayhunter/needs-check` and start the service. If the original settings are unknown, leave it stopped.

To turn off automatic startup and stop the current recording, run both commands and wait for `state=stopped` in the summary.

```sh
/etc/init.d/rayhunter disable
/etc/init.d/rayhunter stop
/etc/init.d/rayhunter summary
```

## Phone dashboard

The optional Spitz build of the original Rayhunter Svelte interface uses the monitor above. Connect to the Spitz's main Wi-Fi and open [http://192.168.8.1:8081/](http://192.168.8.1:8081/). The stock web server already uses port 8080 on the reference router. The dashboard starts separately under `procd` and binds only to `br-lan` at the stated IPv4 address. It requires the default LAN subnet `192.168.8.0/24`. No port forwarding or internet service is needed.

Anyone on that LAN can read recording progress, recent counts, warnings, cached RSSI when available and system statistics. Use this HTTP interface on a trusted private network. An independent owner code is needed to stop or start monitoring. Enter it only on the intended router. These buttons leave the boot setting unchanged. Stopping discards the current partial window. Both services run on the Spitz, so closing the browser leaves recording active.

Expand a row in **History** for a downloadable JSON summary. The dashboard remembers the last 60 observed windows in memory, starting with the latest one available when the web process starts. The most recent warning counts remain visible from the monitor until reboot or replacement by a newer warning. The web adapter reads only aggregate fields and the size of the current file. Raw recordings, detailed warning reports, system logs and router configuration stay off the web interface.

### Building the Spitz variant

From the checkout root, use Node.js with npm and Go 1.23 or later. The standard web build is still the default.

```sh
(cd daemon/web && npm ci && npm test && VITE_SPITZ=1 npm run build)
(cd tools/spitz/web && go test ./... && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
    go build -trimpath -buildvcs=false -ldflags='-s -w -buildid=' -o /tmp/rayhunter-web .)
```

On the matching router, place the executable and `daemon/web/build/{index.html.gz,favicon.png,rayhunter_text.png,rayhunter_orca_only.png}` in `/usr/local/lib/rayhunter-web/`. Use root ownership, mode 700 for the directory and executable, and 600 for data. For optional controls, generate a separate random 16-character lowercase alphanumeric code on a trusted computer. Store its SHA-256 digest (hash the code without a newline) as 64 hexadecimal characters in `control.sha256` in that directory. Keep the actual code private. Omit the digest for read-only operation.

Check port 8081 is available. Install `tools/spitz/web/rayhunter-web.init` as root-owned `/etc/init.d/rayhunter-web` with mode 755. Verify the files before enabling. Restart the web service after any asset or code change.

```sh
/etc/init.d/rayhunter-web enable
/etc/init.d/rayhunter-web start
/etc/init.d/rayhunter-web status
```

To remove dashboard access while leaving monitoring active, run `/etc/init.d/rayhunter-web disable` and `/etc/init.d/rayhunter-web stop`.

## Pushover alerts

The optional `rayhunter-pushover` service watches the automatic monitor's latest checked warning. With internet access and a correct clock, the Spitz sends an outbound HTTPS notification to [Pushover](https://pushover.net/api). Your phone can be on another network. The dashboard remains on the LAN. The service opens no ports and leaves connection selection and mobile data settings alone.

The message says “Your router detected a Rayhunter warning. Review the local dashboard.” Pushover receives the app token, user key, device name, title and fixed message. Capture files, subscriber details and cell identifiers stay on the router. Use your own account and a dedicated [application token](https://pushover.net/apps/build). If the selected device is renamed or disabled, [Pushover can deliver to other active devices on that account](https://pushover.net/api#identifiers).

Build with Go 1.23 or later from the checkout root.

```sh
(cd tools/spitz/pushover && go test ./... && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
    go build -trimpath -buildvcs=false -ldflags='-s -w -buildid=' -o /tmp/rayhunter-pushover .)
```

Install the executable in `/usr/local/lib/rayhunter-pushover/` with root ownership and mode 700 for both the directory and executable. Install `tools/spitz/pushover/rayhunter-pushover.init` as `/etc/init.d/rayhunter-pushover` with root ownership and mode 755. Use a private editor or encrypted transfer to provision a root-owned mode 600 file named `credentials.json` inside the service directory. It must contain a JSON object with three string fields, `token`, `user` and `device`. Verify the phone's exact registered name with [Pushover](https://pushover.net/). Keep keys out of shell arguments, console logs and the checkout.

```sh
/etc/init.d/rayhunter-pushover enable
/etc/init.d/rayhunter-pushover start
/etc/init.d/rayhunter-pushover status
/etc/init.d/rayhunter-pushover summary
```

When `Paired` is true the local file passed format and permission checks. Run `/etc/init.d/rayhunter-pushover test_push` once to request a labelled test. Check the summary again after a few seconds. An `accepted` result means Pushover queued the message. Check the phone separately.

The service polls every five seconds. It ignores old warnings at pairing, alerts on the first new warning and combines further warnings for five minutes. During outages or HTTP 5xx errors it retries the newest pending warning with increasing delays of 30 seconds to five minutes. Pending items expire after 24 hours or a reboot. Service restarts retain the pending state in RAM. A rejection or ambiguous result stops retries for that event. A crash during a send can lose an alert, and retries after a server failure can duplicate one. Treat an alert as a reason to check the dashboard. Silence cannot establish safety.

To stop notifications without affecting the monitor or dashboard, run `/etc/init.d/rayhunter-pushover disable` and `/etc/init.d/rayhunter-pushover stop`. Revoke the dedicated app token if you retire the router.

### Optional SIM fallback for notifications

On the stock GL-X3000NR running 4.7.4, the optional `cellular` helper can send a warning or a requested test when the **Ethernet WAN cable is disconnected**. The LAN ports can stay connected. If the WAN cable has a link but its upstream internet is broken, the notifier waits for connectivity. A working Wi-Fi uplink also takes priority over dialing.

This mode requires the registered home network on slot 1, a compatible active IPv4 data context, no competing cellular profile or session, and the stock interfaces and tools. It refuses roaming. The helper uses the existing context without editing the APN, saved SIM, WAN or multi-WAN settings. It closes the data session after each attempt. Keep ordinary mobile broadband disabled in the GL.iNet settings if you want notification-only data use.

The helper blocks forwarding and unmarked traffic on the modem interface before dialing. It obtains a private DHCP lease and installs a temporary route for the notifier's marked and device-bound DNS and HTTPS sockets. The sender resolves only the Pushover API name, checks the server certificate using the system clock and sends the usual fixed message. The helper skips dialing if the clock predates its installation. After a long time without power, connect WAN for time sync if the date is wrong.

Build the Linux notifier as above. Run `python3 -B tools/spitz/pushover/test-cellular.py` on the build host for the offline scenarios. On the router, check the date and install `tools/spitz/pushover/cellular` as a root-owned mode 700 file next to the executable. Install the startup script at the same time or later so the stock boot-time fallback has a recent timestamp. Keep an accurate clock. Never place Pushover credentials in the helper.

The normal warning grouping still applies. A failed mobile connection can get one more dial for the same warning, with at least two minutes between attempts. A test gets one dial. A queued alert can still go over Ethernet when it returns. Cellular charges can include connection setup and minimum billing increments. For the last attempt, check `/var/run/rayhunter-pushover/mobile-status` as root. A value of `cleanup=0` means the helper could not confirm shutdown and blocks another session. Check the cellular state before resuming. To disable only this fallback, wait until the session has closed and move `cellular` out of the installation directory.

## Use on the router

For manual recording, stop any running monitor first and wait for it to release the port. In a root shell, change to the installed directory and read the modem status. This works without a SIM.

```sh
cd /usr/local/lib/rayhunter-spitz
sha256sum -c SHA256SUMS
./rayhunter-capture --status
```

For an ordinary LTE recording, put an active nano-SIM in the selected slot while the router is powered off. Power it back on and wait for cellular registration. Keep this shell connected for the capture. [GL.iNet setup guide](https://docs.gl-inet.com/router/en/4/user_guide/gl-x3000/#how-to-set-up-spitz-ax)

```sh
umask 077
session=$(mktemp -d /tmp/rayhunter-lte-XXXXXX) || exit 1
if ./rayhunter-capture --capture 60 "$session/lte.qmdl"; then
    if [ -s "$session/lte.qmdl" ]; then
        ./rayhunter-check --path "$session/lte.qmdl" --show-skipped --json "$session/report.json"
    else
        echo "No LTE signalling recorded in this interval."
    fi
fi
```

The recorder accepts 1–300 seconds and creates a new file. The output is limited to 8 MiB. It saves LTE RRC plus incoming and outgoing LTE EMM and ESM signalling. Other diagnostic traffic is discarded. Captures in `/tmp` disappear on reboot. Keep recordings and reports private because they may contain subscriber or cell identifiers. A zero-message report needs another recording during normal cellular use.

The capture command reads the current LTE log mask, adds any missing requested bits and verifies the resulting mask. On normal stop or a handled interruption, it reads the mask again and restores its prior value if it still owns the change. Its closing summary gives the mask and terminal results. Unexpected replies or an occupied diagnostic port stop the operation. Keep one diagnostic client active at a time. The command runs in the foreground. An abrupt power loss or a forced kill can prevent its cleanup.

## Build

Build on Linux with a C11 compiler, or cross-compile for the stock router from this directory. The cross build used Zig 0.14.1.

```sh
zig cc -target aarch64-linux-musl -static -Os -s -std=c11 -Wall -Wextra -Werror \
    rayhunter-capture.c -o rayhunter-capture
python3 -B test-capture.py
```

For the analyser, use the `rayhunter-check-linux-aarch64/rayhunter-check` member of EFF’s `rayhunter-v0.13.0-linux-aarch64.zip`. The release ZIP SHA-256 is `dc81d8d6610c3785f7959d23541e109d7191f53c3d8752192cb9e8183e269267`. The checker SHA-256 is `40ec7dd9574f98820cf8c14d4716021f0f2b8c1b60676b7ab41ab5ecd7a0b9de`. [EFF v0.13.0 assets](https://github.com/EFForg/rayhunter/releases/tag/v0.13.0)

The target case uses USB device `2c7c:0801`, interface 00, at `/dev/ttyUSB0`. Network data can continue through the modem’s PCIe interface. The recorder runs on the OpenWrt host. It requires no modification to the modem firmware. Its LTE output is intended for the separate analyser. A live alerting daemon, a web interface and standalone 5G analysis are outside this manual workflow. [Quectel USB interface guide](https://www.quectel.com/content/uploads/2024/04/Quectel_UMTS_LTE_5G_Linux_USB_Driver_User_Guide_V3.2.pdf#page=16)
