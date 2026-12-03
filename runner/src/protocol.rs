//! Wire protocol for the multy runner (v0). See docs/RUNNER-PROTOCOL.md.

use serde::{Deserialize, Serialize};

pub const PROTOCOL_VERSION: u32 = 0;

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Request {
    pub v: u32,
    pub id: String,
    pub method: String,
    #[serde(default)]
    pub params: serde_json::Value,
    #[serde(default)]
    pub auth: Option<Auth>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Auth {
    pub lease_id: String,
    pub fence: u64,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(untagged)]
pub enum Response {
    Ok { v: u32, id: String, result: serde_json::Value },
    Err { v: u32, id: String, error: RpcError },
    Event { v: u32, id: String, event: String, data: serde_json::Value },
}

impl Response {
    pub fn ok(id: impl Into<String>, result: serde_json::Value) -> Self {
        Self::Ok {
            v: PROTOCOL_VERSION,
            id: id.into(),
            result,
        }
    }

    pub fn err(id: impl Into<String>, error: RpcError) -> Self {
        Self::Err {
            v: PROTOCOL_VERSION,
            id: id.into(),
            error,
        }
    }

    pub fn event(event: impl Into<String>, data: serde_json::Value) -> Self {
        Self::Event {
            v: PROTOCOL_VERSION,
            id: "-".into(),
            event: event.into(),
            data,
        }
    }
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct RpcError {
    pub code: String,
    pub message: String,
}

impl RpcError {
    pub fn new(code: impl Into<String>, message: impl Into<String>) -> Self {
        Self {
            code: code.into(),
            message: message.into(),
        }
    }

    pub fn not_found(what: impl Into<String>) -> Self {
        Self::new("not_found", what)
    }

    pub fn unsupported(what: impl Into<String>) -> Self {
        Self::new("unsupported", what)
    }

    pub fn permission_required(permission: impl Into<String>) -> Self {
        Self::new("permission_required", permission)
    }

    pub fn internal(what: impl Into<String>) -> Self {
        Self::new("internal", what)
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum Risk {
    ReadOnly,
    Mutating,
    Privileged,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Resource {
    pub id: String,
    pub kind: String,
    #[serde(default)]
    pub metadata: std::collections::BTreeMap<String, String>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Capability {
    pub name: String,
    pub operations: Vec<String>,
    pub risk: Risk,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ArtifactRef {
    #[serde(default)]
    pub id: Option<String>,
    #[serde(default)]
    pub kind: Option<String>,
    pub uri: String,
    #[serde(default)]
    pub sha256: Option<String>,
    #[serde(default)]
    pub size: Option<u64>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Invocation {
    pub capability: String,
    pub operation: String,
    #[serde(default)]
    pub input: serde_json::Value,
    #[serde(default)]
    pub idempotency_key: Option<String>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct InvokeResult {
    #[serde(default)]
    pub output: serde_json::Value,
    #[serde(default)]
    pub artifacts: Vec<ArtifactRef>,
    #[serde(default)]
    pub exit_code: Option<i32>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Observation {
    pub kind: String,
    #[serde(default)]
    pub data: serde_json::Value,
    #[serde(default)]
    pub artifacts: Vec<ArtifactRef>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct RunnerInfo {
    pub version: String,
    pub protocol: u32,
    pub host: String,
    pub platform: String,
    pub permissions: Vec<PermissionStatus>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct PermissionStatus {
    pub name: String,
    pub granted: bool,
    #[serde(default)]
    pub detail: Option<String>,
}

/// Frame: 4-byte big-endian length, then JSON body.
pub fn encode_frame(body: &[u8]) -> Vec<u8> {
    let mut out = Vec::with_capacity(4 + body.len());
    out.extend_from_slice(&(body.len() as u32).to_be_bytes());
    out.extend_from_slice(body);
    out
}

pub fn decode_frame_len(header: [u8; 4]) -> usize {
    u32::from_be_bytes(header) as usize
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn frame_round_trip() {
        let body = br#"{"v":0,"id":"1","method":"runner.info"}"#;
        let frame = encode_frame(body);
        assert_eq!(decode_frame_len(frame[..4].try_into().unwrap()), body.len());
        assert_eq!(&frame[4..], body);
    }

    #[test]
    fn response_shapes() {
        let ok = Response::ok("1", serde_json::json!({"ok": true}));
        assert!(serde_json::to_string(&ok).unwrap().contains("\"result\""));
        let err = Response::err("1", RpcError::permission_required("macos.accessibility"));
        let s = serde_json::to_string(&err).unwrap();
        assert!(s.contains("permission_required"));
        assert!(s.contains("macos.accessibility"));
    }

    #[test]
    fn request_defaults() {
        let req: Request =
            serde_json::from_str(r#"{"v":0,"id":"7","method":"session.invoke"}"#).unwrap();
        assert!(req.params.is_null());
        assert!(req.auth.is_none());
    }
}