import os
import math
import sys
import unittest
from decimal import Decimal, localcontext

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "..", "app"))

import main


class AssessTest(unittest.TestCase):
    def test_normal_reading(self):
        result = main.assess("motor-01", "vibration_rms", [1.1, 1.2, 1.0, 1.3, 1.2, 1.25])
        self.assertEqual(result["level"], "normal")
        self.assertEqual(result["device_id"], "motor-01")
        self.assertAlmostEqual(result["last"], 1.25)

    def test_moderate_deviation_is_warning(self):
        result = main.assess("motor-01", "vibration_rms", [1.1, 1.2, 1.0, 1.3, 1.2, 1.5])
        self.assertEqual(result["level"], "warning")
        self.assertGreaterEqual(abs(result["z"]), main.WARN_Z)

    def test_spike_does_not_mask_itself(self):
        history = [1.1, 1.2, 1.0, 1.3, 1.2]
        result = main.assess("motor-01", "vibration_rms", history + [4.8])
        self.assertEqual(result["level"], "critical")
        self.assertAlmostEqual(result["z"], main.zscore(4.8, history), places=3)

    def test_extreme_spike_is_critical(self):
        result = main.assess("motor-01", "vibration_rms", [1.0, 1.0, 1.0, 1.0, 1.0, 12.0])
        self.assertEqual(result["level"], "critical")

    def test_short_series_is_neutral(self):
        result = main.assess("motor-01", "vibration_rms", [1.0, 2.0])
        self.assertEqual(result["z"], 0.0)
        self.assertEqual(result["level"], "normal")

    def test_empty_series(self):
        result = main.assess("motor-01", "vibration_rms", [])
        self.assertEqual(result["last"], 0.0)
        self.assertEqual(result["rms"], 0.0)

    def test_rms_value(self):
        self.assertAlmostEqual(main.rms([3.0, 4.0]), 3.5355339059327378)

    def test_rms_preserves_large_finite_measurements(self):
        for value in (1e154, 1e200, 1e308, float.fromhex("0x1.fffffffffffffp+1023")):
            with self.subTest(value=value):
                result = main.assess("motor-01", "vibration_rms", [value] * 6)
                self.assertTrue(math.isfinite(result["rms"]))
                self.assertAlmostEqual(result["rms"] / value, 1.0)
                self.assertEqual(result["level"], "normal")

    def test_entry_points_reject_non_numeric_samples(self):
        for invalid in (True, False, None, "0", [], {}, 10**400, float("inf"), float("nan")):
            for operation in ("assess", "diagnose"):
                with self.subTest(operation=operation, invalid=repr(invalid)):
                    with self.assertRaises(ValueError):
                        if operation == "assess":
                            main.assess("motor-01", "vibration_rms", [0, invalid])
                        else:
                            main.diagnose("motor-01", [invalid] + [0.0] * 1023)

    def test_zscore_preserves_large_finite_readings(self):
        cases = (
            ([1e308] * 5, 1e308, 0.0),
            ([1e200, -1e200, 1e200], -1e200, -math.sqrt(2)),
            ([1e-200, -1e-200, 1e-200], -1e-200, -(4 / 3) * 1e-194),
        )
        for history, value, expected in cases:
            with self.subTest(history=history, value=value):
                actual = main.zscore(value, history)
                self.assertTrue(math.isfinite(actual))
                self.assertAlmostEqual(actual / expected if expected else actual, 1.0 if expected else 0.0, places=6)

    def test_extreme_spikes_preserve_historical_variance(self):
        for amplitude, spike in ((1.0, 1e200), (1e100, 1e300), (1e100, sys.float_info.max), (1e-8, 1e200)):
            for sign in (-1, 1):
                with self.subTest(amplitude=amplitude, spike=spike, sign=sign):
                    history = [amplitude, -amplitude, amplitude]
                    value = sign * spike
                    with localcontext() as context:
                        context.prec = 80
                        numbers = [Decimal.from_float(item) for item in history]
                        mean = sum(numbers) / len(numbers)
                        deviation = (sum((item - mean) ** 2 for item in numbers) / len(numbers)).sqrt()
                        expected = float((Decimal.from_float(value) - mean) / max(deviation, Decimal.from_float(main.SD_FLOOR)))
                    actual = main.zscore(value, history)
                    self.assertTrue(math.isfinite(actual))
                    self.assertAlmostEqual(actual / expected, 1.0, places=12)
                    result = main.assess("motor-01", "vibration_rms", history + [value])
                    self.assertAlmostEqual(result["z"] / expected, 1.0, places=12)
                    self.assertTrue(math.isfinite(result["rms"]))
                    self.assertEqual(result["level"], "critical")

    def test_representable_offsets_preserve_anomaly_scores(self):
        history = [-2.0, 0.0, 2.0, 0.0]
        for value, level in ((4.0, "normal"), (6.0, "warning"), (10.0, "critical"), (-6.0, "warning")):
            for offset in (-1e16, 1e16):
                with self.subTest(value=value, offset=offset):
                    shifted = [offset + item for item in history + [value]]
                    self.assertEqual([item - offset for item in shifted], history + [value])
                    expected = value / math.sqrt(2.0)
                    self.assertAlmostEqual(main.zscore(shifted[-1], shifted[:-1]), expected, places=12)
                    result = main.assess("motor-01", "vibration_rms", shifted)
                    self.assertEqual(result["z"], round(expected, 3))
                    self.assertEqual(result["level"], level)
                    self.assertEqual(result["last"], shifted[-1])
                    self.assertTrue(math.isfinite(result["rms"]))

    def test_opposite_large_reading_preserves_finite_score(self):
        for minimum in (5e307, 8e307):
            with self.subTest(minimum=minimum):
                history = [1e308, 1e308, minimum]
                value = -1e308
                with localcontext() as context:
                    context.prec = 80
                    numbers = [Decimal.from_float(item) for item in history]
                    mean = sum(numbers) / len(numbers)
                    deviation = (sum((item - mean) ** 2 for item in numbers) / len(numbers)).sqrt()
                    expected = float((Decimal.from_float(value) - mean) / deviation)
                result = main.assess("motor-01", "vibration_rms", history + [value])
                self.assertEqual(result["z"], round(expected, 3))
                self.assertEqual(result["level"], "critical")

    def test_integer_baselines_preserve_small_anomalies(self):
        history = [-1, 0, 1, 0]
        for offset in (10**16, -(10**16), 10**100 + 1, -(10**100) - 1, 10**308):
            for value, level in ((2, "normal"), (4, "warning"), (5, "critical"), (-4, "warning")):
                with self.subTest(offset=offset, value=value):
                    values = [offset + item for item in history + [value]]
                    expected = value / math.sqrt(0.5)
                    self.assertAlmostEqual(main.zscore(values[-1], values[:-1]), expected, places=12)
                    result = main.assess("motor-01", "vibration_rms", values)
                    self.assertEqual(result["z"], round(expected, 3))
                    self.assertEqual(result["level"], level)
                    self.assertEqual(result["last"], offset + value)
                    self.assertTrue(math.isfinite(result["rms"]))

    def test_integer_offset_overflow_preserves_finite_score(self):
        history = [10**308, 10**308, 8 * 10**307]
        value = -(10**308)
        with localcontext() as context:
            context.prec = 80
            mean = sum(Decimal(item) for item in history) / len(history)
            deviation = (sum((Decimal(item) - mean) ** 2 for item in history) / len(history)).sqrt()
            expected = float((Decimal(value) - mean) / deviation)
        result = main.assess("motor-01", "vibration_rms", history + [value])
        self.assertEqual(result["z"], round(expected, 3))
        self.assertEqual(result["level"], "critical")

    def test_mixed_integral_baselines_preserve_anomaly_scores(self):
        for offset in (10**16, 10**18, 2**330, -(10**18), -(2**330), 10**100 + 1):
            for values in (
                [offset + 1, float(offset), offset + 1, offset + 5],
                [offset - 1, float(offset), offset - 1, offset - 5],
                [offset + 1, float(offset), offset - 1, offset + 4],
                [float(offset), offset + 1, offset - 1, offset + 5],
                [offset - 1, offset - 2, offset - 3, float(offset)],
            ):
                with self.subTest(offset=offset, values=values):
                    with localcontext() as context:
                        context.prec = 400
                        exact = [Decimal(item) for item in values]
                        mean = sum(exact[:-1]) / 3
                        sd = (sum((item - mean)**2 for item in exact[:-1]) / 3).sqrt()
                        expected = float((exact[-1] - mean) / max(sd, Decimal("0.000001")))
                    self.assertAlmostEqual(main.zscore(values[-1], values[:-1]), expected, places=12)
                    result = main.assess("motor-01", "vibration_rms", values)
                    self.assertEqual(result["z"], round(expected, 3))
                    self.assertEqual(result["level"], "critical" if abs(expected) >= 6 else "warning" if abs(expected) >= 3 else "normal")
                    self.assertEqual(result["last"], values[-1])
                    self.assertIs(type(result["last"]), type(values[-1]))

    def test_mixed_fractional_values_preserve_anomaly_scores(self):
        for values in ([1, 1.5, 2, 4.5], [1.5, 2, 2.5, 8], [-2, -1.5, -1, -4.5]):
            with self.subTest(values=values):
                mean = sum(values[:-1]) / 3
                sd = math.sqrt(sum((item - mean)**2 for item in values[:-1]) / 3)
                expected = (values[-1] - mean) / sd
                self.assertAlmostEqual(main.zscore(values[-1], values[:-1]), expected, places=12)

    def test_diagnose_rejects_non_numeric_frequencies(self):
        for field in ("sample_rate_hz", "rotation_hz"):
            for invalid in (True, False, None, "1000", [], {}, 10**400, float("inf"), float("nan")):
                with self.subTest(field=field, invalid=repr(invalid)):
                    with self.assertRaises(ValueError):
                        main.diagnose("motor-01", [0.0] * 1024, **{field: invalid})

    def test_assess_rejects_numeric_overflow(self):
        for values in ([1e308, 1e308, 1e308, -1e308], [0.0, 0.0, 0.0, 1e308]):
            with self.subTest(values=values):
                with self.assertRaisesRegex(ValueError, "numeric range"):
                    main.assess("motor-01", "vibration_rms", values)

    def test_assess_preserves_large_representable_results(self):
        for values in ([1e100] * 6, [1e308] * 6, [1e200, -1e200] * 3, [1e-200, -1e-200] * 3):
            with self.subTest(values=values):
                result = main.assess("motor-01", "vibration_rms", values)
                self.assertTrue(math.isfinite(result["rms"]))
                self.assertEqual(result["z"], round(main.zscore(values[-1], main.baseline(values)), 3))
                self.assertEqual(result["level"], "normal")
                self.assertAlmostEqual(result["rms"] / max(abs(value) for value in values), 1)


if __name__ == "__main__":
    unittest.main()
