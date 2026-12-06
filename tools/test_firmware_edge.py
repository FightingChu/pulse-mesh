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

    def test_input_failure_reports_record_and_preserves_processed_prefix(self):
        first = b'/api/v1/samples\t{"event_id":"first"}\r\n'
        second = b'/api/v1/diagnose\t{"event_id":"second"}\n'
        suffix = b'/api/v1/samples\t{"event_id":"must-not-run"}\n'
        expected_cache = first.replace(b"\r\n", b"\n") + second
        prefix_requests = [("/api/v1/samples", b'{"event_id":"first"}'),
                           ("/api/v1/diagnose", b'{"event_id":"second"}')]
        for status in (201, 503):
            for name, invalid in [("route", b'/admin\t{"private_note":"not-for-diagnostics"}\n' + suffix),
                                  ("truncated", b'/api/v1/samples\t{"private_note":"not-for-diagnostics"}')]:
                with self.subTest(status=status, invalid=name):
                    cache = self.folder / f"{status}-{name}.jsonl"
                    self.environment["PULSE_CACHE_PATH"] = str(cache)
                    with receiver(status) as (address, requests):
                        self.environment["PULSE_CLOUD_ADDR"] = address
                        completed = self.run_edge(first + second + invalid, "--stdin")
                    self.assertEqual(completed.returncode, 1)
                    forwarded, cached = (2, 0) if status == 201 else (0, 2)
                    self.assertIn(
                        f"gateway input failed: input record 3 (forwarded={forwarded}, cached={cached}): ".encode(),
                        completed.stderr,
                    )
                    self.assertIn(b"invalid or oversized input record", completed.stderr)
                    self.assertNotIn(b"not-for-diagnostics", completed.stderr)
                    self.assertEqual(completed.stdout, b"")
                    self.assertEqual(requests, prefix_requests if status == 201 else prefix_requests[:1])
                    if status == 201:
                        self.assertFalse(cache.exists())
                    else:
                        self.assertEqual(cache.read_bytes(), expected_cache)
                        with receiver(201) as (address, replayed):
                            self.environment["PULSE_CLOUD_ADDR"] = address
                            recovered = self.run_edge(b"", "--stdin")
                        self.assertEqual(recovered.returncode, 0, recovered.stderr)
                        self.assertEqual(replayed, prefix_requests)
                        self.assertFalse(cache.exists())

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
        self.assertIn(b"cache replay: record 1 (acknowledged=0): request not acknowledged", completed.stderr)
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

    def test_replay_failure_locates_the_record_without_exposing_payloads(self):
        first = b'/api/v1/samples\t{"event_id":"first"}\r\n'
        secret = b'not-for-diagnostics'
        second = b'/api/v1/diagnose\t{"private_note":"' + secret + b'"}\n'
        for name, invalid, status, reason in (
            ("route", b'/unsupported-' + secret + b'\t{}\n', 201, b"unsupported route"),
            ("oversized", b'/api/v1/samples\t' + b'x' * (128 * 1024 + 1) + b'\n', 201, b"payload exceeds 128 KiB"),
            ("rejected", second, 503, b"request not acknowledged"),
        ):
            with self.subTest(case=name):
                cache = self.folder / (name + ".jsonl")
                original = first + invalid + b'/api/v1/samples\t{"event_id":"must-not-run"}\n'
                cache.write_bytes(original)
                self.environment["PULSE_CACHE_PATH"] = str(cache)
                requests = []

                class Handler(BaseHTTPRequestHandler):
                    def do_POST(self):
                        requests.append((self.path, self.rfile.read(int(self.headers["Content-Length"]))))
                        self.send_response(201 if len(requests) == 1 else status)
                        self.send_header("Content-Length", "0")
                        self.end_headers()

                    def log_message(self, *_):
                        pass

                with ThreadingHTTPServer(("127.0.0.1", 0), Handler) as server:
                    worker = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True)
                    worker.start()
                    self.environment["PULSE_CLOUD_ADDR"] = "%s:%d" % server.server_address
                    try:
                        completed = self.run_edge(b"", "--stdin")
                    finally:
                        server.shutdown()
                        worker.join(timeout=5)
                self.assertEqual(completed.returncode, 1)
                self.assertIn(b"cache replay: record 2 (acknowledged=1): " + reason, completed.stderr)
                self.assertIn(b"cache replay incomplete", completed.stderr)
                self.assertEqual(completed.stdout.strip(), b"cache replay: acknowledged requests=1")
                self.assertNotIn(secret, completed.stderr)
                self.assertEqual(cache.read_bytes(), original)
                expected = [("/api/v1/samples", b'{"event_id":"first"}')]
                if name == "rejected":
                    expected.append(("/api/v1/diagnose", b'{"private_note":"' + secret + b'"}'))
                self.assertEqual(requests, expected)
                if name == "rejected":
                    with receiver(201) as (address, recovered):
                        self.environment["PULSE_CLOUD_ADDR"] = address
                        completed = self.run_edge(b"", "--stdin")
                    self.assertEqual(completed.returncode, 0, completed.stderr)
                    self.assertEqual(completed.stderr, b"")
                    self.assertEqual(recovered, expected + [("/api/v1/samples", b'{"event_id":"must-not-run"}')])
                    self.assertFalse(cache.exists())

    def test_confirmed_replay_reports_why_cache_cleanup_was_not_completed(self):
        original = b'/api/v1/samples\t{"event_id":"confirmed"}\n'
        appended = b'/api/v1/samples\t{"event_id":"added-during-replay"}\n'
        cases = [
            ("changed", original + appended, b"cache replay: cache changed during replay; retained"),
            ("invalid-utf8", original + b"\xff\n", b"cache replay: cannot verify acknowledged cache:"),
        ]
        if os.name == "nt":
            cases.append(("held-open", original, b"cache replay: cannot remove acknowledged cache:"))
        for name, retained, message in cases:
            with self.subTest(case=name):
                cache = self.folder / (name + ".jsonl")
                cache.write_bytes(original)
                self.environment["PULSE_CACHE_PATH"] = str(cache)
                requests = []
                failures = []

                class Handler(BaseHTTPRequestHandler):
                    def do_POST(self):
                        requests.append((self.path, self.rfile.read(int(self.headers["Content-Length"]))))
                        try:
                            if name != "held-open":
                                cache.write_bytes(retained)
                            self.send_response(201)
                            self.send_header("Content-Length", "0")
                            self.end_headers()
                        except OSError as error:
                            failures.append(str(error))

                    def log_message(self, *_):
                        pass

                held = cache.open("rb") if name == "held-open" else None
                try:
                    with ThreadingHTTPServer(("127.0.0.1", 0), Handler) as server:
                        worker = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True)
                        worker.start()
                        self.environment["PULSE_CLOUD_ADDR"] = "%s:%d" % server.server_address
                        try:
                            completed = self.run_edge(b"", "--stdin")
                        finally:
                            server.shutdown()
                            worker.join(timeout=5)
                    self.assertEqual(failures, [])
                    self.assertEqual(completed.returncode, 1)
                    self.assertEqual(completed.stdout.strip(), b"cache replay: acknowledged requests=1")
                    self.assertIn(message, completed.stderr)
                    self.assertIn(b"cache replay incomplete", completed.stderr)
                    self.assertNotIn(b"request not acknowledged", completed.stderr)
                    self.assertNotIn(b"added-during-replay", completed.stderr)
                    self.assertEqual(requests, [("/api/v1/samples", b'{"event_id":"confirmed"}')])
                    self.assertEqual(cache.read_bytes(), retained)
                finally:
                    if held is not None:
                        held.close()
                if name != "invalid-utf8":
                    with receiver(201) as (address, recovered):
                        self.environment["PULSE_CLOUD_ADDR"] = address
                        completed = self.run_edge(b"", "--stdin")
                    self.assertEqual(completed.returncode, 0, completed.stderr)
                    self.assertEqual(completed.stderr, b"")
                    self.assertEqual(recovered, [(route.decode(), body) for route, body in
                                                (line.split(b"\t", 1) for line in retained.splitlines())])
                    self.assertFalse(cache.exists())

    def test_slow_response_headers_do_not_extend_the_confirmation_deadline(self):
        pending = b'/api/v1/samples\t{"event_id":"pending"}\n'
        incoming = b'/api/v1/samples\t{"event_id":"new"}\n/api/v1/diagnose\t{"event_id":"diagnosis"}\n'
        for mode in ("interim-replay", "partial-input"):
            with self.subTest(mode=mode):
                stopped = threading.Event()
                finished = threading.Event()
                final_sent = threading.Event()
                requests = []

                class SlowHandler(BaseHTTPRequestHandler):
                    def do_POST(self):
                        requests.append((self.path, self.rfile.read(int(self.headers["Content-Length"]))))
                        try:
                            if mode == "partial-input":
                                self.wfile.write(b"HTTP/1.1 201 Created\r\nX-Slow: ")
                            for _ in range(14):
                                self.wfile.write(b"HTTP/1.1 103 Early Hints\r\n\r\n" if mode == "interim-replay" else b".")
                                self.wfile.flush()
                                if stopped.wait(0.5):
                                    return
                            final_sent.set()
                            self.wfile.write(b"HTTP/1.1 201 Created\r\nContent-Length: 0\r\n\r\n"
                                             if mode == "interim-replay" else b"\r\nContent-Length: 0\r\n\r\n")
                            self.wfile.flush()
                        except OSError:
                            pass  # The gateway may close the connection at its deadline.
                        finally:
                            finished.set()

                    def log_message(self, *_):
                        pass

                path = self.folder / (mode + ".jsonl")
                self.environment["PULSE_CACHE_PATH"] = str(path)
                data = b"" if mode == "interim-replay" else incoming
                expected = pending if mode == "interim-replay" else incoming
                if mode == "interim-replay":
                    path.write_bytes(pending)
                with ThreadingHTTPServer(("127.0.0.1", 0), SlowHandler) as server:
                    thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True)
                    thread.start()
                    self.environment["PULSE_CLOUD_ADDR"] = "%s:%d" % server.server_address
                    try:
                        completed = self.run_edge(data, "--stdin")
                    finally:
                        stopped.set()
                        server.shutdown()
                        thread.join(timeout=5)
                    self.assertTrue(finished.wait(5), "slow response handler did not finish")
                self.assertFalse(final_sent.is_set(), "gateway waited for a response beyond the header deadline")
                self.assertEqual(path.read_bytes(), expected)
                if mode == "interim-replay":
                    self.assertNotEqual(completed.returncode, 0, completed.stdout)
                    self.assertIn(b"cache replay incomplete", completed.stderr)
                    self.assertNotIn(b"acknowledged requests", completed.stdout)
                else:
                    self.assertEqual(completed.returncode, 0, completed.stderr)
                    self.assertEqual(completed.stdout.strip(), b"input requests: forwarded=0, cached=2")
                self.assertEqual(requests, [("/api/v1/samples", expected.splitlines()[0].split(b"\t", 1)[1])])
                with receiver(201) as (address, replayed):
                    self.environment["PULSE_CLOUD_ADDR"] = address
                    completed = self.run_edge(b"", "--stdin")
                self.assertEqual(completed.returncode, 0, completed.stderr)
                self.assertEqual(replayed, [(route.decode(), body) for route, body in
                                            (line.split(b"\t", 1) for line in expected.splitlines())])
                self.assertFalse(path.exists())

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
                    if name == "unknown-route":
                        self.assertIn(b"cache replay: record 1 (acknowledged=0): unsupported route", completed.stderr)
                    else:
                        self.assertIn(b"cache replay: cannot read cache:", completed.stderr)
                        self.assertNotIn(b"cache replay: record", completed.stderr)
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
        self.assertIn(b"input record 1 (forwarded=0, cached=0):", completed.stderr)
        self.assertNotIn(b"input requests:", completed.stdout)
        self.assertEqual(requests, [("/api/v1/samples", b"{}")])
        self.assertTrue(self.cache.is_dir())


if __name__ == "__main__":
    unittest.main()
