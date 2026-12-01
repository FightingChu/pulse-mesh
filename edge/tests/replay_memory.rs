use std::alloc::{GlobalAlloc, Layout, System};
use std::fs;
use std::net::TcpListener;
use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::time::{SystemTime, UNIX_EPOCH};

use pulse_edge::flush_cache;

struct MeasuredAllocator;

static MEASURING: AtomicBool = AtomicBool::new(false);
static LARGEST_ALLOCATION: AtomicUsize = AtomicUsize::new(0);

fn record_allocation(size: usize) {
    if MEASURING.load(Ordering::Relaxed) {
        LARGEST_ALLOCATION.fetch_max(size, Ordering::Relaxed);
    }
}

unsafe impl GlobalAlloc for MeasuredAllocator {
    unsafe fn alloc(&self, layout: Layout) -> *mut u8 {
        record_allocation(layout.size());
        unsafe { System.alloc(layout) }
    }

    unsafe fn dealloc(&self, pointer: *mut u8, layout: Layout) {
        unsafe { System.dealloc(pointer, layout) }
    }

    unsafe fn realloc(&self, pointer: *mut u8, layout: Layout, size: usize) -> *mut u8 {
        record_allocation(size);
        unsafe { System.realloc(pointer, layout, size) }
    }
}

#[global_allocator]
static ALLOCATOR: MeasuredAllocator = MeasuredAllocator;

struct TestCache(PathBuf);

impl Drop for TestCache {
    fn drop(&mut self) {
        let _ = fs::remove_file(&self.0);
    }
}

#[test]
fn rejected_first_record_does_not_allocate_an_index_for_remaining_lines() {
    let timestamp = SystemTime::now().duration_since(UNIX_EPOCH).unwrap();
    let cache = TestCache(std::env::temp_dir().join(format!(
        "pulse-replay-memory-{}-{}.jsonl",
        std::process::id(),
        timestamp.as_nanos()
    )));
    let mut original = b"/unsupported\t{}\n".to_vec();
    original.resize(1024 * 1024, b'\n');
    fs::write(&cache.0, &original).unwrap();
    let listener = TcpListener::bind("127.0.0.1:0").unwrap();
    listener.set_nonblocking(true).unwrap();
    let address = listener.local_addr().unwrap().to_string();

    LARGEST_ALLOCATION.store(0, Ordering::Relaxed);
    MEASURING.store(true, Ordering::Relaxed);
    let sent = flush_cache(&address, &cache.0);
    MEASURING.store(false, Ordering::Relaxed);
    let largest = LARGEST_ALLOCATION.load(Ordering::Relaxed);
    println!(
        "largest replay allocation: {largest} bytes for {} cache bytes",
        original.len()
    );

    assert_eq!(sent, 0);
    assert_eq!(fs::read(&cache.0).unwrap(), original);
    assert_eq!(
        listener.accept().unwrap_err().kind(),
        std::io::ErrorKind::WouldBlock
    );
    // Allow snapshot buffer growth, but not an entry for every remaining short line.
    assert!(
        largest <= 4 * original.len(),
        "largest replay allocation {largest} bytes for {} cache bytes",
        original.len()
    );
}
