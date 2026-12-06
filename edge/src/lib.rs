use std::fmt::Write as _;
use std::fs::{self, OpenOptions};
use std::io::{self, Read, Seek, Write};
use std::net::{SocketAddr, TcpStream, ToSocketAddrs};
use std::path::Path;
use std::sync::Mutex;
use std::time::{Duration, Instant};

pub const DEFAULT_ADDR: &str = "127.0.0.1:8080";
pub const DEFAULT_CACHE: &str = "cache.jsonl";
pub const SAMPLE_PATH: &str = "/api/v1/samples";
pub const BATCH_PATH: &str = "/api/v1/samples/batch";
pub const DIAGNOSE_PATH: &str = "/api/v1/diagnose";
const MAX_CACHE_BYTES: u64 = 64 * 1024 * 1024;
const MAX_RECORD_BYTES: usize = 128 * 1024;
static OUTBOX_LOCK: Mutex<()> = Mutex::new(());

#[derive(Clone, Debug, PartialEq)]
pub struct EdgeConfig {
    pub cloud_addr: String,
    pub cache_path: String,
    pub device_id: String,
    pub sample_count: usize,
    pub sample_interval: Duration,
    pub sample_rate_hz: f64,
    pub rotation_hz: f64,
    pub bearing_amplitude: f64,
}

impl EdgeConfig {
    pub fn from_env() -> Result<Self, String> {
        let mut invalid_key = None;
        let config = Self::from_lookup(|key| match std::env::var(key) {
            Ok(value) => Some(value),
            Err(std::env::VarError::NotPresent) => None,
            Err(std::env::VarError::NotUnicode(_)) => {
                invalid_key = Some(key.to_string());
                None
            }
        });
        if let Some(key) = invalid_key {
            return Err(format!("{key} must contain valid Unicode"));
        }
        config
    }

    pub fn from_lookup(mut get: impl FnMut(&str) -> Option<String>) -> Result<Self, String> {
        let cloud_addr = get("PULSE_CLOUD_ADDR").unwrap_or_else(|| DEFAULT_ADDR.to_string());
        let cache_path = get("PULSE_CACHE_PATH").unwrap_or_else(|| DEFAULT_CACHE.to_string());
        if cloud_addr.is_empty() {
            return Err("PULSE_CLOUD_ADDR must not be empty".to_string());
        }
        if cache_path.is_empty() {
            return Err("PULSE_CACHE_PATH must not be empty".to_string());
        }
        let device_id = get("PULSE_EDGE_DEVICE_ID").unwrap_or_else(|| "motor-01".to_string());
        if device_id.is_empty()
            || device_id.len() > 64
            || !device_id
                .bytes()
                .all(|byte| byte.is_ascii_alphanumeric() || matches!(byte, b'-' | b'_' | b'.'))
        {
            return Err(
                "PULSE_EDGE_DEVICE_ID must be 1-64 ASCII letters, digits, dot, dash or underscore"
                    .to_string(),
            );
        }

        let sample_count = parse_env(&mut get, "PULSE_SAMPLE_COUNT", 10usize)?;
        if !(1..=100).contains(&sample_count) {
            return Err("PULSE_SAMPLE_COUNT must be between 1 and 100".to_string());
        }
        let sample_interval_ms = parse_env(&mut get, "PULSE_SAMPLE_INTERVAL_MS", 200u64)?;
        if sample_interval_ms > 60_000 {
            return Err("PULSE_SAMPLE_INTERVAL_MS must not exceed 60000".to_string());
        }
        let sample_rate_hz = parse_env(&mut get, "PULSE_SAMPLE_RATE_HZ", 1000.0f64)?;
        let rotation_hz = parse_env(&mut get, "PULSE_ROTATION_HZ", 25.0f64)?;
        let bearing_amplitude = parse_env(&mut get, "PULSE_BEARING_AMPLITUDE", 0.6f64)?;
        if !sample_rate_hz.is_finite()
            || !rotation_hz.is_finite()
            || !bearing_amplitude.is_finite()
            || sample_rate_hz <= 0.0
            || sample_rate_hz < 240.0
            || rotation_hz < 0.0
            || sample_rate_hz < 2.0 * rotation_hz
            || bearing_amplitude < 0.0
        {
            return Err(
                "sampling rate must be at least 240 Hz; frequencies and amplitude must be finite and non-negative"
                    .to_string(),
            );
        }

        Ok(Self {
            cloud_addr,
            cache_path,
            device_id,
            sample_count,
            sample_interval: Duration::from_millis(sample_interval_ms),
            sample_rate_hz,
            rotation_hz,
            bearing_amplitude,
        })
    }
}

fn parse_env<T: std::str::FromStr>(
    get: &mut impl FnMut(&str) -> Option<String>,
    key: &str,
    default: T,
) -> Result<T, String> {
    match get(key) {
        Some(raw) => raw.parse().map_err(|_| format!("invalid {key}: {raw}")),
        None => Ok(default),
    }
}

pub struct Sample<'a> {
    pub event_id: &'a str,
    pub device_id: &'a str,
    pub metric: &'a str,
    pub value: f64,
    pub level: &'a str,
    pub temp_c: f64,
}

pub struct OwnedSample {
    pub event_id: String,
    pub device_id: String,
    pub metric: String,
    pub value: f64,
    pub level: String,
    pub temp_c: f64,
}

fn escape_json_string(value: &str) -> String {
    let mut escaped = String::with_capacity(value.len());
    for character in value.chars() {
        match character {
            '"' => escaped.push_str("\\\""),
            '\\' => escaped.push_str("\\\\"),
            '\n' => escaped.push_str("\\n"),
            '\r' => escaped.push_str("\\r"),
            '\t' => escaped.push_str("\\t"),
            '\u{0008}' => escaped.push_str("\\b"),
            '\u{000c}' => escaped.push_str("\\f"),
            '\u{0000}'..='\u{001f}' => {
                write!(&mut escaped, "\\u{:04x}", character as u32).unwrap();
            }
            _ => escaped.push(character),
        }
    }
    escaped
}

impl Sample<'_> {
    pub fn to_json(&self) -> String {
        format!(
            "{{\"event_id\":\"{}\",\"device_id\":\"{}\",\"metric\":\"{}\",\"value\":{:.2},\"level\":\"{}\",\"temp_c\":{:.1}}}",
            escape_json_string(self.event_id),
            escape_json_string(self.device_id),
            escape_json_string(self.metric),
            self.value,
            escape_json_string(self.level),
            self.temp_c
        )
    }
}

impl OwnedSample {
    pub fn to_json(&self) -> String {
        Sample {
            event_id: &self.event_id,
            device_id: &self.device_id,
            metric: &self.metric,
            value: self.value,
            level: &self.level,
            temp_c: self.temp_c,
        }
        .to_json()
    }
}

pub fn forward(addr: &str, body: &str) -> bool {
    forward_to(addr, SAMPLE_PATH, body)
}

pub fn forward_to(addr: &str, path: &str, body: &str) -> bool {
    if path != SAMPLE_PATH && path != BATCH_PATH && path != DIAGNOSE_PATH {
        return false;
    }
    let request = format!(
        "POST {} HTTP/1.1\r\nHost: {}\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{}",
        path,
        addr,
        body.len(),
        body
    );
    let Ok(addresses) = addr.to_socket_addrs() else {
        return false;
    };
    let Some(mut stream) =
        connect_before_deadline(addresses, Instant::now() + Duration::from_secs(5))
    else {
        return false;
    };
    let _ = stream.set_write_timeout(Some(Duration::from_secs(5)));
    if stream.write_all(request.as_bytes()).is_err() {
        return false;
    }
    read_http_success(&mut ResponseReader {
        stream,
        deadline: Instant::now() + Duration::from_secs(5),
    })
}

fn connect_before_deadline(
    addresses: impl Iterator<Item = SocketAddr>,
    deadline: Instant,
) -> Option<TcpStream> {
    for address in addresses {
        let remaining = deadline.saturating_duration_since(Instant::now());
        if remaining.is_zero() {
            return None;
        }
        if let Ok(stream) = TcpStream::connect_timeout(&address, remaining) {
            return (Instant::now() < deadline).then_some(stream);
        }
    }
    None
}

struct ResponseReader {
    stream: TcpStream,
    deadline: Instant,
}

impl Read for ResponseReader {
    fn read(&mut self, buffer: &mut [u8]) -> io::Result<usize> {
        let remaining = self.deadline.saturating_duration_since(Instant::now());
        if remaining.is_zero() {
            return Err(io::ErrorKind::TimedOut.into());
        }
        self.stream.set_read_timeout(Some(remaining))?;
        let result = self.stream.read(buffer);
        if Instant::now() >= self.deadline {
            return Err(io::ErrorKind::TimedOut.into());
        }
        result
    }
}

fn read_http_success(stream: &mut impl Read) -> bool {
    let mut response: Vec<u8> = Vec::with_capacity(256);
    let mut chunk = [0u8; 256];
    let mut header_start = 0;
    loop {
        while let Some(header_length) = response[header_start..]
            .windows(4)
            .position(|window| window == b"\r\n\r\n")
        {
            let header_end = header_start + header_length + 4;
            let header = &response[header_start..header_end];
            let Some(line_end) = header.windows(2).position(|window| window == b"\r\n") else {
                return false;
            };
            let mut parts = header[..line_end].splitn(3, |byte| *byte == b' ');
            let version = parts.next();
            let status = parts
                .next()
                .filter(|code| code.len() == 3 && code.iter().all(|byte| byte.is_ascii_digit()))
                .and_then(|code| std::str::from_utf8(code).ok()?.parse::<u16>().ok());
            if parts.next().is_none_or(|reason| {
                reason
                    .iter()
                    .any(|byte| byte.is_ascii_control() && *byte != b'\t')
            }) {
                return false;
            }
            for line in
                header[line_end + 2..header.len() - 2].split_inclusive(|byte| *byte == b'\n')
            {
                let Some(field) = line.strip_suffix(b"\r\n") else {
                    return false;
                };
                let Some(colon) = field.iter().position(|byte| *byte == b':') else {
                    return false;
                };
                if colon == 0
                    || !field[..colon].iter().all(|byte| {
                        byte.is_ascii_alphanumeric() || b"!#$%&'*+-.^_`|~".contains(byte)
                    })
                    || field[colon + 1..]
                        .iter()
                        .any(|byte| byte.is_ascii_control() && *byte != b'\t')
                {
                    return false;
                }
            }
            match (version, status) {
                (Some(b"HTTP/1.1" | b"HTTP/1.0"), Some(100 | 102..=199)) => {
                    header_start = header_end;
                }
                (Some(b"HTTP/1.1" | b"HTTP/1.0"), Some(200..=299)) => return true,
                _ => return false,
            }
        }
        if response.len() == 8192 {
            return false;
        }
        let remaining = (8192 - response.len()).min(chunk.len());
        match stream.read(&mut chunk[..remaining]) {
            Ok(0) => return false,
            Ok(count) => response.extend_from_slice(&chunk[..count]),
            Err(error) if error.kind() == io::ErrorKind::Interrupted => continue,
            Err(_) => return false,
        }
    }
}

pub fn waveform(
    rotation_hz: f64,
    bearing_amplitude: f64,
    n: usize,
    sample_rate_hz: f64,
) -> Vec<f64> {
    if !rotation_hz.is_finite()
        || !bearing_amplitude.is_finite()
        || !sample_rate_hz.is_finite()
        || sample_rate_hz <= 0.0
    {
        return Vec::new();
    }
    // A zero-phase sine sampled every half or whole turn is zero at every sample.
    let sine_step = |turns: f64| {
        if turns == 0.5 || turns == 1.0 {
            0.0
        } else {
            std::f64::consts::TAU * turns
        }
    };
    let rotation_turns = rotation_hz / sample_rate_hz;
    let rotation_step = sine_step(rotation_turns);
    let harmonic_step = sine_step(2.0 * rotation_turns);
    let bearing_step = sine_step(120.0 / sample_rate_hz);
    (0..n)
        .map(|index| {
            let fundamental = (rotation_step * index as f64).sin();
            let harmonic = 0.15 * (harmonic_step * index as f64).sin();
            let bearing = bearing_amplitude * (bearing_step * index as f64).sin();
            fundamental + harmonic + bearing
        })
        .collect()
}

pub fn diagnose_body(
    event_id: &str,
    device_id: &str,
    values: &[f64],
    sample_rate_hz: f64,
    rotation_hz: f64,
) -> String {
    if !sample_rate_hz.is_finite() || sample_rate_hz <= 0.0 || !rotation_hz.is_finite() {
        return String::new();
    }
    let encoded: Vec<String> = values
        .iter()
        .map(|v| {
            if v.abs() >= 1e16 || (*v != 0.0 && v.abs() < 0.0001) {
                format!("{v:e}")
            } else {
                format!("{v:.4}")
            }
        })
        .collect();
    format!(
        "{{\"event_id\":\"{}\",\"device_id\":\"{}\",\"values\":[{}],\"sample_rate_hz\":{},\"rotation_hz\":{}}}",
        escape_json_string(event_id),
        escape_json_string(device_id),
        encoded.join(","),
        sample_rate_hz,
        rotation_hz
    )
}

pub fn batch_body(samples: &[OwnedSample]) -> String {
    let encoded: Vec<String> = samples.iter().map(OwnedSample::to_json).collect();
    format!("[{}]", encoded.join(","))
}

pub fn append_cache(path: &Path, body: &str) -> io::Result<()> {
    append_cache_to(path, SAMPLE_PATH, body)
}

pub fn append_cache_to(path: &Path, route: &str, body: &str) -> io::Result<()> {
    if route != SAMPLE_PATH && route != BATCH_PATH && route != DIAGNOSE_PATH {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            "unsupported cache route",
        ));
    }
    if body.len() > MAX_RECORD_BYTES || body.contains(['\r', '\n']) {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            "invalid or oversized cache record",
        ));
    }
    let _guard = OUTBOX_LOCK
        .lock()
        .map_err(|_| io::Error::other("offline cache lock poisoned"))?;
    let mut file = OpenOptions::new()
        .create(true)
        .read(true)
        .write(true)
        .open(path)?;
    let start = file.metadata()?.len();
    let mut record = Vec::with_capacity(route.len() + body.len() + 2);
    writeln!(&mut record, "{}\t{}", route, body)?;
    if start.saturating_add(record.len() as u64) > MAX_CACHE_BYTES {
        return Err(io::Error::new(
            io::ErrorKind::WriteZero,
            "offline cache limit reached",
        ));
    }
    if start > 0 {
        file.seek(std::io::SeekFrom::End(-1))?;
        let mut last_byte = [0u8; 1];
        file.read_exact(&mut last_byte)?;
        if last_byte[0] != b'\n' {
            return Err(io::Error::new(
                io::ErrorKind::InvalidData,
                "offline cache has an unterminated record; replay or recover it before appending",
            ));
        }
    }
    file.seek(std::io::SeekFrom::End(0))?;
    if let Err(write_error) = file.write_all(&record).and_then(|()| file.sync_data()) {
        let rollback_error = file.set_len(start).and_then(|()| file.sync_data());
        return match rollback_error {
            Ok(()) => Err(write_error),
            Err(rollback_error) => Err(io::Error::new(
                rollback_error.kind(),
                format!("write failed: {write_error}; rollback failed: {rollback_error}"),
            )),
        };
    }
    Ok(())
}

fn read_cache_snapshot(path: &Path) -> io::Result<String> {
    let file = fs::File::open(path)?;
    if file.metadata()?.len() > MAX_CACHE_BYTES {
        return Err(io::Error::new(
            io::ErrorKind::InvalidData,
            "offline cache limit exceeded",
        ));
    }
    let mut content = String::new();
    file.take(MAX_CACHE_BYTES + 1)
        .read_to_string(&mut content)?;
    if content.len() as u64 > MAX_CACHE_BYTES {
        return Err(io::Error::new(
            io::ErrorKind::InvalidData,
            "offline cache limit exceeded",
        ));
    }
    Ok(content)
}

pub fn read_cache(path: &Path) -> io::Result<Vec<String>> {
    let _guard = OUTBOX_LOCK
        .lock()
        .map_err(|_| io::Error::other("offline cache lock poisoned"))?;
    let content = match read_cache_snapshot(path) {
        Ok(content) => content,
        Err(error) if error.kind() == io::ErrorKind::NotFound => return Ok(Vec::new()),
        Err(error) => return Err(error),
    };
    Ok(content.lines().map(String::from).collect())
}

pub fn flush_cache(addr: &str, path: &Path) -> usize {
    let pending = {
        let Ok(_guard) = OUTBOX_LOCK.lock() else {
            eprintln!("cache replay: cannot read cache: offline cache lock poisoned");
            return 0;
        };
        match read_cache_snapshot(path) {
            Ok(content) => content,
            Err(error) if error.kind() == io::ErrorKind::NotFound => return 0,
            Err(error) => {
                eprintln!("cache replay: cannot read cache: {error}");
                return 0;
            }
        }
    };
    let mut sent = 0;
    for line in pending.lines() {
        let (route, body) = if line.trim_start_matches([' ', '\t', '\r']).starts_with('{') {
            (SAMPLE_PATH, line)
        } else {
            line.split_once('\t').unwrap_or((SAMPLE_PATH, line))
        };
        let failure = if body.len() > MAX_RECORD_BYTES {
            Some("payload exceeds 128 KiB")
        } else if route != SAMPLE_PATH && route != BATCH_PATH && route != DIAGNOSE_PATH {
            Some("unsupported route")
        } else if !forward_to(addr, route, body) {
            Some("request not acknowledged")
        } else {
            None
        };
        if let Some(reason) = failure {
            eprintln!(
                "cache replay: record {} (acknowledged={sent}): {reason}",
                sent + 1
            );
            return sent;
        }
        sent += 1;
    }
    remove_unchanged_cache(path, &pending);
    sent
}

fn remove_unchanged_cache(path: &Path, snapshot: &str) {
    let Ok(_guard) = OUTBOX_LOCK.lock() else {
        eprintln!("cache replay: cannot verify acknowledged cache: offline cache lock poisoned");
        return;
    };
    match read_cache_snapshot(path) {
        Ok(current) if current == snapshot => {
            if let Err(error) = fs::remove_file(path) {
                if error.kind() != io::ErrorKind::NotFound {
                    eprintln!("cache replay: cannot remove acknowledged cache: {error}");
                }
            }
        }
        Ok(_) => eprintln!("cache replay: cache changed during replay; retained"),
        Err(error) if error.kind() == io::ErrorKind::NotFound => (),
        Err(error) => eprintln!("cache replay: cannot verify acknowledged cache: {error}"),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::Cursor;
    use std::path::PathBuf;

    fn temp_path(name: &str) -> PathBuf {
        let mut p = std::env::temp_dir();
        p.push(format!("pulse-edge-{}-{}", std::process::id(), name));
        let _ = fs::remove_file(&p);
        p
    }

    #[test]
    fn response_header_limit_is_independent_of_read_boundaries() {
        for header_length in [8191usize, 8192, 8193, 8300] {
            let mut response = b"HTTP/1.1 200 OK\r\nX-Padding: ".to_vec();
            response.resize(header_length - 4, b'x');
            response.extend_from_slice(b"\r\n\r\n");
            for first_read in [1usize, 127, 256] {
                let mut stream = Cursor::new(&response[..first_read])
                    .chain(Cursor::new(&response[first_read..]));
                assert_eq!(
                    read_http_success(&mut stream),
                    header_length <= 8192,
                    "header length {header_length}, first read {first_read}"
                );
                let (prefix, remainder) = stream.into_inner();
                assert!(prefix.position() + remainder.position() <= 8192);
            }
        }
    }

    #[test]
    fn response_body_does_not_count_toward_header_limit() {
        let mut response = b"HTTP/1.1 200 OK\r\nContent-Length: 9000\r\n\r\n".to_vec();
        response.extend_from_slice(&[b'x'; 9000]);
        assert!(read_http_success(&mut Cursor::new(response)));
    }

    #[test]
    fn interrupted_response_reads_resume_without_losing_header_bytes() {
        struct InterruptedOnce<'a> {
            prefix: Cursor<&'a [u8]>,
            suffix: Cursor<&'a [u8]>,
            pending: bool,
        }

        impl Read for InterruptedOnce<'_> {
            fn read(&mut self, buffer: &mut [u8]) -> io::Result<usize> {
                if self.prefix.position() < self.prefix.get_ref().len() as u64 {
                    return self.prefix.read(buffer);
                }
                if self.pending {
                    self.pending = false;
                    return Err(io::ErrorKind::Interrupted.into());
                }
                self.suffix.read(buffer)
            }
        }

        for (response, expected) in [
            (
                b"HTTP/1.1 201 Created\r\nContent-Length: 0\r\n\r\n".as_slice(),
                true,
            ),
            (
                b"HTTP/1.1 103 Early Hints\r\n\r\nHTTP/1.1 200 OK\r\nX-Detail: ready\r\n\r\n"
                    .as_slice(),
                true,
            ),
            (b"HTTP/1.1 503 Unavailable\r\n\r\n".as_slice(), false),
            (
                b"HTTP/1.1 200 OK\r\nBad Header: value\r\n\r\n".as_slice(),
                false,
            ),
            (b"HTTP/1.1 200 OK\r\n".as_slice(), false),
        ] {
            for split in 0..=response.len() {
                let mut stream = InterruptedOnce {
                    prefix: Cursor::new(&response[..split]),
                    suffix: Cursor::new(&response[split..]),
                    pending: true,
                };
                assert_eq!(
                    read_http_success(&mut stream),
                    expected,
                    "response={response:?}, interrupted after {split} bytes"
                );
            }
        }
    }

    #[test]
    fn terminal_response_read_errors_are_not_retried() {
        struct FailedRead {
            kind: io::ErrorKind,
            calls: usize,
        }

        impl Read for FailedRead {
            fn read(&mut self, _: &mut [u8]) -> io::Result<usize> {
                self.calls += 1;
                assert_eq!(self.calls, 1, "retried terminal read error {:?}", self.kind);
                Err(self.kind.into())
            }
        }

        for kind in [
            io::ErrorKind::TimedOut,
            io::ErrorKind::WouldBlock,
            io::ErrorKind::ConnectionReset,
        ] {
            let mut stream = FailedRead { kind, calls: 0 };
            assert!(!read_http_success(&mut stream));
            assert_eq!(stream.calls, 1);
        }
    }

    #[test]
    fn response_header_fields_reject_invalid_syntax() {
        let mut fields = vec![
            b"Missing-Colon\r\n".to_vec(),
            b": empty-name\r\n".to_vec(),
            b"Bad Name: value\r\n".to_vec(),
            b"Bad(Name): value\r\n".to_vec(),
            b"X-Test : value\r\n".to_vec(),
            b"X-\xff: value\r\n".to_vec(),
            b"X-Test: value\r\n folded\r\n".to_vec(),
            b"X-Test: value\r\n\tcontinued: value\r\n".to_vec(),
            b"X-Test: value\nX-Other: value\r\n".to_vec(),
        ];
        for control in (0u8..=31).chain(std::iter::once(127)) {
            if control != b'\t' {
                fields.push([b"X-Test: before".as_slice(), &[control], b"after\r\n"].concat());
            }
        }
        for field in fields {
            for response in [
                [b"HTTP/1.1 200 OK\r\n".as_slice(), &field, b"\r\n"].concat(),
                [
                    b"HTTP/1.1 103 Early Hints\r\n".as_slice(),
                    &field,
                    b"\r\nHTTP/1.1 200 OK\r\n\r\n",
                ]
                .concat(),
                [
                    b"HTTP/1.1 103 Early Hints\r\n\r\nHTTP/1.1 200 OK\r\n".as_slice(),
                    &field,
                    b"\r\n",
                ]
                .concat(),
            ] {
                for split in 0..=response.len() {
                    let mut stream =
                        Cursor::new(&response[..split]).chain(Cursor::new(&response[split..]));
                    assert!(
                        !read_http_success(&mut stream),
                        "accepted invalid header field {field:?}, response={response:?}, split={split}"
                    );
                }
            }
        }
    }

    #[test]
    fn response_header_fields_accept_tokens_and_opaque_values() {
        let mut fields =
            b"X-!#$%&'*+-.^_`|~09aZ:\tvalue: detail \t\r\nX-Empty:\r\nX-Opaque: ".to_vec();
        fields.extend(0x80u8..=0xff);
        fields.extend_from_slice(b"\r\n");
        let response = [
            b"HTTP/1.1 103 Early Hints\r\n".as_slice(),
            &fields,
            b"\r\nHTTP/1.1 201 Created\r\n",
            &fields,
            b"Content-Length: 0\r\n\r\n",
        ]
        .concat();
        for split in 0..=response.len() {
            let mut stream = Cursor::new(&response[..split]).chain(Cursor::new(&response[split..]));
            assert!(read_http_success(&mut stream), "split={split}");
        }
    }

    #[test]
    fn response_status_fields_require_ascii_space_separators() {
        for status_line in [
            "HTTP/1.1\u{00a0}200 OK",
            "HTTP/1.1\u{2003}200 OK",
            "HTTP/1.1\t200 OK",
            "HTTP/1.1 200\u{00a0}OK",
            "HTTP/1.1 200\tOK",
            " HTTP/1.1 200 OK",
            "HTTP/1.1  200 OK",
            "HTTP/1.1 200",
        ] {
            let response = format!("{status_line}\r\nContent-Length: 0\r\n\r\n");
            for prefix in ["", "HTTP/1.1 103 Early Hints\r\n\r\n"] {
                let wire = format!("{prefix}{response}");
                for split in 0..=wire.len() {
                    let mut stream = Cursor::new(&wire.as_bytes()[..split])
                        .chain(Cursor::new(&wire.as_bytes()[split..]));
                    assert!(
                        !read_http_success(&mut stream),
                        "accepted malformed status {status_line:?}, prefix={prefix:?}, split={split}"
                    );
                }
            }
        }
    }

    #[test]
    fn response_status_reason_rejects_control_bytes() {
        for control in (0u8..=31).chain(std::iter::once(127)) {
            if control == b'\t' {
                continue;
            }
            let status_line = format!("HTTP/1.1 200 OK{}detail\r\n\r\n", char::from(control));
            for response in [
                status_line.clone(),
                format!(
                    "HTTP/1.1 103 Early{0}Hints\r\n\r\nHTTP/1.1 200 OK\r\n\r\n",
                    char::from(control)
                ),
                format!("HTTP/1.1 103 Early Hints\r\n\r\n{status_line}"),
            ] {
                for split in 0..=response.len() {
                    let mut stream = Cursor::new(&response.as_bytes()[..split])
                        .chain(Cursor::new(&response.as_bytes()[split..]));
                    assert!(
                        !read_http_success(&mut stream),
                        "accepted control byte {control:#04x}, response={response:?}, split={split}"
                    );
                }
            }
        }
    }

    #[test]
    fn response_status_reasons_accept_opaque_high_bytes() {
        for octet in 0x80u8..=0xff {
            for (status, expected) in [
                (200, true),
                (201, true),
                (204, true),
                (400, false),
                (503, false),
            ] {
                let final_response = [
                    format!("HTTP/1.1 {status} ").as_bytes(),
                    &[octet],
                    b"\r\nContent-Length: 0\r\n\r\n",
                ]
                .concat();
                let interim = [b"HTTP/1.1 103 ".as_slice(), &[octet], b"\r\n\r\n"].concat();
                for prefix in [b"".as_slice(), interim.as_slice()] {
                    let response = [prefix, final_response.as_slice()].concat();
                    for split in 0..=response.len() {
                        let mut stream =
                            Cursor::new(&response[..split]).chain(Cursor::new(&response[split..]));
                        assert_eq!(
                            read_http_success(&mut stream),
                            expected,
                            "reason octet {octet:#04x}, status={status}, interim={}, split={split}",
                            !prefix.is_empty()
                        );
                    }
                }
            }
        }
    }

    #[test]
    fn response_status_reason_does_not_change_success() {
        for status_line in [
            "HTTP/1.0 200 OK",
            "HTTP/1.1 201 Created successfully",
            "HTTP/1.1 204 ",
            "HTTP/1.1 200 OK\twith detail",
            "HTTP/1.1 200 已接收\u{00a0}正常",
        ] {
            let response = format!("{status_line}\r\nContent-Length: 0\r\n\r\n");
            assert!(
                read_http_success(&mut Cursor::new(response)),
                "{status_line:?}"
            );
        }
    }

    #[test]
    fn informational_responses_require_a_final_success() {
        let interim =
            b"HTTP/1.1 100 Continue\r\n\r\nHTTP/1.1 103 Early Hints\r\nLink: </health>\r\n\r\n";
        for (final_response, expected) in [
            (
                b"HTTP/1.1 201 Created\r\nContent-Length: 0\r\n\r\n".as_slice(),
                true,
            ),
            (
                b"HTTP/1.1 503 Unavailable\r\nContent-Length: 0\r\n\r\n".as_slice(),
                false,
            ),
            (b"HTTP/1.1 200 OK\r\n".as_slice(), false),
            (b"HTTP/1.1 +200 OK\r\n\r\n".as_slice(), false),
            (b"".as_slice(), false),
        ] {
            let response = [interim.as_slice(), final_response].concat();
            for split in 0..=response.len() {
                let mut stream =
                    Cursor::new(&response[..split]).chain(Cursor::new(&response[split..]));
                assert_eq!(
                    read_http_success(&mut stream),
                    expected,
                    "final response {:?}, split {split}",
                    String::from_utf8_lossy(final_response)
                );
            }
        }
        assert!(!read_http_success(&mut Cursor::new(
            b"HTTP/1.1 101 Switching Protocols\r\n\r\nHTTP/1.1 200 OK\r\n\r\n"
        )));
    }

    #[test]
    fn informational_responses_share_the_header_read_budget() {
        for total_length in [8192usize, 8193] {
            let mut response = b"HTTP/1.1 103 Early Hints\r\nX-Padding: ".to_vec();
            let final_response = b"\r\n\r\nHTTP/1.1 201 Created\r\nContent-Length: 0\r\n\r\n";
            response.resize(total_length - final_response.len(), b'x');
            response.extend_from_slice(final_response);
            let mut stream = Cursor::new(response);
            assert_eq!(read_http_success(&mut stream), total_length <= 8192);
            assert!(stream.position() <= 8192);
        }
    }

    #[test]
    fn body_keeps_edge_verdict() {
        let body = Sample {
            event_id: "boot-123-sample-0",
            device_id: "motor-01",
            metric: "vibration_rms",
            value: 1.234,
            level: "normal",
            temp_c: 55.5,
        }
        .to_json();
        assert_eq!(
            body,
            "{\"event_id\":\"boot-123-sample-0\",\"device_id\":\"motor-01\",\"metric\":\"vibration_rms\",\"value\":1.23,\"level\":\"normal\",\"temp_c\":55.5}"
        );
    }

    #[test]
    fn edge_config_has_safe_defaults() {
        let config = EdgeConfig::from_lookup(|_| None).unwrap();
        assert_eq!(config.cloud_addr, DEFAULT_ADDR);
        assert_eq!(config.cache_path, DEFAULT_CACHE);
        assert_eq!(config.device_id, "motor-01");
        assert_eq!(config.sample_count, 10);
        assert_eq!(config.sample_interval, Duration::from_millis(200));
        assert_eq!(config.sample_rate_hz, 1000.0);
    }

    #[test]
    fn edge_config_accepts_supported_overrides() {
        let config = EdgeConfig::from_lookup(|key| match key {
            "PULSE_CLOUD_ADDR" => Some("10.0.0.8:8080".to_string()),
            "PULSE_EDGE_DEVICE_ID" => Some("pump_02.a".to_string()),
            "PULSE_SAMPLE_COUNT" => Some("20".to_string()),
            "PULSE_SAMPLE_INTERVAL_MS" => Some("50".to_string()),
            "PULSE_SAMPLE_RATE_HZ" => Some("2048".to_string()),
            "PULSE_ROTATION_HZ" => Some("30".to_string()),
            _ => None,
        })
        .unwrap();
        assert_eq!(config.cloud_addr, "10.0.0.8:8080");
        assert_eq!(config.device_id, "pump_02.a");
        assert_eq!(config.sample_count, 20);
        assert_eq!(config.sample_interval, Duration::from_millis(50));
        assert_eq!(config.sample_rate_hz, 2048.0);
    }

    #[test]
    fn edge_config_rejects_out_of_range_values() {
        for (key, value) in [
            ("PULSE_CLOUD_ADDR", ""),
            ("PULSE_CACHE_PATH", ""),
            ("PULSE_EDGE_DEVICE_ID", "bad device"),
            ("PULSE_SAMPLE_COUNT", "101"),
            ("PULSE_SAMPLE_INTERVAL_MS", "60001"),
            ("PULSE_SAMPLE_RATE_HZ", "100"),
            ("PULSE_ROTATION_HZ", "600"),
            ("PULSE_BEARING_AMPLITUDE", "-1"),
        ] {
            let result = EdgeConfig::from_lookup(|candidate| {
                if candidate == key {
                    Some(value.to_string())
                } else {
                    None
                }
            });
            assert!(result.is_err(), "{key}={value} should be rejected");
        }
    }

    #[test]
    fn cache_roundtrip() {
        let path = temp_path("roundtrip");
        append_cache(&path, "{\"a\":1}").unwrap();
        append_cache(&path, "{\"b\":2}").unwrap();
        let lines = read_cache(&path).unwrap();
        assert_eq!(
            lines,
            vec![
                format!("{}\t{{\"a\":1}}", SAMPLE_PATH),
                format!("{}\t{{\"b\":2}}", SAMPLE_PATH)
            ]
        );
        assert!(path.exists(), "reading must not consume the outbox");
        let _ = fs::remove_file(path);
    }

    #[test]
    fn take_missing_cache_is_empty() {
        let path = temp_path("missing");
        assert!(read_cache(&path).unwrap().is_empty());
    }

    #[test]
    fn invalid_cache_path_is_not_reported_as_empty() {
        let path = Path::new("cache\0.jsonl");
        let expected = fs::File::open(path).unwrap_err().kind();
        assert_ne!(expected, io::ErrorKind::NotFound);
        let error = read_cache(path).expect_err("invalid path was reported as an empty cache");
        assert_eq!(error.kind(), expected);
    }

    #[test]
    fn flush_keeps_unsent_lines() {
        let path = temp_path("flush");
        append_cache(&path, "{\"a\":1}").unwrap();
        let sent = flush_cache("127.0.0.1:1", &path);
        assert_eq!(sent, 0);
        let kept = fs::read_to_string(&path).unwrap();
        assert!(kept.contains("{\"a\":1}"));
        let _ = fs::remove_file(&path);
    }

    #[test]
    fn flush_removes_cache_after_successful_ack() {
        use std::io::{Read as _, Write as _};
        use std::net::TcpListener;
        use std::thread;

        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let addr = listener.local_addr().unwrap().to_string();
        let handle = thread::spawn(move || {
            let (mut stream, _) = listener.accept().unwrap();
            let mut buf = [0u8; 512];
            let _ = stream.read(&mut buf).unwrap();
            stream
                .write_all(b"HTTP/1.1 201 Created\r\nContent-Length: 0\r\n\r\n")
                .unwrap();
        });

        let path = temp_path("flush-success");
        append_cache(&path, "{\"a\":1}").unwrap();
        assert_eq!(flush_cache(&addr, &path), 1);
        handle.join().unwrap();
        assert!(!path.exists(), "acknowledged outbox should be removed");
    }

    #[test]
    fn server_error_does_not_ack_forward() {
        use std::io::Write as _;
        use std::net::TcpListener;
        use std::thread;

        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let addr = listener.local_addr().unwrap().to_string();
        let handle = thread::spawn(move || {
            let (mut stream, _) = listener.accept().unwrap();
            stream
                .write_all(b"HTTP/1.1 500 Internal Server Error\r\nContent-Length: 0\r\n\r\n")
                .unwrap();
        });
        assert!(!forward_to(&addr, SAMPLE_PATH, "{}"));
        handle.join().unwrap();
    }

    #[test]
    fn flush_preserves_diagnosis_route() {
        use std::io::{Read as _, Write as _};
        use std::net::TcpListener;
        use std::thread;

        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let addr = listener.local_addr().unwrap().to_string();
        let handle = thread::spawn(move || {
            let (mut stream, _) = listener.accept().unwrap();
            let mut buf = [0u8; 1024];
            let n = stream.read(&mut buf).unwrap();
            stream
                .write_all(b"HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
                .unwrap();
            String::from_utf8_lossy(&buf[..n]).to_string()
        });

        let path = temp_path("flush-route");
        append_cache_to(&path, DIAGNOSE_PATH, "{\"values\":[]}").unwrap();
        assert_eq!(flush_cache(&addr, &path), 1);
        let request = handle.join().unwrap();
        assert!(request.starts_with("POST /api/v1/diagnose HTTP/1.1"));
    }

    #[test]
    fn waveform_has_expected_shape() {
        let samples = waveform(25.0, 0.6, 1024, 1000.0);
        assert_eq!(samples.len(), 1024);
        let peak = samples.iter().cloned().fold(f64::MIN, f64::max);
        assert!(peak > 1.0 && peak < 3.0, "peak = {}", peak);
    }

    #[test]
    fn invalid_waveform_configuration_returns_empty() {
        assert!(waveform(25.0, 0.6, 1024, 0.0).is_empty());
        assert!(waveform(f64::NAN, 0.6, 1024, 1000.0).is_empty());
    }

    #[test]
    fn diagnose_body_encodes_all_values() {
        let body = diagnose_body(
            "boot-123-spectrum-0",
            "motor-01",
            &[0.0, 0.5, -0.5],
            1000.0,
            25.0,
        );
        assert!(body.starts_with(
            "{\"event_id\":\"boot-123-spectrum-0\",\"device_id\":\"motor-01\",\"values\":["
        ));
        assert!(body.contains("0.0000,0.5000,-0.5000"));
        assert!(body.ends_with("],\"sample_rate_hz\":1000,\"rotation_hz\":25}"));
    }

    #[test]
    fn batch_body_encodes_multiple_idempotent_samples() {
        let body = batch_body(&[
            OwnedSample {
                event_id: "boot-1-sample-0".to_string(),
                device_id: "motor-01".to_string(),
                metric: "vibration_rms".to_string(),
                value: 1.2,
                level: "normal".to_string(),
                temp_c: 55.0,
            },
            OwnedSample {
                event_id: "boot-1-sample-1".to_string(),
                device_id: "motor-01".to_string(),
                metric: "vibration_rms".to_string(),
                value: 4.8,
                level: "critical".to_string(),
                temp_c: 56.0,
            },
        ]);
        assert!(body.starts_with("[{\"event_id\":\"boot-1-sample-0\""));
        assert!(body.contains("{\"event_id\":\"boot-1-sample-1\""));
        assert!(body.ends_with("}]"));
    }

    #[test]
    fn connection_attempts_fall_back_within_the_shared_deadline() {
        let listener = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        listener.set_nonblocking(true).unwrap();
        let address = listener.local_addr().unwrap();
        let refused = SocketAddr::from(([127, 0, 0, 1], 0));
        let stream = connect_before_deadline(
            [refused, address].into_iter(),
            Instant::now() + Duration::from_secs(5),
        )
        .expect("a refused address prevented trying the reachable candidate");
        assert_eq!(stream.peer_addr().unwrap(), address);
        assert!(listener.accept().is_ok());
    }

    #[test]
    fn connection_deadline_rejects_expired_and_late_candidates() {
        let listener = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        listener.set_nonblocking(true).unwrap();
        let address = listener.local_addr().unwrap();
        assert!(connect_before_deadline([address].into_iter(), Instant::now()).is_none());
        let refused = SocketAddr::from(([127, 0, 0, 1], 0));
        let addresses = std::iter::once(refused).chain(std::iter::once_with(|| {
            // Present the next candidate only after the shared budget expires.
            std::thread::sleep(Duration::from_millis(25));
            address
        }));
        assert!(
            connect_before_deadline(addresses, Instant::now() + Duration::from_millis(10))
                .is_none()
        );
        assert_eq!(
            listener.accept().unwrap_err().kind(),
            io::ErrorKind::WouldBlock
        );
        assert!(connect_before_deadline(std::iter::empty(), Instant::now()).is_none());
    }

    #[test]
    fn forward_to_uses_requested_path() {
        use std::io::{Read as _, Write as _};
        use std::net::TcpListener;
        use std::thread;

        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let addr = listener.local_addr().unwrap().to_string();
        let handle = thread::spawn(move || {
            let (mut stream, _) = listener.accept().unwrap();
            let mut buf = [0u8; 512];
            let n = stream.read(&mut buf).unwrap();
            stream
                .write_all(b"HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
                .unwrap();
            String::from_utf8_lossy(&buf[..n]).to_string()
        });

        assert!(forward_to(&addr, DIAGNOSE_PATH, "{\"a\":1}"));
        let request = handle.join().unwrap();
        assert!(
            request.starts_with("POST /api/v1/diagnose HTTP/1.1"),
            "{}",
            request
        );
    }

    #[test]
    fn rejects_unrecognized_route_before_connecting() {
        assert!(!forward_to("127.0.0.1:1", "/admin", "{}"));
        let path = temp_path("route-invalid");
        assert!(append_cache_to(&path, "/admin", "{}").is_err());
        assert!(!path.exists());
    }

    #[test]
    fn cache_rejects_invalid_route_and_multiline_body() {
        let path = temp_path("invalid-record");
        assert!(append_cache_to(&path, "/admin", "{}").is_err());
        assert!(append_cache(&path, "{}\n{}").is_err());
        assert!(!path.exists());
    }

    #[test]
    fn concurrent_cache_appends_keep_records_separate() {
        use std::sync::{Arc, Barrier};

        let path = temp_path("concurrent-appends");
        let writers = 32;
        let barrier = Arc::new(Barrier::new(writers));
        let mut handles = Vec::new();
        for index in 0..writers {
            let writer_path = path.clone();
            let writer_barrier = Arc::clone(&barrier);
            handles.push(std::thread::spawn(move || {
                writer_barrier.wait();
                append_cache(&writer_path, &format!("{{\"event\":{index}}}"))
            }));
        }
        for handle in handles {
            handle.join().unwrap().unwrap();
        }

        let records = read_cache(&path).unwrap();
        assert_eq!(records.len(), writers);
        let mut events = std::collections::HashSet::new();
        for record in records {
            let (route, body) = record.split_once('\t').unwrap();
            assert_eq!(route, SAMPLE_PATH);
            let event = body
                .strip_prefix("{\"event\":")
                .and_then(|value| value.strip_suffix('}'))
                .unwrap()
                .parse::<usize>()
                .unwrap();
            events.insert(event);
        }
        assert_eq!(events.len(), writers);
        let _ = fs::remove_file(path);
    }

    #[test]
    fn cache_capacity_rejects_without_partial_record() {
        let path = temp_path("capacity");
        let file = OpenOptions::new()
            .create(true)
            .write(true)
            .open(&path)
            .unwrap();
        file.set_len(MAX_CACHE_BYTES - 1).unwrap();
        drop(file);
        let err = append_cache(&path, "{}").unwrap_err();
        assert_eq!(err.kind(), std::io::ErrorKind::WriteZero);
        assert_eq!(path.metadata().unwrap().len(), MAX_CACHE_BYTES - 1);
        let _ = fs::remove_file(path);
    }
}
