package handler

import (
	"net/http" // 返回健康检查使用的 HTTP 状态码。

	"github.com/gin-gonic/gin" // 输出结构化健康状态响应。
)

type dependencyHealthResponse struct {
	Database string `json:"database"`

	ObjectStorage string `json:"object_storage"`

	AgentRuntime string `json:"agent_runtime"`

	Redis string `json:"redis"`
}

type healthResponse struct {
	Status string `json:"status"`

	Dependencies dependencyHealthResponse `json:"dependencies"`
}

// HealthDependencyStatus 提供必需依赖的最近健康状态。
type HealthDependencyStatus interface {
	Status() string
}

// DependencyAvailability 提供可选依赖最近一次检查到的可用状态。
type DependencyAvailability interface {
	Available() bool
}

// AgentRuntimeHealth 提供 Python Runtime 最近一次健康状态。
type AgentRuntimeHealth interface {
	Status() string
}

// RedisHealthStatus 提供可选 Redis 依赖最近一次健康状态。
type RedisHealthStatus interface {
	Status() string
}

// HealthHandler 负责独立处理进程存活和依赖就绪状态。
type HealthHandler struct {
	database      HealthDependencyStatus
	objectStorage DependencyAvailability
	agentRuntime  AgentRuntimeHealth
	redis         RedisHealthStatus
}

// NewHealthHandler 创建综合健康检查处理器。
func NewHealthHandler(
	database HealthDependencyStatus,
	objectStorage DependencyAvailability,
	agentRuntime AgentRuntimeHealth,
	redisHealth ...RedisHealthStatus,
) *HealthHandler {
	handler := &HealthHandler{
		database:      database,
		objectStorage: objectStorage,
		agentRuntime:  agentRuntime,
	}
	if len(redisHealth) > 0 {
		handler.redis = redisHealth[0]
	}
	return handler
}

// Live 返回 Go 进程存活状态，不探测外部依赖。
func Live(c *gin.Context) {
	c.JSON(
		http.StatusOK,
		gin.H{"status": "ok"},
	)
}

// Live 返回 Go 进程存活状态，不探测外部依赖。
func (h *HealthHandler) Live(c *gin.Context) {
	Live(c)
}

// Health 返回 Go 数据库和可选依赖的综合就绪状态。
func (h *HealthHandler) Health(c *gin.Context) {
	databaseStatus := "unavailable"
	if h != nil && h.database != nil {
		databaseStatus = h.database.Status()
	}

	objectStorageStatus := "unavailable"
	if h != nil && h.objectStorage != nil && h.objectStorage.Available() {
		objectStorageStatus = "available"
	}

	agentRuntimeStatus := "disabled"
	if h != nil && h.agentRuntime != nil {
		agentRuntimeStatus = h.agentRuntime.Status()
	}
	redisStatus := "disabled"
	if h != nil && h.redis != nil {
		redisStatus = h.redis.Status()
	}

	statusValue := "ok"
	statusCode := http.StatusOK
	if databaseStatus != "available" {
		statusValue = "unavailable"
		statusCode = http.StatusServiceUnavailable
	} else if objectStorageStatus != "available" ||
		agentRuntimeStatus != "available" ||
		(redisStatus != "available" && redisStatus != "disabled") {
		statusValue = "degraded"
	}

	c.JSON(
		statusCode,
		healthResponse{
			Status: statusValue,
			Dependencies: dependencyHealthResponse{
				Database:      databaseStatus,
				ObjectStorage: objectStorageStatus,
				AgentRuntime:  agentRuntimeStatus,
				Redis:         redisStatus,
			},
		},
	)
}

// Health 处理没有配置可选依赖状态读取器时的基础健康检查。
func Health(c *gin.Context) {
	writeHealthResponse(c, true)
}

func writeHealthResponse(
	c *gin.Context,
	objectStorageAvailable bool,
	agentRuntimeStatus ...string,
) {
	status := "ok"
	objectStorage := "available"
	if !objectStorageAvailable {
		status = "degraded"
		objectStorage = "unavailable"
	}
	runtimeStatus := "available"
	if len(agentRuntimeStatus) > 0 && agentRuntimeStatus[0] != "" {
		runtimeStatus = agentRuntimeStatus[0]
	}
	if runtimeStatus != "available" {
		status = "degraded"
	}

	c.JSON(
		http.StatusOK,
		healthResponse{
			Status: status,
			Dependencies: dependencyHealthResponse{
				Database:      "available",
				ObjectStorage: objectStorage,
				AgentRuntime:  runtimeStatus,
				Redis:         "disabled",
			},
		},
	)
}
