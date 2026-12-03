mod driver;
mod drivers;
mod protocol;
mod server;

use std::path::PathBuf;

fn main() {
    let args: Vec<String> = std::env::args().collect();
    let code = match args.get(1).map(String::as_str) {
        Some("runner") => run_runner(&args[2..]),
        Some("info") => {
            print_info();
            0
        }
        _ => {
            eprintln!("usage: multy-runner runner [--socket PATH] [--root DIR]\n       multy-runner info");
            2
        }
    };
    std::process::exit(code);
}

fn print_info() {
    let info = protocol::RunnerInfo {
        version: env!("CARGO_PKG_VERSION").into(),
        protocol: protocol::PROTOCOL_VERSION,
        host: std::env::var("HOSTNAME").unwrap_or_else(|_| "localhost".into()),
        platform: std::env::consts::OS.into(),
        permissions: vec![],
    };
    println!("{}", serde_json::to_string_pretty(&info).unwrap());
}

fn run_runner(args: &[String]) -> i32 {
    let mut socket = default_socket();
    let mut roots: Vec<PathBuf> = vec![std::env::current_dir().unwrap_or_else(|_| ".".into())];
    let mut i = 0;
    while i < args.len() {
        match args[i].as_str() {
            "--socket" => {
                i += 1;
                if let Some(v) = args.get(i) {
                    socket = PathBuf::from(v);
                }
            }
            "--root" => {
                i += 1;
                if let Some(v) = args.get(i) {
                    roots = vec![PathBuf::from(v)];
                }
            }
            other => {
                eprintln!("unknown flag {other}");
                return 2;
            }
        }
        i += 1;
    }
    let mut drivers = driver::Drivers::new();
    for root in roots {
        drivers.register(Box::new(drivers::local::LocalDriver::new(root)));
    }
    if let Err(e) = server::serve(&socket, drivers) {
        eprintln!("runner: {e}");
        return 1;
    }
    0
}

fn default_socket() -> PathBuf {
    if let Ok(p) = std::env::var("MULTY_RUNNER_SOCKET") {
        return PathBuf::from(p);
    }
    let home = std::env::var("HOME").unwrap_or_else(|_| ".".into());
    PathBuf::from(home).join(".multy").join("runner.sock")
}
