package core

import "errors"

// Sentinel errors. Callers should use errors.Is.
var (
	// ErrNoPlugin means no registered plugin serves the resource kind.
	ErrNoPlugin = errors.New("core: no plugin for resource")
	// ErrNoCapability means no plugin provides the requested capability/operation.
	ErrNoCapability = errors.New("core: capability not provided")
	// ErrDenied means the policy refused the operation.
	ErrDenied = errors.New("core: policy denied")
	// ErrApprovalRequired means the policy wants an operator decision. The
	// orchestrator must surface this rather than treating it as a hard deny.
	ErrApprovalRequired = errors.New("core: approval required")
	// ErrLeaseConflict means the resource is held incompatibly.
	ErrLeaseConflict = errors.New("core: lease conflict")
	// ErrStaleFence means the caller presented an outdated fencing token.
	ErrStaleFence = errors.New("core: stale fence token")
	// ErrLeaseExpired means the lease TTL elapsed before the operation.
	ErrLeaseExpired = errors.New("core: lease expired")
	// ErrSessionClosed means a Session was used after Close.
	ErrSessionClosed = errors.New("core: session closed")
	// ErrIntegrity means an artifact failed hash/length verification.
	ErrIntegrity = errors.New("core: artifact integrity check failed")
)
