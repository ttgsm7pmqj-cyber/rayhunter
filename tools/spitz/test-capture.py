#!/usr/bin/env python3
"""Exercise the real serial reader and mask transaction against a PTY modem."""

import binascii
import errno
import fcntl
import hashlib
import os
from pathlib import Path
import pty
import select
import signal
import struct
import subprocess
import sys
import tempfile
import termios
import time
import unittest


VERSION = b"\x00"
LTE_BITS = 245
LTE_BYTES = (LTE_BITS + 7) // 8
LTE_ITEMS = (0xC0, 0xE2, 0xE3, 0xEC, 0xED)
RRC = bytes.fromhex(
    "100023002300c0b000000000000000001a0f400f400101001307000000000b0000000002001015"
)
GET_MASK = bytes.fromhex("73000000040000000b000000")


def reflect(value, width):
    return int(f"{value:0{width}b}"[::-1], 2)


def crc16(payload):
    reflected = bytes(reflect(byte, 8) for byte in payload)
    return reflect(binascii.crc_hqx(reflected, 0xFFFF), 16) ^ 0xFFFF


def frame(payload):
    wire = payload + struct.pack("<H", crc16(payload))
    return wire.replace(b"\x7d", b"\x7d\x5d").replace(b"\x7e", b"\x7d\x5e") + b"\x7e"


def mask_reply(operation, mask, bits=LTE_BITS):
    return struct.pack("<IIIII", 0x73, operation, 0, 11, bits) + mask


def set_mask(mask):
    return struct.pack("<IIII", 0x73, 3, 11, LTE_BITS) + mask


def add_lte_mask(mask):
    result = bytearray(mask)
    for item in LTE_ITEMS:
        result[item // 8] |= 1 << (item % 8)
    return bytes(result)


def nas_frame(code, prefix=b""):
    # A small NAS record with body bytes that force HDLC escaping.
    return frame(prefix + struct.pack("<BBHHHQ", 0x10, 0, 19, 19, code, 0) + b"\x01\x0f\x00\x00\x07\x7d\x7e")


class SerialModem:
    def __init__(self, testcase, args):
        self.case = testcase
        self.master, self.slave = pty.openpty()
        self.original_tty = self.tty_state()
        self.unread = b""
        self.process = subprocess.Popen(
            [testcase.binary, *args],
            env={**os.environ, "RAYHUNTER_CAPTURE_TEST_PTY": os.ttyname(self.slave)},
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
        )
        testcase.addCleanup(self.close)

    def tty_state(self):
        attrs = termios.tcgetattr(self.slave)
        if sys.platform == "darwin":
            attrs[3] &= ~termios.PENDIN  # Managed by the Darwin PTY.
        return attrs

    def close(self):
        if self.process.poll() is None:
            self.process.kill()
            self.process.communicate(timeout=3)
        os.close(self.master)
        os.close(self.slave)

    def expect(self, payload):
        deadline = time.monotonic() + 4
        while b"\x7e" not in self.unread:
            remaining = deadline - time.monotonic()
            ready, _, _ = select.select([self.master], [], [], max(0, remaining))
            if not ready:
                details = self.process.communicate(timeout=1) if self.process.poll() is not None else ""
                self.case.fail(f"Expected request {payload[:16].hex()} but received none {details}")
            self.unread += os.read(self.master, 8192)
        packet, self.unread = self.unread.split(b"\x7e", 1)
        self.case.assertEqual(packet + b"\x7e", frame(payload))

    def respond(self, payload, fragment=False):
        self.write(frame(payload), fragment)

    def write(self, stream, fragment=False):
        if fragment:
            for offset in range(0, len(stream), 7):
                self.write(stream[offset:offset + 7])
                time.sleep(0.005)
            return
        while stream:
            stream = stream[os.write(self.master, stream):]

    def version(self):
        self.expect(VERSION)
        self.respond(VERSION + bytes(54), fragment=True)

    def get(self, mask, bits=LTE_BITS):
        self.expect(GET_MASK)
        self.respond(mask_reply(4, mask, bits), fragment=True)

    def apply(self, mask, short=False):
        self.expect(set_mask(mask))
        self.respond(mask_reply(3, mask)[:12] if short else mask_reply(3, mask))

    def finish(self, code):
        out, err = self.process.communicate(timeout=8)
        self.case.assertEqual(self.process.returncode, code, (out, err))
        self.case.assertEqual(self.tty_state(), self.original_tty)
        self.case.assertEqual(self.unread, b"")
        self.case.assertEqual(select.select([self.master], [], [], 0)[0], [])
        return out, err


class TestCapture(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        directory = tempfile.TemporaryDirectory(
            prefix="spitz-pty-", dir=os.environ.get("RAYHUNTER_CAPTURE_TEST_TMPDIR"),
        )
        cls.addClassCleanup(directory.cleanup)
        cls.root = Path(directory.name)
        cls.binary = cls.root / "rayhunter-capture-test"
        source = Path(__file__).with_name("rayhunter-capture.c")
        subprocess.run(
            ["cc", "-std=c11", "-Wall", "-Wextra", "-Werror", "-O2",
             "-DRAYHUNTER_CAPTURE_TEST", str(source), "-o", cls.binary],
            check=True,
        )
        original = bytearray(LTE_BYTES)
        original[0] = 0x21
        original[-1] = 0xE4  # Include padding bits the helper must preserve byte for byte.
        original[0xE2 // 8] |= 1 << (0xE2 % 8)
        cls.original = bytes(original)
        cls.applied = add_lte_mask(original)

    def begin_capture(self, modem):
        modem.version()
        modem.get(self.original)
        modem.get(self.original)
        modem.apply(self.applied)
        modem.get(self.applied)

    def restore_original(self, modem):
        modem.get(self.applied)
        modem.apply(self.original, short=True)
        modem.get(self.original)

    def test_status_sends_only_version_and_get(self):
        modem = SerialModem(self, ["--status"])
        modem.version()
        modem.get(self.original)
        out, err = modem.finish(0)
        self.assertEqual(err, "")
        self.assertIn("version=verified lte_mask_bits=245 lte_mask_enabled_bits=4", out)
        self.assertIn("mask=untouched termios=verified_original file=none", out)

    def test_status_bad_length_preserves_state_and_stops(self):
        modem = SerialModem(self, ["--status"])
        modem.version()
        modem.expect(GET_MASK)
        modem.respond(b"\x15" + GET_MASK + b"\x00" * 4)
        out, err = modem.finish(1)
        self.assertIn("lte_config_reply opcode=0x15 payload_bytes=17", err)
        self.assertIn("read_lte_mask:", err)
        self.assertIn("mask=untouched termios=verified_original file=none", out)

    def test_capture_selects_framed_lte_and_restores_mask(self):
        output = self.root / "filtered.qmdl"
        modem = SerialModem(self, ["--capture", "1", output])
        self.begin_capture(modem)
        golden = frame(RRC)
        self.assertEqual(
            hashlib.sha256(golden).hexdigest(),
            "991e0687dc15b0325f7a8287680df33d239a108912ba865d0ccace5af8ad6b40",
        )
        accepted = golden + b"".join(nas_frame(code) for code in (0xB0E2, 0xB0E3, 0xB0EC, 0xB0ED))
        bad_crc = golden[:8] + b"\x10" + golden[9:]
        bad_length = frame(RRC[:4] + b"\x01" + RRC[5:])
        bad_rrc_header = frame(RRC[:-4] + b"\x00" + RRC[-3:])
        other = frame(RRC[:6] + b"\xeb\x11" + RRC[8:])
        modem.write(b"\x7e" + bad_crc + b"\x7d\x00\x7e" + other + bad_length + bad_rrc_header + accepted,
                    fragment=True)
        self.restore_original(modem)
        out, err = modem.finish(0)
        self.assertEqual(err, "")
        self.assertIn("capture_mask=verified bits_added=4", out)
        self.assertIn("stop=duration frames=5", out)
        self.assertIn("bad_frames=2 bad_logs=2 other_frames=1 rrc=1 esm_in=1 esm_out=1 emm_in=1 emm_out=1", out)
        self.assertIn("mask=verified_original termios=verified_original file=valid_prefix", out)
        self.assertEqual(output.read_bytes(), accepted)
        self.assertEqual(output.stat().st_mode & 0o777, 0o600)

    def test_multi_radio_logs_are_saved_as_plain_qmdl(self):
        output = self.root / "wrapped.qmdl"
        modem = SerialModem(self, ["--capture", "1", output])
        self.begin_capture(modem)
        prefix = bytes.fromhex("98 01 00 00 01 00 00 00")
        codes = (0xB0E2, 0xB0E3, 0xB0EC, 0xB0ED)
        wrapped = frame(prefix + RRC)
        bad_crc = wrapped[:1] + b"\x02" + wrapped[2:]
        malformed = frame(prefix + RRC[:-1]) + frame(prefix + b"\x10")
        ignored = (frame(prefix + prefix + RRC) + frame(b"\x80" + prefix[1:] + RRC)
                   + frame(prefix + b"\x79") + nas_frame(0xB0EB, prefix))
        truncated = b"".join(frame(prefix[:i]) for i in range(1, len(prefix) + 1))
        valid = wrapped + b"".join(nas_frame(code, prefix) for code in codes) + frame(RRC)
        modem.write(bad_crc + malformed + ignored + truncated + valid, fragment=True)
        self.restore_original(modem)
        out, err = modem.finish(0)
        self.assertEqual(err, "")
        self.assertIn("stop=duration frames=6", out)
        self.assertIn("bad_frames=1 bad_logs=10 other_frames=4 rrc=2 esm_in=1 esm_out=1 emm_in=1 emm_out=1", out)
        self.assertIn("mask=verified_original termios=verified_original file=valid_prefix", out)
        self.assertEqual(output.read_bytes(), frame(RRC) + b"".join(nas_frame(c) for c in codes) + frame(RRC))

    def test_refuses_mask_with_wrong_length_without_creating_file(self):
        output = self.root / "unsupported.qmdl"
        modem = SerialModem(self, ["--capture", "1", output])
        modem.version()
        modem.get(self.original[:-1])
        out, err = modem.finish(1)
        self.assertIn("read_lte_mask:", err)
        self.assertIn("opcode=0x73 payload_bytes=50 op=4 status=0 equipment=11 mask_bits=245", err)
        self.assertIn("mask=untouched termios=verified_original file=none", out)
        self.assertFalse(output.exists())

    def test_existing_file_is_preserved(self):
        output = self.root / "keep.qmdl"
        output.write_bytes(b"previous capture")
        modem = SerialModem(self, ["--capture", "1", output])
        modem.version()
        modem.get(self.original)
        out, err = modem.finish(1)
        self.assertIn("output:", err)
        self.assertIn("mask=untouched termios=verified_original file=none", out)
        self.assertEqual(output.read_bytes(), b"previous capture")

    def test_concurrent_mask_divergence_is_preserved(self):
        output = self.root / "diverged.qmdl"
        modem = SerialModem(self, ["--capture", "1", output])
        self.begin_capture(modem)
        foreign = bytes([self.applied[0] ^ 0x80]) + self.applied[1:]
        modem.get(foreign)
        out, err = modem.finish(1)
        self.assertEqual(err, "")
        self.assertIn("stop=duration frames=0", out)
        self.assertIn("mask=diverged termios=verified_original", out)

    def test_signal_during_set_still_verifies_and_restores(self):
        output = self.root / "interrupt.qmdl"
        modem = SerialModem(self, ["--capture", "1", output])
        modem.version()
        modem.get(self.original)
        modem.get(self.original)
        modem.expect(set_mask(self.applied))
        modem.process.send_signal(signal.SIGTERM)
        self.restore_original(modem)
        out, err = modem.finish(128 + signal.SIGTERM)
        self.assertIn("set_lte_mask:", err)
        self.assertIn("mask=verified_original termios=verified_original", out)

    def test_already_enabled_needs_no_set(self):
        output = self.root / "already-enabled.qmdl"
        modem = SerialModem(self, ["--capture", "1", output])
        modem.version()
        modem.get(self.applied)
        modem.get(self.applied)
        modem.get(self.applied)
        out, err = modem.finish(0)
        self.assertEqual(err, "")
        self.assertIn("capture_mask=verified bits_added=0", out)
        self.assertIn("mask=verified_original termios=verified_original", out)

    def test_holds_advisory_lock(self):
        modem = SerialModem(self, ["--status"])
        modem.expect(VERSION)
        with self.assertRaises(OSError) as caught:
            fcntl.flock(modem.slave, fcntl.LOCK_EX | fcntl.LOCK_NB)
        self.assertIn(caught.exception.errno, (errno.EACCES, errno.EAGAIN))
        modem.respond(VERSION + bytes(54))
        modem.get(self.original)
        modem.finish(0)


if __name__ == "__main__":
    unittest.main()
