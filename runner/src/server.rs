//! Unix-socket server for the runner protocol.
//!
//! Frames are length-prefixed JSON. The server owns the Driver registry and
//! the table of open sessions. Every session is bound to the lease/fence that
//! opened it; mutating calls must present the same pair, so a control plane
//! that lost its lease cannot keep driving a device.

use std::collections::HashMap;
use std::io::{Read, Write};
use std::os::unix::net::{UnixListener, UnixStream};
use std::path::Path;
use std::sync::{Arc, Mutex};

use crate::driver::{Driver, Drivers, Session};
use crate::protocol::{
    decode_frame_len, encode_frame, Auth, Request, Response, RpcError, PROTOCOL_VERSION,
};

struct SessionEntry {
    session: Box<dyn Session>,
    lease_id: String,
    fence: u64,
    capability: String,
}

struct State {
    drivers: Drivers,
    sessions: HashMap<String, SessionEntry>,
    next_session: u64,
}

pub fn serve(socket: &Path, drivers: Drivers) -> std::io::Result<()> {
    if let Some(parent) = socket.parent() {
        std::fs::create_dir_all(parent)?;
    }
    let _ = std::fs::remove_file(socket);
    let listener = UnixListener::bind(socket)?;
    // The socket is a local control channel. Restrict it to this user: any
    // local process that can open it can drive devices.
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        let _ = std::fs::set_permissions(socket, std::fs::Permissions::from_mode(0o600));
    }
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
    let auth = req.auth.clone();
    let result = match req.method.as_str() {
        "runner.info" => runner_info(state),
        "resource.list" => resource_list(state),
        "resource.get" => resource_get(state, &req.params),
        "resource.capabilities" => resource_capabilities(state, &req.params),
        "session.open" => session_open(state, &req.params, auth.as_ref()),
        "session.invoke" => session_invoke(state, &req.params, auth.as_ref()),
        "session.observe" => session_observe(state, &req.params, auth.as_ref()),
        "session.close" => session_close(state, &req.params, auth.as_ref()),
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
    let resource = find_resource(&st, &id)?;
    Ok(serde_json::json!({ "resource": resource }))
}

fn resource_capabilities(
    state: &Arc<Mutex<State>>,
    params: &serde_json::Value,
) -> Result<serde_json::Value, RpcError> {
    let id = param_str(params, "id")?;
    let st = state.lock().unwrap();
    let resource = find_resource(&st, &id)?;
    let driver = st
        .drivers
        .for_kind(&resource.kind)
        .ok_or_else(|| RpcError::not_found(format!("driver for {}", resource.kind)))?;
    let caps = driver.capabilities(&resource)?;
    Ok(serde_json::json!({ "capabilities": caps }))
}

fn session_open(
    state: &Arc<Mutex<State>>,
    params: &serde_json::Value,
    auth: Option<&Auth>,
) -> Result<serde_json::Value, RpcError> {
    let resource_id = param_str(params, "resource")?;
    let capability = param_str(params, "capability")?;
    let auth = auth.ok_or_else(|| RpcError::new("permission_denied", "missing lease auth"))?;
    if auth.lease_id.is_empty() {
        return Err(RpcError::new("permission_denied", "empty lease id"));
    }
    let mut st = state.lock().unwrap();
    let resource = find_resource(&st, &resource_id)?;
    let driver = st
        .drivers
        .for_kind(&resource.kind)
        .ok_or_else(|| RpcError::not_found(format!("driver for {}", resource.kind)))?;
    let caps = driver.capabilities(&resource)?;
    if !caps.iter().any(|c| c.name == capability) {
        return Err(RpcError::new(
            "unsupported",
            format!("capability {capability} not provided by {}", resource.kind),
        ));
    }
    let session = driver.open(&resource, &capability)?;
    st.next_session += 1;
    let id = format!("s{}_{}", st.next_session, std::process::id());
    st.sessions.insert(
        id.clone(),
        SessionEntry {
            session,
            lease_id: auth.lease_id.clone(),
            fence: auth.fence,
            capability,
        },
    );
    Ok(serde_json::json!({ "session_id": id, "lease_id": auth.lease_id }))
}

fn authorize_session(entry: &SessionEntry, auth: Option<&Auth>) -> Result<(), RpcError> {
    let auth = auth.ok_or_else(|| RpcError::new("permission_denied", "missing lease auth"))?;
    if auth.lease_id != entry.lease_id {
        return Err(RpcError::new("permission_denied", "lease mismatch"));
    }
    if auth.fence != entry.fence {
        return Err(RpcError::new("stale_fence", "fencing token is stale"));
    }
    Ok(())
}

fn session_invoke(
    state: &Arc<Mutex<State>>,
    params: &serde_json::Value,
    auth: Option<&Auth>,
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
    // Split the borrow: drivers and sessions are independent fields, and the
    // driver capability table must be consulted while the session is mutably
    // borrowed for the eventual invoke.
    let State { drivers, sessions, .. } = &mut *st;
    let entry = sessions
        .get_mut(&id)
        .ok_or_else(|| RpcError::not_found(format!("session {id}")))?;
    authorize_session(entry, auth)?;
    if call.capability != entry.capability {
        return Err(RpcError::new(
            "permission_denied",
            format!(
                "session opened with capability {}, not {}",
                entry.capability, call.capability
            ),
        ));
    }
    let caps = drivers
        .for_kind(&entry.session.resource().kind)
        .ok_or_else(|| RpcError::not_found("driver"))?
        .capabilities(entry.session.resource())?;
    let allowed = caps
        .iter()
        .find(|c| c.name == call.capability)
        .map(|c| c.operations.iter().any(|op| op == &call.operation))
        .unwrap_or(false);
    if !allowed {
        return Err(RpcError::new(
            "unsupported",
            format!(
                "operation {} not in capability {}",
                call.operation, call.capability
            ),
        ));
    }
    let res = entry.session.invoke(call)?;
    Ok(serde_json::to_value(res).unwrap())
}

fn session_observe(
    state: &Arc<Mutex<State>>,
    params: &serde_json::Value,
    auth: Option<&Auth>,
) -> Result<serde_json::Value, RpcError> {
    let id = param_str(params, "session_id")?;
    let mut st = state.lock().unwrap();
    let entry = st
        .sessions
        .get_mut(&id)
        .ok_or_else(|| RpcError::not_found(format!("session {id}")))?;
    authorize_session(entry, auth)?;
    let obs = entry.session.observe()?;
    Ok(serde_json::to_value(obs).unwrap())
}

fn session_close(
    state: &Arc<Mutex<State>>,
    params: &serde_json::Value,
    auth: Option<&Auth>,
) -> Result<serde_json::Value, RpcError> {
    let id = param_str(params, "session_id")?;
    let mut st = state.lock().unwrap();
    {
        let entry = st
            .sessions
            .get(&id)
            .ok_or_else(|| RpcError::not_found(format!("session {id}")))?;
        authorize_session(entry, auth)?;
    }
    let mut entry = st.sessions.remove(&id).unwrap();
    entry.session.close()?;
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
    use crate::protocol::Auth;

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
        for _ in 0..100 {
            if sock.exists() {
                break;
            }
            std::thread::sleep(std::time::Duration::from_millis(10));
        }
        sock
    }

    fn call(
        stream: &mut UnixStream,
        id: &str,
        method: &str,
        params: serde_json::Value,
        auth: Option<Auth>,
    ) -> Response {
        let req = Request {
            v: PROTOCOL_VERSION,
            id: id.into(),
            method: method.into(),
            params,
            auth,
        };
        let body = serde_json::to_vec(&req).unwrap();
        stream.write_all(&encode_frame(&body)).unwrap();
        let mut header = [0u8; 4];
        stream.read_exact(&mut header).unwrap();
        let mut body = vec![0u8; decode_frame_len(header)];
        stream.read_exact(&mut body).unwrap();
        serde_json::from_slice(&body).unwrap()
    }

    fn auth(lease: &str, fence: u64) -> Option<Auth> {
        Some(Auth {
            lease_id: lease.into(),
            fence,
        })
    }

    fn open_session(stream: &mut UnixStream, resource: &str) -> String {
        let opened = call(
            stream,
            "open",
            "session.open",
            serde_json::json!({"resource": resource, "capability": "fs.read"}),
            auth("lease_1", 1),
        );
        match opened {
            Response::Ok { result, .. } => result["session_id"].as_str().unwrap().to_string(),
            other => panic!("unexpected {other:?}"),
        }
    }

    fn resource_id(stream: &mut UnixStream) -> String {
        let list = call(stream, "list", "resource.list", serde_json::json!({}), None);
        match list {
            Response::Ok { result, .. } => result["resources"][0]["id"].as_str().unwrap().to_string(),
            other => panic!("unexpected {other:?}"),
        }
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

        let info = call(&mut stream, "1", "runner.info", serde_json::json!({}), None);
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

        let resource_id = resource_id(&mut stream);
        let sid = open_session(&mut stream, &resource_id);

        let read = call(
            &mut stream,
            "4",
            "session.invoke",
            serde_json::json!({
                "session_id": sid,
                "call": {"capability": "fs.read", "operation": "read", "input": {"path": "hello.txt"}}
            }),
            auth("lease_1", 1),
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
            auth("lease_1", 1),
        );
        assert!(matches!(closed, Response::Ok { .. }));
        let _ = std::fs::remove_file(&sock);
    }

    #[test]
    fn session_calls_require_matching_lease_and_fence() {
        let root = std::env::temp_dir().join(format!(
            "multy-runner-auth-{}",
            std::time::SystemTime::now()
                .duration_since(std::time::UNIX_EPOCH)
                .unwrap()
                .as_nanos()
        ));
        std::fs::create_dir_all(&root).unwrap();
        std::fs::write(root.join("hello.txt"), "world").unwrap();
        let sock = spawn_server(root);
        let mut stream = UnixStream::connect(&sock).unwrap();
        let rid = resource_id(&mut stream);
        let sid = open_session(&mut stream, &rid);

        // no auth at all
        let no_auth = call(
            &mut stream,
            "a",
            "session.invoke",
            serde_json::json!({
                "session_id": sid,
                "call": {"capability": "fs.read", "operation": "read", "input": {"path": "hello.txt"}}
            }),
            None,
        );
        assert!(matches!(no_auth, Response::Err { ref error, .. } if error.code == "permission_denied"));

        // wrong lease
        let wrong_lease = call(
            &mut stream,
            "b",
            "session.invoke",
            serde_json::json!({
                "session_id": sid,
                "call": {"capability": "fs.read", "operation": "read", "input": {"path": "hello.txt"}}
            }),
            auth("other_lease", 1),
        );
        assert!(matches!(wrong_lease, Response::Err { ref error, .. } if error.code == "permission_denied"));

        // stale fence
        let stale = call(
            &mut stream,
            "c",
            "session.invoke",
            serde_json::json!({
                "session_id": sid,
                "call": {"capability": "fs.read", "operation": "read", "input": {"path": "hello.txt"}}
            }),
            auth("lease_1", 2),
        );
        assert!(matches!(stale, Response::Err { ref error, .. } if error.code == "stale_fence"));

        let _ = std::fs::remove_file(&sock);
    }

    #[test]
    fn session_rejects_capability_escalation_and_unknown_ops() {
        let root = std::env::temp_dir().join(format!(
            "multy-runner-cap-{}",
            std::time::SystemTime::now()
                .duration_since(std::time::UNIX_EPOCH)
                .unwrap()
                .as_nanos()
        ));
        std::fs::create_dir_all(&root).unwrap();
        let sock = spawn_server(root);
        let mut stream = UnixStream::connect(&sock).unwrap();
        let rid = resource_id(&mut stream);
        let sid = open_session(&mut stream, &rid);

        // session is fs.read; try to write
        let escalate = call(
            &mut stream,
            "a",
            "session.invoke",
            serde_json::json!({
                "session_id": sid,
                "call": {"capability": "fs.write", "operation": "write", "input": {"path": "x", "content": "x"}}
            }),
            auth("lease_1", 1),
        );
        assert!(matches!(escalate, Response::Err { ref error, .. } if error.code == "permission_denied"));

        // operation not in the capability
        let bad_op = call(
            &mut stream,
            "b",
            "session.invoke",
            serde_json::json!({
                "session_id": sid,
                "call": {"capability": "fs.read", "operation": "run", "input": {"argv": ["true"]}}
            }),
            auth("lease_1", 1),
        );
        assert!(matches!(bad_op, Response::Err { ref error, .. } if error.code == "unsupported"));

        let _ = std::fs::remove_file(&sock);
    }

    #[test]
    fn resource_capabilities_lists_operations() {
        let root = std::env::temp_dir().join(format!(
            "multy-runner-caps-{}",
            std::time::SystemTime::now()
                .duration_since(std::time::UNIX_EPOCH)
                .unwrap()
                .as_nanos()
        ));
        std::fs::create_dir_all(&root).unwrap();
        let sock = spawn_server(root);
        let mut stream = UnixStream::connect(&sock).unwrap();
        let rid = resource_id(&mut stream);

        let caps = call(
            &mut stream,
            "c",
            "resource.capabilities",
            serde_json::json!({"id": rid}),
            None,
        );
        match caps {
            Response::Ok { result, .. } => {
                let names: Vec<String> = result["capabilities"]
                    .as_array()
                    .unwrap()
                    .iter()
                    .map(|c| c["name"].as_str().unwrap().to_string())
                    .collect();
                assert!(names.contains(&"fs.read".to_string()));
                assert!(names.contains(&"fs.write".to_string()));
                assert!(names.contains(&"command.run".to_string()));
            }
            other => panic!("unexpected {other:?}"),
        }
        let _ = std::fs::remove_file(&sock);
    }
}