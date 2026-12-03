//! Local workspace driver: the reference Driver implementation.
//!
//! A "local-workspace" resource is a directory on this machine. It supports
//! read, write (confined to the workspace root) and command execution. This
//! is the same contract the Go control plane's git-workspace plugin uses
//! in-process, proven here across the runner boundary.

use std::path::{Component, Path, PathBuf};
use std::process::Command;

use crate::driver::{static_caps, Driver, Session};
use crate::protocol::{
    ArtifactRef, Capability, Invocation, InvokeResult, Observation, Resource, Risk, RpcError,
};

pub struct LocalDriver {
    pub root: PathBuf,
}

impl LocalDriver {
    pub fn new(root: impl Into<PathBuf>) -> Self {
        Self { root: root.into() }
    }

    fn resource(&self) -> Resource {
        let id = self
            .root
            .canonicalize()
            .unwrap_or_else(|_| self.root.clone())
            .display()
            .to_string();
        let mut metadata = std::collections::BTreeMap::new();
        metadata.insert("root".into(), id.clone());
        metadata.insert("host".into(), hostname());
        Resource {
            id,
            kind: "local-workspace".into(),
            metadata,
        }
    }
}

fn hostname() -> String {
    std::env::var("HOSTNAME")
        .or_else(|_| std::env::var("COMPUTERNAME"))
        .unwrap_or_else(|_| "localhost".into())
}

impl Driver for LocalDriver {
    fn kind(&self) -> &'static str {
        "local-workspace"
    }

    fn list(&self) -> Result<Vec<Resource>, RpcError> {
        Ok(vec![self.resource()])
    }

    fn capabilities(&self, _resource: &Resource) -> Result<Vec<Capability>, RpcError> {
        Ok(static_caps(&[
            ("fs.read", &["read", "list", "search"], Risk::ReadOnly),
            ("fs.write", &["write", "edit"], Risk::Mutating),
            ("command.run", &["run"], Risk::Mutating),
        ]))
    }

    fn open(&self, resource: &Resource, capability: &str) -> Result<Box<dyn Session>, RpcError> {
        if resource.kind != "local-workspace" {
            return Err(RpcError::not_found(format!("resource {}", resource.id)));
        }
        Ok(Box::new(LocalSession {
            id: format!("local-{}", std::process::id()),
            resource: resource.clone(),
            root: self.root.clone(),
            capability: capability.to_string(),
        }))
    }
}

pub struct LocalSession {
    id: String,
    resource: Resource,
    root: PathBuf,
    capability: String,
}

impl LocalSession {
    fn resolve(&self, rel: &str) -> Result<PathBuf, RpcError> {
        let p = Path::new(rel);
        if p.is_absolute() {
            return Err(RpcError::new(
                "permission_denied",
                format!("absolute path not allowed: {rel}"),
            ));
        }
        for c in p.components() {
            if matches!(c, Component::ParentDir) {
                return Err(RpcError::new(
                    "permission_denied",
                    format!("path escapes workspace: {rel}"),
                ));
            }
        }
        Ok(self.root.join(p))
    }

    fn require(&self, cap: &str) -> Result<(), RpcError> {
        if self.capability == cap || self.capability == "fs.write" && cap == "fs.read" {
            Ok(())
        } else {
            Err(RpcError::new(
                "permission_denied",
                format!("session lacks capability {cap}"),
            ))
        }
    }
}

impl Session for LocalSession {
    fn id(&self) -> &str {
        &self.id
    }

    fn resource(&self) -> &Resource {
        &self.resource
    }

    fn invoke(&mut self, call: Invocation) -> Result<InvokeResult, RpcError> {
        match call.operation.as_str() {
            "read" => {
                self.require("fs.read")?;
                let path = call.input.get("path").and_then(|v| v.as_str()).unwrap_or("");
                let full = self.resolve(path)?;
                let bytes = std::fs::read(&full)
                    .map_err(|e| RpcError::internal(format!("read {path}: {e}")))?;
                Ok(InvokeResult {
                    output: serde_json::json!({ "content": String::from_utf8_lossy(&bytes) }),
                    artifacts: vec![],
                    exit_code: None,
                })
            }
            "list" => {
                self.require("fs.read")?;
                let path = call.input.get("path").and_then(|v| v.as_str()).unwrap_or(".");
                let full = self.resolve(path)?;
                let mut entries = vec![];
                for e in std::fs::read_dir(&full)
                    .map_err(|e| RpcError::internal(format!("list {path}: {e}")))?
                {
                    let e = e.map_err(|e| RpcError::internal(e.to_string()))?;
                    entries.push(e.file_name().to_string_lossy().to_string());
                }
                entries.sort();
                Ok(InvokeResult {
                    output: serde_json::json!({ "entries": entries }),
                    artifacts: vec![],
                    exit_code: None,
                })
            }
            "write" => {
                self.require("fs.write")?;
                let path = call
                    .input
                    .get("path")
                    .and_then(|v| v.as_str())
                    .ok_or_else(|| RpcError::new("invalid", "missing path"))?;
                let content = call
                    .input
                    .get("content")
                    .and_then(|v| v.as_str())
                    .unwrap_or("");
                let full = self.resolve(path)?;
                if let Some(parent) = full.parent() {
                    std::fs::create_dir_all(parent)
                        .map_err(|e| RpcError::internal(format!("mkdir: {e}")))?;
                }
                std::fs::write(&full, content)
                    .map_err(|e| RpcError::internal(format!("write {path}: {e}")))?;
                Ok(InvokeResult {
                    output: serde_json::json!({ "written": path }),
                    artifacts: vec![],
                    exit_code: None,
                })
            }
            "run" => {
                self.require("command.run")?;
                let argv: Vec<String> = call
                    .input
                    .get("argv")
                    .and_then(|v| serde_json::from_value(v.clone()).ok())
                    .ok_or_else(|| RpcError::new("invalid", "run expects {\"argv\": [...]}"))?;
                if argv.is_empty() {
                    return Err(RpcError::new("invalid", "empty argv"));
                }
                let out = Command::new(&argv[0])
                    .args(&argv[1..])
                    .current_dir(&self.root)
                    .output()
                    .map_err(|e| RpcError::internal(format!("spawn {}: {e}", argv[0])))?;
                let mut output = String::from_utf8_lossy(&out.stdout).to_string();
                output.push_str(&String::from_utf8_lossy(&out.stderr));
                Ok(InvokeResult {
                    output: serde_json::json!({ "output": output }),
                    artifacts: vec![],
                    exit_code: out.status.code(),
                })
            }
            other => Err(RpcError::new(
                "unsupported",
                format!("operation {other} not supported by {}", self.capability),
            )),
        }
    }

    fn observe(&mut self) -> Result<Observation, RpcError> {
        Ok(Observation {
            kind: "local-workspace".into(),
            data: serde_json::json!({ "root": self.root.display().to_string() }),
            artifacts: vec![],
        })
    }

    fn artifacts(&mut self) -> Result<Vec<ArtifactRef>, RpcError> {
        Ok(vec![])
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn temp_root() -> PathBuf {
        let dir = std::env::temp_dir().join(format!(
            "multy-runner-test-{}-{}",
            std::process::id(),
            std::time::SystemTime::now()
                .duration_since(std::time::UNIX_EPOCH)
                .unwrap()
                .as_nanos()
        ));
        std::fs::create_dir_all(&dir).unwrap();
        dir
    }

    fn open(root: &Path, cap: &str) -> Box<dyn Session> {
        let d = LocalDriver::new(root);
        let r = d.resource();
        d.open(&r, cap).unwrap()
    }

    #[test]
    fn write_then_read_round_trip() {
        let root = temp_root();
        let mut s = open(&root, "fs.write");
        s.invoke(Invocation {
            capability: "fs.write".into(),
            operation: "write".into(),
            input: serde_json::json!({"path": "a/b.txt", "content": "hello"}),
            idempotency_key: None,
        })
        .unwrap();
        let mut s = open(&root, "fs.read");
        let res = s
            .invoke(Invocation {
                capability: "fs.read".into(),
                operation: "read".into(),
                input: serde_json::json!({"path": "a/b.txt"}),
                idempotency_key: None,
            })
            .unwrap();
        assert_eq!(res.output["content"], "hello");
    }

    #[test]
    fn traversal_and_absolute_paths_are_refused() {
        let root = temp_root();
        let mut s = open(&root, "fs.write");
        for path in ["../escape", "/etc/passwd", "a/../../escape"] {
            let err = s
                .invoke(Invocation {
                    capability: "fs.write".into(),
                    operation: "write".into(),
                    input: serde_json::json!({"path": path, "content": "x"}),
                    idempotency_key: None,
                })
                .unwrap_err();
            assert_eq!(err.code, "permission_denied", "path {path}");
        }
    }

    #[test]
    fn read_session_cannot_write() {
        let root = temp_root();
        let mut s = open(&root, "fs.read");
        let err = s
            .invoke(Invocation {
                capability: "fs.write".into(),
                operation: "write".into(),
                input: serde_json::json!({"path": "x", "content": "x"}),
                idempotency_key: None,
            })
            .unwrap_err();
        assert_eq!(err.code, "permission_denied");
    }

    #[test]
    fn command_runs_in_workspace() {
        let root = temp_root();
        std::fs::write(root.join("marker"), "1").unwrap();
        let mut s = open(&root, "command.run");
        let res = s
            .invoke(Invocation {
                capability: "command.run".into(),
                operation: "run".into(),
                input: serde_json::json!({"argv": ["ls"]}),
                idempotency_key: None,
            })
            .unwrap();
        assert!(res.output["output"].as_str().unwrap().contains("marker"));
        assert_eq!(res.exit_code, Some(0));
    }
}