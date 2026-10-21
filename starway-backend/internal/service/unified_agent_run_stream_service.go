package service

import (
	"context" // 传递统一流式请求的取消信号。
	"errors"  // 区分不存在运行和数据库等其他错误。

	"github.com/wxw-wxw-wxw/starway/internal/model"      // 复用 AgentRun 模式常量。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 识别不存在的运行。
)

// AgentRunModeReader 定义统一 SSE 分流所需的运行模式查询能力。
type AgentRunModeReader interface {
	GetMode(
		ctx context.Context,
		userID string,
		requestID string,
	) (string, error)
}

// AgentRunStreamer 是 main/side 两种编排服务的共同流式能力。
type AgentRunStreamer interface {
	Stream(
		ctx context.Context,
		userID string,
		requestID string,
		emit func(AgentRunStreamEvent) error,
	) error
}

// UnifiedAgentRunStreamService 将同一 SSE 入口分流到 main 或 side 服务。
type UnifiedAgentRunStreamService struct {
	modeReader AgentRunModeReader

	mainService AgentRunStreamer

	sideService AgentRunStreamer
}

// NewUnifiedAgentRunStreamService 创建主线、旁路共用的流式服务。
func NewUnifiedAgentRunStreamService(
	modeReader AgentRunModeReader,
	mainService AgentRunStreamer,
	sideService AgentRunStreamer,
) *UnifiedAgentRunStreamService {
	return &UnifiedAgentRunStreamService{
		modeReader:  modeReader,
		mainService: mainService,
		sideService: sideService,
	}
}

// Stream 根据持久化模式选择对应的终态和上下文处理逻辑。
func (s *UnifiedAgentRunStreamService) Stream(
	ctx context.Context,
	userID string,
	requestID string,
	emit func(AgentRunStreamEvent) error,
) error {
	if s == nil || s.modeReader == nil {
		return ErrAgentRuntimeUnavailable
	}
	mode, err := s.modeReader.GetMode(ctx, userID, requestID)
	if errors.Is(err, repository.ErrAgentRunNotFound) {
		return repository.ErrAgentRunNotFound
	}
	if err != nil {
		return err
	}
	switch mode {
	case model.AgentRunModeMain:
		if s.mainService == nil {
			return ErrAgentRuntimeUnavailable
		}
		return s.mainService.Stream(ctx, userID, requestID, emit)
	case model.AgentRunModeSide:
		if s.sideService == nil {
			return ErrAgentRuntimeUnavailable
		}
		return s.sideService.Stream(ctx, userID, requestID, emit)
	default:
		return ErrAgentRunRuntimeContextInvalid
	}
}
