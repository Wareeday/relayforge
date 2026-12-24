use serde_json::{json, Value};
use std::{
    io::{Read, Write},
    process::{Command, Stdio},
    thread,
    time::{Duration, Instant},
};
fn runtime(language: &str) -> Option<Vec<&'static str>> {
    match language {
        "python" => Some(vec!["python:3.12-alpine", "python", "-I", "-B", "-c"]),
        "javascript" => Some(vec!["node:22-alpine", "node", "-e"]),
        _ => None,
    }
}
pub fn execute(step: &Value) -> Value {
    let Some(args) = runtime(step["language"].as_str().unwrap_or("")) else {
        return json!({"error":"unsupported language"});
    };
    let name = format!(
        "relay-{}-{}",
        std::process::id(),
        std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .unwrap()
            .as_nanos()
    );
    let mut command = Command::new("docker");
    command
        .args([
            "run",
            "--rm",
            "-i",
            "--pull=never",
            "--name",
            &name,
            "--network=none",
            "--read-only",
            "--cap-drop=ALL",
            "--security-opt=no-new-privileges",
            "--pids-limit=32",
            "--memory=128m",
            "--memory-swap=128m",
            "--cpus=0.5",
            "--user=65534:65534",
            "--log-driver=none",
        ])
        .args(args)
        .arg(step["code"].as_str().unwrap())
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::null());
    let Ok(mut child) = command.spawn() else {
        return json!({"error":"container runtime unavailable"});
    };
    let mut stdin = child.stdin.take().unwrap();
    let data = step["input"].to_string();
    thread::spawn(move || {
        let _ = stdin.write_all(data.as_bytes());
    });
    let output = child.stdout.take().unwrap();
    let reader = thread::spawn(move || {
        let mut buf = vec![];
        output.take(16385).read_to_end(&mut buf).map(|_| buf)
    });
    let start = Instant::now();
    loop {
        if let Ok(Some(status)) = child.try_wait() {
            if !status.success() {
                return json!({"error":"container or script failed"});
            }
            break;
        }
        if start.elapsed() > Duration::from_secs(5) {
            let _ = child.kill();
            let _ = child.wait();
            let _ = Command::new("docker").args(["rm", "-f", &name]).output();
            return json!({"error":"execution timed out"});
        }
        thread::sleep(Duration::from_millis(20));
    }
    match reader.join() {
        Ok(Ok(buf)) if buf.len() <= 16384 => match serde_json::from_slice::<Value>(&buf) {
            Ok(v) => json!({"output":v}),
            Err(_) => json!({"error":"expected a JSON result"}),
        },
        _ => json!({"error":"output limit exceeded"}),
    }
}
#[test]
fn rejects_other_languages() {
    assert!(runtime("sh").is_none());
}
