package router

import (
	"errors"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/wxw-wxw-wxw/starway/internal/handler"
	"github.com/wxw-wxw-wxw/starway/internal/middleware"
)

type AuthHandler interface {
	Register(
		c *gin.Context,
	)

	Login(
		c *gin.Context,
	)

	Refresh(
		c *gin.Context,
	)

	Logout(
		c *gin.Context,
	)

	LogoutAll(
		c *gin.Context,
	)

	ChangePassword(
		c *gin.Context,
	)
}

type UserHandler interface {
	Me(
		c *gin.Context,
	)
}

type CourseHandler interface {
	Create(
		c *gin.Context,
	)

	Get(
		c *gin.Context,
	)

	Update(
		c *gin.Context,
	)

	UpdateStatus(
		c *gin.Context,
	)

	ListPublished(
		c *gin.Context,
	)

	ListMine(
		c *gin.Context,
	)
}

// LessonHandler 定义课时路由需要的 HTTP 处理能力。
type LessonHandler interface {
	Create(
		c *gin.Context,
	)

	List(
		c *gin.Context,
	)
}

// LessonProgressHandler 定义课时进度路由需要的 HTTP 处理能力。
type LessonProgressHandler interface {
	Update(
		c *gin.Context,
	)

	Get(
		c *gin.Context,
	)
}

type AssignmentHandler interface {
	Create(c *gin.Context)

	Get(c *gin.Context)

	ListByCourse(c *gin.Context)

	Update(c *gin.Context)

	UpdateStatus(c *gin.Context)
}

type EnrollmentHandler interface {
	Enroll(
		c *gin.Context,
	)

	ListMine(
		c *gin.Context,
	)
}

// SubmissionHandler 定义学生提交作业路由需要的 HTTP 处理能力。
type SubmissionHandler interface {
	Submit(c *gin.Context)

	GetMine(c *gin.Context)

	ListByAssignment(c *gin.Context)

	ListAttempts(c *gin.Context)

	GetAttempt(c *gin.Context)

	GradeAttempt(c *gin.Context)

	PublishGrades(c *gin.Context)

	DownloadAttachment(c *gin.Context)
}

// AIImageHandler 定义 AI 图片上传、预览与删除路由需要的 HTTP 处理能力。
type AIImageHandler interface {
	Upload(c *gin.Context)

	Preview(c *gin.Context)

	Delete(c *gin.Context)
}

// ImageClarificationHandler 定义回答图片澄清路由需要的 HTTP 处理能力。
//
// 只有回答一个动作：澄清的读取走运行详情与 SSE 的澄清快照，不在这里开第二条
// 只读入口。
type ImageClarificationHandler interface {
	Answer(
		c *gin.Context,
	)
}

// ConversationHandler 定义 AI 会话路由需要的 HTTP 处理能力。
type ConversationHandler interface {
	Rename(c *gin.Context)

	Create(c *gin.Context)

	Get(c *gin.Context)

	List(c *gin.Context)

	Delete(c *gin.Context)

	Ask(c *gin.Context)

	ListMessages(c *gin.Context)

	GetRun(c *gin.Context)

	Retry(c *gin.Context)
}

// AgentRunStreamHandler 定义 AgentRun 流式路由需要的 HTTP 处理能力。
type AgentRunStreamHandler interface {
	Stream(c *gin.Context)
}

// ReviewSessionHandler 定义复习会话路由需要的 HTTP 处理能力。
//
// 复习资源的公开入口只挂在这里：启动、历史、详情、自评、取消、作答和运行重试。
// 复习 Conversation 是复习会话自己的类型隔离，不在普通会话路由上暴露，所以这里
// 一个会话路由都不注册。
type ReviewSessionHandler interface {
	Start(c *gin.Context)

	List(c *gin.Context)

	Get(c *gin.Context)

	SelfAssess(c *gin.Context)

	Cancel(c *gin.Context)

	SubmitAnswer(c *gin.Context)

	Retry(c *gin.Context)
}

// HealthHandler 定义存活和依赖健康路由需要的 HTTP 处理能力。
type HealthHandler interface {
	Health(c *gin.Context)
	Live(c *gin.Context)
}

// SideInteractionHandler 定义旁路线程和轮次路由需要的 HTTP 处理能力。
type SideInteractionHandler interface {
	CreateThread(c *gin.Context)

	CreateReviewThread(c *gin.Context)

	ListThreads(c *gin.Context)

	GetThread(c *gin.Context)

	DeleteThread(c *gin.Context)

	CreateInteraction(c *gin.Context)

	ListInteractions(c *gin.Context)

	GetInteraction(c *gin.Context)

	RetryInteraction(c *gin.Context)
}

// ConversationPinHandler 定义会话 Pin 路由需要的 HTTP 处理能力。
type ConversationPinHandler interface {
	Get(c *gin.Context)

	Set(c *gin.Context)

	Remove(c *gin.Context)
}

// LearningProfileHandler 定义用户学习画像路由需要的 HTTP 处理能力。
type LearningProfileHandler interface {
	Get(c *gin.Context)

	Patch(c *gin.Context)
}

// LearningEventHandler 定义用户学习事件查询和生命周期路由需要的 HTTP 处理能力。
type LearningEventHandler interface {
	List(c *gin.Context)

	Resolve(c *gin.Context)

	Restore(c *gin.Context)

	Dispute(c *gin.Context)

	Delete(c *gin.Context)
}

// ReviewPlanHandler 定义复习计划自评、查询和生命周期路由需要的 HTTP 处理能力。
type ReviewPlanHandler interface {
	DecideReview(c *gin.Context)

	List(c *gin.Context)

	ListDue(c *gin.Context)

	Get(c *gin.Context)

	Pause(c *gin.Context)

	Resume(c *gin.Context)

	Snooze(c *gin.Context)

	Delete(c *gin.Context)
}

// New 创建并配置 Starway 的 HTTP Router。
func New(
	appLogger *zap.Logger,
	authHandler AuthHandler,
	userHandler UserHandler,
	courseHandler CourseHandler,
	enrollmentHandler EnrollmentHandler,
	lessonHandler LessonHandler,
	lessonProgressHandler LessonProgressHandler,
	assignmentHandler AssignmentHandler,
	conversationHandler ConversationHandler,
	tokenManager middleware.TokenParser,
	submissionHandlers ...SubmissionHandler,
) *gin.Engine {
	return newRouter(
		appLogger,
		authHandler,
		userHandler,
		courseHandler,
		enrollmentHandler,
		lessonHandler,
		lessonProgressHandler,
		assignmentHandler,
		conversationHandler,
		nil,
		nil,
		nil,
		middleware.Auth(
			tokenManager,
		),
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		submissionHandlers...,
	)
}

// NewWithAgentRunStream 创建包含 AgentRun SSE 路由的 Router。
func NewWithAgentRunStream(
	appLogger *zap.Logger,
	authHandler AuthHandler,
	userHandler UserHandler,
	courseHandler CourseHandler,
	enrollmentHandler EnrollmentHandler,
	lessonHandler LessonHandler,
	lessonProgressHandler LessonProgressHandler,
	assignmentHandler AssignmentHandler,
	conversationHandler ConversationHandler,
	agentRunStreamHandler AgentRunStreamHandler,
	tokenManager middleware.TokenParser,
	submissionHandlers ...SubmissionHandler,
) *gin.Engine {
	return newRouter(
		appLogger,
		authHandler,
		userHandler,
		courseHandler,
		enrollmentHandler,
		lessonHandler,
		lessonProgressHandler,
		assignmentHandler,
		conversationHandler,
		agentRunStreamHandler,
		nil,
		nil,
		middleware.Auth(
			tokenManager,
		),
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		submissionHandlers...,
	)
}

// NewWithAgentRunStreamAndSide 创建同时包含主线 SSE 和旁路资源路由的 Router。
func NewWithAgentRunStreamAndSide(
	appLogger *zap.Logger,
	authHandler AuthHandler,
	userHandler UserHandler,
	courseHandler CourseHandler,
	enrollmentHandler EnrollmentHandler,
	lessonHandler LessonHandler,
	lessonProgressHandler LessonProgressHandler,
	assignmentHandler AssignmentHandler,
	conversationHandler ConversationHandler,
	agentRunStreamHandler AgentRunStreamHandler,
	sideInteractionHandler SideInteractionHandler,
	tokenManager middleware.TokenParser,
	submissionHandlers ...SubmissionHandler,
) *gin.Engine {
	return newRouter(
		appLogger,
		authHandler,
		userHandler,
		courseHandler,
		enrollmentHandler,
		lessonHandler,
		lessonProgressHandler,
		assignmentHandler,
		conversationHandler,
		agentRunStreamHandler,
		sideInteractionHandler,
		nil,
		middleware.Auth(
			tokenManager,
		),
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		submissionHandlers...,
	)
}

// NewWithAgentRunStreamAndSideAndHealth 创建包含 AI、旁路和独立健康路由的 Router。
func NewWithAgentRunStreamAndSideAndHealth(
	appLogger *zap.Logger,
	authHandler AuthHandler,
	userHandler UserHandler,
	courseHandler CourseHandler,
	enrollmentHandler EnrollmentHandler,
	lessonHandler LessonHandler,
	lessonProgressHandler LessonProgressHandler,
	assignmentHandler AssignmentHandler,
	conversationHandler ConversationHandler,
	agentRunStreamHandler AgentRunStreamHandler,
	sideInteractionHandler SideInteractionHandler,
	healthHandler HealthHandler,
	tokenManager middleware.TokenParser,
	submissionHandlers ...SubmissionHandler,
) *gin.Engine {
	return newRouter(
		appLogger,
		authHandler,
		userHandler,
		courseHandler,
		enrollmentHandler,
		lessonHandler,
		lessonProgressHandler,
		assignmentHandler,
		conversationHandler,
		agentRunStreamHandler,
		sideInteractionHandler,
		healthHandler,
		middleware.Auth(
			tokenManager,
		),
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		submissionHandlers...,
	)
}

// NewWithAgentRunStreamAndSideAndHealthAndMemory 创建包含 G7 Pin 和画像路由的 Router。
func NewWithAgentRunStreamAndSideAndHealthAndMemory(
	appLogger *zap.Logger,
	authHandler AuthHandler,
	userHandler UserHandler,
	courseHandler CourseHandler,
	enrollmentHandler EnrollmentHandler,
	lessonHandler LessonHandler,
	lessonProgressHandler LessonProgressHandler,
	assignmentHandler AssignmentHandler,
	conversationHandler ConversationHandler,
	agentRunStreamHandler AgentRunStreamHandler,
	sideInteractionHandler SideInteractionHandler,
	healthHandler HealthHandler,
	conversationPinHandler ConversationPinHandler,
	learningProfileHandler LearningProfileHandler,
	learningEventHandler LearningEventHandler,
	tokenManager middleware.TokenParser,
	submissionHandlers ...SubmissionHandler,
) *gin.Engine {
	return newRouter(
		appLogger,
		authHandler,
		userHandler,
		courseHandler,
		enrollmentHandler,
		lessonHandler,
		lessonProgressHandler,
		assignmentHandler,
		conversationHandler,
		agentRunStreamHandler,
		sideInteractionHandler,
		healthHandler,
		middleware.Auth(
			tokenManager,
		),
		conversationPinHandler,
		learningProfileHandler,
		learningEventHandler,
		nil,
		nil,
		nil,
		nil,
		nil,
		submissionHandlers...,
	)
}

// NewWithAgentRunStreamAndSideAndHealthAndMemoryAndReviewPlan 创建包含 G7.1 复习计划路由的 Router。
func NewWithAgentRunStreamAndSideAndHealthAndMemoryAndReviewPlan(
	appLogger *zap.Logger,
	authHandler AuthHandler,
	userHandler UserHandler,
	courseHandler CourseHandler,
	enrollmentHandler EnrollmentHandler,
	lessonHandler LessonHandler,
	lessonProgressHandler LessonProgressHandler,
	assignmentHandler AssignmentHandler,
	conversationHandler ConversationHandler,
	agentRunStreamHandler AgentRunStreamHandler,
	sideInteractionHandler SideInteractionHandler,
	healthHandler HealthHandler,
	conversationPinHandler ConversationPinHandler,
	learningProfileHandler LearningProfileHandler,
	learningEventHandler LearningEventHandler,
	reviewPlanHandler ReviewPlanHandler,
	tokenManager middleware.TokenParser,
	submissionHandlers ...SubmissionHandler,
) *gin.Engine {
	return newRouter(
		appLogger,
		authHandler,
		userHandler,
		courseHandler,
		enrollmentHandler,
		lessonHandler,
		lessonProgressHandler,
		assignmentHandler,
		conversationHandler,
		agentRunStreamHandler,
		sideInteractionHandler,
		healthHandler,
		middleware.Auth(
			tokenManager,
		),
		conversationPinHandler,
		learningProfileHandler,
		learningEventHandler,
		reviewPlanHandler,
		nil,
		nil,
		nil,
		nil,
		submissionHandlers...,
	)
}

// NewWithAgentRunStreamAndSideAndHealthAndMemoryAndReviewPlanAndReviewSession
// 创建包含 G7.1 复习会话与复习流式入口的 Router。
//
// reviewAgentStreamHandler 是复习运行在统一流式地址上的分流处理器：它读运行
// 模式，复习模式走复习编排，其余模式原样交给通用处理器。为空时统一地址仍由
// 上面的 agentRunStreamHandler 提供，只是复习运行拿不到白名单载荷。
func NewWithAgentRunStreamAndSideAndHealthAndMemoryAndReviewPlanAndReviewSession(
	appLogger *zap.Logger,
	authHandler AuthHandler,
	userHandler UserHandler,
	courseHandler CourseHandler,
	enrollmentHandler EnrollmentHandler,
	lessonHandler LessonHandler,
	lessonProgressHandler LessonProgressHandler,
	assignmentHandler AssignmentHandler,
	conversationHandler ConversationHandler,
	agentRunStreamHandler AgentRunStreamHandler,
	sideInteractionHandler SideInteractionHandler,
	healthHandler HealthHandler,
	conversationPinHandler ConversationPinHandler,
	learningProfileHandler LearningProfileHandler,
	learningEventHandler LearningEventHandler,
	reviewPlanHandler ReviewPlanHandler,
	reviewAgentStreamHandler AgentRunStreamHandler,
	reviewSessionHandler ReviewSessionHandler,
	tokenManager middleware.TokenParser,
	submissionHandlers ...SubmissionHandler,
) *gin.Engine {
	return newRouter(
		appLogger,
		authHandler,
		userHandler,
		courseHandler,
		enrollmentHandler,
		lessonHandler,
		lessonProgressHandler,
		assignmentHandler,
		conversationHandler,
		agentRunStreamHandler,
		sideInteractionHandler,
		healthHandler,
		middleware.Auth(
			tokenManager,
		),
		conversationPinHandler,
		learningProfileHandler,
		learningEventHandler,
		reviewPlanHandler,
		reviewAgentStreamHandler,
		reviewSessionHandler,
		nil,
		nil,
		submissionHandlers...,
	)
}

// NewWithSessionAuth 创建生产 Router：所有受保护路由统一使用数据库会话认证。
//
// 与上面那批历史构造入口的区别只有认证方式，路由注册完全共用 newRouter：
//
//   - 受保护路由挂 middleware.SessionAuth：令牌只用来定位会话，放行与否由数据库里的
//     会话与用户状态决定；数据库不可用时返回 503，绝不退回"验签通过就放行"。
//   - 旧版不带会话编号的访问令牌在切换后一律 401，用户需要重新登录一次。
//   - register、login、refresh 是公开路由，不挂受保护中间件。
//
// sessionLookup 与 tokenManager 缺一不可：两者为空都说明装配漏了东西，直接返回错误
// 拒绝构造，而不是等到第一个请求到来时才在中间件里崩溃。返回错误而不是 panic，
// 是为了让启动流程按既有方式记录日志并退出。aiImageHandler 与 imageClarificationHandler
// 同样失败关闭：两者都是受保护路由上的写入口，装配漏了就不该启动出半个能力——
// 回答澄清缺装配时静默 404 会让"澄清闭环"在线上凭空少一环。
//
// 生产入口必须由 main.go 调用；历史构造入口只为旧测试保留。
func NewWithSessionAuth(
	appLogger *zap.Logger,
	authHandler AuthHandler,
	userHandler UserHandler,
	courseHandler CourseHandler,
	enrollmentHandler EnrollmentHandler,
	lessonHandler LessonHandler,
	lessonProgressHandler LessonProgressHandler,
	assignmentHandler AssignmentHandler,
	conversationHandler ConversationHandler,
	agentRunStreamHandler AgentRunStreamHandler,
	sideInteractionHandler SideInteractionHandler,
	healthHandler HealthHandler,
	conversationPinHandler ConversationPinHandler,
	learningProfileHandler LearningProfileHandler,
	learningEventHandler LearningEventHandler,
	reviewPlanHandler ReviewPlanHandler,
	reviewAgentStreamHandler AgentRunStreamHandler,
	reviewSessionHandler ReviewSessionHandler,
	aiImageHandler AIImageHandler,
	imageClarificationHandler ImageClarificationHandler,
	tokenManager middleware.TokenParser,
	sessionLookup middleware.SessionLookup,
	submissionHandlers ...SubmissionHandler,
) (*gin.Engine, error) {

	if tokenManager == nil {

		return nil, errors.New(
			"session auth router requires a token parser",
		)
	}

	if sessionLookup == nil {

		return nil, errors.New(
			"session auth router requires a session lookup",
		)
	}

	if aiImageHandler == nil {

		return nil, errors.New(
			"session auth router requires an ai image handler",
		)
	}

	if imageClarificationHandler == nil {

		return nil, errors.New(
			"session auth router requires an image clarification handler",
		)
	}

	return newRouter(
		appLogger,
		authHandler,
		userHandler,
		courseHandler,
		enrollmentHandler,
		lessonHandler,
		lessonProgressHandler,
		assignmentHandler,
		conversationHandler,
		agentRunStreamHandler,
		sideInteractionHandler,
		healthHandler,
		middleware.SessionAuth(
			tokenManager,
			sessionLookup,
		),
		conversationPinHandler,
		learningProfileHandler,
		learningEventHandler,
		reviewPlanHandler,
		reviewAgentStreamHandler,
		reviewSessionHandler,
		aiImageHandler,
		imageClarificationHandler,
		submissionHandlers...,
	), nil
}

func newRouter(
	appLogger *zap.Logger,
	authHandler AuthHandler,
	userHandler UserHandler,
	courseHandler CourseHandler,
	enrollmentHandler EnrollmentHandler,
	lessonHandler LessonHandler,
	lessonProgressHandler LessonProgressHandler,
	assignmentHandler AssignmentHandler,
	conversationHandler ConversationHandler,
	agentRunStreamHandler AgentRunStreamHandler,
	sideInteractionHandler SideInteractionHandler,
	healthHandler HealthHandler,

	// protectedAuth 是挂在 /api/v1 下所有受保护路由上的认证中间件。
	//
	// 本函数不决定用哪一套认证：调用方显式传入。旧构造入口传 middleware.Auth，
	// 生产入口 NewWithSessionAuth 传 middleware.SessionAuth，这样这里既没有隐式
	// 回退分支，也不必复制整套路由注册。
	protectedAuth gin.HandlerFunc,

	conversationPinHandler ConversationPinHandler,
	learningProfileHandler LearningProfileHandler,
	learningEventHandler LearningEventHandler,
	reviewPlanHandler ReviewPlanHandler,
	reviewAgentStreamHandler AgentRunStreamHandler,
	reviewSessionHandler ReviewSessionHandler,

	// aiImageHandler 为空时不注册图片路由：只有生产入口会传它，历史构造入口
	// 一律传 nil，这样旧测试的期望路由表原样保留。
	aiImageHandler AIImageHandler,

	// imageClarificationHandler 与 aiImageHandler 同理：为空时不注册回答澄清的
	// 路由，历史构造入口的路由表里不会凭空多出一条路径。
	imageClarificationHandler ImageClarificationHandler,

	submissionHandlers ...SubmissionHandler,
) *gin.Engine {

	engine := gin.New()

	engine.Use(
		middleware.RequestID(),
		middleware.RequestLogger(appLogger),
	)

	healthRoute := handler.Health
	liveRoute := handler.Live
	if healthHandler != nil {
		healthRoute = healthHandler.Health
		liveRoute = healthHandler.Live
	}
	engine.GET("/live", liveRoute)
	engine.GET("/health", healthRoute)

	apiV1 := engine.Group(
		"/api/v1",
	)

	authRoutes := apiV1.Group(
		"/auth",
	)

	authRoutes.POST(
		"/register",
		authHandler.Register,
	)

	authRoutes.POST(
		"/login",
		authHandler.Login,
	)

	// 刷新是公开路由（没有访问令牌也能调用），但不挂受保护中间件：
	// 它凭刷新 Cookie 与 CSRF 校验值自证身份，由处理器自己校验来源与 CSRF。
	authRoutes.POST(
		"/refresh",
		authHandler.Refresh,
	)

	protectedRoutes := apiV1.Group(
		"",
	)

	protectedRoutes.Use(
		protectedAuth,
	)

	protectedRoutes.GET(
		"/me",
		userHandler.Me,
	)

	// 三条认证状态变更路由也走严格会话认证：访问令牌里的会话编号必须仍然在数据库里
	// 有效，因此退出成功之后，同一枚旧令牌的下一次请求会在中间件处立刻被拒。
	protectedRoutes.POST(
		"/auth/logout",
		authHandler.Logout,
	)

	protectedRoutes.POST(
		"/auth/logout-all",
		authHandler.LogoutAll,
	)

	protectedRoutes.POST(
		"/me/password",
		authHandler.ChangePassword,
	)

	if conversationPinHandler != nil {
		protectedRoutes.GET(
			"/conversations/:conversation_id/pin",
			conversationPinHandler.Get,
		)

		protectedRoutes.PUT(
			"/conversations/:conversation_id/pin",
			conversationPinHandler.Set,
		)

		protectedRoutes.DELETE(
			"/conversations/:conversation_id/pin",
			conversationPinHandler.Remove,
		)
	}

	if learningProfileHandler != nil {
		protectedRoutes.GET(
			"/me/learning-profile",
			learningProfileHandler.Get,
		)

		protectedRoutes.PATCH(
			"/me/learning-profile",
			learningProfileHandler.Patch,
		)
	}

	if learningEventHandler != nil {
		protectedRoutes.GET(
			"/me/learning-events",
			learningEventHandler.List,
		)

		protectedRoutes.POST(
			"/me/learning-events/:event_id/resolve",
			learningEventHandler.Resolve,
		)

		protectedRoutes.POST(
			"/me/learning-events/:event_id/restore",
			learningEventHandler.Restore,
		)

		protectedRoutes.POST(
			"/me/learning-events/:event_id/dispute",
			learningEventHandler.Dispute,
		)

		protectedRoutes.DELETE(
			"/me/learning-events/:event_id",
			learningEventHandler.Delete,
		)
	}

	if reviewPlanHandler != nil {
		protectedRoutes.POST(
			"/me/learning-events/:event_id/review-decision",
			reviewPlanHandler.DecideReview,
		)

		protectedRoutes.GET(
			"/me/reviews/due",
			reviewPlanHandler.ListDue,
		)

		protectedRoutes.GET(
			"/me/review-plans",
			reviewPlanHandler.List,
		)

		protectedRoutes.GET(
			"/me/review-plans/:plan_id",
			reviewPlanHandler.Get,
		)

		protectedRoutes.POST(
			"/me/review-plans/:plan_id/pause",
			reviewPlanHandler.Pause,
		)

		protectedRoutes.POST(
			"/me/review-plans/:plan_id/resume",
			reviewPlanHandler.Resume,
		)

		protectedRoutes.POST(
			"/me/review-plans/:plan_id/snooze",
			reviewPlanHandler.Snooze,
		)

		protectedRoutes.DELETE(
			"/me/review-plans/:plan_id",
			reviewPlanHandler.Delete,
		)
	}

	if reviewSessionHandler != nil {
		// 复习会话的公开用例：启动只创建状态和运行，作答与重试也返回"下一步
		// 动作"，模型结果一律通过统一 AgentRun 流式地址消费。
		protectedRoutes.POST(
			"/me/review-plans/:plan_id/sessions",
			reviewSessionHandler.Start,
		)

		protectedRoutes.GET(
			"/me/review-plans/:plan_id/sessions",
			reviewSessionHandler.List,
		)

		protectedRoutes.GET(
			"/me/review-sessions/:session_id",
			reviewSessionHandler.Get,
		)

		protectedRoutes.POST(
			"/me/review-sessions/:session_id/self-assessment",
			reviewSessionHandler.SelfAssess,
		)

		protectedRoutes.POST(
			"/me/review-sessions/:session_id/cancel",
			reviewSessionHandler.Cancel,
		)

		protectedRoutes.POST(
			"/me/review-items/:item_id/answer",
			reviewSessionHandler.SubmitAnswer,
		)

		protectedRoutes.POST(
			"/agent-runs/:request_id/review-retries",
			reviewSessionHandler.Retry,
		)
	}

	protectedRoutes.POST(
		"/conversations",
		conversationHandler.Create,
	)

	protectedRoutes.GET(
		"/conversations",
		conversationHandler.List,
	)

	protectedRoutes.GET(
		"/conversations/:conversation_id",
		conversationHandler.Get,
	)

	protectedRoutes.DELETE(
		"/conversations/:conversation_id",
		conversationHandler.Delete,
	)

	protectedRoutes.PATCH(
		"/conversations/:conversation_id",
		conversationHandler.Rename,
	)

	protectedRoutes.POST(
		"/conversations/:conversation_id/messages",
		conversationHandler.Ask,
	)

	protectedRoutes.GET(
		"/conversations/:conversation_id/messages",
		conversationHandler.ListMessages,
	)

	protectedRoutes.GET(
		"/agent-runs/:request_id",
		conversationHandler.GetRun,
	)

	protectedRoutes.POST(
		"/agent-runs/:request_id/retries",
		conversationHandler.Retry,
	)

	if sideInteractionHandler != nil {
		protectedRoutes.POST(
			"/conversations/:conversation_id/side-threads",
			sideInteractionHandler.CreateThread,
		)

		protectedRoutes.GET(
			"/conversations/:conversation_id/side-threads",
			sideInteractionHandler.ListThreads,
		)

		protectedRoutes.GET(
			"/side-threads/:side_thread_id",
			sideInteractionHandler.GetThread,
		)

		protectedRoutes.DELETE(
			"/side-threads/:side_thread_id",
			sideInteractionHandler.DeleteThread,
		)

		// 复习的旁路追问是受控入口：普通入口只认 main 会话，复习会话必须带上
		// 复习会话与题目编号，由服务端校验所有权、终态与题目归属。
		protectedRoutes.POST(
			"/me/review-sessions/:session_id/items/:item_id/side-threads",
			sideInteractionHandler.CreateReviewThread,
		)

		protectedRoutes.POST(
			"/side-threads/:side_thread_id/interactions",
			sideInteractionHandler.CreateInteraction,
		)

		protectedRoutes.GET(
			"/side-threads/:side_thread_id/interactions",
			sideInteractionHandler.ListInteractions,
		)

		protectedRoutes.GET(
			"/side-interactions/:interaction_id",
			sideInteractionHandler.GetInteraction,
		)

		protectedRoutes.POST(
			"/agent-runs/:request_id/side-retries",
			sideInteractionHandler.RetryInteraction,
		)
	}

	// 统一流式地址只有一条：复习分流处理器自己按运行模式决定走复习编排还是
	// 交给通用处理器，所以它在场时优先挂它，而不是同时挂两个同路径处理器。
	streamHandler := agentRunStreamHandler
	if reviewAgentStreamHandler != nil {
		streamHandler = reviewAgentStreamHandler
	}
	if streamHandler != nil {
		protectedRoutes.POST(
			"/agent-runs/:request_id/stream",
			streamHandler.Stream,
		)
	}

	protectedRoutes.GET(
		"/courses/mine",
		courseHandler.ListMine,
	)

	protectedRoutes.GET(
		"/courses",
		courseHandler.ListPublished,
	)

	protectedRoutes.GET(
		"/enrollments/mine",
		enrollmentHandler.ListMine,
	)

	protectedRoutes.POST(
		"/courses",
		courseHandler.Create,
	)

	protectedRoutes.POST(
		"/courses/:course_id/assignments",
		assignmentHandler.Create,
	)

	protectedRoutes.GET(
		"/courses/:course_id/assignments",
		assignmentHandler.ListByCourse,
	)

	protectedRoutes.GET(
		"/assignments/:assignment_id",
		assignmentHandler.Get,
	)

	protectedRoutes.PATCH(
		"/assignments/:assignment_id",
		assignmentHandler.Update,
	)

	protectedRoutes.PATCH(
		"/assignments/:assignment_id/status",
		assignmentHandler.UpdateStatus,
	)

	if len(submissionHandlers) > 0 && submissionHandlers[0] != nil {
		protectedRoutes.POST(
			"/assignments/:assignment_id/submissions",
			submissionHandlers[0].Submit,
		)

		protectedRoutes.GET(
			"/submission-attachments/:attachment_id/download",
			submissionHandlers[0].DownloadAttachment,
		)

		protectedRoutes.GET(
			"/assignments/:assignment_id/submissions/mine",
			submissionHandlers[0].GetMine,
		)

		protectedRoutes.GET(
			"/assignments/:assignment_id/submissions",
			submissionHandlers[0].ListByAssignment,
		)

		protectedRoutes.GET(
			"/submissions/:submission_id/attempts",
			submissionHandlers[0].ListAttempts,
		)

		protectedRoutes.GET(
			"/submission-attempts/:attempt_id",
			submissionHandlers[0].GetAttempt,
		)

		protectedRoutes.PUT(
			"/submission-attempts/:attempt_id/grade",
			submissionHandlers[0].GradeAttempt,
		)

		protectedRoutes.POST(
			"/assignments/:assignment_id/grades/publish",
			submissionHandlers[0].PublishGrades,
		)
	}

	// AI 图片只有这三条受保护路由：上传由 POST 承载多部分正文，预览签发短时
	// 访问地址，删除走软删并支持重放。历史构造入口不传处理器，因此不注册。
	if aiImageHandler != nil {
		protectedRoutes.POST(
			"/ai-images",
			aiImageHandler.Upload,
		)

		protectedRoutes.GET(
			"/ai-images/:image_id/preview",
			aiImageHandler.Preview,
		)

		protectedRoutes.DELETE(
			"/ai-images/:image_id",
			aiImageHandler.Delete,
		)
	}

	// 回答图片澄清只有这一条受保护路由：编号来自路径，回答来自请求体，用户归属
	// 由处理器从认证上下文取，路由层不做任何业务判断。历史构造入口不传处理器，
	// 因此不注册。
	if imageClarificationHandler != nil {
		protectedRoutes.POST(
			"/image-clarifications/:clarification_id/answers",
			imageClarificationHandler.Answer,
		)
	}

	protectedRoutes.POST(
		"/courses/:course_id/enrollments",
		enrollmentHandler.Enroll,
	)

	protectedRoutes.POST(
		"/courses/:course_id/lessons",
		lessonHandler.Create,
	)

	protectedRoutes.GET(
		"/courses/:course_id/lessons",
		lessonHandler.List,
	)

	protectedRoutes.PUT(
		"/lessons/:lesson_id/progress",
		lessonProgressHandler.Update,
	)

	protectedRoutes.GET(
		"/lessons/:lesson_id/progress",
		lessonProgressHandler.Get,
	)

	protectedRoutes.PATCH(
		"/courses/:course_id",
		courseHandler.Update,
	)

	protectedRoutes.PATCH(
		"/courses/:course_id/status",
		courseHandler.UpdateStatus,
	)

	protectedRoutes.GET(
		"/courses/:course_id",
		courseHandler.Get,
	)

	return engine
}

// InternalImageAccessHandler 定义内部图片访问端点需要的 HTTP 处理能力。
//
// 该端点只供服务端组件（Python 运行时）用共享凭据调用，不挂任何用户认证：
// 它不读取登录上下文，全部归属判断都在处理器与服务内部完成。
type InternalImageAccessHandler interface {
	CheckAccess(
		c *gin.Context,
	)
}

// RegisterInternalImageAccess 独立注册内部图片访问端点。
//
// 与既有构造入口分开：调用方显式传入处理器与共享凭据，历史入口的期望路由
// 表原样保留。处理器为空时不注册任何路由；凭据为空时中间件对一切请求返回
// 401（失败关闭）。该函数只追加 /internal 下的路径，不改动受保护路由。
func RegisterInternalImageAccess(
	engine *gin.Engine,
	handler InternalImageAccessHandler,
	sharedSecret string,
) {
	if engine == nil || handler == nil {
		return
	}

	internal := engine.Group(
		"/internal",
		middleware.InternalCredential(sharedSecret),
	)

	internal.POST(
		"/v1/agent-run-image-access",
		handler.CheckAccess,
	)
}
