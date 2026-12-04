import json
import math
import os
import subprocess
import unittest


class FirmwareOutputTest(unittest.TestCase):
    def test_closed_output_pipe_reports_failure(self):
        for arguments in ([], ['--gateway']):
            with self.subTest(arguments=arguments):
                read_fd, write_fd = os.pipe()
                os.close(read_fd)
                with os.fdopen(write_fd, 'wb') as output:
                    completed = subprocess.run(
                        [os.environ['PULSE_FIRMWARE_EXE'], *arguments], stdout=output, timeout=10
                    )
                self.assertNotEqual(completed.returncode, 0, 'simulator reported success with no output reader')

    def test_gateway_output_carries_samples_and_original_waveform(self):
        completed = subprocess.run(
            [os.environ['PULSE_FIRMWARE_EXE'], '--gateway'], capture_output=True, check=True, timeout=10
        )
        self.assertTrue(completed.stdout.endswith(b'\n'))
        records = [line.split(b'\t', 1) for line in completed.stdout.splitlines()]
        self.assertEqual([route for route, _ in records], [b'/api/v1/samples'] * 50 + [b'/api/v1/diagnose'])
        self.assertTrue(all(len(body) <= 128 * 1024 for _, body in records))
        samples = [json.loads(body) for _, body in records[:-1]]
        self.assertEqual(samples[42]['value'], 4.8)
        self.assertEqual(samples[42]['level'], 'critical')
        diagnosis = json.loads(records[-1][1])
        self.assertEqual((diagnosis['sample_rate_hz'], diagnosis['rotation_hz']), (1000, 25))
        self.assertEqual(len(diagnosis['values']), 1024)
        for index, value in enumerate(diagnosis['values']):
            expected = (math.sin(2 * math.pi * (25 / 1000) * index)
                        + 0.15 * math.sin(2 * math.pi * (50 / 1000) * index)
                        + 0.6 * math.sin(2 * math.pi * (120 / 1000) * index))
            self.assertAlmostEqual(value, expected, delta=1e-12)
        events = [sample['event_id'] for sample in samples] + [diagnosis['event_id']]
        self.assertEqual(len(set(events)), 51)

    def test_unknown_argument_is_rejected_without_output(self):
        completed = subprocess.run(
            [os.environ['PULSE_FIRMWARE_EXE'], '--unknown'], capture_output=True, timeout=10
        )
        self.assertEqual(completed.returncode, 2)
        self.assertEqual(completed.stdout, b'')

    def test_each_reading_has_distinct_event_identity(self):
        executable = os.environ['PULSE_FIRMWARE_EXE']
        previous_events = set()
        for run in range(2):
            with self.subTest(run=run):
                completed = subprocess.run(
                    [executable], capture_output=True, text=True, check=True, timeout=10
                )
                records = [json.loads(line) for line in completed.stdout.splitlines()]
                samples = [record for record in records if record['metric'] == 'vibration_rms']
                spectra = [record for record in records if record['metric'] == 'spectrum']
                self.assertEqual(len(samples), 50)
                self.assertEqual(len(spectra), 1)
                event_ids = [record['event_id'] for record in records]
                self.assertEqual(len(set(event_ids)), len(records), 'readings share an event ID')
                self.assertTrue(all(event_ids))
                self.assertTrue(all(len(event_id) <= 128 for event_id in event_ids))
                self.assertFalse(previous_events.intersection(event_ids), 'restart reused event IDs')
                previous_events.update(event_ids)
                self.assertEqual(samples[42]['level'], 'critical')
                self.assertEqual(samples[42]['value'], 4.8)


if __name__ == '__main__':
    unittest.main()
