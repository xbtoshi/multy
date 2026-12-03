//! Unix-socket server for the runner protocol.
//!
//! One connection is one session. Frames are length-prefixed JSON. The server
//! holds a Driver registry and a table of open sessions keyed by id.

use std::collections::HashMap;
use std::io::{Read, Write};
use std::os::unix::net::{UnixListener, UnixStream};
use std::path::Path;
use std::sync::{Arc, Mutex};

use crate::driver::{Driver, Drivers, Session};
use crate::protocol::{
    decode_frame_len, encode_frame, Auth, Request, Response, RpcError, PROTOCOL_VERSION,
};

struct State {
    drivers: Drivers,
    sessions: HashMap<String, Box<dyn Session>>,
    next_session: u64,
}

pub fn serve(socket: &Path, drivers: Drivers) -> std::io::Result<()> {
    if let Some(parent) = socket.parent() {
        std::fs::create_dir_all(parent)?;
    }
    let _ = std::fs::remove_file(socket);
    let listener = UnixListener::bind(socket)?;
    let state = Arc::new(Mutex::new(State {
        drivers,
        sessions: HashMap::new(),
        next_session: 0,
    }));
    eprintln!("multy-runner listening on {}", socket.display());
    for stream in listener.incoming() {
        match stream {
            Ok(stream) => {
                let state = Arc::clone(&state);
                std::thread::spawn(move || {
                    if let Err(e) = handle_conn(stream, state) {
                        eprintln!("connection: {e}");
                    }
                });
            }
            Err(e) => eprintln!("accept: {e}"),
        }
    }
    Ok(())
}

fn handle_conn(mut stream: UnixStream, state: Arc<Mutex<State>>) -> std::io::Result<()> {
    loop {
        let mut header = [0u8; 4];
        match stream.read_exact(&mut header) {
            Ok(()) => {}
            Err(e) if e.kind() == std::io::ErrorKind::UnexpectedEof => return Ok(()),
            Err(e) => return Err(e),
        }
        let len = decode_frame_len(header);
        if len > 16 * 1024 * 1024 {
            return Err(std::io::Error::new(
                std::io::ErrorKind::InvalidData,
                "frame too large",
            ));
        }
        let mut body = vec![0u8; len];
        stream.read_exact(&mut body)?;
        let req: Request = match serde_json::from_slice(&body) {
            Ok(r) => r,
            Err(e) => {
                let resp = Response::err("", RpcError::new("invalid", format!("bad json: {e}")));
                write_frame(&mut stream, &resp)?;
                continue;
            }
        };
        let resp = dispatch(&state, req);
        write_frame(&mut stream, &resp)?;
    }
}

fn write_frame(stream: &mut UnixStream, resp: &Response) -> std::io::Result<()> {
    let body = serde_json::to_vec(resp).unwrap_or_else(|_| b"{}".to_vec());
    stream.write_all(&encode_frame(&body))?;
    stream.flush()
}

fn dispatch(state: &Arc<Mutex<State>>, req: Request) -> Response {
    if req.v != PROTOCOL_VERSION {
        return Response::err(
            req.id,
            RpcError::new("unsupported", format!("protocol version {}", req.v)),
        );
    }
    let id = req.id.clone();
    let result = match req.method.as_str() {
        "runner.info" => runner_info(state),
        "resource.list" => resource_list(state),
        "resource.get" => resource_get(state, &req.params),
        "session.open" => session_open(state, &req.params, req.auth.as_ref()),
        "session.invoke" => session_invoke(state, &req.params),
        "session.observe" => session_observe(state, &req.params),
        "session.close" => session_close(state, &req.params),
        other => Err(RpcError::unsupported(format!("method {other}"))),
    };
    match result {
        Ok(v) => Response::ok(id, v),
        Err(e) => Response::err(id, e),
    }
}

fn runner_info(state: &Arc<Mutex<State>>) -> Result<serde_json::Value, RpcError> {
    let st = state.lock().unwrap();
    let permissions: Vec<_> = st
        .drivers
        .permissions()
        .into_iter()
        .map(|(name, granted, detail)| crate::protocol::PermissionStatus {
            name,
            granted,
            detail,
        })
        .collect();
    Ok(serde_json::json!({
        "version": env!("CARGO_PKG_VERSION"),
        "protocol": PROTOCOL_VERSION,
        "platform": std::env::consts::OS,
        "drivers": st.drivers.kinds(),
        "permissions": permissions,
    }))
}

fn resource_list(state: &Arc<Mutex<State>>) -> Result<serde_json::Value, RpcError> {
    let st = state.lock().unwrap();
    let mut all = vec![];
    for kind in st.drivers.kinds() {
        if let Some(d) = st.drivers.for_kind(kind) {
            all.extend(d.list()?);
        }
    }
    Ok(serde_json::json!({ "resources": all }))
}

fn resource_get(
    state: &Arc<Mutex<State>>,
    params: &serde_json::Value,
) -> Result<serde_json::Value, RpcError> {
    let id = param_str(params, "id")?;
    let st = state.lock().unwrap();
    for kind in st.drivers.kinds() {
        if let Some(d) = st.drivers.for_kind(kind) {
            for r in d.list()? {
                if r.id == id {
                    return Ok(serde_json::json!({ "resource": r }));
                }
            }
        }
    }
    Err(RpcError::not_found(format!("resource {id}")))
}

fn session_open(
    state: &Arc<Mutex<State>>,
    params: &serde_json::Value,
    auth: Option<&Auth>,
) -> Result<serde_json::Value, RpcError> {
    let resource_id = param_str(params, "resource")?;
    let capability = param_str(params, "capability")?;
    let mut st = state.lock().unwrap();
    let resource = find_resource(&st, &resource_id)?;
    let driver = st
        .drivers
        .for_kind(&resource.kind)
        .ok_or_else(|| RpcError::not_found(format!("driver for {}", resource.kind)))?;
    let mut session = driver.open(&resource, &capability)?;
    st.next_session += 1;
    let id = format!("s{}_{}", st.next_session, std::process::id());
    // Replace the driver-assigned id with the runner-level session id.
    let _ = &mut session;
    st.sessions.insert(id.clone(), session);
    let lease = auth.map(|a| a.lease_id.clone()).unwrap_or_default();
    Ok(serde_json::json!({ "session_id": id, "lease_id": lease }))
}

fn session_invoke(
    state: &Arc<Mutex<State>>,
    params: &serde_json::Value,
) -> Result<serde_json::Value, RpcError> {
    let id = param_str(params, "session_id")?;
    let call: crate::protocol::Invocation = serde_json::from_value(
        params
            .get("call")
            .cloned()
            .unwrap_or(serde_json::Value::Null),
    )
    .map_err(|e| RpcError::new("invalid", e.to_string()))?;
    let mut st = state.lock().unwrap();
    let session = st
        .sessions
        .get_mut(&id)
        .ok_or_else(|| RpcError::not_found(format!("session {id}")))?;
    let res = session.invoke(call)?;
    Ok(serde_json::to_value(res).unwrap())
}

fn session_observe(
    state: &Arc<Mutex<State>>,
    params: &serde_json::Value,
) -> Result<serde_json::Value, RpcError> {
    let id = param_str(params, "session_id")?;
    let mut st = state.lock().unwrap();
    let session = st
        .sessions
        .get_mut(&id)
        .ok_or_else(|| RpcError::not_found(format!("session {id}")))?;
    let obs = session.observe()?;
    Ok(serde_json::to_value(obs).unwrap())
}

fn session_close(
    state: &Arc<Mutex<State>>,
    params: &serde_json::Value,
) -> Result<serde_json::Value, RpcError> {
    let id = param_str(params, "session_id")?;
    let mut st = state.lock().unwrap();
    let mut session = st
        .sessions
        .remove(&id)
        .ok_or_else(|| RpcError::not_found(format!("session {id}")))?;
    session.close()?;
    Ok(serde_json::json!({ "closed": id }))
}

fn find_resource(st: &State, id: &str) -> Result<crate::protocol::Resource, RpcError> {
    for kind in st.drivers.kinds() {
        if let Some(d) = st.drivers.for_kind(kind) {
            for r in d.list()? {
                if r.id == id {
                    return Ok(r);
                }
            }
        }
    }
    Err(RpcError::not_found(format!("resource {id}")))
}

fn param_str(params: &serde_json::Value, key: &str) -> Result<String, RpcError> {
    params
        .get(key)
        .and_then(|v| v.as_str())
        .map(String::from)
        .ok_or_else(|| RpcError::new("invalid", format!("missing param {key}")))
}

#[allow(dead_code)]
fn _assert_driver_object_safe(_: &dyn Driver) {}

#[cfg(test)]
mod tests {
    use super::*;

    fn spawn_server(root: std::path::PathBuf) -> std::path::PathBuf {
        let sock = std::env::temp_dir().join(format!(
            "multy-runner-test-{}.sock",
            std::time::SystemTime::now()
                .duration_since(std::time::UNIX_EPOCH)
                .unwrap()
                .as_nanos()
        ));
        let mut drivers = Drivers::new();
        drivers.register(Box::new(crate::drivers::local::LocalDriver::new(root)));
        let s = sock.clone();
        std::thread::spawn(move || {
            let _ = serve(&s, drivers);
        });
        // wait for socket
        for _ in 0..100 {
            if sock.exists() {
                break;
            }
            std::thread::sleep(std::time::Duration::from_millis(10));
        }
        sock
    }

    fn call(stream: &mut UnixStream, id: &str, method: &str, params: serde_json::Value) -> Response {
        let req = Request {
            v: PROTOCOL_VERSION,
            id: id.into(),
            method: method.into(),
            params,
            auth: None,
        };
        let body = serde_json::to_vec(&req).unwrap();
        stream.write_all(&encode_frame(&body)).unwrap();
        let mut header = [0u8; 4];
        stream.read_exact(&mut header).unwrap();
        let mut body = vec![0u8; decode_frame_len(header)];
        stream.read_exact(&mut body).unwrap();
        serde_json::from_slice(&body).unwrap()
    }

    #[test]
    fn end_to_end_session_over_socket() {
        let root = std::env::temp_dir().join(format!(
            "multy-runner-e2e-{}",
            std::time::SystemTime::now()
                .duration_since(std::time::UNIX_EPOCH)
                .unwrap()
                .as_nanos()
        ));
        std::fs::create_dir_all(&root).unwrap();
        std::fs::write(root.join("hello.txt"), "world").unwrap();
        let sock = spawn_server(root.clone());
        let mut stream = UnixStream::connect(&sock).unwrap();

        let info = call(&mut stream, "1", "runner.info", serde_json::json!({}));
        match info {
            Response::Ok { result, .. } => {
                assert!(result["drivers"]
                    .as_array()
                    .unwrap()
                    .iter()
                    .any(|v| v == "local-workspace"));
            }
            other => panic!("unexpected {other:?}"),
        }

        let list = call(&mut stream, "2", "resource.list", serde_json::json!({}));
        let resource_id = match list {
            Response::Ok { result, .. } => result["resources"][0]["id"].as_str().unwrap().to_string(),
            other => panic!("unexpected {other:?}"),
        };

        let opened = call(
            &mut stream,
            "3",
            "session.open",
            serde_json::json!({"resource": resource_id, "capability": "fs.read"}),
        );
        let sid = match opened {
            Response::Ok { result, .. } => result["session_id"].as_str().unwrap().to_string(),
            other => panic!("unexpected {other:?}"),
        };

        let read = call(
            &mut stream,
            "4",
            "session.invoke",
            serde_json::json!({
                "session_id": sid,
                "call": {"capability": "fs.read", "operation": "read", "input": {"path": "hello.txt"}}
            }),
        );
        match read {
            Response::Ok { result, .. } => {
                assert_eq!(result["output"]["content"], "world");
            }
            other => panic!("unexpected {other:?}"),
        }

        let closed = call(
            &mut stream,
            "5",
            "session.close",
            serde_json::json!({"session_id": sid}),
        );
        assert!(matches!(closed, Response::Ok { .. }));
        let _ = std::fs::remove_file(&sock);
    }
}