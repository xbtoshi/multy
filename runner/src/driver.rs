//! Driver abstraction: a Driver is one kind of controllable target (local
//! workspace, Android device, iOS device, macOS GUI, ...). The runner core
//! owns transport, sessions and lease checks; drivers own the platform.

use crate::protocol::{
    ArtifactRef, Capability, Invocation, InvokeResult, Observation, Resource, Risk, RpcError,
};

pub trait Driver: Send + Sync {
    fn kind(&self) -> &'static str;
    fn list(&self) -> Result<Vec<Resource>, RpcError>;
    fn capabilities(&self, resource: &Resource) -> Result<Vec<Capability>, RpcError>;
    fn open(&self, resource: &Resource, capability: &str) -> Result<Box<dyn Session>, RpcError>;
    /// Permissions this driver needs and whether the OS has granted them.
    fn permissions(&self) -> Vec<(String, bool, Option<String>)> {
        Vec::new()
    }
}

pub trait Session: Send {
    fn id(&self) -> &str;
    fn resource(&self) -> &Resource;
    fn invoke(&mut self, call: Invocation) -> Result<InvokeResult, RpcError>;
    fn observe(&mut self) -> Result<Observation, RpcError>;
    fn artifacts(&mut self) -> Result<Vec<ArtifactRef>, RpcError> {
        Ok(Vec::new())
    }
    fn close(&mut self) -> Result<(), RpcError> {
        Ok(())
    }
}

/// Registry of drivers by resource kind.
#[derive(Default)]
pub struct Drivers {
    drivers: Vec<Box<dyn Driver>>,
}

impl Drivers {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn register(&mut self, driver: Box<dyn Driver>) {
        self.drivers.push(driver);
    }

    pub fn for_kind(&self, kind: &str) -> Option<&dyn Driver> {
        self.drivers
            .iter()
            .find(|d| d.kind() == kind)
            .map(|d| d.as_ref())
    }

    pub fn kinds(&self) -> Vec<&'static str> {
        self.drivers.iter().map(|d| d.kind()).collect()
    }

    pub fn permissions(&self) -> Vec<(String, bool, Option<String>)> {
        self.drivers.iter().flat_map(|d| d.permissions()).collect()
    }
}

/// Helper for drivers whose operation set is static.
pub fn static_caps(entries: &[(&str, &[&str], Risk)]) -> Vec<Capability> {
    entries
        .iter()
        .map(|(name, ops, risk)| Capability {
            name: (*name).to_string(),
            operations: ops.iter().map(|s| (*s).to_string()).collect(),
            risk: *risk,
        })
        .collect()
}

#[cfg(test)]
mod tests {
    use super::*;

    struct Dummy;
    impl Driver for Dummy {
        fn kind(&self) -> &'static str { "dummy" }
        fn list(&self) -> Result<Vec<Resource>, RpcError> { Ok(vec![]) }
        fn capabilities(&self, _: &Resource) -> Result<Vec<Capability>, RpcError> { Ok(vec![]) }
        fn open(&self, _: &Resource, _: &str) -> Result<Box<dyn Session>, RpcError> {
            Err(RpcError::unsupported("dummy"))
        }
    }

    #[test]
    fn registry_routes_by_kind() {
        let mut d = Drivers::new();
        d.register(Box::new(Dummy));
        assert!(d.for_kind("dummy").is_some());
        assert!(d.for_kind("missing").is_none());
        assert_eq!(d.kinds(), vec!["dummy"]);
    }

    #[test]
    fn static_caps_shape() {
        let caps = static_caps(&[
            ("device.observe", &["screenshot", "logs"], Risk::ReadOnly),
            ("device.ui", &["tap"], Risk::Mutating),
        ]);
        assert_eq!(caps.len(), 2);
        assert_eq!(caps[1].operations, vec!["tap"]);
    }
}