import json
import math
import os
from pathlib import Path
import socket
import subprocess
import sys
import tempfile
import threading
import time
import unittest
import urllib.error
import urllib.request

from test_firmware_edge import firmware_pipe

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "ai" / "app"))

import main as ai


class PipelineTest(unittest.TestCase):
    def test_offline_replay_and_restart_preserve_large_diagnoses(self):
        cloud_exe = str(Path(os.environ["PULSE_CLOUD_EXE"]).resolve(strict=True))
        edge_exe = str(Path(os.environ["PULSE_EDGE_EXE"]).resolve(strict=True))
        firmware_exe = str(Path(os.environ["PULSE_FIRMWARE_EXE"]).resolve(strict=True))
        workspace = Path(self.enterContext(tempfile.TemporaryDirectory(prefix="pulse-pipeline-")))
        ai_calls = []
        ai_connections = set()
        stopped_connections = set()
        ai_errors = []
        self.addCleanup(lambda: self.assertEqual(ai_errors, [], "unexpected AI handler errors"))

        class Handler(ai.H):
            def do_POST(self):
                ai_calls.append(self.path)
                ai_connections.add(self.client_address)
                super().do_POST()

            def log_message(self, *args):
                pass

        class Server(ai.BoundedThreadingHTTPServer):
            def handle_error(self, request, client_address):
                error = sys.exception()
                if isinstance(error, ConnectionResetError) and client_address in stopped_connections:
                    return
                ai_errors.append(repr(error))
                super().handle_error(request, client_address)

        server = Server(("127.0.0.1", 0), Handler)
        self.addCleanup(server.server_close)
        thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True)
        thread.start()
        self.addCleanup(thread.join, 5)
        self.addCleanup(server.shutdown)
        reservation = self.enterContext(socket.socket())
        reservation.bind(("127.0.0.1", 0))
        cloud_address = "%s:%d" % reservation.getsockname()
        base_url = "http://" + cloud_address
        cache = workspace / "cache.jsonl"
        config = os.environ.copy()
        config.update(
            PULSE_ADDR=cloud_address,
            PULSE_AI_URL="http://%s:%d" % server.server_address,
            PULSE_DATA_DIR=str(workspace / "data"),
            PULSE_ALERT_WINDOW="5m",
            PULSE_CLOUD_ADDR=cloud_address,
            PULSE_CACHE_PATH=str(cache),
            PULSE_SAMPLE_COUNT="1",
            PULSE_SAMPLE_INTERVAL_MS="0",
            PULSE_SAMPLE_RATE_HZ="1000",
            PULSE_ROTATION_HZ="25",
            PULSE_BEARING_AMPLITUDE="1e200",
            PULSE_EDGE_DEVICE_ID="motor-01",
        )
        creation_flags = subprocess.CREATE_NO_WINDOW if os.name == "nt" else 0
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))

        def run_edge(*arguments, input=None):
            completed = subprocess.run(
                [edge_exe, *arguments], input=input, cwd=workspace, env=config, capture_output=True,
                encoding="utf-8", timeout=20, creationflags=creation_flags,
            )
            self.assertEqual(completed.returncode, 0, completed.stdout + completed.stderr)
            return completed

        def request(path, body=None):
            headers = {"Content-Type": "application/json"} if body is not None else {}
            req = urllib.request.Request(base_url + path, data=body, headers=headers)
            with opener.open(req, timeout=5) as response:
                return response.status, json.load(response)

        def stop_cloud(process):
            if process.poll() is None:
                stopped_connections.update(ai_connections)
                process.terminate()
                process.wait(timeout=10)

        def start_cloud(name):
            log_path = workspace / name
            log = self.enterContext(log_path.open("wb"))
            process = subprocess.Popen(
                [cloud_exe], cwd=workspace, env=config, stdin=subprocess.DEVNULL,
                stdout=log, stderr=subprocess.STDOUT, creationflags=creation_flags,
            )
            self.addCleanup(stop_cloud, process)
            deadline = time.monotonic() + 10
            while time.monotonic() < deadline:
                if process.poll() is not None:
                    self.fail("cloud exited: " + log_path.read_text(errors="replace"))
                try:
                    status, payload = request("/health/ready")
                    self.assertEqual((status, payload), (200, {"status": "ready"}))
                    return process
                except urllib.error.URLError:
                    time.sleep(0.05)
            self.fail("cloud did not become ready: " + log_path.read_text(errors="replace"))

        def snapshot():
            return {
                name: request(path)[1]
                for name, path in (
                    ("samples", "/api/v1/samples"),
                    ("diagnoses", "/api/v1/diagnoses"),
                    ("alerts", "/api/v1/alerts?include_acked=1"),
                )
            }

        def check_workbench(name, journals, saved):
            copied = workspace / name
            copied.mkdir()
            for path, content in journals.items():
                (copied / path.name).write_bytes(content)

            def timestamp(value):
                self.assertTrue(value.endswith("Z"), "pipeline timestamps must be UTC")
                whole, _, fraction = value[:-1].partition(".")
                return whole + "." + fraction.ljust(9, "0") + "Z"

            devices = sorted({item["device_id"] for items in saved.values() for item in items})
            for index, device in enumerate([None, *devices]):
                with self.subTest(workbench=name, device=device):
                    output = copied / f"scope-{index}.html"
                    arguments = [] if device is None else ["--device", device]
                    completed = subprocess.run(
                        [sys.executable, "-X", "utf8", str(Path(__file__).resolve().parents[1] / "inspection" / "workbench.py"),
                         "--journals", str(copied), "--output", str(output), *arguments],
                        capture_output=True, text=True, encoding="utf-8", timeout=20,
                        creationflags=creation_flags,
                    )
                    self.assertEqual(completed.returncode, 0, completed.stdout + completed.stderr)
                    page = output.read_text(encoding="utf-8")
                    self.assertTrue(page.rstrip().endswith("</html>"))
                    data = json.loads(page.split('id="dataset">', 1)[1].split("</script>", 1)[0])
                    self.assertEqual(data["device"], device or "全部设备")
                    reports = data["reports"]
                    selected = {
                        kind: [item for item in items if device is None or item["device_id"] == device]
                        for kind, items in saved.items()
                    }
                    inventory = {
                        identity: [sum(item["device_id"] == identity for item in selected[kind])
                                   for kind in ("samples", "diagnoses", "alerts")]
                        for identity in devices if device is None or identity == device
                    }
                    self.assertEqual({row[0]: row[1:4] for row in reports["inventory"]["rows"]}, inventory)
                    for report in reports.values():
                        self.assertFalse(report["truncated"])
                        if device is not None:
                            self.assertTrue(all(row[0] == device for row in report["rows"]))
                    for kind, report, time_field in [("samples", "sample-last", "ts"),
                                                     ("diagnoses", "diagnosis-latest", "diagnosed_at")]:
                        latest = {}
                        for item in selected[kind]:
                            key = (item["device_id"], item["metric"]) if kind == "samples" else item["device_id"]
                            if key not in latest or timestamp(item[time_field]) > timestamp(latest[key][time_field]):
                                latest[key] = item
                        if kind == "samples":
                            actual = {(row[0], row[1]): row[2:] for row in reports[report]["rows"]}
                            expected = {key: [item["value"], timestamp(item["ts"]), item["event_id"]]
                                        for key, item in latest.items()}
                        else:
                            actual = {row[0]: row[1:] for row in reports[report]["rows"]}
                            expected = {key: [item["fault"], item["dominant_hz"], item["peak_amplitude"],
                                              timestamp(item["diagnosed_at"]), item["event_id"]]
                                        for key, item in latest.items()}
                        self.assertEqual(actual, expected)
                    self.assertEqual(
                        {row[1]: row for row in reports["alerts-open"]["rows"]},
                        {item["id"]: [item["device_id"], item["id"], item["level"], item["metric"],
                                      item["message"], timestamp(item["created_at"]), item["event_id"]]
                         for item in selected["alerts"] if not item["acked"]},
                    )
                    self.assertEqual(
                        {row[1]: row[:5] for row in reports["ack-turnaround"]["rows"]},
                        {item["id"]: [item["device_id"], item["id"], item["level"],
                                      timestamp(item["created_at"]), timestamp(item["acked_at"])]
                         for item in selected["alerts"] if item["acked"]},
                    )
                    for path, content in journals.items():
                        self.assertEqual(path.read_bytes(), content, "workbench changed source " + path.name)
                        self.assertEqual((copied / path.name).read_bytes(), content, "workbench changed copy " + path.name)

        offline_run = run_edge()
        self.assertIn("cached for retry: batch samples=1", offline_run.stdout.splitlines())
        self.assertIn("cached for retry: diagnosis points=1024", offline_run.stdout.splitlines())
        retained_notice = "cache replay: cache remains at " + str(cache)
        self.assertNotIn(retained_notice, offline_run.stderr.splitlines())
        pending = [line.split(b"\t", 1) for line in cache.read_bytes().splitlines()]
        self.assertEqual([route for route, _ in pending], [b"/api/v1/samples/batch", b"/api/v1/diagnose"])
        for _, body in pending:
            self.assertLessEqual(len(body), 128 * 1024)
            json.loads(body)
        cached_sample = json.loads(pending[0][1])[0]
        cached_diagnosis = json.loads(pending[1][1])
        self.assertEqual(len(cached_diagnosis["values"]), 1024)
        self.assertEqual(ai_calls, [])
        legacy_sample = {
            "device_id": "legacy-motor", "event_id": "legacy-tabbed",
            "metric": "vibration_rms", "value": 4.8, "level": "critical", "temp_c": 55.0,
        }
        legacy_body = ("\t " + json.dumps(legacy_sample, separators=(",\t", ":\t")) + "\t").encode()
        cache.write_bytes(legacy_body + b"\n" + cache.read_bytes())
        pending.insert(0, [b"/api/v1/samples", legacy_body])

        firmware_cache = workspace / "firmware-cache.jsonl"
        config["PULSE_CACHE_PATH"] = str(firmware_cache)
        firmware_run = firmware_pipe(firmware_exe, edge_exe, config, workspace)
        self.assertEqual(firmware_run.returncode, 0, firmware_run.stdout + firmware_run.stderr)
        self.assertIn("input requests: forwarded=0, cached=51", firmware_run.stdout.splitlines())
        firmware_wire = firmware_cache.read_bytes()
        firmware_pending = [line.split(b"\t", 1) for line in firmware_wire.splitlines()]
        self.assertEqual([route for route, _ in firmware_pending],
                         [b"/api/v1/samples"] * 50 + [b"/api/v1/diagnose"])
        firmware_samples = [json.loads(body) for _, body in firmware_pending[:-1]]
        firmware_diagnosis = json.loads(firmware_pending[-1][1])
        self.assertEqual(len({item["event_id"] for item in firmware_samples + [firmware_diagnosis]}), 51)
        self.assertEqual(len(firmware_diagnosis["values"]), 1024)
        config["PULSE_CACHE_PATH"] = str(cache)

        reservation.close()
        cloud = start_cloud("cloud-first.log")
        replay_run = run_edge()
        self.assertIn("cache replay: acknowledged requests=3", replay_run.stdout.splitlines())
        self.assertIn("diagnose sent: 1024 points", replay_run.stdout)
        self.assertFalse(cache.exists(), "successful replay left the outbox behind")
        self.assertNotIn(retained_notice, replay_run.stderr.splitlines())
        saved = snapshot()
        self.assertEqual(len(saved["samples"]), 3)
        self.assertEqual(len(saved["diagnoses"]), 2)
        self.assertEqual(len(saved["alerts"]), 3)
        legacy_stored = next(item for item in saved["samples"] if item["event_id"] == legacy_sample["event_id"])
        for field, value in legacy_sample.items():
            self.assertEqual(legacy_stored[field], value)
        self.assertTrue(legacy_stored["ts"])
        legacy_alert = next(item for item in saved["alerts"] if item["event_id"] == legacy_sample["event_id"])
        self.assertEqual(legacy_alert["device_id"], legacy_sample["device_id"])
        self.assertEqual(legacy_alert["level"], "critical")
        self.assertEqual(legacy_alert["value"], legacy_sample["value"])
        self.assertIn(cached_sample["event_id"], {item["event_id"] for item in saved["samples"]})
        self.assertIn(cached_diagnosis["event_id"], {item["event_id"] for item in saved["diagnoses"]})
        self.assertEqual(ai_calls, ["/spectrum", "/spectrum"])
        for result in saved["diagnoses"]:
            self.assertEqual(result["fault"], "bearing_wear")
            self.assertAlmostEqual(result["dominant_hz"], 120, delta=2)
            self.assertTrue(math.isfinite(result["peak_amplitude"]))
            self.assertGreater(result["peak_amplitude"], 1e199)
        alert_id = saved["alerts"][0]["id"]
        self.assertEqual(request("/api/v1/alerts/%s/ack" % alert_id, b"")[0], 200)
        saved = snapshot()
        self.assertTrue(next(item for item in saved["alerts"] if item["id"] == alert_id)["acked"])
        journals = {
            path: path.read_bytes()
            for path in (workspace / "data").glob("*.jsonl")
        }
        self.assertEqual({path.name for path in journals}, {"samples.jsonl", "diagnoses.jsonl", "alerts.jsonl"})
        contender_config = config.copy()
        contender_config["PULSE_ADDR"] = "127.0.0.1:0"
        contender = subprocess.run(
            [cloud_exe], cwd=workspace, env=contender_config, stdin=subprocess.DEVNULL,
            capture_output=True, text=True, timeout=10, creationflags=creation_flags,
        )
        self.assertNotEqual(contender.returncode, 0, contender.stdout + contender.stderr)
        self.assertIn("lock data directory: data directory is already locked", contender.stderr)
        self.assertIsNone(cloud.poll(), "competing process stopped the original cloud")
        self.assertEqual(request("/health/ready"), (200, {"status": "ready"}))
        self.assertEqual(snapshot(), saved)
        for path, content in journals.items():
            self.assertEqual(path.read_bytes(), content, "competing process changed " + path.name)
        stop_cloud(cloud)
        check_workbench("large-diagnosis-report", journals, saved)
        cloud = start_cloud("cloud-restored.log")
        self.assertEqual(snapshot(), saved)
        restored_journals = {path: path.read_bytes() for path in journals}
        for route, body in pending:
            status, response = request(route.decode("ascii"), body)
            self.assertEqual(status, 200)
            if route == b"/api/v1/samples/batch":
                self.assertEqual(response["stored"], 0)
                self.assertEqual(response["duplicates"], 1)
                self.assertEqual(response["alerts"], [])
            elif route == b"/api/v1/samples":
                self.assertTrue(response["duplicate"])
                self.assertIsNone(response["alert"])
                self.assertEqual(response["stored"], len(saved["samples"]))
            else:
                self.assertTrue(response["duplicate"])
                self.assertIsNone(response["alert"])
                self.assertEqual(response["diagnosis"]["event_id"], cached_diagnosis["event_id"])
        self.assertEqual(snapshot(), saved)
        for path, content in restored_journals.items():
            self.assertEqual(path.read_bytes(), content, "retry after restart changed " + path.name)
        self.assertEqual(ai_calls, ["/spectrum", "/spectrum"], "duplicate diagnosis reached AI after restart")

        stop_cloud(cloud)
        config["PULSE_DATA_DIR"] = str(workspace / "firmware-data")
        cloud = start_cloud("cloud-firmware.log")
        config["PULSE_CACHE_PATH"] = str(firmware_cache)
        replayed = run_edge("--stdin", input="")
        self.assertIn("cache replay: acknowledged requests=51", replayed.stdout.splitlines())
        self.assertIn("input requests: forwarded=0, cached=0", replayed.stdout.splitlines())
        self.assertFalse(firmware_cache.exists())
        firmware_saved = snapshot()
        self.assertEqual(len(firmware_saved["samples"]), 50)
        self.assertEqual(len(firmware_saved["diagnoses"]), 1)
        self.assertEqual(len(firmware_saved["alerts"]), 2)
        stored_samples = {item["event_id"]: item for item in firmware_saved["samples"]}
        for source in firmware_samples:
            for field, value in source.items():
                self.assertEqual(stored_samples[source["event_id"]][field], value)
        result = next(item for item in firmware_saved["diagnoses"]
                      if item["event_id"] == firmware_diagnosis["event_id"])
        self.assertEqual(result["device_id"], "motor-01")
        self.assertEqual(result["fault"], "bearing_wear")
        self.assertAlmostEqual(result["dominant_hz"], 25.0, delta=1.0)
        self.assertGreater(result["high_band"], 0.25)
        firmware_alerts = {item["event_id"]: item for item in firmware_saved["alerts"]}
        self.assertEqual(firmware_alerts[firmware_samples[42]["event_id"]]["level"], "critical")
        self.assertEqual(firmware_alerts[firmware_diagnosis["event_id"]]["metric"], "fault:bearing_wear")
        self.assertEqual(ai_calls, ["/spectrum"] * 3)
        firmware_journals = {path: path.read_bytes() for path in (workspace / "firmware-data").glob("*.jsonl")}
        self.assertEqual({path.name for path in firmware_journals},
                         {"samples.jsonl", "diagnoses.jsonl", "alerts.jsonl"})
        stop_cloud(cloud)
        check_workbench("firmware-report", firmware_journals, firmware_saved)
        cloud = start_cloud("cloud-firmware-restored.log")
        retried = run_edge("--stdin", input=firmware_wire.decode("utf-8"))
        self.assertIn("input requests: forwarded=51, cached=0", retried.stdout.splitlines())
        self.assertEqual(snapshot(), firmware_saved)
        self.assertFalse(firmware_cache.exists())
        self.assertEqual(ai_calls, ["/spectrum"] * 3, "duplicate firmware diagnosis reached AI")
        for path, content in firmware_journals.items():
            self.assertEqual(path.read_bytes(), content, "firmware retry changed " + path.name)
        stop_cloud(cloud)
        config["PULSE_DATA_DIR"] = str(workspace / "data")
        start_cloud("cloud-original-restored.log")
        config["PULSE_CACHE_PATH"] = str(cache)

        for rate, reported in ((240.009, 120.0), (240.011, 120.01), (240.03, 120.02), (1000, 500.0)):
            with self.subTest(nyquist_sample_rate=rate):
                payload = json.dumps({
                    "device_id": "nyquist-motor", "event_id": "rate-%s" % rate,
                    "values": [1.0, -1.0] * 512, "sample_rate_hz": rate, "rotation_hz": 0,
                }).encode()
                previous_calls = len(ai_calls)
                previous_count = len(snapshot()["diagnoses"])
                status, response = request("/api/v1/diagnose", payload)
                self.assertEqual(status, 200)
                self.assertEqual(response["diagnosis"]["dominant_hz"], reported)
                self.assertEqual(response["diagnosis"]["peak_amplitude"], 1.0)
                self.assertEqual(response["diagnosis"]["fault"], "bearing_wear")
                self.assertEqual(len(ai_calls), previous_calls + 1)
                status, retry = request("/api/v1/diagnose", payload)
                self.assertEqual(status, 200)
                self.assertTrue(retry["duplicate"])
                self.assertIsNone(retry["alert"])
                self.assertEqual(retry["diagnosis"], response["diagnosis"])
                self.assertEqual(len(ai_calls), previous_calls + 1)
                self.assertEqual(len(snapshot()["diagnoses"]), previous_count + 1)

        for amplitude, fault in ((0.36, "normal"), (0.45, "bearing_wear")):
            with self.subTest(nyquist_amplitude=amplitude):
                event_id = "mixed-%s" % amplitude
                values = [math.sin(2 * math.pi * 64 * i / 1024) + amplitude * (-1)**i for i in range(1024)]
                payload = json.dumps({
                    "device_id": "mixed-motor", "event_id": event_id,
                    "values": values, "sample_rate_hz": 512, "rotation_hz": 0,
                }).encode()
                previous = snapshot()
                previous_calls = len(ai_calls)
                status, response = request("/api/v1/diagnose", payload)
                self.assertEqual(status, 200)
                result = response["diagnosis"]
                self.assertEqual(result["fault"], fault)
                self.assertEqual(result["dominant_hz"], 32.0)
                self.assertEqual(result["peak_amplitude"], 1.0)
                self.assertAlmostEqual(result["high_band"], 2 * amplitude**2 / (1 + 2 * amplitude**2), delta=0.0001)
                self.assertEqual(len(ai_calls), previous_calls + 1)
                if fault == "normal":
                    self.assertIsNone(response["alert"])
                else:
                    self.assertEqual(response["alert"]["event_id"], event_id)
                    self.assertEqual(response["alert"]["level"], "critical")
                    self.assertEqual(response["alert"]["metric"], "fault:bearing_wear")
                current = snapshot()
                self.assertEqual(len(current["diagnoses"]), len(previous["diagnoses"]) + 1)
                self.assertEqual(next(item for item in current["diagnoses"] if item["event_id"] == event_id), result)
                self.assertEqual(len(current["alerts"]), len(previous["alerts"]) + (fault != "normal"))

        original_config = config.copy()
        for amplitude in ("1e-6", "1e-200", "0"):
            with self.subTest(transport_amplitude=amplitude):
                small_cache = workspace / ("small-" + amplitude + ".jsonl")
                device = "small-" + amplitude
                with socket.socket() as offline:
                    offline.bind(("127.0.0.1", 0))
                    config.update(
                        PULSE_CLOUD_ADDR="%s:%d" % offline.getsockname(),
                        PULSE_CACHE_PATH=str(small_cache), PULSE_EDGE_DEVICE_ID=device,
                        PULSE_ROTATION_HZ="0", PULSE_BEARING_AMPLITUDE=amplitude,
                    )
                    run_edge()
                pending_small = [line.split(b"\t", 1) for line in small_cache.read_bytes().splitlines()]
                self.assertEqual([route for route, _ in pending_small],
                                 [b"/api/v1/samples/batch", b"/api/v1/diagnose"])
                small_waveform = json.loads(pending_small[-1][1])
                self.assertLessEqual(len(pending_small[-1][1]), 128 * 1024)
                self.assertEqual(len(small_waveform["values"]), 1024)
                if amplitude == "0":
                    self.assertEqual(small_waveform["values"], [0.0] * 1024)
                else:
                    self.assertGreater(sum(value != 0 for value in small_waveform["values"]), 1000)
                    self.assertGreater(max(small_waveform["values"]) / float(amplitude), 0.99)
                config["PULSE_CLOUD_ADDR"] = cloud_address
                previous_calls = len(ai_calls)
                replay = run_edge("--stdin", input="")
                self.assertIn("cache replay: acknowledged requests=2", replay.stdout.splitlines())
                self.assertFalse(small_cache.exists())
                diagnosis, = request("/api/v1/diagnoses?device=" + device)[1]
                expected_fault = "normal" if amplitude == "0" else "bearing_wear"
                self.assertEqual(diagnosis["fault"], expected_fault)
                self.assertEqual(diagnosis["event_id"], small_waveform["event_id"])
                self.assertEqual(diagnosis["dominant_hz"], 0 if amplitude == "0" else 120.12)
                self.assertEqual(diagnosis["high_band"], 0 if amplitude == "0" else 1.0)
                diagnosis_alerts = [item for item in request("/api/v1/alerts?device=" + device)[1]
                                    if item["metric"].startswith("fault:")]
                self.assertEqual(len(diagnosis_alerts), 0 if amplitude == "0" else 1)
                self.assertEqual(len(ai_calls), previous_calls + 1)
                _, duplicate = request("/api/v1/diagnose", pending_small[-1][1])
                self.assertTrue(duplicate["duplicate"])
                self.assertEqual(duplicate["diagnosis"], diagnosis)
                self.assertEqual(len(ai_calls), previous_calls + 1)
        config.update(original_config)

        # The cloud rejects this old sample (missing metric) while accepting live requests.
        rejected = b'/api/v1/samples\t{"device_id":"old-motor","event_id":"pending","value":1}\n'
        cache.write_bytes(rejected)
        retained_run = run_edge()
        self.assertIn("forwarded batch samples=1", retained_run.stdout.splitlines())
        self.assertIn("diagnose sent: 1024 points", retained_run.stdout.splitlines())
        self.assertEqual(cache.read_bytes(), rejected)
        self.assertIn(retained_notice, retained_run.stderr.splitlines())
        replay_only = subprocess.run(
            [edge_exe, "--stdin"], input="", cwd=workspace, env=config, capture_output=True,
            encoding="utf-8", timeout=20, creationflags=creation_flags,
        )
        self.assertNotEqual(replay_only.returncode, 0, replay_only.stdout)
        self.assertIn("cache replay incomplete", replay_only.stderr)
        self.assertNotIn("input requests:", replay_only.stdout)
        self.assertEqual(cache.read_bytes(), rejected)


if __name__ == "__main__":
    unittest.main()
