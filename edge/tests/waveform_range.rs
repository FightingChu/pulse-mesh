use pulse_edge::{diagnose_body, waveform, EdgeConfig};

#[test]
fn zero_phase_sines_at_nyquist_have_zero_samples() {
    for (rotation, amplitude, rate) in [(0.0, 1e12, 240.0), (500.0, 0.0, 1000.0)] {
        assert_eq!(waveform(rotation, amplitude, 1024, rate), vec![0.0; 1024]);
    }
    // At a quarter turn per sample the fundamental survives, but its second harmonic vanishes.
    for (i, v) in waveform(250.0, 0.0, 1024, 1000.0).iter().enumerate() {
        assert_eq!(*v, (std::f64::consts::FRAC_PI_2 * i as f64).sin());
    }
    let near = waveform(0.0, 1.0, 1024, 240.01);
    assert!(near.iter().any(|v| v.abs() > 0.1));
}

#[test]
fn accepted_large_frequencies_produce_finite_waveforms() {
    for rotation in ["1e307", "2e307", "4e307"] {
        let config = EdgeConfig::from_lookup(|key| match key {
            "PULSE_SAMPLE_RATE_HZ" => Some("1e308".to_string()),
            "PULSE_ROTATION_HZ" => Some(rotation.to_string()),
            "PULSE_BEARING_AMPLITUDE" => Some("0".to_string()),
            _ => None,
        })
        .unwrap();
        let values = waveform(
            config.rotation_hz,
            config.bearing_amplitude,
            1024,
            config.sample_rate_hz,
        );
        assert_eq!(values.len(), 1024);
        let equivalent_rotation = config.rotation_hz / config.sample_rate_hz * 1000.0;
        let reference = waveform(equivalent_rotation, 0.0, 1024, 1000.0);
        for (index, (actual, expected)) in values.iter().zip(reference).enumerate() {
            assert!(actual.is_finite(), "rotation={rotation} sample={index}");
            assert!(
                (actual - expected).abs() < 1e-10,
                "rotation={rotation} sample={index}: {actual} != {expected}"
            );
        }
        let body = diagnose_body(
            "range-test",
            "motor-01",
            &values,
            config.sample_rate_hz,
            config.rotation_hz,
        );
        assert!(!body.contains("NaN") && !body.contains("inf"));
    }
}

#[test]
fn ordinary_waveform_keeps_existing_signal_components() {
    for (rotation, amplitude, rate) in [(25.0, 0.6, 1000.0), (30.0, 0.3, 2048.0), (0.0, 0.0, 240.0)]
    {
        let values = waveform(rotation, amplitude, 1024, rate);
        assert_eq!(values.len(), 1024);
        for (index, actual) in values.iter().enumerate() {
            let time = index as f64 / rate;
            let expected = (std::f64::consts::TAU * rotation * time).sin()
                + 0.15 * (std::f64::consts::TAU * 2.0 * rotation * time).sin()
                + amplitude * (std::f64::consts::TAU * 120.0 * time).sin();
            assert!(
                (actual - expected).abs() < 1e-12,
                "sample={index}: {actual} != {expected}"
            );
        }
    }
}

#[test]
fn accepted_large_amplitudes_fit_diagnosis_request_limit() {
    for amplitude in ["1e100", "1e200", "1e308", "1.7976931348623157e308"] {
        let config = EdgeConfig::from_lookup(|key| match key {
            "PULSE_BEARING_AMPLITUDE" => Some(amplitude.to_string()),
            "PULSE_EDGE_DEVICE_ID" => Some("m".repeat(64)),
            _ => None,
        })
        .unwrap();
        let values = waveform(
            config.rotation_hz,
            config.bearing_amplitude,
            1024,
            config.sample_rate_hz,
        );
        assert!(values.iter().all(|value| value.is_finite()));
        let body = diagnose_body(
            &"e".repeat(128),
            &config.device_id,
            &values,
            config.sample_rate_hz,
            config.rotation_hz,
        );
        assert!(
            body.len() <= 128 * 1024,
            "amplitude={amplitude}: {} bytes exceed the API and cache limit",
            body.len()
        );
        let numbers = body
            .split_once("\"values\":[")
            .unwrap()
            .1
            .split_once(']')
            .unwrap()
            .0;
        let decoded: Vec<f64> = numbers
            .split(',')
            .map(|number| number.parse().unwrap())
            .collect();
        assert_eq!(decoded.len(), values.len());
        for (index, (actual, original)) in decoded.iter().zip(&values).enumerate() {
            assert!(actual.is_finite());
            if original.abs() >= 1e16 {
                assert_eq!(actual, original, "amplitude={amplitude}, sample={index}");
            } else {
                assert!((actual - original).abs() <= 0.00005, "sample={index}");
            }
        }
    }
}
