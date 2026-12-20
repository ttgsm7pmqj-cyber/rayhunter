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
