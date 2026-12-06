use std::io::{self, BufRead, Read};
use std::path::Path;
use std::sync::atomic::{AtomicU64, Ordering};
use std::thread;

use pulse_edge::{
    append_cache_to, batch_body, diagnose_body, flush_cache, forward_to, waveform, EdgeConfig,
    OwnedSample, BATCH_PATH, DIAGNOSE_PATH, SAMPLE_PATH,
};

fn level_of(value: f64) -> &'static str {
    if value > 4.0 {
        "critical"
    } else if value > 2.5 {
        "warning"
    } else {
        "normal"
    }
}

fn main() {
    let mut arguments = std::env::args_os().skip(1);
    let from_stdin = match (arguments.next(), arguments.next()) {
        (None, None) => false,
        (Some(argument), None) if argument == "--stdin" => true,
        _ => {
            eprintln!("usage: pulse-edge [--stdin]");
            std::process::exit(2);
        }
    };
    let config = EdgeConfig::from_env().unwrap_or_else(|error| {
        eprintln!("invalid edge configuration: {error}");
        std::process::exit(2);
    });
    let cache = Path::new(&config.cache_path);

    let replayed = flush_cache(&config.cloud_addr, cache);
    if replayed > 0 {
        println!("cache replay: acknowledged requests={replayed}");
    }
    match cache.try_exists() {
        Ok(true) => eprintln!("cache replay: cache remains at {}", cache.display()),
        Ok(false) => (),
        Err(err) => eprintln!("cache replay: cannot check {}: {err}", cache.display()),
    }

    if from_stdin {
        if let Err(error) = forward_input(&config, io::stdin().lock()) {
            eprintln!("gateway input failed: {error}");
            std::process::exit(1);
        }
        return;
    }

    let session_id = session_id();
    let mut samples = Vec::with_capacity(config.sample_count);
    for tick in 0..config.sample_count {
        let value = if tick == config.sample_count * 7 / 10 {
            4.8
        } else {
            1.2
        };
        let event_id = format!("{session_id}-sample-{tick}");
        samples.push(OwnedSample {
            event_id,
            device_id: config.device_id.clone(),
            metric: "vibration_rms".to_string(),
            value,
            level: level_of(value).to_string(),
            temp_c: 55.0 + (tick % 10) as f64,
        });
        if tick + 1 < config.sample_count {
            thread::sleep(config.sample_interval);
        }
    }
    let batch = batch_body(&samples);
    if forward_to(&config.cloud_addr, BATCH_PATH, &batch) {
        println!("forwarded batch samples={}", samples.len());
    } else {
        append_cache_to(cache, BATCH_PATH, &batch).expect("cache offline sample batch");
        println!("cached for retry: batch samples={}", samples.len());
    }

    let values = waveform(
        config.rotation_hz,
        config.bearing_amplitude,
        1024,
        config.sample_rate_hz,
    );
    let diagnosis_event_id = format!("{session_id}-spectrum-0");
    let body = diagnose_body(
        &diagnosis_event_id,
        &config.device_id,
        &values,
        config.sample_rate_hz,
        config.rotation_hz,
    );
    if forward_to(&config.cloud_addr, DIAGNOSE_PATH, &body) {
        println!("diagnose sent: {} points", values.len());
    } else {
        append_cache_to(cache, DIAGNOSE_PATH, &body).expect("cache offline diagnosis");
        println!("cached for retry: diagnosis points={}", values.len());
    }
}

fn read_input(input: &mut impl BufRead) -> io::Result<Option<(String, String)>> {
    // Match the cloud/outbox payload limit, plus route, tab and CRLF framing.
    const MAX_BODY: usize = 128 * 1024;
    const MAX_LINE: usize = MAX_BODY + BATCH_PATH.len() + 3;
    let invalid = || {
        io::Error::new(
            io::ErrorKind::InvalidData,
            "invalid or oversized input record",
        )
    };
    let mut line = Vec::new();
    let length = input
        .take((MAX_LINE + 1) as u64)
        .read_until(b'\n', &mut line)?;
    if length == 0 {
        return Ok(None);
    }
    if length > MAX_LINE || line.pop() != Some(b'\n') {
        return Err(invalid());
    }
    if line.last() == Some(&b'\r') {
        line.pop();
    }
    let line = String::from_utf8(line).map_err(|_| invalid())?;
    let (route, body) = line.split_once('\t').ok_or_else(invalid)?;
    if !matches!(route, SAMPLE_PATH | BATCH_PATH | DIAGNOSE_PATH)
        || body.is_empty()
        || body.len() > MAX_BODY
        || body.contains('\r')
    {
        return Err(invalid());
    }
    Ok(Some((route.to_string(), body.to_string())))
}

fn forward_input(config: &EdgeConfig, mut input: impl BufRead) -> io::Result<()> {
    let mut forwarded = 0;
    let mut cached = 0;
    loop {
        let input_error = |error: io::Error| {
            io::Error::new(
                error.kind(),
                format!(
                    "input record {} (forwarded={forwarded}, cached={cached}): {error}",
                    forwarded + cached + 1
                ),
            )
        };
        let Some((route, body)) = read_input(&mut input).map_err(&input_error)? else {
            break;
        };
        if cached == 0 && forward_to(&config.cloud_addr, &route, &body) {
            forwarded += 1;
        } else {
            append_cache_to(Path::new(&config.cache_path), &route, &body).map_err(input_error)?;
            cached += 1;
        }
    }
    if forwarded == 0 && cached == 0 && Path::new(&config.cache_path).try_exists()? {
        return Err(io::Error::other("cache replay incomplete"));
    }
    println!("input requests: forwarded={forwarded}, cached={cached}");
    Ok(())
}

fn session_id() -> String {
    static COUNTER: AtomicU64 = AtomicU64::new(0);
    format!(
        "{}-{}-{}",
        std::process::id(),
        std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .map(|elapsed| elapsed.as_nanos())
            .unwrap_or_default(),
        COUNTER.fetch_add(1, Ordering::Relaxed)
    )
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::Cursor;

    #[test]
    fn input_preserves_payload_and_accepts_lf_and_crlf() {
        for route in [SAMPLE_PATH, BATCH_PATH, DIAGNOSE_PATH] {
            for ending in ["\n", "\r\n"] {
                let body = "{\t\"device_id\":\"电机\",\"value\":1.2500}";
                let mut input = Cursor::new(format!("{route}\t{body}{ending}{route}\t[]{ending}"));
                assert_eq!(
                    read_input(&mut input).unwrap(),
                    Some((route.to_string(), body.to_string()))
                );
                assert_eq!(
                    read_input(&mut input).unwrap(),
                    Some((route.to_string(), "[]".to_string()))
                );
                assert_eq!(read_input(&mut input).unwrap(), None);
            }
        }
    }

    #[test]
    fn input_rejects_invalid_framing_and_encoding() {
        for bytes in [
            b"{}\n".as_slice(),
            b"/admin\t{}\n",
            b"/api/v1/samples\t\n",
            b"/api/v1/samples\t{}",
            b"/api/v1/samples\t{}\r\r\n",
            b"/api/v1/samples\t\xff\n",
            b"\n",
        ] {
            assert_eq!(
                read_input(&mut Cursor::new(bytes)).unwrap_err().kind(),
                io::ErrorKind::InvalidData,
                "{bytes:?}"
            );
        }
    }

    #[test]
    fn input_bounds_reads_and_counts_payload_bytes_without_framing() {
        for route in [SAMPLE_PATH, BATCH_PATH, DIAGNOSE_PATH] {
            for ending in ["\n", "\r\n"] {
                let body = "é".repeat(64 * 1024);
                let mut input = Cursor::new(format!("{route}\t{body}{ending}"));
                assert_eq!(read_input(&mut input).unwrap().unwrap().1, body);
                let mut input = Cursor::new(format!("{route}\t{body}x{ending}"));
                assert!(read_input(&mut input).is_err());
            }
        }
        let mut input = Cursor::new(vec![b'x'; 1024 * 1024]);
        assert!(read_input(&mut input).is_err());
        assert!(input.position() < 129 * 1024);
    }
}
