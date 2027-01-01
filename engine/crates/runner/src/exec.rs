use std::fs::File;
use std::io::{BufRead, BufReader, Read};
use std::os::unix::fs::MetadataExt;
use std::os::unix::process::{CommandExt, ExitStatusExt};
use std::path::Path;
use std::process::{Command, Stdio};
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::mpsc;
use std::sync::Arc;
use std::time::{Duration, Instant};

use serde::Serialize;

#[derive(Clone, Debug, PartialEq, Serialize)]
pub struct Log {
    pub stream: String,
    pub text: String,
}

#[derive(Clone, Debug)]
pub struct Limits {
    pub timeout: Duration,
    pub memory_mb: u64,
    pub limit_address_space: bool,
    pub uid: Option<u32>,
    pub max_log_bytes: usize,
}

#[derive(Clone, Debug, PartialEq)]
pub enum Exit {
    Code(i32),
    Signal(i32),
    TimedOut,
    Memory,
    Abandoned,
}

#[derive(Clone, Debug, PartialEq)]
pub enum Event {
    Log(Log),
    Text(String),
    Usage {
        input_tokens: u64,
        output_tokens: u64,
    },
    Tick,
}

pub type Sink<'a> = &'a mut dyn FnMut(Event) -> bool;

const TICK: Duration = Duration::from_millis(200);
const MAX_FEED_TEXT: usize = 1024 * 1024;
const MAX_FEED_LINE: usize = 256 * 1024;
const MAX_TOKENS: u64 = 1_000_000_000;

pub struct Feed {
    file: File,
    pending: Vec<u8>,
    skipping: bool,
    text_left: usize,
}

impl Feed {
    pub fn create(path: &Path) -> std::io::Result<Feed> {
        File::create(path)?;
        Ok(Feed {
            file: File::open(path)?,
            pending: Vec::new(),
            skipping: false,
            text_left: MAX_FEED_TEXT,
        })
    }

    fn event(&mut self, line: &[u8]) -> Option<Event> {
        let value: serde_json::Value = serde_json::from_slice(line).ok()?;
        let count = |name: &str| {
            value
                .get(name)
                .and_then(serde_json::Value::as_u64)
                .unwrap_or(0)
                .min(MAX_TOKENS)
        };
        match value.get("type")?.as_str()? {
            "text" => {
                let text = value.get("text")?.as_str()?;
                if text.is_empty() {
                    return None;
                }
                if text.len() > self.text_left {
                    self.text_left = 0;
                    return None;
                }
                self.text_left -= text.len();
                Some(Event::Text(text.to_string()))
            }
            "usage" => Some(Event::Usage {
                input_tokens: count("inputTokens"),
                output_tokens: count("outputTokens"),
            }),
            _ => None,
        }
    }

    fn drain(&mut self, sink: Sink) -> bool {
        let mut chunk = [0u8; 16 * 1024];
        loop {
            let size = match self.file.read(&mut chunk) {
                Ok(0) | Err(_) => return true,
                Ok(size) => size,
            };
            self.pending.extend_from_slice(&chunk[..size]);
            while let Some(end) = self.pending.iter().position(|byte| *byte == b'\n') {
                let line: Vec<u8> = self.pending.drain(..=end).collect();
                if std::mem::take(&mut self.skipping) {
                    continue;
                }
                if let Some(event) = self.event(&line[..end]) {
                    if !sink(event) {
                        return false;
                    }
                }
            }
            if self.pending.len() > MAX_FEED_LINE {
                self.pending.clear();
                self.skipping = true;
            }
        }
    }
}

#[derive(Clone, Debug)]
pub struct Finished {
    pub exit: Exit,
    pub logs: Vec<Log>,
}

#[cfg(all(target_os = "linux", target_env = "gnu"))]
type Resource = libc::__rlimit_resource_t;
#[cfg(not(all(target_os = "linux", target_env = "gnu")))]
type Resource = libc::c_int;

fn limit(resource: Resource, value: u64) -> std::io::Result<()> {
    let rule = libc::rlimit {
        rlim_cur: value as libc::rlim_t,
        rlim_max: value as libc::rlim_t,
    };
    if unsafe { libc::setrlimit(resource, &rule) } == 0 {
        Ok(())
    } else {
        Err(std::io::Error::last_os_error())
    }
}

fn collect<R: Read + Send + 'static>(
    reader: R,
    stream: &'static str,
    used: Arc<AtomicUsize>,
    cap: usize,
    logs: mpsc::Sender<Log>,
) {
    std::thread::spawn(move || {
        let mut lines = BufReader::new(reader);
        let mut buffer = Vec::new();
        loop {
            buffer.clear();
            match lines
                .by_ref()
                .take(64 * 1024)
                .read_until(b'\n', &mut buffer)
            {
                Ok(0) | Err(_) => break,
                Ok(_) => {}
            }
            let text = String::from_utf8_lossy(&buffer)
                .trim_end_matches(['\n', '\r'])
                .to_string();
            if used.fetch_add(text.len() + 1, Ordering::Relaxed) >= cap {
                continue;
            }
            let _ = logs.send(Log {
                stream: stream.to_string(),
                text,
            });
        }
    });
}

pub fn kill_uid(uid: u32) {
    for _ in 0..20 {
        let mut found = false;
        let Ok(entries) = std::fs::read_dir("/proc") else {
            return;
        };
        for entry in entries.flatten() {
            let name = entry.file_name();
            let Some(pid) = name.to_str().and_then(|n| n.parse::<i32>().ok()) else {
                continue;
            };
            let Ok(meta) = entry.metadata() else {
                continue;
            };
            if meta.uid() == uid {
                found = true;
                unsafe {
                    libc::kill(pid, libc::SIGKILL);
                }
            }
        }
        if !found {
            return;
        }
        std::thread::sleep(Duration::from_millis(10));
    }
}

#[cfg(not(target_os = "macos"))]
fn group_of(pid: i32) -> Option<i32> {
    let stat = std::fs::read_to_string(format!("/proc/{pid}/stat")).ok()?;
    let rest = &stat[stat.rfind(')')? + 1..];
    rest.split_whitespace().nth(2)?.parse().ok()
}

#[cfg(not(target_os = "macos"))]
fn private_pages(pid: i32) -> u64 {
    let Ok(statm) = std::fs::read_to_string(format!("/proc/{pid}/statm")) else {
        return 0;
    };
    let mut fields = statm.split_whitespace().skip(1);
    let resident: u64 = fields.next().and_then(|f| f.parse().ok()).unwrap_or(0);
    let shared: u64 = fields.next().and_then(|f| f.parse().ok()).unwrap_or(0);
    resident.saturating_sub(shared)
}

#[cfg(not(target_os = "macos"))]
pub fn memory_in_use(group: i32, uid: Option<u32>) -> u64 {
    let Ok(entries) = std::fs::read_dir("/proc") else {
        return 0;
    };
    let page = unsafe { libc::sysconf(libc::_SC_PAGESIZE) }.max(1) as u64;
    let mut pages = 0u64;
    for entry in entries.flatten() {
        let name = entry.file_name();
        let Some(pid) = name.to_str().and_then(|n| n.parse::<i32>().ok()) else {
            continue;
        };
        let member = match uid {
            Some(uid) => entry.metadata().is_ok_and(|meta| meta.uid() == uid),
            None => group_of(pid) == Some(group),
        };
        if member {
            pages += private_pages(pid);
        }
    }
    pages * page
}

#[cfg(target_os = "macos")]
pub fn memory_in_use(group: i32, _uid: Option<u32>) -> u64 {
    let mut pids = [0 as libc::pid_t; 1024];
    let room = std::mem::size_of_val(&pids) as libc::c_int;
    let count = unsafe { libc::proc_listpgrppids(group, pids.as_mut_ptr().cast(), room) };
    let mut total = 0u64;
    for pid in pids.iter().take(count.max(0) as usize) {
        if *pid <= 0 {
            continue;
        }
        let mut usage: libc::rusage_info_v2 = unsafe { std::mem::zeroed() };
        let read = unsafe {
            libc::proc_pid_rusage(
                *pid,
                libc::RUSAGE_INFO_V2,
                (&mut usage as *mut libc::rusage_info_v2).cast(),
            )
        };
        if read == 0 {
            total += usage.ri_phys_footprint;
        }
    }
    total
}

pub fn run(
    program: &str,
    args: &[String],
    dir: &Path,
    env: &[(String, String)],
    limits: &Limits,
    mut feed: Option<&mut Feed>,
    sink: Sink,
) -> std::io::Result<Finished> {
    let mut command = Command::new(program);
    command
        .args(args)
        .current_dir(dir)
        .env_clear()
        .envs(env.iter().map(|(k, v)| (k.as_str(), v.as_str())))
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .process_group(0);
    if let Some(uid) = limits.uid {
        command.uid(uid).gid(uid);
    }
    let memory = limits.memory_mb.saturating_mul(1024 * 1024);
    let cpu_seconds = limits.timeout.as_secs() + 5;
    let own_uid = limits.uid.is_some();
    let limit_address_space = limits.limit_address_space;
    unsafe {
        command.pre_exec(move || {
            #[cfg(target_os = "linux")]
            if libc::prctl(libc::PR_SET_PDEATHSIG, libc::SIGKILL as libc::c_ulong) != 0 {
                return Err(std::io::Error::last_os_error());
            }
            if limit_address_space && cfg!(target_os = "linux") {
                limit(libc::RLIMIT_DATA, memory)?;
            }
            limit(libc::RLIMIT_FSIZE, 256 * 1024 * 1024)?;
            limit(libc::RLIMIT_NOFILE, 512)?;
            limit(libc::RLIMIT_CORE, 0)?;
            limit(libc::RLIMIT_CPU, cpu_seconds)?;
            if own_uid {
                limit(libc::RLIMIT_NPROC, 256)?;
            }
            Ok(())
        });
    }

    let mut child = command.spawn()?;
    let pid = child.id() as i32;
    let used = Arc::new(AtomicUsize::new(0));
    let (log_tx, log_rx) = mpsc::channel::<Log>();
    if let Some(out) = child.stdout.take() {
        collect(
            out,
            "stdout",
            used.clone(),
            limits.max_log_bytes,
            log_tx.clone(),
        );
    }
    if let Some(err) = child.stderr.take() {
        collect(
            err,
            "stderr",
            used.clone(),
            limits.max_log_bytes,
            log_tx.clone(),
        );
    }
    drop(log_tx);

    let deadline = Instant::now() + limits.timeout;
    let mut logs = Vec::new();
    let mut stop = None;
    let mut next_check = Instant::now();
    let mut next_tick = Instant::now() + TICK;
    let status = loop {
        let mut listening = true;
        while let Ok(log) = log_rx.try_recv() {
            logs.push(log.clone());
            listening = sink(Event::Log(log)) && listening;
        }
        if let Some(feed) = feed.as_deref_mut() {
            listening = feed.drain(sink) && listening;
        }
        let now = Instant::now();
        if now >= next_tick {
            next_tick = now + TICK;
            listening = sink(Event::Tick) && listening;
        }
        if let Some(status) = child.try_wait()? {
            break status;
        }
        let check = now >= next_check;
        if check {
            next_check = now + Duration::from_millis(100);
        }
        if !listening {
            stop = Some(Exit::Abandoned);
        } else if check && memory_in_use(pid, limits.uid) > memory {
            stop = Some(Exit::Memory);
        } else if now >= deadline {
            stop = Some(Exit::TimedOut);
        }
        if stop.is_some() {
            unsafe {
                libc::kill(-pid, libc::SIGKILL);
            }
            break child.wait()?;
        }
        std::thread::sleep(Duration::from_millis(15));
    };
    unsafe {
        libc::kill(-pid, libc::SIGKILL);
    }
    if let Some(uid) = limits.uid {
        kill_uid(uid);
    }
    let wait_until = Instant::now() + Duration::from_millis(1000);
    while let Ok(log) = log_rx.recv_timeout(wait_until.saturating_duration_since(Instant::now())) {
        logs.push(log.clone());
        sink(Event::Log(log));
    }
    if let Some(feed) = feed {
        feed.drain(sink);
    }

    let exit = match stop {
        Some(exit) => exit,
        None => match status.code() {
            Some(code) => Exit::Code(code),
            None => Exit::Signal(status.signal().unwrap_or(0)),
        },
    };
    Ok(Finished { exit, logs })
}
