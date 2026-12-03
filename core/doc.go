// Package core is multy's target-agnostic orchestration kernel.
//
// The core knows only five things: resources, capabilities, leases, artifacts
// and verification. It never imports a concrete target type — a git
// repository, a phone, a browser session and a database are all just
// Resources served by plugins.
//
// Authority model: plugins describe what CAN be done; the orchestrator decides
// what MAY be done. Every session is opened through the Router, which resolves
// a capability, asks the Policy, acquires a fenced resource Lease, and only
// then hands the caller a Session. MCP is one transport a plugin may use; it
// is never the authority.
//
// The package has no dependencies on the rest of the ARTEX tree (no db, no
// agent, no traffic). It is the seam a fork can grow from without dragging the
// pentest domain along.
package core
