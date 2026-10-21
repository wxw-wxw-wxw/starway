package service

import (
	"time"

	"github.com/google/uuid"
	"github.com/wxw-wxw-wxw/starway/internal/agentruntime"
	"github.com/wxw-wxw-wxw/starway/internal/config"
)

const (
	DualPathAssemblyVersion = "dual-path-main-assembly-v1"
)

// DualPathAdmissionService combines an immutable opt-in allowlist with a fresh
// readiness snapshot. It does not own the Runtime client or alter legacy status.
type DualPathAdmissionService struct {
	enabled  bool
	allUsers bool
	users    map[uuid.UUID]struct{}
	health   *agentruntime.HealthTrackedClient
	now      func() time.Time
	maxAge   time.Duration
}

func NewDualPathAdmission(
	cfg config.DualPathConfig,
	health *agentruntime.HealthTrackedClient,
	healthCheckInterval time.Duration,
	healthCheckTimeout time.Duration,
) *DualPathAdmissionService {
	users := make(map[uuid.UUID]struct{}, len(cfg.TestUserIDs))
	for id := range cfg.TestUserIDs {
		users[id] = struct{}{}
	}
	maxAge := 2*healthCheckInterval + healthCheckTimeout
	if healthCheckInterval <= 0 || healthCheckTimeout <= 0 || maxAge <= 0 {
		maxAge = 2*30*time.Second + 5*time.Second
	}
	return &DualPathAdmissionService{
		enabled:  cfg.Enabled,
		allUsers: cfg.AllUsers,
		users:    users,
		health:   health,
		now:      time.Now,
		maxAge:   maxAge,
	}
}

// Enabled satisfies the existing admission seam. Invalid or stale readiness is closed.
func (a *DualPathAdmissionService) Enabled(userID string) bool {
	if a == nil || !a.enabled || a.health == nil {
		return false
	}
	id, err := uuid.Parse(userID)
	if err != nil || id.String() != userID {
		return false
	}
	if _, ok := a.users[id]; !ok && !a.allUsers {
		return false
	}
	snapshot, ok := a.health.DualPathReadiness(a.now(), a.maxAge)
	return ok && snapshot.AssemblyVersion == DualPathAssemblyVersion
}
