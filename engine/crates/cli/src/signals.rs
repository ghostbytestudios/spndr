#[cfg(unix)]
mod unix {
    use std::sync::atomic::{AtomicBool, Ordering};

    static STOP: AtomicBool = AtomicBool::new(false);

    extern "C" fn stop(_: libc::c_int) {
        STOP.store(true, Ordering::Relaxed);
    }

    pub fn listen() {
        let handler = stop as extern "C" fn(libc::c_int);
        unsafe {
            libc::signal(libc::SIGTERM, handler as libc::sighandler_t);
            libc::signal(libc::SIGINT, libc::SIG_IGN);
        }
    }

    pub fn stop_requested() -> bool {
        STOP.load(Ordering::Relaxed)
    }
}

#[cfg(unix)]
pub use unix::{listen, stop_requested};

#[cfg(not(unix))]
pub fn listen() {}

#[cfg(not(unix))]
pub fn stop_requested() -> bool {
    false
}
