use std::os::unix::fs::{DirBuilderExt, MetadataExt, PermissionsExt};
use std::path::{Path, PathBuf};
use std::time::Duration;

pub const SLOTS: usize = 8;
const FIRST_UID: u32 = 20_000;
const UID_GROUPS: u32 = 5_000;

#[derive(Clone, Debug)]
pub struct Config {
    pub work_dir: PathBuf,
    pub cache_dir: PathBuf,
    pub uid_base: Option<u32>,
    pub python: String,
    pub node: String,
    pub npm: String,
    pub install_timeout: Duration,
    pub max_output_bytes: usize,
    pub max_log_bytes: usize,
}

pub fn is_root() -> bool {
    unsafe { libc::geteuid() == 0 }
}

fn open_to_others(path: &Path) -> bool {
    path.ancestors().all(|dir| {
        std::fs::metadata(dir).is_ok_and(|meta| meta.is_dir() && meta.permissions().mode() & 1 == 1)
    })
}

fn make_dir(path: &Path, mode: u32) -> Result<(), String> {
    std::fs::DirBuilder::new()
        .recursive(true)
        .mode(mode)
        .create(path)
        .map_err(|error| {
            format!(
                "The folder {} for code nodes is not available. {error}",
                path.display()
            )
        })
}

fn root_dir() -> Result<PathBuf, String> {
    let base = std::env::temp_dir().join("spndr-code");
    make_dir(&base, 0o755)?;
    let meta = std::fs::symlink_metadata(&base).map_err(|error| error.to_string())?;
    if !meta.is_dir() || meta.uid() != 0 || meta.permissions().mode() & 0o022 != 0 {
        return Err(format!(
            "The folder {} does not belong to the root user. Remove it and try again.",
            base.display()
        ));
    }
    Ok(base)
}

impl Config {
    pub fn new(work_dir: PathBuf, cache_dir: PathBuf) -> Result<Config, String> {
        let root = is_root();
        let mode = if root { 0o755 } else { 0o700 };
        make_dir(&work_dir, mode)?;
        make_dir(&cache_dir, mode)?;
        let (work_dir, cache_dir) =
            if root && !(open_to_others(&work_dir) && open_to_others(&cache_dir)) {
                let base = root_dir()?;
                let dirs = (base.join("work"), base.join("cache"));
                make_dir(&dirs.0, mode)?;
                make_dir(&dirs.1, mode)?;
                dirs
            } else {
                (work_dir, cache_dir)
            };
        let group = std::process::id() % UID_GROUPS;
        Ok(Config {
            work_dir,
            cache_dir,
            uid_base: root.then_some(FIRST_UID + group * SLOTS as u32),
            python: "python3".into(),
            node: "node".into(),
            npm: "npm".into(),
            install_timeout: Duration::from_secs(300),
            max_output_bytes: 1024 * 1024,
            max_log_bytes: 256 * 1024,
        })
    }
}
