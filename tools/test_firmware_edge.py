import json
import os
from pathlib import Path
import subprocess
import tempfile
import threading
import unittest
from contextlib import contextmanager
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


def firmware_pipe(firmware, edge, environment, cwd):
    flags = subprocess.CREATE_NO_WINDOW if os.name == "nt" else 0
    producer = subprocess.Popen(
        [firmware, "--gateway"], cwd=cwd, stdout=subprocess.PIPE,
        stderr=subprocess.PIPE, creationflags=flags,
    )
    consumer = None
    try:
        consumer = subprocess.Popen(
            [edge, "--stdin"], stdin=producer.stdout, stdout=subprocess.PIPE,
            stderr=subprocess.PIPE, env=environment, cwd=cwd, text=True,
            encoding="utf-8", creationflags=flags,
        )
        producer.stdout.close()
        stdout, stderr = consumer.communicate(timeout=20)
        producer.wait(timeout=5)
        if producer.returncode:
            raise AssertionError("firmware failed: " + producer.stderr.read().decode(errors="replace"))
        return subprocess.CompletedProcess(consumer.args, consumer.returncode, stdout, stderr)
    finally:
        if consumer is not None:
            if consumer.poll() is None:
                consumer.kill()
            consumer.communicate(timeout=5)
        if producer.poll() is None:
            producer.kill()
            producer.wait(timeout=5)
        producer.stdout.close()
        producer.stderr.close()


@contextmanager
def receiver(status):
    requests = []

    class Handler(BaseHTTPRequestHandler):
        def do_POST(self):
            length = int(self.headers["Content-Length"])
            requests.append((self.path, self.rfile.read(length)))
            self.send_response(status)
            self.send_header("Content-Length", "0")
            self.end_headers()

        def log_message(self, *_):
            pass

    with ThreadingHTTPServer(("127.0.0.1", 0), Handler) as server:
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            yield "%s:%d" % server.server_address, requests
        finally:
            server.shutdown()
            thread.join(timeout=5)


class FirmwareEdgePipeTest(unittest.TestCase):
    def setUp(self):
        self.firmware = str(Path(os.environ["PULSE_FIRMWARE_EXE"]).resolve(strict=True))
        self.edge = str(Path(os.environ["PULSE_EDGE_EXE"]).resolve(strict=True))
        self.folder = Path(self.enterContext(tempfile.TemporaryDirectory(prefix="pulse-firmware-edge-")))
        self.cache = self.folder / "cache.jsonl"
        self.environment = os.environ.copy()
        self.environment.update(
            PULSE_CACHE_PATH=str(self.cache), PULSE_EDGE_DEVICE_ID="unused-simulator",
            PULSE_SAMPLE_COUNT="1", PULSE_SAMPLE_INTERVAL_MS="0", PULSE_SAMPLE_RATE_HZ="1000",
            PULSE_ROTATION_HZ="25", PULSE_BEARING_AMPLITUDE="0.6",
        )

    def run_edge(self, data, *arguments):
        return subprocess.run(
            [self.edge, *arguments], input=data, capture_output=True, env=self.environment,
            cwd=self.folder, timeout=20,
            creationflags=subprocess.CREATE_NO_WINDOW if os.name == "nt" else 0,
        )

    def test_gateway_output_reaches_receiver_through_edge_stdin(self):
        with receiver(201) as (address, requests):
            self.environment["PULSE_CLOUD_ADDR"] = address
            completed = firmware_pipe(self.firmware, self.edge, self.environment, self.folder)
        self.assertEqual(completed.returncode, 0, completed.stdout + completed.stderr)
        self.assertEqual(completed.stdout.strip(), "input requests: forwarded=51, cached=0")
        self.assertEqual(completed.stderr, "")
        self.assertFalse(self.cache.exists())
        self.assertEqual(len(requests), 51)
        self.assertEqual([path for path, _ in requests[:50]], ["/api/v1/samples"] * 50)
        self.assertEqual(requests[-1][0], "/api/v1/diagnose")
        bodies = [json.loads(body) for _, body in requests]
        self.assertEqual(bodies[42]["value"], 4.8)
        self.assertEqual(bodies[42]["level"], "critical")
        diagnosis = bodies[-1]
        self.assertEqual(len(diagnosis["values"]), 1024)
        self.assertEqual((diagnosis["sample_rate_hz"], diagnosis["rotation_hz"]), (1000, 25))
        self.assertEqual(len({body["event_id"] for body in bodies}), 51)
        self.assertEqual({body["device_id"] for body in bodies}, {"motor-01"})

    def test_first_rejection_caches_remaining_requests_in_order(self):
        captured = subprocess.run(
            [self.firmware, "--gateway"], capture_output=True, check=True, timeout=10,
            creationflags=subprocess.CREATE_NO_WINDOW if os.name == "nt" else 0,
        ).stdout.replace(b"\r\n", b"\n")
        with receiver(503) as (address, requests):
            self.environment["PULSE_CLOUD_ADDR"] = address
            completed = self.run_edge(captured, "--stdin")
        self.assertEqual(completed.returncode, 0, completed.stderr)
        self.assertEqual(completed.stdout.strip(), b"input requests: forwarded=0, cached=51")
        self.assertEqual(self.cache.read_bytes(), captured)
        self.assertEqual(len(requests), 1)
        route, body = captured.splitlines()[0].split(b"\t", 1)
        self.assertEqual(requests[0], (route.decode(), body))
        with receiver(201) as (address, replayed):
            self.environment["PULSE_CLOUD_ADDR"] = address
            completed = self.run_edge(b"", "--stdin")
        self.assertEqual(completed.returncode, 0, completed.stderr)
        self.assertIn(b"cache replay: acknowledged requests=51", completed.stdout)
        self.assertIn(b"input requests: forwarded=0, cached=0", completed.stdout)
        self.assertEqual(replayed, [(route.decode(), body) for route, body in
                                    (line.split(b"\t", 1) for line in captured.splitlines())])
        self.assertFalse(self.cache.exists())

    def test_invalid_input_never_reaches_receiver_or_cache(self):
        with receiver(201) as (address, requests):
            self.environment["PULSE_CLOUD_ADDR"] = address
            for data in (
                b"{}\n", b"/admin\t{}\n", b"/api/v1/samples\t{}",
                b"/api/v1/samples\t\xff\n", b"/api/v1/samples\t{}\r\r\n",
                b"/api/v1/samples\t" + b"x" * (128 * 1024 + 1) + b"\n",
            ):
                with self.subTest(data_length=len(data)):
                    completed = self.run_edge(data, "--stdin")
                    self.assertNotEqual(completed.returncode, 0)
                    self.assertIn(b"gateway input failed:", completed.stderr)
                    self.assertNotIn(b"input requests:", completed.stdout)
                    self.assertFalse(self.cache.exists())
            completed = self.run_edge(b"", "--unknown")
            self.assertEqual(completed.returncode, 2)
            self.assertEqual(requests, [])

    def test_empty_locations_fail_before_replay_or_input(self):
        pending = b'/api/v1/samples\t{"event_id":"pending"}\n'
        self.cache.write_bytes(pending)
        with receiver(201) as (address, requests):
            configured = {**self.environment, "PULSE_CLOUD_ADDR": address}
            for key in ("PULSE_CLOUD_ADDR", "PULSE_CACHE_PATH"):
                self.environment = {**configured, key: ""}
                for arguments, data in [((), b""), (("--stdin",), b""),
                                        (("--stdin",), b'/api/v1/samples\t{"event_id":"new"}\n')]:
                    with self.subTest(key=key, arguments=arguments, input=data):
                        completed = self.run_edge(data, *arguments)
                        self.assertEqual(completed.returncode, 2, completed.stdout + completed.stderr)
                        self.assertIn(b"invalid edge configuration:", completed.stderr)
                        self.assertIn(key.encode(), completed.stderr)
                        self.assertEqual(completed.stdout, b"")
                        self.assertEqual(self.cache.read_bytes(), pending)
            self.assertEqual(requests, [], "invalid configuration reached the receiver")
            self.environment = configured
            completed = self.run_edge(b"", "--stdin")
            self.assertEqual(completed.returncode, 0, completed.stderr)
            self.assertIn(b"cache replay: acknowledged requests=1", completed.stdout)
            self.assertEqual(requests, [("/api/v1/samples", b'{"event_id":"pending"}')])
            self.assertFalse(self.cache.exists())

    def test_replay_only_failure_preserves_cache_and_returns_failure(self):
        pending = b'/api/v1/samples\t{"event_id":"pending"}\n'
        self.cache.write_bytes(pending)
        with receiver(503) as (address, requests):
            self.environment["PULSE_CLOUD_ADDR"] = address
            completed = self.run_edge(b"", "--stdin")
        self.assertNotEqual(completed.returncode, 0, completed.stdout)
        self.assertIn(b"cache replay incomplete", completed.stderr)
        self.assertNotIn(b"input requests:", completed.stdout)
        self.assertEqual(self.cache.read_bytes(), pending)
        self.assertEqual(requests, [("/api/v1/samples", b'{"event_id":"pending"}')])
        with receiver(201) as (address, replayed):
            self.environment["PULSE_CLOUD_ADDR"] = address
            completed = self.run_edge(b"", "--stdin")
        self.assertEqual(completed.returncode, 0, completed.stderr)
        self.assertIn(b"cache replay: acknowledged requests=1", completed.stdout)
        self.assertEqual(replayed, requests)
        self.assertFalse(self.cache.exists())

    def test_replay_only_rejects_unreadable_or_invalid_cache(self):
        with receiver(201) as (address, requests):
            self.environment["PULSE_CLOUD_ADDR"] = address
            for name, content in (("directory", None), ("invalid-utf8", b"\xff\n"),
                                  ("unknown-route", b"/admin\t{}\n")):
                with self.subTest(name=name):
                    path = self.folder / name
                    if content is None:
                        path.mkdir()
                    else:
                        path.write_bytes(content)
                    self.environment["PULSE_CACHE_PATH"] = str(path)
                    completed = self.run_edge(b"", "--stdin")
                    self.assertNotEqual(completed.returncode, 0, completed.stdout)
                    self.assertIn(b"cache replay incomplete", completed.stderr)
                    self.assertNotIn(b"input requests:", completed.stdout)
                    if content is None:
                        self.assertTrue(path.is_dir())
                    else:
                        self.assertEqual(path.read_bytes(), content)
            self.assertEqual(requests, [])

    def test_replay_only_succeeds_without_pending_records(self):
        with receiver(201) as (address, requests):
            self.environment["PULSE_CLOUD_ADDR"] = address
            for empty_file in (False, True):
                with self.subTest(empty_file=empty_file):
                    if empty_file:
                        self.cache.write_bytes(b"")
                    completed = self.run_edge(b"", "--stdin")
                    self.assertEqual(completed.returncode, 0, completed.stderr)
                    self.assertEqual(completed.stdout.strip(), b"input requests: forwarded=0, cached=0")
                    self.assertEqual(completed.stderr, b"")
                    self.assertFalse(self.cache.exists())
            self.assertEqual(requests, [])

    def test_cache_write_failure_is_not_reported_as_success(self):
        self.cache.mkdir()
        with receiver(503) as (address, requests):
            self.environment["PULSE_CLOUD_ADDR"] = address
            completed = self.run_edge(b"/api/v1/samples\t{}\n", "--stdin")
        self.assertNotEqual(completed.returncode, 0)
        self.assertIn(b"gateway input failed:", completed.stderr)
        self.assertNotIn(b"input requests:", completed.stdout)
        self.assertEqual(requests, [("/api/v1/samples", b"{}")])
        self.assertTrue(self.cache.is_dir())


if __name__ == "__main__":
    unittest.main()
