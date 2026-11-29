use std::ffi::OsString;
use std::process::Command;

use pulse_edge::{EdgeConfig, DEFAULT_ADDR, DEFAULT_CACHE};

#[cfg(windows)]
fn invalid_unicode() -> OsString {
    use std::os::windows::ffi::OsStringExt;
    OsString::from_wide(&[0xd800])
}

#[cfg(unix)]
fn invalid_unicode() -> OsString {
    use std::os::unix::ffi::OsStringExt;
    OsString::from_vec(vec![0xff])
}

#[test]
fn environment_configuration_distinguishes_missing_and_invalid_values() {
    const SCENARIO: &str = "PULSE_TEST_ENV_SCENARIO";
    const KEYS: [&str; 8] = [
        "PULSE_CLOUD_ADDR",
        "PULSE_CACHE_PATH",
        "PULSE_EDGE_DEVICE_ID",
        "PULSE_SAMPLE_COUNT",
        "PULSE_SAMPLE_INTERVAL_MS",
        "PULSE_SAMPLE_RATE_HZ",
        "PULSE_ROTATION_HZ",
        "PULSE_BEARING_AMPLITUDE",
    ];
    if let Ok(scenario) = std::env::var(SCENARIO) {
        match scenario.as_str() {
            "missing" => {
                let config = EdgeConfig::from_env().unwrap();
                assert_eq!(config.cloud_addr, DEFAULT_ADDR);
                assert_eq!(config.cache_path, DEFAULT_CACHE);
                assert_eq!(config, EdgeConfig::from_lookup(|_| None).unwrap());
            }
            "unicode" => {
                let config = EdgeConfig::from_env().unwrap();
                assert_eq!(config.cache_path, "缓存-😀.jsonl");
                assert_eq!(config.sample_count, 2);
            }
            key => {
                let error = EdgeConfig::from_env()
                    .expect_err("invalid environment encoding silently selected a default");
                assert!(error.contains(key), "missing variable name: {error}");
                assert!(error.contains("Unicode"), "missing encoding error: {error}");
            }
        }
        return;
    }

    for scenario in ["missing", "unicode"].into_iter().chain(KEYS) {
        let mut child = Command::new(std::env::current_exe().unwrap());
        child.args([
            "--exact",
            "environment_configuration_distinguishes_missing_and_invalid_values",
            "--nocapture",
        ]);
        for key in KEYS {
            child.env_remove(key);
        }
        child.env(SCENARIO, scenario);
        if scenario == "unicode" {
            child.env("PULSE_CACHE_PATH", "缓存-😀.jsonl");
            child.env("PULSE_SAMPLE_COUNT", "2");
        } else if scenario != "missing" {
            child.env(scenario, invalid_unicode());
        }
        let output = child.output().unwrap();
        assert!(
            output.status.success(),
            "scenario={scenario}: {}{}",
            String::from_utf8_lossy(&output.stdout),
            String::from_utf8_lossy(&output.stderr)
        );
    }
}
