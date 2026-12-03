package server

import (
	"context"
	"net"
	"net/http"
	"time"

	"github.com/Autumn-27/artex/llmcap"
	"github.com/Autumn-27/artex/runnerclient"
	"github.com/Autumn-27/artex/server/perm"
)

// multyStatus is the multy-specific status block surfaced to the WebUI:
// runner connectivity, gateway slot usage, and orchestration state.
type multyStatus struct {
	Runner      runnerStatus      `json:"runner"`
	Gateway     gatewayStatus     `json:"gateway"`
	Orchestrate orchestrateStatus `json:"orchestrator"`
}

type runnerStatus struct {
	Socket    string   `json:"socket"`
	Connected bool     `json:"connected"`
	Version   string   `json:"version,omitempty"`
	Platform  string   `json:"platform,omitempty"`
	Drivers   []string `json:"drivers,omitempty"`
	Error     string   `json:"error,omitempty"`
}

type gatewayStatus struct {
	Limit    int `json:"limit"`
	InFlight int `json:"in_flight"`
	Peak     int `json:"peak"`
}

type orchestrateStatus struct {
	Enabled bool `json:"enabled"`
}

func (s *Server) multyStatusHandler(w http.ResponseWriter, _ *http.Request) {
	out := multyStatus{}
	out.Runner = probeRunner()
	lim := llmcap.SharedLimiter()
	out.Gateway = gatewayStatus{
		Limit:    lim.Capacity(),
		InFlight: lim.InFlight(),
		Peak:     lim.Peak(),
	}
	out.Orchestrate = orchestrateStatus{Enabled: s.engine.EngineOrchestrator() != nil}
	writeJSON(w, 200, out)
}

func probeRunner() runnerStatus {
	sock := runnerclient.DefaultSocket()
	out := runnerStatus{Socket: sock}
	conn, err := net.DialTimeout("unix", sock, 300*time.Millisecond)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(700 * time.Millisecond))
	c := runnerclient.NewClient(conn)
	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	info, err := c.Info(ctx)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	out.Connected = true
	out.Version = info.Version
	out.Platform = info.Platform
	out.Drivers = info.Drivers
	return out
}

// multyResources lists resources visible through the runner (when connected).
func (s *Server) multyResources(w http.ResponseWriter, _ *http.Request) {
	sock := runnerclient.DefaultSocket()
	conn, err := net.DialTimeout("unix", sock, 300*time.Millisecond)
	if err != nil {
		writeErr(w, 503, "runner not connected: "+err.Error())
		return
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	c := runnerclient.NewClient(conn)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	resources, err := c.Resources(ctx)
	if err != nil {
		writeErr(w, 502, "runner error: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"resources": resources})
}

// multyOrchestrationStatus exposes the orchestrator's active assignments.
func (s *Server) multyOrchestrationStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, 200, map[string]any{
		"enabled": s.engine.EngineOrchestrator() != nil,
	})
}

// registerMultyRoutes wires the multy-specific read-only endpoints.
func (s *Server) registerMultyRoutes(mux *apiMux) {
	s.handle(mux, "GET /api/multy/status", perm.Authenticated, s.multyStatusHandler)
	s.handle(mux, "GET /api/multy/resources", perm.Authenticated, s.multyResources)
	s.handle(mux, "GET /api/multy/orchestration", perm.Authenticated, s.multyOrchestrationStatus)
}
