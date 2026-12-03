use regex::Regex;
use serde::{Deserialize, Serialize};
use std::fs::{self, File, OpenOptions};
use std::io::{self, BufRead, BufReader, Read, Seek, Write};
use std::path::{Path, PathBuf};
use std::sync::{Mutex, OnceLock};

const MAX_LOG_BYTES: u64 = 20 * 1024 * 1024;
const MAX_RECORD_BYTES: usize = 32 * 1024;
const MAX_MESSAGE_CHARS: usize = 4096;

#[derive(Serialize, Deserialize)]
struct LogRecord {
    timestamp: String,
    source: String,
    level: String,
    #[serde(default)]
    component: String,
    message: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    session_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    run_id: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    turn: Option<u32>,
}

struct Sink {
    path: PathBuf,
    file: Option<File>,
    size: u64,
}

impl Sink {
    fn open(path: PathBuf) -> io::Result<Self> {
        if let Some(parent) = path.parent() {
            fs::create_dir_all(parent)?;
        }
        let file = open_log(&path, false)?;
        let size = file.metadata()?.len();
        Ok(Self { path, file: Some(file), size })
    }

    fn write(&mut self, data: &[u8]) -> io::Result<()> {
        if self.file.is_none() {
            let file = open_log(&self.path, false)?;
            self.size = file.metadata()?.len();
            self.file = Some(file);
        }
        if self.size.saturating_add(data.len() as u64) > MAX_LOG_BYTES {
            self.file.take();
            let [current, newer, older] = log_paths(&self.path);
            remove_if_exists(&older)?;
            rename_if_exists(&newer, &older)?;
            rename_if_exists(&current, &newer)?;
            self.file = Some(open_log(&self.path, false)?);
            self.size = 0;
        }
        if let Some(file) = self.file.as_mut() {
            if let Err(error) = file.write_all(data) {
                // 部分写入后重新读取真实大小，不让轮转计数失真。
                self.file.take();
                return Err(error);
            }
            self.size += data.len() as u64;
        }
        Ok(())
    }

    fn clear(&mut self) -> io::Result<()> {
        let [_, newer, older] = log_paths(&self.path);
        remove_if_exists(&older)?;
        remove_if_exists(&newer)?;
        self.file.take();
        let file = open_log(&self.path, true)?;
        self.file = Some(file);
        self.size = 0;
        Ok(())
    }
}

fn open_log(path: &Path, truncate: bool) -> io::Result<File> {
    let mut options = OpenOptions::new();
    options.create(true).write(true);
    if truncate {
        options.truncate(true);
    } else {
        options.append(true);
    }
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        options.mode(0o600);
    }
    options.open(path)
}

pub fn remove_if_exists(path: &Path) -> io::Result<()> {
    match fs::remove_file(path) {
        Err(error) if error.kind() == io::ErrorKind::NotFound => Ok(()),
        result => result,
    }
}

fn rename_if_exists(from: &Path, to: &Path) -> io::Result<()> {
    match fs::rename(from, to) {
        Err(error) if error.kind() == io::ErrorKind::NotFound => Ok(()),
        result => result,
    }
}

pub fn log_paths(path: &Path) -> [PathBuf; 3] {
    let backup = |index| {
        let mut name = path.as_os_str().to_os_string();
        name.push(format!(".{index}"));
        PathBuf::from(name)
    };
    [path.to_path_buf(), backup(1), backup(2)]
}

#[derive(Default)]
struct State {
    sink: Option<Sink>,
    debug_enabled: bool,
}

static STATE: Mutex<State> = Mutex::new(State { sink: None, debug_enabled: false });

pub fn configure(path: PathBuf, enabled: bool) -> io::Result<()> {
    let mut guard = STATE.lock().map_err(|_| io::Error::other("日志锁已损坏"))?;
    if guard.sink.as_ref().map(|sink| &sink.path) != Some(&path) {
        guard.sink = Some(Sink::open(path)?);
    }
    guard.debug_enabled = enabled;
    Ok(())
}

pub fn debug_enabled() -> bool {
    STATE.lock().map(|guard| guard.debug_enabled).unwrap_or(false)
}

fn level_allowed(debug_enabled: bool, level: &str) -> bool {
    debug_enabled || matches!(level, "WARN" | "ERROR")
}

pub fn log(level: &str, component: &str, message: &str, session_id: Option<&str>, run_id: Option<&str>, turn: Option<u32>) {
    let Ok(mut guard) = STATE.lock() else { return; };
    let level = match level {
        "DEBUG" | "INFO" | "WARN" | "ERROR" => level,
        _ => "INFO",
    };
    if !level_allowed(guard.debug_enabled, level) { return; }
    let Some(sink) = guard.sink.as_mut() else { return; };
    let record = LogRecord {
        timestamp: chrono::Utc::now().to_rfc3339_opts(chrono::SecondsFormat::Millis, true),
        source: "desktop".into(),
        level: level.into(),
        component: safe_label(component).unwrap_or_else(|| "agent".into()),
        message: redact_message(message),
        session_id: session_id.and_then(safe_label),
        run_id: run_id.and_then(safe_label),
        turn,
    };
    if let Ok(mut bytes) = serde_json::to_vec(&record) {
        bytes.push(b'\n');
        let _ = sink.write(&bytes);
    }
}

pub fn clear() -> io::Result<()> {
    let mut guard = STATE.lock().map_err(|_| io::Error::other("日志锁已损坏"))?;
    guard.sink.as_mut().ok_or_else(|| io::Error::other("日志路径未初始化"))?.clear()
}

// 只保留协议标识符，不把任意对象、空白文本或常见令牌当作结构化字段。
fn safe_label(label: &str) -> Option<String> {
    (!label.is_empty() && label.len() <= 160
        && label.bytes().all(|b| b.is_ascii_alphanumeric() || b"-_.:$".contains(&b))
        && redact_message(label) == label).then(|| label.to_owned())
}

fn redact_message(message: &str) -> String {
    static TRAILING: OnceLock<Regex> = OnceLock::new();
    static TOKENS: OnceLock<Regex> = OnceLock::new();
    let trailing = TRAILING.get_or_init(|| Regex::new(
r#"(?i)\b(?:api[_-]?key|(?:access[_-]?|refresh[_-]?|auth[_-]?)token|password|passwd|secret|authorization|cookie|(?:request|response)[_-]?body|body|content|prompt|tool[_-]?output|stdout|stderr|err(?:or)?|fail(?:ed|ure)?|panic)\b["']?\s*[:=]|\bbearer\s+|-----BEGIN [A-Z ]*PRIVATE KEY-----"#,
    ).expect("日志字段正则有效"));
    let tokens = TOKENS.get_or_init(|| Regex::new(
        r"(?i)\b(?:sk-[a-z0-9_-]{8,}|gh[pousr]_[a-z0-9_]{8,}|github_pat_[a-z0-9_]{8,}|xox[baprs]-[a-z0-9-]{8,})\b|\bhttps?://[^\s]+",
    ).expect("日志令牌正则有效"));
    // 保留安全前缀；带标签的凭据、正文和错误原文整段移除（包括换行）。
    // 控制在日志长度量级；正则额外检查尾部，避免把截断的凭据开头留下。
    let raw: String = message.chars().take(MAX_MESSAGE_CHARS * 2).collect();
    let (prefix, masked) = trailing.find(&raw).map_or((raw.as_str(), false), |m| (&raw[..m.start()], true));
    let flattened = prefix.replace(['\n', '\r'], " ↵ ");
    let sanitized = tokens.replace_all(&flattened, "[REDACTED]");
    let mut out: String = sanitized.chars().take(MAX_MESSAGE_CHARS).collect();
    if masked {
        out.push_str("[REDACTED]");
    } else if out.len() < sanitized.len() || raw.len() < message.len() {
        out.push_str("…[truncated]");
    }
    out
}

fn export_record(line: &[u8], source: &str) -> Option<LogRecord> {
    // 仅白名单字段进入 ZIP，丢弃 payload/请求、配置值、会话或附件正文等额外字段。
    let mut record: LogRecord = serde_json::from_slice(line).ok()?;
    if record.source != source || !matches!(record.level.as_str(), "DEBUG" | "INFO" | "WARN" | "ERROR") {
        return None;
    }
    chrono::DateTime::parse_from_rfc3339(&record.timestamp).ok()?;
    record.component = safe_label(&record.component).unwrap_or_else(|| source.into());
    record.session_id = record.session_id.as_deref().and_then(safe_label);
    record.run_id = record.run_id.as_deref().and_then(safe_label);
    record.message = redact_message(&record.message);
    Some(record)
}

fn redacted_jsonl(path: &Path, source: &str) -> io::Result<Vec<u8>> {
    let metadata = match fs::symlink_metadata(path) {
        Ok(metadata) => metadata,
        Err(error) if error.kind() == io::ErrorKind::NotFound => return Ok(Vec::new()),
        Err(error) => return Err(error),
    };
    if !metadata.is_file() { return Ok(Vec::new()); }
    // 轮转可能恰好发生在 metadata 与 open 之间，消失的代次跳过。
    let file = match File::open(path) {
        Ok(file) => file,
        Err(error) if error.kind() == io::ErrorKind::NotFound => return Ok(Vec::new()),
        Err(error) => return Err(error),
    };
    let mut reader = BufReader::new(file.take(MAX_LOG_BYTES));
    let mut line = Vec::new();
    let mut out = Vec::new();
    while reader.read_until(b'\n', &mut line)? > 0 {
        if line.len() <= MAX_RECORD_BYTES && line.ends_with(b"\n") {
            if let Some(record) = export_record(&line, source) {
                serde_json::to_writer(&mut out, &record)?;
                out.push(b'\n');
            }
        }
        line.clear();
    }
    Ok(out)
}

pub fn write_zip<W: Write + Seek>(writer: W, desktop: &Path, server: &Path) -> Result<(), String> {
    let mut archive = zip::ZipWriter::new(writer);
    let options = zip::write::FileOptions::default().compression_method(zip::CompressionMethod::Deflated);
    for (source, base) in [("desktop", desktop), ("server", server)] {
        for (path, suffix) in log_paths(base).iter().zip(["current", "backup-1", "backup-2"]) {
            let data = redacted_jsonl(path, source).map_err(|e| format!("读取或脱敏日志失败: {e}"))?;
            if data.is_empty() { continue; }
            archive.start_file(format!("{source}/{suffix}.jsonl"), options).map_err(|e| e.to_string())?;
            archive.write_all(&data).map_err(|e| e.to_string())?;
        }
    }
    archive.start_file("README.txt", options).map_err(|e| e.to_string())?;
    archive.write_all(b"ADMX diagnostic export: redacted JSONL events from desktop and server. No configuration, attachments or conversation databases. Review before sharing.\n")
        .map_err(|e| e.to_string())?;
    archive.finish().map_err(|e| e.to_string())?;
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::Cursor;

    #[test]
    fn redacts_credential_and_body_patterns() {
        for input in ["api_key=plain-sensitive", "Bearer plain-sensitive", "sk-plain-sensitive-token",
            "https://person:plain-sensitive@example.invalid/", "http error=plain-sensitive\nremainder",
            "{\"content\":\"plain-sensitive\"}"] {
            let redacted = redact_message(input);
            assert!(!redacted.contains("plain-sensitive") && !redacted.contains("remainder"));
        }
        assert_eq!(redact_message("run completed"), "run completed");
        assert!(redact_message(&"x".repeat(MAX_MESSAGE_CHARS + 20)).contains("truncated"));
    }

    #[test]
    fn zip_only_contains_allowlisted_log_fields_and_generations() {
        let dir = test_dir("export");
        let desktop = dir.join("desktop.jsonl");
        let server = dir.join("server.jsonl");
        for (source, path) in [("desktop", desktop.clone()), ("server", log_paths(&server)[2].clone())] {
            let row = serde_json::json!({"timestamp":"2026-01-01T00:00:00Z","source":source,"level":"WARN",
                "component":"http","message":"sent api-key=inline-secret\nsecret-tail","session_id":"s-1","turn":7,
                "nested":{"password":"other-secret"},"body":"message-marker"});
            fs::write(path, format!("{row}\nnot valid [raw-marker]\n{row}")).unwrap();
        }
        fs::write(dir.join("config.json"), "config-marker").unwrap();
        let mut buffer = Cursor::new(Vec::new());
        write_zip(&mut buffer, &desktop, &server).unwrap();
        let mut archive = zip::ZipArchive::new(buffer).unwrap();
        assert_eq!(archive.len(), 3);
        for member in ["desktop/current.jsonl", "server/backup-2.jsonl"] {
            let mut text = String::new();
            archive.by_name(member).unwrap().read_to_string(&mut text).unwrap();
            assert_eq!(text.lines().count(), 1);
            for private in ["inline-secret", "secret-tail", "other-secret", "message-marker", "raw-marker", "config-marker"] {
                assert!(!text.contains(private));
            }
            let record: LogRecord = serde_json::from_str(&text).unwrap();
            assert_eq!(record.turn, Some(7));
            assert_eq!(record.session_id.as_deref(), Some("s-1"));
        }
        fs::remove_dir_all(dir).unwrap();
    }

    #[test]
    fn appends_after_reopen_rotates_and_clears_all_generations() {
        let dir = test_dir("rotate");
        let [path, newer, older] = log_paths(&dir.join("desktop.jsonl"));
        Sink::open(path.clone()).unwrap().write(b"first\n").unwrap();
        let mut sink = Sink::open(path.clone()).unwrap();
        sink.write(b"second\n").unwrap();
        assert_eq!(fs::read(&path).unwrap(), b"first\nsecond\n");
        fs::write(&newer, b"older").unwrap();
        sink.size = MAX_LOG_BYTES;
        sink.write(b"rotated\n").unwrap();
        assert_eq!(fs::read(&newer).unwrap(), b"first\nsecond\n");
        assert_eq!(fs::read(&older).unwrap(), b"older");
        assert!(!level_allowed(false, "INFO") && !level_allowed(false, "DEBUG"));
        assert!(level_allowed(false, "WARN") && level_allowed(false, "ERROR"));
        sink.clear().unwrap();
        assert!(!newer.exists() && !older.exists());
        sink.write(b"after clear\n").unwrap();
        assert_eq!(fs::read(&path).unwrap(), b"after clear\n");
        drop(sink);
        fs::remove_dir_all(dir).unwrap();
    }

    fn test_dir(label: &str) -> PathBuf {
        let dir = std::env::temp_dir().join(format!("admx-diag-{label}-{}", std::process::id()));
        fs::create_dir(&dir).unwrap();
        dir
    }
}
