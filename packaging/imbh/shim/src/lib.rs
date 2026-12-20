//! A small C ABI over IMBH for bao: blocking calls, scalar arguments, results as JSON in a buffer
//! that the caller frees. No callbacks into Go, no async across the boundary.
//!
//! Every call returns 0 (ok), 1 (an error, the buffer holds the message) or 2 (a Rust panic that
//! was caught, the buffer holds its message). A panic that is not caught ends the process.
//!
//! A call carries a request id (not 0). `ib_cancel(h, id)` from another thread stops the query of that
//! id: its future is dropped, which stops DataFusion's work, and the call returns 1 "cancelled".
//! Queries return at most max_rows rows and max_bytes bytes (the envelope says when it cut).

use std::collections::HashMap;
use std::panic::{AssertUnwindSafe, catch_unwind};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex, OnceLock};

use imbh::arrow::record_batch::RecordBatch;
use imbh::Db;
use imbh_lgtm::{
    EvalLimits, EvalRange, FetchBounds, ImbhQueryModel, LogFetchRequest, LogStreamSchema,
    MetricKind, MetricResolution, MetricsSemanticsExt, TranslateContext,
    build_log_query as lgtm_log_query, translate_logql, translate_promql,
};
use serde::Deserialize;

struct Handle {
    db: Arc<Db>,
    rt: &'static tokio::runtime::Runtime,
    inflight: Mutex<HashMap<u64, tokio::sync::watch::Sender<bool>>>,
}

/// One runtime for every database of the process: a runtime per database costs threads and memory that a program
/// with hundreds of databases cannot spare. The first open decides how many workers it has (at least 2).
fn shared_runtime(workers: usize) -> Result<&'static tokio::runtime::Runtime, String> {
    static RT: OnceLock<tokio::runtime::Runtime> = OnceLock::new();
    if let Some(rt) = RT.get() {
        return Ok(rt);
    }
    let rt = tokio::runtime::Builder::new_multi_thread()
        .worker_threads(workers.max(2))
        .enable_time()
        .build()
        .map_err(|e| e.to_string())?;
    Ok(RT.get_or_init(|| rt))
}

fn table() -> &'static Mutex<HashMap<u64, Arc<Handle>>> {
    static T: OnceLock<Mutex<HashMap<u64, Arc<Handle>>>> = OnceLock::new();
    T.get_or_init(|| Mutex::new(HashMap::new()))
}
static NEXT: AtomicU64 = AtomicU64::new(1);

#[derive(Deserialize, Default)]
struct OpenOpts {
    path: String,
    #[serde(default)]
    retention_days: u64,
    #[serde(default)]
    max_disk_bytes: u64,
    #[serde(default)]
    memory_budget_bytes: u64,
    #[serde(default)]
    read_only: bool,
    #[serde(default)]
    flush: String,
    #[serde(default)]
    worker_threads: usize,
    /// "always" (fsync each ingest, the receipt is durable), "off", or "interval=<seconds>"; empty: imbh's default.
    #[serde(default)]
    wal: String,
    /// Seconds between the maintenance passes (retention, seals by the flush policy, fsync of the interval WAL), on
    /// this handle's runtime; 0: none (the caller calls maintain).
    #[serde(default)]
    maintenance_secs: u64,
}

#[derive(Deserialize, Default)]
struct Search {
    #[serde(default)]
    service: String,
    #[serde(default)]
    matches: String,
    #[serde(default)]
    limit: usize,
}

#[derive(Deserialize, Default)]
struct Lgtm {
    #[serde(default)]
    query: String,
    #[serde(default)]
    start: i64,
    #[serde(default)]
    end: i64,
    #[serde(default)]
    step: i64,
    #[serde(default)]
    limit: i64,
}

fn rows_json(batches: &[RecordBatch]) -> Result<Vec<u8>, String> {
    let mut w = arrow_json::ArrayWriter::new(Vec::new());
    for b in batches {
        w.write(b).map_err(|e| e.to_string())?;
    }
    w.finish().map_err(|e| e.to_string())?;
    let out = w.into_inner();
    if out.is_empty() { Ok(b"[]".to_vec()) } else { Ok(out) }
}

const MAX_ROWS: usize = 10_000;
const MAX_BYTES: usize = 8 << 20;

#[derive(Deserialize, Default)]
struct SqlReq {
    sql: String,
    #[serde(default)]
    max_rows: usize,
    #[serde(default)]
    max_bytes: usize,
}

/// Runs f until it ends or ib_cancel(h, id) is called.
async fn cancellable<T>(h: &Handle, id: u64, f: impl std::future::Future<Output = Result<T, String>>) -> Result<T, String> {
    let (tx, mut rx) = tokio::sync::watch::channel(false);
    if id != 0 {
        h.inflight.lock().unwrap().insert(id, tx);
    }
    let r = tokio::select! {
        r = f => r,
        _ = async {
            loop {
                if *rx.borrow() { break; }
                if rx.changed().await.is_err() { std::future::pending::<()>().await; }
            }
        } => Err("cancelled".to_string()),
    };
    if id != 0 {
        h.inflight.lock().unwrap().remove(&id);
    }
    r
}

/// Rows of a batch stream as {"truncated":bool,"rows":[...]}, cut at max_rows and max_bytes.
fn envelope(batches: &[RecordBatch], truncated: bool) -> Result<Vec<u8>, String> {
    let rows = rows_json(batches)?;
    let mut out = Vec::with_capacity(rows.len() + 32);
    out.extend_from_slice(if truncated { b"{\"truncated\":true,\"rows\":" } else { b"{\"truncated\":false,\"rows\":" });
    out.extend_from_slice(&rows);
    out.push(b'}');
    Ok(out)
}

async fn run_sql(h: &Handle, r: SqlReq) -> Result<Vec<u8>, String> {
    use futures::StreamExt;
    let max_rows = if r.max_rows == 0 { MAX_ROWS } else { r.max_rows.min(MAX_ROWS) };
    let max_bytes = if r.max_bytes == 0 { MAX_BYTES } else { r.max_bytes.min(MAX_BYTES) };
    let mut stream = h.db.sql(&r.sql).stream().await.map_err(|e| e.to_string())?;
    let (mut rows, mut bytes, mut truncated) = (0usize, 0usize, false);
    let mut out: Vec<RecordBatch> = Vec::new();
    while let Some(b) = stream.next().await {
        let b = b.map_err(|e| e.to_string())?;
        let room = max_rows - rows;
        let b = if b.num_rows() > room { truncated = true; b.slice(0, room) } else { b };
        rows += b.num_rows();
        bytes += b.get_array_memory_size();
        if b.num_rows() > 0 {
            out.push(b);
        }
        if truncated || rows >= max_rows || bytes >= max_bytes {
            truncated = truncated || rows >= max_rows || bytes >= max_bytes;
            break; // dropping the stream stops the query
        }
    }
    drop(stream);
    envelope(&out, truncated)
}

fn open(o: OpenOpts) -> Result<Handle, String> {
    let mut b = Db::builder(&o.path);
    if o.read_only {
        b = b.access(imbh::Access::ReadOnly);
    }
    if o.memory_budget_bytes > 0 {
        b = b.memory_budget(imbh::MemoryBudget::total(o.memory_budget_bytes as usize));
    }
    if o.retention_days > 0 || o.max_disk_bytes > 0 {
        let mut r = if o.retention_days > 0 { imbh::Retention::days(o.retention_days) } else { imbh::Retention::none() };
        if o.max_disk_bytes > 0 {
            r = r.max_disk_bytes(o.max_disk_bytes);
        }
        b = b.retention(r);
    }
    if !o.flush.is_empty() {
        let p = o.flush.parse::<imbh::FlushPolicy>().map_err(|e| format!("flush: {e}"))?;
        b = b.flush(p);
    }
    let rt = shared_runtime(o.worker_threads)?;
    match o.wal.as_str() {
        "" => {}
        "always" => b = b.wal(imbh::WalMode::Always),
        "off" => b = b.wal(imbh::WalMode::Off),
        w => {
            let secs = w.strip_prefix("interval=").and_then(|n| n.parse::<u64>().ok()).ok_or_else(|| format!("wal: unknown mode {w:?}"))?;
            b = b.wal(imbh::WalMode::Interval(std::time::Duration::from_secs(secs)));
        }
    }
    if o.maintenance_secs > 0 {
        b = b.maintenance(imbh::Maintenance::Runtime(rt.handle().clone(), std::time::Duration::from_secs(o.maintenance_secs)));
    }
    let db = b.open().map_err(|e| e.to_string())?;
    Ok(Handle { db, rt, inflight: Mutex::new(HashMap::new()) })
}

async fn promql(h: &Handle, r: Lgtm) -> Result<Vec<u8>, String> {
    let catalog = h.db.metrics().catalog().await.map_err(|e| e.to_string())?;
    let metrics = catalog
        .into_iter()
        .map(|m| {
            let kind = match m.kind.as_str() {
                "sum" => MetricKind::CumulativeCounter,
                "histogram" => MetricKind::CumulativeHistogram,
                _ => MetricKind::Gauge,
            };
            MetricResolution { query_name: m.metric.replace('.', "_"), storage_name: m.metric, kind }
        })
        .collect();
    let ctx = TranslateContext { metrics };
    let t = translate_promql(&r.query, &ctx).map_err(|d| format!("promql: {}", d.message))?;
    let ImbhQueryModel::Prom(expr) = t.model else { return Err("promql: not a metric expression".into()) };
    let range = EvalRange { start_ns: r.start, end_ns: r.end, step_ns: r.step.max(1) as u64, lookback_ns: 300_000_000_000 };
    let b = h.db.metrics().execute_promql_batches(&expr, range, EvalLimits::default()).await.map_err(|e| format!("promql: {e}"))?;
    envelope(&[b], false)
}

async fn logql(h: &Handle, r: Lgtm) -> Result<Vec<u8>, String> {
    let t = translate_logql(&r.query, &TranslateContext::default()).map_err(|d| format!("logql: {}", d.message))?;
    match t.model {
        ImbhQueryModel::LogSelector(filter) => {
            let bounds = FetchBounds::new(r.start, r.end).map_err(|e| format!("logql: {e}"))?;
            let req = LogFetchRequest { bounds, filter, max_entries: if r.limit > 0 { r.limit as usize } else { 1000 } };
            let q = lgtm_log_query(&req, &LogStreamSchema::service_only()).map_err(|e| format!("logql: {e}"))?;
            let b = h.db.logs().query_batches(q).await.map_err(|e| e.to_string())?;
            envelope(&b, false)
        }
        _ => Err("logql: only a log selector is supported by this trial".into()),
    }
}

fn call_inner(h: &Handle, op: u32, id: u64, req: &[u8]) -> Result<Vec<u8>, String> {
    match op {
        1 | 2 | 3 => {
            // The async methods fsync the WAL before they return under WalMode::Always; the blocking() wrappers
            // call the fail-fast variants, whose receipt is never durable.
            let r = h
                .rt
                .block_on(async {
                    match op {
                        1 => h.db.ingest_otlp_logs(req).await,
                        2 => h.db.ingest_otlp_traces(req).await,
                        _ => h.db.ingest_otlp_metrics(req).await,
                    }
                })
                .map_err(|e| e.to_string())?;
            Ok(format!("{{\"accepted\":{},\"rejected\":{},\"durable\":{}}}", r.accepted, r.rejected, r.durable).into_bytes())
        }
        10 => {
            let r: SqlReq = serde_json::from_slice(req).map_err(|e| format!("bad sql request: {e}"))?;
            h.rt.block_on(cancellable(h, id, run_sql(h, r)))
        }
        11 => {
            let r: Search = serde_json::from_slice(req).map_err(|e| format!("bad search request: {e}"))?;
            let mut q = imbh::LogQuery::new();
            if !r.service.is_empty() {
                q = q.service(&r.service);
            }
            if !r.matches.is_empty() {
                q = q.matches(&r.matches);
            }
            q = q.limit(if r.limit == 0 { 100 } else { r.limit });
            let b = h.rt.block_on(cancellable(h, id, async { h.db.logs().query_batches(q).await.map_err(|e| e.to_string()) }))?;
            envelope(&b, false)
        }
        12 => {
            let r: Lgtm = serde_json::from_slice(req).map_err(|e| e.to_string())?;
            h.rt.block_on(cancellable(h, id, promql(h, r)))
        }
        13 => {
            let r: Lgtm = serde_json::from_slice(req).map_err(|e| e.to_string())?;
            h.rt.block_on(cancellable(h, id, logql(h, r)))
        }
        14 => h.rt.block_on(h.db.flush()).map(|_| b"{}".to_vec()).map_err(|e| e.to_string()),
        15 => h.rt.block_on(h.db.maintain()).map(|r| format!("{r:?}").into_bytes()).map_err(|e| e.to_string()),
        16 => h.rt.block_on(h.db.compact()).map(|r| format!("{r:?}").into_bytes()).map_err(|e| e.to_string()),
        17 => h
            .rt
            .block_on(h.db.stats())
            .map(|s| format!("{{\"buffer_bytes\":{},\"wal_bytes\":{}}}", s.buffer_bytes, s.wal_bytes).into_bytes())
            .map_err(|e| e.to_string()),
        // Trial hooks: a caught panic.
        90 => panic!("deliberate panic in Rust (op 90)"),
        _ => Err(format!("unknown op {op}")),
    }
}

unsafe fn give(out_ptr: *mut *mut u8, out_len: *mut usize, v: Vec<u8>) {
    let b = v.into_boxed_slice();
    unsafe {
        *out_len = b.len();
        *out_ptr = Box::into_raw(b) as *mut u8;
    }
}

fn panic_text(e: Box<dyn std::any::Any + Send>) -> String {
    if let Some(s) = e.downcast_ref::<&str>() {
        (*s).to_string()
    } else if let Some(s) = e.downcast_ref::<String>() {
        s.clone()
    } else {
        "panic".into()
    }
}

/// ib_open opens a store. opts is a JSON object. On 0 *out_h is the handle.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn ib_open(opts: *const u8, opts_len: usize, out_h: *mut u64, out_ptr: *mut *mut u8, out_len: *mut usize) -> i32 {
    unsafe {
        *out_ptr = std::ptr::null_mut();
        *out_len = 0;
        let req = std::slice::from_raw_parts(opts, opts_len);
        let r = catch_unwind(AssertUnwindSafe(|| -> Result<Handle, String> {
            let o: OpenOpts = serde_json::from_slice(req).map_err(|e| format!("bad options: {e}"))?;
            open(o)
        }));
        match r {
            Ok(Ok(h)) => {
                let id = NEXT.fetch_add(1, Ordering::Relaxed);
                table().lock().unwrap().insert(id, Arc::new(h));
                *out_h = id;
                0
            }
            Ok(Err(e)) => { give(out_ptr, out_len, e.into_bytes()); 1 }
            Err(p) => { give(out_ptr, out_len, panic_text(p).into_bytes()); 2 }
        }
    }
}

/// ib_call runs one operation. On return *out_ptr/*out_len hold a buffer to release with ib_free.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn ib_call(h: u64, op: u32, id: u64, req: *const u8, req_len: usize, out_ptr: *mut *mut u8, out_len: *mut usize) -> i32 {
    unsafe {
        *out_ptr = std::ptr::null_mut();
        *out_len = 0;
        let hd = table().lock().unwrap().get(&h).cloned();
        let Some(hd) = hd else { give(out_ptr, out_len, b"unknown handle".to_vec()); return 1 };
        let body: &[u8] = if req_len == 0 { &[] } else { std::slice::from_raw_parts(req, req_len) };
        match catch_unwind(AssertUnwindSafe(|| call_inner(&hd, op, id, body))) {
            Ok(Ok(v)) => { give(out_ptr, out_len, v); 0 }
            Ok(Err(e)) => { give(out_ptr, out_len, e.into_bytes()); 1 }
            Err(p) => { give(out_ptr, out_len, panic_text(p).into_bytes()); 2 }
        }
    }
}

/// ib_cancel stops the call with that request id, if it is running. Safe to call at any time, from any thread;
/// a cancel that comes before the call started is lost (the caller repeats it until the call returns).
#[unsafe(no_mangle)]
pub extern "C" fn ib_cancel(h: u64, id: u64) {
    let hd = table().lock().unwrap().get(&h).cloned();
    if let Some(hd) = hd {
        if let Some(tx) = hd.inflight.lock().unwrap().get(&id) {
            let _ = tx.send(true);
        }
    }
}

/// ib_close shuts the store down (final seal) and forgets the handle.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn ib_close(h: u64, out_ptr: *mut *mut u8, out_len: *mut usize) -> i32 {
    unsafe {
        *out_ptr = std::ptr::null_mut();
        *out_len = 0;
        let hd = table().lock().unwrap().remove(&h);
        let Some(hd) = hd else { return 0 };
        match catch_unwind(AssertUnwindSafe(|| hd.rt.block_on(hd.db.close()))) {
            Ok(Ok(())) => 0,
            Ok(Err(e)) => { give(out_ptr, out_len, e.to_string().into_bytes()); 1 }
            Err(p) => { give(out_ptr, out_len, panic_text(p).into_bytes()); 2 }
        }
    }
}

/// ib_free releases a buffer given back by the calls above.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn ib_free(p: *mut u8, n: usize) {
    if !p.is_null() {
        unsafe { drop(Box::from_raw(std::slice::from_raw_parts_mut(p, n) as *mut [u8])) };
    }
}

/// ib_version gives what the program says of the engine: "imbh <version> <commit> (shim 2)". Free it with ib_free.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn ib_version(out_ptr: *mut *mut u8, out_len: *mut usize) {
    let v = format!("imbh {} {} (shim 2)", imbh_version(), option_env!("IMBH_COMMIT").unwrap_or("unknown"));
    unsafe { give(out_ptr, out_len, v.into_bytes()) }
}

fn imbh_version() -> &'static str {
    option_env!("IMBH_VERSION").unwrap_or("unknown")
}

/// ib_abort_test panics outside of catch_unwind: a Rust panic that crosses the C ABI.
#[unsafe(no_mangle)]
pub extern "C" fn ib_uncaught_panic() {
    panic!("uncaught panic across the C ABI");
}
