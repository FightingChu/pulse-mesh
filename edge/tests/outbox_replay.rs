use std::fs;
use std::io::{BufRead, BufReader, Read, Write};
use std::net::{TcpListener, TcpStream};
use std::path::{Path, PathBuf};
use std::thread;
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use pulse_edge::{
    append_cache, append_cache_to, diagnose_body, flush_cache, read_cache, waveform, Sample,
    BATCH_PATH, DIAGNOSE_PATH, SAMPLE_PATH,
};

struct TestCache(PathBuf);

impl TestCache {
    fn new() -> Self {
        let timestamp = SystemTime::now().duration_since(UNIX_EPOCH).unwrap();
        Self(std::env::temp_dir().join(format!(
            "pulse-replay-{}-{}.jsonl",
            std::process::id(),
            timestamp.as_nanos()
        )))
    }

    fn path(&self) -> &Path {
        &self.0
    }
}

impl Drop for TestCache {
    fn drop(&mut self) {
        let _ = fs::remove_file(&self.0);
    }
}

fn read_request(stream: &mut TcpStream) -> String {
    // Accepted sockets can inherit the listener's nonblocking mode on Windows.
    stream.set_nonblocking(false).unwrap();
    stream
        .set_read_timeout(Some(Duration::from_secs(5)))
        .unwrap();
    let mut reader = BufReader::new(stream);
    let mut line = String::new();
    reader.read_line(&mut line).unwrap();
    assert!(line.starts_with("POST /api/v1/samples HTTP/1.1"));
    let mut content_length = None;
    loop {
        line.clear();
        assert!(reader.read_line(&mut line).unwrap() > 0);
        if line == "\r\n" {
            break;
        }
        if let Some(raw) = line.strip_prefix("Content-Length: ") {
            content_length = Some(raw.trim().parse::<usize>().unwrap());
        }
    }
    let mut body = vec![0; content_length.unwrap()];
    reader.read_exact(&mut body).unwrap();
    String::from_utf8(body).unwrap()
}

#[test]
fn appending_during_replay_preserves_new_records() {
    let cache = TestCache::new();
    let initial = r#"{"event_id":"before-replay"}"#;
    let appended = r#"{"event_id":"during-replay"}"#;
    append_cache(cache.path(), initial).unwrap();
    let listener = TcpListener::bind("127.0.0.1:0").unwrap();
    let address = listener.local_addr().unwrap().to_string();
    let writer_path = cache.0.clone();
    let worker = thread::spawn(move || {
        let (mut stream, _) = listener.accept().unwrap();
        assert_eq!(read_request(&mut stream), initial);
        append_cache(&writer_path, appended).unwrap();
        stream
            .write_all(b"HTTP/1.1 201 Created\r\nContent-Length: 0\r\n\r\n")
            .unwrap();
    });
    let acknowledged = flush_cache(&address, cache.path());
    worker.join().unwrap();
    assert_eq!(acknowledged, 1);
    assert_eq!(
        read_cache(cache.path()).unwrap(),
        vec![
            format!("{SAMPLE_PATH}\t{initial}"),
            format!("{SAMPLE_PATH}\t{appended}")
        ]
    );

    let listener = TcpListener::bind("127.0.0.1:0").unwrap();
    let address = listener.local_addr().unwrap().to_string();
    let worker = thread::spawn(move || {
        for expected in [initial, appended] {
            let (mut stream, _) = listener.accept().unwrap();
            assert_eq!(read_request(&mut stream), expected);
            stream
                .write_all(b"HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
                .unwrap();
        }
    });
    let acknowledged = flush_cache(&address, cache.path());
    worker.join().unwrap();
    assert_eq!(acknowledged, 2);
    assert!(!cache.path().exists());
}

#[test]
fn large_finite_waveform_can_be_cached_without_changing_payload() {
    let cache = TestCache::new();
    let values = waveform(25.0, 1e200, 1024, 1000.0);
    let body = diagnose_body("large-waveform", "motor-01", &values, 1000.0, 25.0);
    append_cache_to(cache.path(), DIAGNOSE_PATH, &body).unwrap();
    assert_eq!(
        read_cache(cache.path()).unwrap(),
        vec![format!("{DIAGNOSE_PATH}\t{body}")]
    );
}

#[test]
fn legacy_json_tabs_are_preserved_during_replay() {
    for body in [
        "{\t\"event_id\":\"legacy\",\"device_id\":\"motor-01\",\"metric\":\"v\",\"value\":1}",
        "\t {\"event_id\":\"legacy\",\"value\":\t1}\t",
        "{\"event_id\":\"legacy\",\"value\":1}\t",
    ] {
        for prefix in ["", "/api/v1/samples\t"] {
            for (status, expected) in [(201, 1), (503, 0)] {
                let cache = TestCache::new();
                let original = format!("{prefix}{body}\n");
                fs::write(cache.path(), &original).unwrap();
                let listener = TcpListener::bind("127.0.0.1:0").unwrap();
                listener.set_nonblocking(true).unwrap();
                let address = listener.local_addr().unwrap().to_string();
                let replay_path = cache.0.clone();
                let replay = thread::spawn(move || flush_cache(&address, &replay_path));
                let received = loop {
                    match listener.accept() {
                        Ok((mut stream, _)) => {
                            let received = read_request(&mut stream);
                            write!(
                                stream,
                                "HTTP/1.1 {status} Result\r\nContent-Length: 0\r\n\r\n"
                            )
                            .unwrap();
                            break Some(received);
                        }
                        Err(error) if error.kind() == std::io::ErrorKind::WouldBlock => {
                            if replay.is_finished() {
                                break None;
                            }
                            thread::sleep(Duration::from_millis(1));
                        }
                        Err(error) => panic!("accept replay: {error}"),
                    }
                };
                let acknowledged = replay.join().unwrap();
                assert_eq!(
                    received.as_deref(),
                    Some(body),
                    "prefix={prefix:?} status={status}"
                );
                assert_eq!(acknowledged, expected);
                if expected == 1 {
                    assert!(!cache.path().exists());
                } else {
                    assert_eq!(fs::read(cache.path()).unwrap(), original.as_bytes());
                }
            }
        }
    }
}

#[test]
fn unsupported_cache_routes_are_not_treated_as_legacy_json() {
    for route in ["/unknown", "/api/v1/samples/", " /api/v1/samples"] {
        let cache = TestCache::new();
        let original = format!("{route}\t{{\t\"event_id\":\"preserve\"}}\n");
        fs::write(cache.path(), &original).unwrap();
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        listener.set_nonblocking(true).unwrap();
        assert_eq!(
            flush_cache(&listener.local_addr().unwrap().to_string(), cache.path()),
            0
        );
        assert_eq!(
            listener.accept().unwrap_err().kind(),
            std::io::ErrorKind::WouldBlock
        );
        assert_eq!(fs::read(cache.path()).unwrap(), original.as_bytes());
    }
}

#[test]
fn incomplete_or_invalid_success_headers_keep_cache() {
    let responses = [
        b"HTTP/1.1 200 OK\r\n".to_vec(),
        b"HTTP/1.1 200 OK\r\nContent-Length: 0\r\n".to_vec(),
        b"HTTP/1.1 +200 OK\r\nContent-Length: 0\r\n\r\n".to_vec(),
        b"HTTP/1.1 0200 OK\r\nContent-Length: 0\r\n\r\n".to_vec(),
        "HTTP/1.1\u{00a0}200 OK\r\nContent-Length: 0\r\n\r\n"
            .as_bytes()
            .to_vec(),
        "HTTP/1.1 200\u{2003}OK\r\nContent-Length: 0\r\n\r\n"
            .as_bytes()
            .to_vec(),
        b"HTTP/1.1\t200 OK\r\nContent-Length: 0\r\n\r\n".to_vec(),
        b" HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n".to_vec(),
        b"HTTP/1.1 200 OK\0detail\r\nContent-Length: 0\r\n\r\n".to_vec(),
        b"HTTP/1.1 200 OK\ndetail\r\nContent-Length: 0\r\n\r\n".to_vec(),
        b"HTTP/1.1 200 OK\rdetail\r\nContent-Length: 0\r\n\r\n".to_vec(),
        b"HTTP/1.1 200 OK\x7fdetail\r\nContent-Length: 0\r\n\r\n".to_vec(),
        b"HTTP/1.1 103 Early\0Hints\r\n\r\nHTTP/1.1 200 OK\r\n\r\n".to_vec(),
        b"HTTP/1.\xff 200 OK\r\nContent-Length: 0\r\n\r\n".to_vec(),
        b"HTTP/1.1 2\xff0 OK\r\nContent-Length: 0\r\n\r\n".to_vec(),
        b"HTTP/1.1 200 OK\r\nMissing-Colon\r\n\r\n".to_vec(),
        b"HTTP/1.1 200 OK\r\nX-Test : value\r\n\r\n".to_vec(),
        b"HTTP/1.1 200 OK\r\nX-Test: before\0after\r\n\r\n".to_vec(),
        b"HTTP/1.1 103 Early Hints\r\nBad Name: value\r\n\r\nHTTP/1.1 200 OK\r\n\r\n".to_vec(),
        b"HTTP/1.1 103 Early Hints\r\n\r\nHTTP/1.1 200 OK\r\nX-Test: value\nX-Other: value\r\n\r\n"
            .to_vec(),
        [b"HTTP/1.1 200 OK\r\nX-Padding: ".as_slice(), &[b'x'; 8192]].concat(),
    ];
    for response in responses {
        let cache = TestCache::new();
        let body = r#"{"event_id":"pending"}"#;
        append_cache(cache.path(), body).unwrap();
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let address = listener.local_addr().unwrap().to_string();
        let worker = thread::spawn(move || {
            let (mut stream, _) = listener.accept().unwrap();
            assert_eq!(read_request(&mut stream), body);
            let _ = stream.write_all(&response);
        });
        let acknowledged = flush_cache(&address, cache.path());
        worker.join().unwrap();
        assert_eq!(acknowledged, 0);
        assert_eq!(
            read_cache(cache.path()).unwrap(),
            vec![format!("{SAMPLE_PATH}\t{body}")]
        );
    }
}

#[test]
fn opaque_status_reasons_allow_successful_cache_replay() {
    for response in [
        b"HTTP/1.1 201 Re\xe7u\r\nContent-Length: 0\r\n\r\n".as_slice(),
        b"HTTP/1.1 103 \xff\r\n\r\nHTTP/1.1 200 Re\xe7u\r\nContent-Length: 0\r\n\r\n".as_slice(),
        b"HTTP/1.1 201 Created\r\nX-Detail: Re\xe7u\tOK\r\nX-Empty:\r\nContent-Length: 0\r\n\r\n"
            .as_slice(),
    ] {
        let cache = TestCache::new();
        let body = r#"{"event_id":"opaque-reason"}"#;
        append_cache(cache.path(), body).unwrap();
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let address = listener.local_addr().unwrap().to_string();
        let worker = thread::spawn(move || {
            let (mut stream, _) = listener.accept().unwrap();
            assert_eq!(read_request(&mut stream), body);
            stream.write_all(response).unwrap();
        });
        let acknowledged = flush_cache(&address, cache.path());
        worker.join().unwrap();
        assert_eq!(acknowledged, 1, "response {response:?}");
        assert!(!cache.path().exists());
    }
}

#[test]
fn response_header_limit_controls_cache_acknowledgement() {
    for header_length in [8191usize, 8192, 8193, 8300] {
        let cache = TestCache::new();
        let body = r#"{"event_id":"header-limit"}"#;
        append_cache(cache.path(), body).unwrap();
        let prefix = b"HTTP/1.1 201 Created\r\nContent-Length: 0\r\nX-Padding: ";
        let suffix = b"\r\n\r\n";
        let mut response = prefix.to_vec();
        response.resize(header_length - suffix.len(), b'x');
        response.extend_from_slice(suffix);
        assert_eq!(response.len(), header_length);

        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let address = listener.local_addr().unwrap().to_string();
        let worker = thread::spawn(move || {
            let (mut stream, _) = listener.accept().unwrap();
            assert_eq!(read_request(&mut stream), body);
            let _ = stream.write_all(&response);
        });
        let acknowledged = flush_cache(&address, cache.path());
        worker.join().unwrap();
        if header_length <= 8192 {
            assert_eq!(acknowledged, 1, "header length {header_length}");
            assert!(!cache.path().exists());
        } else {
            assert_eq!(acknowledged, 0, "header length {header_length}");
            assert_eq!(
                read_cache(cache.path()).unwrap(),
                vec![format!("{SAMPLE_PATH}\t{body}")]
            );
        }
    }
}

#[test]
fn interim_headers_do_not_decide_cache_acknowledgement() {
    for (final_response, expected) in [
        (
            b"HTTP/1.1 201 Created\r\nContent-Length: 0\r\n\r\n".as_slice(),
            1,
        ),
        (
            b"HTTP/1.1 503 Unavailable\r\nContent-Length: 0\r\n\r\n".as_slice(),
            0,
        ),
        (b"".as_slice(), 0),
    ] {
        let cache = TestCache::new();
        let body = r#"{"event_id":"interim-response"}"#;
        append_cache(cache.path(), body).unwrap();
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let address = listener.local_addr().unwrap().to_string();
        let worker = thread::spawn(move || {
            let (mut stream, _) = listener.accept().unwrap();
            assert_eq!(read_request(&mut stream), body);
            let response = [
                b"HTTP/1.1 100 Continue\r\n\r\nHTTP/1.1 103 Early Hints\r\n\r\n".as_slice(),
                final_response,
            ]
            .concat();
            let _ = stream.write_all(&response);
        });
        let acknowledged = flush_cache(&address, cache.path());
        worker.join().unwrap();
        assert_eq!(acknowledged, expected);
        if expected == 1 {
            assert!(!cache.path().exists());
        } else {
            assert_eq!(
                read_cache(cache.path()).unwrap(),
                vec![format!("{SAMPLE_PATH}\t{body}")]
            );
        }
    }
}

#[test]
fn escaped_sample_strings_replay_as_one_unchanged_record() {
    let cache = TestCache::new();
    let body = Sample {
        event_id: "event\"\\\n\t",
        device_id: "电机",
        metric: "vibration\r\nvalue",
        value: 1.25,
        level: "normal",
        temp_c: 55.5,
    }
    .to_json();
    append_cache(cache.path(), &body).unwrap();
    assert_eq!(
        read_cache(cache.path()).unwrap(),
        vec![format!("{SAMPLE_PATH}\t{body}")]
    );
    let listener = TcpListener::bind("127.0.0.1:0").unwrap();
    let address = listener.local_addr().unwrap().to_string();
    let worker = thread::spawn(move || {
        let (mut stream, _) = listener.accept().unwrap();
        assert_eq!(read_request(&mut stream), body);
        stream
            .write_all(b"HTTP/1.1 201 Created\r\nContent-Length: 0\r\n\r\n")
            .unwrap();
    });
    let acknowledged = flush_cache(&address, cache.path());
    worker.join().unwrap();
    assert_eq!(acknowledged, 1);
    assert!(!cache.path().exists());
}

#[test]
fn appending_after_unterminated_record_keeps_cache_unchanged() {
    for tail in [
        b"/api/v1/samples\t{\"event_id\":\"partial".as_slice(),
        b"/api/v1/samples\t{\"event_id\":\"complete\"}".as_slice(),
        b"{\"event_id\":\"legacy\"}".as_slice(),
        b"/api/v1/diagnose\t{\"device_id\":\"\xe7".as_slice(),
        b"\r".as_slice(),
    ] {
        for prefix in [
            b"".as_slice(),
            b"/api/v1/samples\t{\"event_id\":\"saved\"}\n".as_slice(),
        ] {
            for route in [SAMPLE_PATH, BATCH_PATH, DIAGNOSE_PATH] {
                let cache = TestCache::new();
                let original = [prefix, tail].concat();
                fs::write(cache.path(), &original).unwrap();
                let result = append_cache_to(cache.path(), route, r#"{"event_id":"next"}"#);
                assert!(
                    result.is_err(),
                    "accepted unterminated tail {tail:?} for {route}"
                );
                assert_eq!(result.unwrap_err().kind(), std::io::ErrorKind::InvalidData);
                assert_eq!(fs::read(cache.path()).unwrap(), original);
            }
        }
    }
}

#[test]
fn appending_after_complete_line_preserves_record_boundaries() {
    for original in [
        b"".as_slice(),
        b"{\"event_id\":\"legacy\"}\n".as_slice(),
        b"/api/v1/samples\t{\"event_id\":\"saved\"}\r\n".as_slice(),
    ] {
        let cache = TestCache::new();
        fs::write(cache.path(), original).unwrap();
        let body = r#"{"event_id":"next"}"#;
        append_cache(cache.path(), body).unwrap();
        let appended = format!("{SAMPLE_PATH}\t{body}\n");
        assert_eq!(
            fs::read(cache.path()).unwrap(),
            [original, appended.as_bytes()].concat()
        );
    }
}

#[test]
fn complete_unterminated_record_can_be_acknowledged_before_appending() {
    for prefix in ["", "/api/v1/samples\t"] {
        let cache = TestCache::new();
        let body = r#"{"event_id":"complete-tail"}"#;
        fs::write(cache.path(), format!("{prefix}{body}")).unwrap();
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let address = listener.local_addr().unwrap().to_string();
        let worker = thread::spawn(move || {
            let (mut stream, _) = listener.accept().unwrap();
            assert_eq!(read_request(&mut stream), body);
            stream
                .write_all(b"HTTP/1.1 201 Created\r\nContent-Length: 0\r\n\r\n")
                .unwrap();
        });
        let acknowledged = flush_cache(&address, cache.path());
        worker.join().unwrap();
        assert_eq!(acknowledged, 1);
        assert!(!cache.path().exists());
        append_cache(cache.path(), r#"{"event_id":"new-reading"}"#).unwrap();
        assert_eq!(
            read_cache(cache.path()).unwrap(),
            vec![format!("{SAMPLE_PATH}\t{{\"event_id\":\"new-reading\"}}")]
        );
    }
}

#[test]
fn oversized_cache_is_not_loaded_replayed_or_modified() {
    let cache = TestCache::new();
    let prefix = format!("{SAMPLE_PATH}\t{{\"event_id\":\"preserve-me\"}}\n");
    let length = 64 * 1024 * 1024 + 1;
    {
        let mut file = fs::File::create(cache.path()).unwrap();
        file.write_all(prefix.as_bytes()).unwrap();
        file.set_len(length).unwrap();
    }
    let result = read_cache(cache.path());
    assert!(result.is_err(), "loaded a cache larger than 64 MiB");
    assert_eq!(result.unwrap_err().kind(), std::io::ErrorKind::InvalidData);

    let listener = TcpListener::bind("127.0.0.1:0").unwrap();
    listener.set_nonblocking(true).unwrap();
    assert_eq!(
        flush_cache(&listener.local_addr().unwrap().to_string(), cache.path()),
        0
    );
    assert_eq!(
        listener.accept().unwrap_err().kind(),
        std::io::ErrorKind::WouldBlock
    );
    assert_eq!(cache.path().metadata().unwrap().len(), length);
    let mut retained = vec![0; prefix.len()];
    fs::File::open(cache.path())
        .unwrap()
        .read_exact(&mut retained)
        .unwrap();
    assert_eq!(retained, prefix.as_bytes());
}

#[test]
fn empty_cache_read_preserves_existing_file() {
    let cache = TestCache::new();
    fs::write(cache.path(), b"").unwrap();
    assert!(read_cache(cache.path()).unwrap().is_empty());
    assert_eq!(fs::read(cache.path()).unwrap(), b"");
}

#[test]
fn cache_at_capacity_can_still_be_read() {
    let cache = TestCache::new();
    let limit = 64 * 1024 * 1024;
    fs::File::create(cache.path())
        .unwrap()
        .set_len(limit)
        .unwrap();
    let records = read_cache(cache.path()).unwrap();
    assert_eq!(records.len(), 1);
    assert_eq!(records[0].len() as u64, limit);
    assert!(records[0].bytes().all(|byte| byte == 0));
    assert_eq!(cache.path().metadata().unwrap().len(), limit);
}

#[test]
fn cache_that_grows_over_capacity_during_replay_is_preserved() {
    let cache = TestCache::new();
    let body = r#"{"event_id":"before-growth"}"#;
    append_cache(cache.path(), body).unwrap();
    let original = fs::read(cache.path()).unwrap();
    let length = 64 * 1024 * 1024 + 1;
    let listener = TcpListener::bind("127.0.0.1:0").unwrap();
    let address = listener.local_addr().unwrap().to_string();
    let writer_path = cache.0.clone();
    let worker = thread::spawn(move || {
        let (mut stream, _) = listener.accept().unwrap();
        assert_eq!(read_request(&mut stream), body);
        fs::OpenOptions::new()
            .write(true)
            .open(writer_path)
            .unwrap()
            .set_len(length)
            .unwrap();
        stream
            .write_all(b"HTTP/1.1 201 Created\r\nContent-Length: 0\r\n\r\n")
            .unwrap();
    });
    let acknowledged = flush_cache(&address, cache.path());
    worker.join().unwrap();
    assert_eq!(acknowledged, 1);
    assert_eq!(cache.path().metadata().unwrap().len(), length);
    let mut retained = vec![0; original.len()];
    fs::File::open(cache.path())
        .unwrap()
        .read_exact(&mut retained)
        .unwrap();
    assert_eq!(retained, original);
}
