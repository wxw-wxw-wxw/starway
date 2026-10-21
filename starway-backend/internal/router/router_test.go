package router

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"          // 指定观察日志器的级别。
	"go.uber.org/zap/zaptest/observer" // 证明图片路由经过请求日志中间件。

	"github.com/wxw-wxw-wxw/starway/internal/middleware"
	"github.com/wxw-wxw-wxw/starway/internal/model"
	"github.com/wxw-wxw-wxw/starway/internal/repository"
	"github.com/wxw-wxw-wxw/starway/internal/token"
)

type fakeTokenParser struct {
	claims *token.Claims
	err    error
}

type fakeAuthHandler struct {
	refreshCalled bool

	logoutCalled bool

	logoutAllCalled bool

	changePasswordCalled bool
}

type fakeUserHandler struct {
	meCalled bool
}

type fakeCourseHandler struct {
	createCalled        bool
	getCalled           bool
	updateStatusCalled  bool
	listPublishedCalled bool
	listMineCalled      bool
	updateCalled        bool

	receivedUserID   string
	receivedCourseID string
}

type fakeEnrollmentHandler struct {
	enrollCalled   bool
	listMineCalled bool

	receivedUserID   string
	receivedCourseID string
}

type fakeLessonHandler struct {
	createCalled bool
	listCalled   bool

	receivedUserID   string
	receivedCourseID string
}

type fakeLessonProgressHandler struct {
	updateCalled bool
	getCalled    bool

	receivedUserID   string
	receivedLessonID string
}

type fakeAssignmentHandler struct {
	createCalled         bool
	getCalled            bool
	listByCourseCalled   bool
	updateCalled         bool
	statusUpdateCalled   bool
	receivedUserID       string
	receivedCourseID     string
	receivedAssignmentID string

	receivedLimitQuery  string
	receivedOffsetQuery string
}

type fakeSubmissionHandler struct {
	submitCalled bool

	getMineCalled bool

	listByAssignmentCalled bool

	listAttemptsCalled bool

	getAttemptCalled bool

	gradeAttemptCalled bool

	publishGradesCalled bool

	downloadAttachmentCalled bool

	receivedUserID string

	receivedAssignmentID string

	receivedSubmissionID string

	receivedAttemptID string

	receivedAttachmentID string
}

type fakeAIImageHandler struct {
	// called 记录被调用的方法名，用来区分三条路由是否各自接到了正确的处理函数。
	called string

	receivedUserID string

	receivedImageID string
}

func (f *fakeAIImageHandler) capture(c *gin.Context, method string) {
	f.called = method
	f.receivedUserID = c.GetString("user_id")
	f.receivedImageID = c.Param("image_id")
}

func (f *fakeAIImageHandler) Upload(c *gin.Context) {
	f.capture(c, "upload")
	c.Status(http.StatusCreated)
}

func (f *fakeAIImageHandler) Preview(c *gin.Context) {
	f.capture(c, "preview")
	c.Status(http.StatusOK)
}

func (f *fakeAIImageHandler) Delete(c *gin.Context) {
	f.capture(c, "delete")
	c.Status(http.StatusAccepted)
}

type fakeConversationHandler struct {
	called string

	receivedUserID string

	receivedConversationID string

	receivedRequestID string

	receivedLimitQuery string

	receivedOffsetQuery string
}

type fakeAgentRunStreamHandler struct {
	called bool

	receivedUserID string

	receivedRequestID string
}

type fakeHealthHandler struct {
	healthCalled bool
	liveCalled   bool
}

type fakeConversationPinHandler struct {
	called         string
	conversationID string
}

func (f *fakeConversationPinHandler) Get(c *gin.Context) {
	f.capture(c, "get")
	c.Status(http.StatusOK)
}

func (f *fakeConversationPinHandler) Set(c *gin.Context) {
	f.capture(c, "set")
	c.Status(http.StatusCreated)
}

func (f *fakeConversationPinHandler) Remove(c *gin.Context) {
	f.capture(c, "remove")
	c.Status(http.StatusNoContent)
}

func (f *fakeConversationPinHandler) capture(
	c *gin.Context,
	operation string,
) {
	f.called = operation
	f.conversationID = c.Param("conversation_id")
}

type fakeLearningProfileHandler struct {
	called string
}

func (f *fakeLearningProfileHandler) Get(c *gin.Context) {
	f.called = "get"
	c.Status(http.StatusOK)
}

func (f *fakeLearningProfileHandler) Patch(c *gin.Context) {
	f.called = "patch"
	c.Status(http.StatusOK)
}

type fakeLearningEventHandler struct {
	called  string
	eventID string
}

func (f *fakeLearningEventHandler) List(c *gin.Context) {
	f.called = "list"
	c.Status(http.StatusOK)
}

func (f *fakeLearningEventHandler) Resolve(c *gin.Context) {
	f.called = "resolve"
	f.eventID = c.Param("event_id")
	c.Status(http.StatusOK)
}

func (f *fakeLearningEventHandler) Restore(c *gin.Context) {
	f.called = "restore"
	f.eventID = c.Param("event_id")
	c.Status(http.StatusOK)
}

func (f *fakeLearningEventHandler) Dispute(c *gin.Context) {
	f.called = "dispute"
	f.eventID = c.Param("event_id")
	c.Status(http.StatusOK)
}

func (f *fakeLearningEventHandler) Delete(c *gin.Context) {
	f.called = "delete"
	f.eventID = c.Param("event_id")
	c.Status(http.StatusNoContent)
}

func (f *fakeHealthHandler) Health(c *gin.Context) {
	f.healthCalled = true
	c.Status(http.StatusOK)
}

type fakeReviewPlanHandler struct {
	called  string
	eventID string
	planID  string
}

func (f *fakeReviewPlanHandler) DecideReview(c *gin.Context) {
	f.called = "decide_review"
	f.eventID = c.Param("event_id")
	c.Status(http.StatusOK)
}

func (f *fakeReviewPlanHandler) List(c *gin.Context) {
	f.called = "list"
	c.Status(http.StatusOK)
}

func (f *fakeReviewPlanHandler) ListDue(c *gin.Context) {
	f.called = "list_due"
	c.Status(http.StatusOK)
}

func (f *fakeReviewPlanHandler) Get(c *gin.Context) {
	f.called = "get"
	f.planID = c.Param("plan_id")
	c.Status(http.StatusOK)
}

func (f *fakeReviewPlanHandler) Pause(c *gin.Context) {
	f.called = "pause"
	f.planID = c.Param("plan_id")
	c.Status(http.StatusOK)
}

func (f *fakeReviewPlanHandler) Resume(c *gin.Context) {
	f.called = "resume"
	f.planID = c.Param("plan_id")
	c.Status(http.StatusOK)
}

func (f *fakeReviewPlanHandler) Snooze(c *gin.Context) {
	f.called = "snooze"
	f.planID = c.Param("plan_id")
	c.Status(http.StatusOK)
}

func (f *fakeReviewPlanHandler) Delete(c *gin.Context) {
	f.called = "delete"
	f.planID = c.Param("plan_id")
	c.Status(http.StatusNoContent)
}

func (f *fakeHealthHandler) Live(c *gin.Context) {
	f.liveCalled = true
	c.Status(http.StatusOK)
}

type fakeSideInteractionHandler struct {
	called string

	receivedConversationID string

	receivedThreadID string

	receivedInteractionID string

	receivedRequestID string

	receivedReviewSessionID string

	receivedReviewItemID string
}

func (f *fakeSideInteractionHandler) CreateThread(c *gin.Context) {
	f.capture(c, "create_thread")
	c.Status(http.StatusCreated)
}

func (f *fakeSideInteractionHandler) CreateReviewThread(c *gin.Context) {
	f.capture(c, "create_review_thread")
	c.Status(http.StatusCreated)
}

func (f *fakeSideInteractionHandler) ListThreads(c *gin.Context) {
	f.capture(c, "list_threads")
	c.Status(http.StatusOK)
}

func (f *fakeSideInteractionHandler) GetThread(c *gin.Context) {
	f.capture(c, "get_thread")
	c.Status(http.StatusOK)
}

func (f *fakeSideInteractionHandler) DeleteThread(c *gin.Context) {
	f.capture(c, "delete_thread")
	c.Status(http.StatusOK)
}

func (f *fakeSideInteractionHandler) CreateInteraction(c *gin.Context) {
	f.capture(c, "create_interaction")
	c.Status(http.StatusAccepted)
}

func (f *fakeSideInteractionHandler) ListInteractions(c *gin.Context) {
	f.capture(c, "list_interactions")
	c.Status(http.StatusOK)
}

func (f *fakeSideInteractionHandler) GetInteraction(c *gin.Context) {
	f.capture(c, "get_interaction")
	c.Status(http.StatusOK)
}

func (f *fakeSideInteractionHandler) RetryInteraction(c *gin.Context) {
	f.capture(c, "retry_interaction")
	c.Status(http.StatusAccepted)
}

func (f *fakeSideInteractionHandler) capture(c *gin.Context, operation string) {
	f.called = operation
	f.receivedConversationID = c.Param("conversation_id")
	f.receivedThreadID = c.Param("side_thread_id")
	f.receivedInteractionID = c.Param("interaction_id")
	f.receivedRequestID = c.Param("request_id")
	f.receivedReviewSessionID = c.Param("session_id")
	f.receivedReviewItemID = c.Param("item_id")
}

func (f *fakeConversationHandler) Create(c *gin.Context) {
	f.captureRequest(c, "create")
	c.Status(http.StatusCreated)
}

func (f *fakeConversationHandler) Get(c *gin.Context) {
	f.captureRequest(c, "get")
	c.Status(http.StatusOK)
}

func (f *fakeConversationHandler) List(c *gin.Context) {
	f.captureRequest(c, "list")
	c.Status(http.StatusOK)
}

func (f *fakeConversationHandler) Delete(c *gin.Context) {
	f.captureRequest(c, "delete")
	c.Status(http.StatusOK)
}

func (f *fakeConversationHandler) Ask(c *gin.Context) {
	f.captureRequest(c, "ask")
	c.Status(http.StatusAccepted)
}

func (f *fakeConversationHandler) ListMessages(c *gin.Context) {
	f.captureRequest(c, "list_messages")
	c.Status(http.StatusOK)
}

func (f *fakeConversationHandler) GetRun(c *gin.Context) {
	f.captureRequest(c, "get_run")
	c.Status(http.StatusOK)
}

func (f *fakeConversationHandler) Retry(c *gin.Context) {
	f.captureRequest(c, "retry")
	c.Status(http.StatusAccepted)
}

func (f *fakeAgentRunStreamHandler) Stream(c *gin.Context) {
	f.called = true
	f.receivedRequestID = c.Param("request_id")

	userIDValue, exists := c.Get(middleware.ContextUserID)
	if exists {
		userID, valid := userIDValue.(string)
		if valid {
			f.receivedUserID = userID
		}
	}

	c.Status(http.StatusOK)
}

func (f *fakeConversationHandler) captureRequest(
	c *gin.Context,
	operation string,
) {
	f.called = operation
	f.receivedConversationID = c.Param("conversation_id")
	f.receivedRequestID = c.Param("request_id")
	f.receivedLimitQuery = c.Query("limit")
	f.receivedOffsetQuery = c.Query("offset")

	userIDValue, exists := c.Get(
		middleware.ContextUserID,
	)
	if !exists {
		return
	}

	userID, valid := userIDValue.(string)
	if valid {
		f.receivedUserID = userID
	}
}

func (f *fakeSubmissionHandler) Submit(c *gin.Context) {
	f.submitCalled = true

	userIDValue, exists := c.Get(middleware.ContextUserID)
	if exists {
		userID, valid := userIDValue.(string)
		if valid {
			f.receivedUserID = userID
		}
	}

	f.receivedAssignmentID = c.Param("assignment_id")
	c.Status(http.StatusCreated)
}

func (f *fakeSubmissionHandler) GetMine(c *gin.Context) {
	f.getMineCalled = true

	userIDValue, exists := c.Get(middleware.ContextUserID)
	if exists {
		userID, valid := userIDValue.(string)
		if valid {
			f.receivedUserID = userID
		}
	}

	f.receivedAssignmentID = c.Param("assignment_id")
	c.Status(http.StatusOK)
}

func (f *fakeSubmissionHandler) ListByAssignment(c *gin.Context) {
	f.listByAssignmentCalled = true
	f.captureManagedRequest(c)
	f.receivedAssignmentID = c.Param("assignment_id")
	c.Status(http.StatusOK)
}

func (f *fakeSubmissionHandler) ListAttempts(c *gin.Context) {
	f.listAttemptsCalled = true
	f.captureManagedRequest(c)
	f.receivedSubmissionID = c.Param("submission_id")
	c.Status(http.StatusOK)
}

func (f *fakeSubmissionHandler) GetAttempt(c *gin.Context) {
	f.getAttemptCalled = true
	f.captureManagedRequest(c)
	f.receivedAttemptID = c.Param("attempt_id")
	c.Status(http.StatusOK)
}

func (f *fakeSubmissionHandler) GradeAttempt(c *gin.Context) {
	f.gradeAttemptCalled = true
	f.captureManagedRequest(c)
	f.receivedAttemptID = c.Param("attempt_id")
	c.Status(http.StatusOK)
}

func (f *fakeSubmissionHandler) PublishGrades(c *gin.Context) {
	f.publishGradesCalled = true
	f.captureManagedRequest(c)
	f.receivedAssignmentID = c.Param("assignment_id")
	c.Status(http.StatusOK)
}

func (f *fakeSubmissionHandler) DownloadAttachment(c *gin.Context) {
	f.downloadAttachmentCalled = true
	f.captureManagedRequest(c)
	f.receivedAttachmentID = c.Param("attachment_id")
	c.Status(http.StatusFound)
}

func (f *fakeSubmissionHandler) captureManagedRequest(c *gin.Context) {
	userIDValue, exists := c.Get(middleware.ContextUserID)
	if exists {
		userID, valid := userIDValue.(string)
		if valid {
			f.receivedUserID = userID
		}
	}
}

func (f *fakeAssignmentHandler) Create(c *gin.Context) {
	f.createCalled = true

	userIDValue, exists := c.Get(middleware.ContextUserID)
	if exists {
		userID, valid := userIDValue.(string)
		if valid {
			f.receivedUserID = userID
		}
	}

	f.receivedCourseID = c.Param("course_id")

	c.Status(http.StatusCreated)
}

func (f *fakeAssignmentHandler) Get(c *gin.Context) {
	f.getCalled = true

	userIDValue, exists := c.Get(middleware.ContextUserID)
	if exists {
		userID, valid := userIDValue.(string)
		if valid {
			f.receivedUserID = userID
		}
	}

	f.receivedAssignmentID = c.Param("assignment_id")

	c.Status(http.StatusOK)
}

// Update 模拟修改作业内容的请求处理器。
func (f *fakeAssignmentHandler) Update(c *gin.Context) {
	f.updateCalled = true

	userIDValue, exists := c.Get(middleware.ContextUserID)
	if exists {
		userID, valid := userIDValue.(string)
		if valid {
			f.receivedUserID = userID
		}
	}

	f.receivedAssignmentID = c.Param("assignment_id")

	c.Status(http.StatusOK)
}

// UpdateStatus 模拟发布或关闭作业的请求处理器。
func (f *fakeAssignmentHandler) UpdateStatus(c *gin.Context) {
	f.statusUpdateCalled = true

	userIDValue, exists := c.Get(middleware.ContextUserID)
	if exists {
		userID, valid := userIDValue.(string)
		if valid {
			f.receivedUserID = userID
		}
	}

	f.receivedAssignmentID = c.Param("assignment_id")

	c.Status(http.StatusOK)
}

// ListByCourse 模拟课程作业列表处理器。
func (f *fakeAssignmentHandler) ListByCourse(c *gin.Context) {
	f.listByCourseCalled = true

	userIDValue, exists := c.Get(middleware.ContextUserID)
	if exists {
		userID, valid := userIDValue.(string)
		if valid {
			f.receivedUserID = userID
		}
	}

	f.receivedCourseID = c.Param("course_id")
	f.receivedLimitQuery = c.Query("limit")
	f.receivedOffsetQuery = c.Query("offset")

	c.Status(http.StatusOK)
}

func (f *fakeLessonProgressHandler) Update(
	c *gin.Context,
) {

	f.updateCalled = true
	f.captureRequestContext(c)

	c.Status(
		http.StatusOK,
	)
}

func (f *fakeLessonProgressHandler) Get(
	c *gin.Context,
) {

	f.getCalled = true
	f.captureRequestContext(c)

	c.Status(
		http.StatusOK,
	)
}

func (f *fakeLessonProgressHandler) captureRequestContext(
	c *gin.Context,
) {

	userIDValue, exists := c.Get(
		middleware.ContextUserID,
	)

	if exists {

		userID, valid := userIDValue.(string)

		if valid {
			f.receivedUserID = userID
		}
	}

	f.receivedLessonID = c.Param(
		"lesson_id",
	)
}

func (f *fakeLessonHandler) Create(
	c *gin.Context,
) {

	f.createCalled = true
	f.captureRequestContext(c)

	c.Status(
		http.StatusCreated,
	)
}

func (f *fakeLessonHandler) List(
	c *gin.Context,
) {

	f.listCalled = true
	f.captureRequestContext(c)

	c.Status(
		http.StatusOK,
	)
}

func (f *fakeLessonHandler) captureRequestContext(
	c *gin.Context,
) {

	userIDValue, exists := c.Get(
		middleware.ContextUserID,
	)

	if exists {

		userID, valid := userIDValue.(string)

		if valid {
			f.receivedUserID = userID
		}
	}

	f.receivedCourseID = c.Param(
		"course_id",
	)
}

func (f *fakeEnrollmentHandler) Enroll(
	c *gin.Context,
) {

	f.enrollCalled = true

	userIDValue, exists := c.Get(
		middleware.ContextUserID,
	)

	if exists {

		userID, valid := userIDValue.(string)

		if valid {
			f.receivedUserID = userID
		}
	}

	f.receivedCourseID = c.Param(
		"course_id",
	)

	c.Status(
		http.StatusCreated,
	)
}

func (f *fakeEnrollmentHandler) ListMine(
	c *gin.Context,
) {

	f.listMineCalled = true

	userIDValue, exists := c.Get(
		middleware.ContextUserID,
	)

	if exists {

		userID, valid := userIDValue.(string)

		if valid {
			f.receivedUserID = userID
		}
	}

	c.Status(
		http.StatusOK,
	)
}

func (f *fakeCourseHandler) Create(
	c *gin.Context,
) {

	f.createCalled = true
	f.captureUserID(c)

	c.Status(
		http.StatusCreated,
	)
}

func (f *fakeCourseHandler) Get(
	c *gin.Context,
) {

	f.getCalled = true
	f.captureUserID(c)
	f.receivedCourseID = c.Param(
		"course_id",
	)

	c.Status(
		http.StatusOK,
	)
}

func (f *fakeCourseHandler) Update(
	c *gin.Context,
) {

	f.updateCalled = true
	f.captureUserID(c)
	f.receivedCourseID = c.Param(
		"course_id",
	)

	c.Status(
		http.StatusOK,
	)
}

func (f *fakeCourseHandler) UpdateStatus(
	c *gin.Context,
) {

	f.updateStatusCalled = true
	f.captureUserID(c)
	f.receivedCourseID = c.Param(
		"course_id",
	)

	c.Status(
		http.StatusOK,
	)
}

func (f *fakeCourseHandler) ListPublished(
	c *gin.Context,
) {

	f.listPublishedCalled = true
	f.captureUserID(c)

	c.Status(
		http.StatusOK,
	)
}

func (f *fakeCourseHandler) ListMine(
	c *gin.Context,
) {

	f.listMineCalled = true
	f.captureUserID(c)

	c.Status(
		http.StatusOK,
	)
}

func (f *fakeCourseHandler) captureUserID(
	c *gin.Context,
) {

	userIDValue, exists := c.Get(
		middleware.ContextUserID,
	)

	if !exists {
		return
	}

	userID, valid := userIDValue.(string)

	if valid {
		f.receivedUserID = userID
	}
}

func (f *fakeUserHandler) Me(
	c *gin.Context,
) {

	f.meCalled = true

	c.Status(
		http.StatusOK,
	)
}

func (f *fakeAuthHandler) Register(
	c *gin.Context,
) {

	c.Status(
		http.StatusCreated,
	)
}

func (f *fakeAuthHandler) Login(
	c *gin.Context,
) {

	c.Status(
		http.StatusOK,
	)
}

func (f *fakeAuthHandler) Refresh(
	c *gin.Context,
) {

	f.refreshCalled = true

	c.Status(
		http.StatusOK,
	)
}

func (f *fakeAuthHandler) Logout(
	c *gin.Context,
) {

	f.logoutCalled = true

	c.Status(
		http.StatusNoContent,
	)
}

func (f *fakeAuthHandler) LogoutAll(
	c *gin.Context,
) {

	f.logoutAllCalled = true

	c.Status(
		http.StatusNoContent,
	)
}

func (f *fakeAuthHandler) ChangePassword(
	c *gin.Context,
) {

	f.changePasswordCalled = true

	c.Status(
		http.StatusNoContent,
	)
}

func (f *fakeTokenParser) Parse(
	tokenString string,
) (*token.Claims, error) {

	if f.err != nil {
		return nil, f.err
	}

	return f.claims, nil
}

func TestRouter_HealthUsesDependencyAwareHandler(
	t *testing.T,
) {
	gin.SetMode(gin.TestMode)
	engine := New(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		&fakeCourseHandler{},
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeTokenParser{},
	)

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/health", nil)
	engine.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("默认健康路由未返回 200：%d", recorder.Code)
	}
}

func TestRouter_HealthAndLiveUseDedicatedHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	healthHandler := &fakeHealthHandler{}
	engine := NewWithAgentRunStreamAndSideAndHealth(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		&fakeCourseHandler{},
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeAgentRunStreamHandler{},
		&fakeSideInteractionHandler{},
		healthHandler,
		&fakeTokenParser{},
	)

	for _, path := range []string{"/health", "/live"} {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, path, nil)
		engine.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s 未返回 200：%d", path, recorder.Code)
		}
	}

	if !healthHandler.healthCalled || !healthHandler.liveCalled {
		t.Fatalf("独立健康处理器未接收到路由请求：%+v", healthHandler)
	}
}

func TestRouter_MeRouteRequiresAuthentication(
	t *testing.T,
) {

	gin.SetMode(
		gin.TestMode,
	)

	engine := New(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		&fakeCourseHandler{},
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeTokenParser{},
	)

	request := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/me",
		nil,
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	if recorder.Code != http.StatusUnauthorized {

		t.Fatalf(
			"expected 401, got %d",
			recorder.Code,
		)
	}
}

func TestRouter_MeRouteWithToken(
	t *testing.T,
) {
	userHandler := &fakeUserHandler{}
	gin.SetMode(
		gin.TestMode,
	)

	engine := New(
		zap.NewNop(),
		&fakeAuthHandler{},
		userHandler,
		&fakeCourseHandler{},
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeTokenParser{
			claims: &token.Claims{
				Role: "student",

				RegisteredClaims: jwt.RegisteredClaims{
					Subject: "user-123",
				},
			},
		},
	)

	request := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/me",
		nil,
	)

	request.Header.Set(
		"Authorization",
		"Bearer test-token",
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	if recorder.Code != http.StatusOK {

		t.Fatalf(
			"expected 200, got %d",
			recorder.Code,
		)
	}
	if !userHandler.meCalled {
		t.Fatal(
			"expected UserHandler.Me to be called",
		)
	}
}

func TestRouter_CreateCourseRouteRequiresAuthentication(
	t *testing.T,
) {

	gin.SetMode(
		gin.TestMode,
	)

	courseHandler := &fakeCourseHandler{}

	engine := New(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		courseHandler,
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeTokenParser{},
	)

	request := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/courses",
		nil,
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf(
			"expected 401, got %d",
			recorder.Code,
		)
	}

	if courseHandler.createCalled {
		t.Fatal(
			"CourseHandler.Create must not be called without authentication",
		)
	}
}

func TestRouter_CreateCourseRouteWithToken(
	t *testing.T,
) {

	gin.SetMode(
		gin.TestMode,
	)

	courseHandler := &fakeCourseHandler{}

	engine := New(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		courseHandler,
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeTokenParser{
			claims: &token.Claims{
				Role: "teacher",

				RegisteredClaims: jwt.RegisteredClaims{
					Subject: "teacher-123",
				},
			},
		},
	)

	request := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/courses",
		nil,
	)

	request.Header.Set(
		"Authorization",
		"Bearer test-token",
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	if recorder.Code != http.StatusCreated {
		t.Fatalf(
			"expected 201, got %d",
			recorder.Code,
		)
	}

	if !courseHandler.createCalled {
		t.Fatal(
			"expected CourseHandler.Create to be called",
		)
	}

	if courseHandler.receivedUserID != "teacher-123" {
		t.Fatalf(
			"expected teacher ID teacher-123, got %s",
			courseHandler.receivedUserID,
		)
	}
}

func TestRouter_CourseListRoutesRequireAuthentication(
	t *testing.T,
) {

	tests := []struct {
		name string
		path string
	}{
		{
			name: "published",
			path: "/api/v1/courses",
		},
		{
			name: "mine",
			path: "/api/v1/courses/mine",
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			gin.SetMode(
				gin.TestMode,
			)

			courseHandler := &fakeCourseHandler{}

			engine := New(
				zap.NewNop(),
				&fakeAuthHandler{},
				&fakeUserHandler{},
				courseHandler,
				&fakeEnrollmentHandler{},
				&fakeLessonHandler{},
				&fakeLessonProgressHandler{},
				&fakeAssignmentHandler{},
				&fakeConversationHandler{},
				&fakeTokenParser{},
			)

			request := httptest.NewRequest(
				http.MethodGet,
				test.path,
				nil,
			)

			recorder := httptest.NewRecorder()

			engine.ServeHTTP(
				recorder,
				request,
			)

			if recorder.Code != http.StatusUnauthorized {
				t.Fatalf(
					"expected 401, got %d",
					recorder.Code,
				)
			}

			if courseHandler.listPublishedCalled ||
				courseHandler.listMineCalled {

				t.Fatal(
					"course list handler must not be called without authentication",
				)
			}
		})
	}
}

func TestRouter_CourseListRoutesWithToken(
	t *testing.T,
) {

	tests := []struct {
		name            string
		path            string
		expectPublished bool
		expectMine      bool
	}{
		{
			name:            "published",
			path:            "/api/v1/courses",
			expectPublished: true,
		},
		{
			name:       "mine",
			path:       "/api/v1/courses/mine",
			expectMine: true,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			gin.SetMode(
				gin.TestMode,
			)

			courseHandler := &fakeCourseHandler{}

			engine := New(
				zap.NewNop(),
				&fakeAuthHandler{},
				&fakeUserHandler{},
				courseHandler,
				&fakeEnrollmentHandler{},
				&fakeLessonHandler{},
				&fakeLessonProgressHandler{},
				&fakeAssignmentHandler{},
				&fakeConversationHandler{},
				&fakeTokenParser{
					claims: &token.Claims{
						Role: "teacher",

						RegisteredClaims: jwt.RegisteredClaims{
							Subject: "teacher-123",
						},
					},
				},
			)

			request := httptest.NewRequest(
				http.MethodGet,
				test.path,
				nil,
			)

			request.Header.Set(
				"Authorization",
				"Bearer test-token",
			)

			recorder := httptest.NewRecorder()

			engine.ServeHTTP(
				recorder,
				request,
			)

			if recorder.Code != http.StatusOK {
				t.Fatalf(
					"expected 200, got %d",
					recorder.Code,
				)
			}

			if courseHandler.listPublishedCalled !=
				test.expectPublished {

				t.Fatalf(
					"unexpected ListPublished call state",
				)
			}

			if courseHandler.listMineCalled !=
				test.expectMine {

				t.Fatalf(
					"unexpected ListMine call state",
				)
			}

			if courseHandler.receivedUserID != "teacher-123" {
				t.Fatalf(
					"expected teacher ID teacher-123, got %s",
					courseHandler.receivedUserID,
				)
			}

			if courseHandler.createCalled {
				t.Fatal(
					"Create must not be called by list routes",
				)
			}
		})
	}
}

func TestRouter_GetCourseRouteRequiresAuthentication(
	t *testing.T,
) {

	gin.SetMode(
		gin.TestMode,
	)

	courseHandler := &fakeCourseHandler{}

	engine := New(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		courseHandler,
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeTokenParser{},
	)

	request := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/courses/11111111-1111-1111-1111-111111111111",
		nil,
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf(
			"expected 401, got %d",
			recorder.Code,
		)
	}

	if courseHandler.getCalled {
		t.Fatal(
			"CourseHandler.Get must not be called without authentication",
		)
	}
}

func TestRouter_GetCourseRouteWithToken(
	t *testing.T,
) {

	const courseID = "11111111-1111-1111-1111-111111111111"

	gin.SetMode(
		gin.TestMode,
	)

	courseHandler := &fakeCourseHandler{}

	engine := New(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		courseHandler,
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeTokenParser{
			claims: &token.Claims{
				Role: "student",

				RegisteredClaims: jwt.RegisteredClaims{
					Subject: "student-123",
				},
			},
		},
	)

	request := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/courses/"+courseID,
		nil,
	)

	request.Header.Set(
		"Authorization",
		"Bearer test-token",
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"expected 200, got %d",
			recorder.Code,
		)
	}

	if !courseHandler.getCalled {
		t.Fatal(
			"expected CourseHandler.Get to be called",
		)
	}

	if courseHandler.receivedUserID != "student-123" {
		t.Fatalf(
			"expected user ID student-123, got %s",
			courseHandler.receivedUserID,
		)
	}

	if courseHandler.receivedCourseID != courseID {
		t.Fatalf(
			"expected course ID %s, got %s",
			courseID,
			courseHandler.receivedCourseID,
		)
	}

	if courseHandler.createCalled ||
		courseHandler.listPublishedCalled ||
		courseHandler.listMineCalled {

		t.Fatal(
			"other course handler methods must not be called",
		)
	}
}

func TestRouter_UpdateCourseStatusRouteRequiresAuthentication(
	t *testing.T,
) {

	gin.SetMode(
		gin.TestMode,
	)

	courseHandler := &fakeCourseHandler{}

	engine := New(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		courseHandler,
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeTokenParser{},
	)

	request := httptest.NewRequest(
		http.MethodPatch,
		"/api/v1/courses/11111111-1111-1111-1111-111111111111/status",
		nil,
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf(
			"expected 401, got %d",
			recorder.Code,
		)
	}

	if courseHandler.updateStatusCalled {
		t.Fatal(
			"CourseHandler.UpdateStatus must not be called without authentication",
		)
	}
}

func TestRouter_UpdateCourseStatusRouteWithToken(
	t *testing.T,
) {

	const courseID = "11111111-1111-1111-1111-111111111111"

	gin.SetMode(
		gin.TestMode,
	)

	courseHandler := &fakeCourseHandler{}

	engine := New(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		courseHandler,
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeTokenParser{
			claims: &token.Claims{
				Role: "teacher",

				RegisteredClaims: jwt.RegisteredClaims{
					Subject: "teacher-123",
				},
			},
		},
	)

	request := httptest.NewRequest(
		http.MethodPatch,
		"/api/v1/courses/"+courseID+"/status",
		nil,
	)

	request.Header.Set(
		"Authorization",
		"Bearer test-token",
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"expected 200, got %d",
			recorder.Code,
		)
	}

	if !courseHandler.updateStatusCalled {
		t.Fatal(
			"expected CourseHandler.UpdateStatus to be called",
		)
	}

	if courseHandler.receivedUserID != "teacher-123" {
		t.Fatalf(
			"expected teacher ID teacher-123, got %s",
			courseHandler.receivedUserID,
		)
	}

	if courseHandler.receivedCourseID != courseID {
		t.Fatalf(
			"expected course ID %s, got %s",
			courseID,
			courseHandler.receivedCourseID,
		)
	}

	if courseHandler.createCalled ||
		courseHandler.getCalled ||
		courseHandler.updateCalled ||
		courseHandler.listPublishedCalled ||
		courseHandler.listMineCalled {

		t.Fatal(
			"other course handler methods must not be called",
		)
	}
}

func TestRouter_UpdateCourseRouteRequiresAuthentication(
	t *testing.T,
) {

	gin.SetMode(
		gin.TestMode,
	)

	courseHandler := &fakeCourseHandler{}

	engine := New(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		courseHandler,
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeTokenParser{},
	)

	request := httptest.NewRequest(
		http.MethodPatch,
		"/api/v1/courses/11111111-1111-1111-1111-111111111111",
		nil,
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf(
			"expected 401, got %d",
			recorder.Code,
		)
	}

	if courseHandler.updateCalled {
		t.Fatal(
			"CourseHandler.Update must not be called without authentication",
		)
	}
}

func TestRouter_UpdateCourseRouteWithToken(
	t *testing.T,
) {

	const courseID = "11111111-1111-1111-1111-111111111111"

	gin.SetMode(
		gin.TestMode,
	)

	courseHandler := &fakeCourseHandler{}

	engine := New(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		courseHandler,
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeTokenParser{
			claims: &token.Claims{
				Role: "teacher",

				RegisteredClaims: jwt.RegisteredClaims{
					Subject: "teacher-123",
				},
			},
		},
	)

	request := httptest.NewRequest(
		http.MethodPatch,
		"/api/v1/courses/"+courseID,
		nil,
	)

	request.Header.Set(
		"Authorization",
		"Bearer test-token",
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"expected 200, got %d",
			recorder.Code,
		)
	}

	if !courseHandler.updateCalled {
		t.Fatal(
			"expected CourseHandler.Update to be called",
		)
	}

	if courseHandler.updateStatusCalled {
		t.Fatal(
			"CourseHandler.UpdateStatus must not be called",
		)
	}

	if courseHandler.receivedUserID != "teacher-123" {
		t.Fatalf(
			"expected teacher ID teacher-123, got %s",
			courseHandler.receivedUserID,
		)
	}

	if courseHandler.receivedCourseID != courseID {
		t.Fatalf(
			"expected course ID %s, got %s",
			courseID,
			courseHandler.receivedCourseID,
		)
	}

	if courseHandler.createCalled ||
		courseHandler.getCalled ||
		courseHandler.listPublishedCalled ||
		courseHandler.listMineCalled {

		t.Fatal(
			"other course handler methods must not be called",
		)
	}
}

func TestRouter_EnrollCourseRouteRequiresAuthentication(
	t *testing.T,
) {

	gin.SetMode(
		gin.TestMode,
	)

	enrollmentHandler := &fakeEnrollmentHandler{}

	engine := New(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		&fakeCourseHandler{},
		enrollmentHandler,
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeTokenParser{},
	)

	request := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/courses/22222222-2222-2222-2222-222222222222/enrollments",
		nil,
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf(
			"expected 401, got %d",
			recorder.Code,
		)
	}

	if enrollmentHandler.enrollCalled {
		t.Fatal(
			"EnrollmentHandler.Enroll must not be called without authentication",
		)
	}
}

func TestRouter_EnrollCourseRouteWithToken(
	t *testing.T,
) {

	const courseID = "22222222-2222-2222-2222-222222222222"

	gin.SetMode(
		gin.TestMode,
	)

	courseHandler := &fakeCourseHandler{}

	enrollmentHandler := &fakeEnrollmentHandler{}

	engine := New(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		courseHandler,
		enrollmentHandler,
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeTokenParser{
			claims: &token.Claims{
				Role: "student",

				RegisteredClaims: jwt.RegisteredClaims{
					Subject: "student-123",
				},
			},
		},
	)

	request := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/courses/"+courseID+"/enrollments",
		nil,
	)

	request.Header.Set(
		"Authorization",
		"Bearer test-token",
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	if recorder.Code != http.StatusCreated {
		t.Fatalf(
			"expected 201, got %d",
			recorder.Code,
		)
	}

	if !enrollmentHandler.enrollCalled {
		t.Fatal(
			"expected EnrollmentHandler.Enroll to be called",
		)
	}

	if enrollmentHandler.receivedUserID != "student-123" {
		t.Fatalf(
			"expected student ID student-123, got %s",
			enrollmentHandler.receivedUserID,
		)
	}

	if enrollmentHandler.receivedCourseID != courseID {
		t.Fatalf(
			"expected course ID %s, got %s",
			courseID,
			enrollmentHandler.receivedCourseID,
		)
	}

	if courseHandler.createCalled ||
		courseHandler.getCalled ||
		courseHandler.updateCalled ||
		courseHandler.updateStatusCalled ||
		courseHandler.listPublishedCalled ||
		courseHandler.listMineCalled {

		t.Fatal(
			"course handler methods must not be called by enrollment route",
		)
	}
}

func TestRouter_ListMyEnrollmentsRouteRequiresAuthentication(
	t *testing.T,
) {

	gin.SetMode(
		gin.TestMode,
	)

	enrollmentHandler := &fakeEnrollmentHandler{}

	engine := New(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		&fakeCourseHandler{},
		enrollmentHandler,
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeTokenParser{},
	)

	request := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/enrollments/mine",
		nil,
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf(
			"expected 401, got %d",
			recorder.Code,
		)
	}

	if enrollmentHandler.listMineCalled {
		t.Fatal(
			"EnrollmentHandler.ListMine must not be called without authentication",
		)
	}
}

func TestRouter_ListMyEnrollmentsRouteWithToken(
	t *testing.T,
) {

	gin.SetMode(
		gin.TestMode,
	)

	enrollmentHandler := &fakeEnrollmentHandler{}

	engine := New(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		&fakeCourseHandler{},
		enrollmentHandler,
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeTokenParser{
			claims: &token.Claims{
				Role: "student",

				RegisteredClaims: jwt.RegisteredClaims{
					Subject: "student-123",
				},
			},
		},
	)

	request := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/enrollments/mine?limit=10&offset=5",
		nil,
	)

	request.Header.Set(
		"Authorization",
		"Bearer test-token",
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"expected 200, got %d",
			recorder.Code,
		)
	}

	if !enrollmentHandler.listMineCalled {
		t.Fatal(
			"expected EnrollmentHandler.ListMine to be called",
		)
	}

	if enrollmentHandler.enrollCalled {
		t.Fatal(
			"EnrollmentHandler.Enroll must not be called by list route",
		)
	}

	if enrollmentHandler.receivedUserID !=
		"student-123" {

		t.Fatalf(
			"expected student ID student-123, got %s",
			enrollmentHandler.receivedUserID,
		)
	}
}

func TestRouter_LessonRoutesRequireAuthentication(
	t *testing.T,
) {

	const courseID = "33333333-3333-3333-3333-333333333333"

	tests := []struct {
		name   string
		method string
	}{
		{
			name:   "create",
			method: http.MethodPost,
		},
		{
			name:   "list",
			method: http.MethodGet,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			gin.SetMode(
				gin.TestMode,
			)

			lessonHandler := &fakeLessonHandler{}

			engine := New(
				zap.NewNop(),
				&fakeAuthHandler{},
				&fakeUserHandler{},
				&fakeCourseHandler{},
				&fakeEnrollmentHandler{},
				lessonHandler,
				&fakeLessonProgressHandler{},
				&fakeAssignmentHandler{},
				&fakeConversationHandler{},
				&fakeTokenParser{},
			)

			request := httptest.NewRequest(
				test.method,
				"/api/v1/courses/"+
					courseID+
					"/lessons",
				nil,
			)

			recorder := httptest.NewRecorder()

			engine.ServeHTTP(
				recorder,
				request,
			)

			if recorder.Code !=
				http.StatusUnauthorized {

				t.Fatalf(
					"expected 401, got %d",
					recorder.Code,
				)
			}

			if lessonHandler.createCalled ||
				lessonHandler.listCalled {

				t.Fatal(
					"lesson handler must not be called without authentication",
				)
			}
		})
	}
}

func TestRouter_LessonRoutesWithToken(
	t *testing.T,
) {

	const courseID = "33333333-3333-3333-3333-333333333333"

	tests := []struct {
		name         string
		method       string
		role         string
		userID       string
		expectedCode int
		expectCreate bool
		expectList   bool
	}{
		{
			name:         "create",
			method:       http.MethodPost,
			role:         "teacher",
			userID:       "teacher-123",
			expectedCode: http.StatusCreated,
			expectCreate: true,
		},
		{
			name:         "list",
			method:       http.MethodGet,
			role:         "student",
			userID:       "student-123",
			expectedCode: http.StatusOK,
			expectList:   true,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			gin.SetMode(
				gin.TestMode,
			)

			lessonHandler := &fakeLessonHandler{}

			engine := New(
				zap.NewNop(),
				&fakeAuthHandler{},
				&fakeUserHandler{},
				&fakeCourseHandler{},
				&fakeEnrollmentHandler{},
				lessonHandler,
				&fakeLessonProgressHandler{},
				&fakeAssignmentHandler{},
				&fakeConversationHandler{},
				&fakeTokenParser{
					claims: &token.Claims{
						Role: test.role,

						RegisteredClaims: jwt.RegisteredClaims{
							Subject: test.userID,
						},
					},
				},
			)

			request := httptest.NewRequest(
				test.method,
				"/api/v1/courses/"+
					courseID+
					"/lessons",
				nil,
			)

			request.Header.Set(
				"Authorization",
				"Bearer test-token",
			)

			recorder := httptest.NewRecorder()

			engine.ServeHTTP(
				recorder,
				request,
			)

			if recorder.Code != test.expectedCode {

				t.Fatalf(
					"expected %d, got %d",
					test.expectedCode,
					recorder.Code,
				)
			}

			if lessonHandler.createCalled !=
				test.expectCreate {

				t.Fatal(
					"unexpected LessonHandler.Create call state",
				)
			}

			if lessonHandler.listCalled !=
				test.expectList {

				t.Fatal(
					"unexpected LessonHandler.List call state",
				)
			}

			if lessonHandler.receivedUserID !=
				test.userID {

				t.Fatalf(
					"expected user ID %s, got %s",
					test.userID,
					lessonHandler.receivedUserID,
				)
			}

			if lessonHandler.receivedCourseID !=
				courseID {

				t.Fatalf(
					"expected course ID %s, got %s",
					courseID,
					lessonHandler.receivedCourseID,
				)
			}
		})
	}
}

func TestRouter_LessonProgressRoutesRequireAuthentication(
	t *testing.T,
) {

	const lessonID = "44444444-4444-4444-4444-444444444444"

	tests := []struct {
		name   string
		method string
	}{
		{
			name:   "update",
			method: http.MethodPut,
		},
		{
			name:   "get",
			method: http.MethodGet,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			gin.SetMode(
				gin.TestMode,
			)

			progressHandler :=
				&fakeLessonProgressHandler{}

			engine := New(
				zap.NewNop(),
				&fakeAuthHandler{},
				&fakeUserHandler{},
				&fakeCourseHandler{},
				&fakeEnrollmentHandler{},
				&fakeLessonHandler{},
				progressHandler,
				&fakeAssignmentHandler{},
				&fakeConversationHandler{},
				&fakeTokenParser{},
			)

			request := httptest.NewRequest(
				test.method,
				"/api/v1/lessons/"+
					lessonID+
					"/progress",
				nil,
			)

			recorder := httptest.NewRecorder()

			engine.ServeHTTP(
				recorder,
				request,
			)

			if recorder.Code !=
				http.StatusUnauthorized {

				t.Fatalf(
					"expected 401, got %d",
					recorder.Code,
				)
			}

			if progressHandler.updateCalled ||
				progressHandler.getCalled {

				t.Fatal(
					"progress handler must not be called without authentication",
				)
			}
		})
	}
}

func TestRouter_LessonProgressRoutesWithToken(
	t *testing.T,
) {

	const lessonID = "44444444-4444-4444-4444-444444444444"

	tests := []struct {
		name         string
		method       string
		expectUpdate bool
		expectGet    bool
	}{
		{
			name:         "update",
			method:       http.MethodPut,
			expectUpdate: true,
		},
		{
			name:      "get",
			method:    http.MethodGet,
			expectGet: true,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			gin.SetMode(
				gin.TestMode,
			)

			progressHandler :=
				&fakeLessonProgressHandler{}

			engine := New(
				zap.NewNop(),
				&fakeAuthHandler{},
				&fakeUserHandler{},
				&fakeCourseHandler{},
				&fakeEnrollmentHandler{},
				&fakeLessonHandler{},
				progressHandler,
				&fakeAssignmentHandler{},
				&fakeConversationHandler{},
				&fakeTokenParser{
					claims: &token.Claims{
						Role: "student",

						RegisteredClaims: jwt.RegisteredClaims{
							Subject: "student-123",
						},
					},
				},
			)

			request := httptest.NewRequest(
				test.method,
				"/api/v1/lessons/"+
					lessonID+
					"/progress",
				nil,
			)

			request.Header.Set(
				"Authorization",
				"Bearer test-token",
			)

			recorder := httptest.NewRecorder()

			engine.ServeHTTP(
				recorder,
				request,
			)

			if recorder.Code != http.StatusOK {
				t.Fatalf(
					"expected 200, got %d",
					recorder.Code,
				)
			}

			if progressHandler.updateCalled !=
				test.expectUpdate {

				t.Fatal(
					"unexpected Update call state",
				)
			}

			if progressHandler.getCalled !=
				test.expectGet {

				t.Fatal(
					"unexpected Get call state",
				)
			}

			if progressHandler.receivedUserID !=
				"student-123" {

				t.Fatalf(
					"expected student ID student-123, got %s",
					progressHandler.receivedUserID,
				)
			}

			if progressHandler.receivedLessonID !=
				lessonID {

				t.Fatalf(
					"expected lesson ID %s, got %s",
					lessonID,
					progressHandler.receivedLessonID,
				)
			}
		})
	}
}

func TestRouter_CreateAssignmentRouteRequiresAuthentication(
	t *testing.T,
) {
	const courseID = "66666666-6666-6666-6666-666666666666"

	tests := []struct {
		name          string
		authorization string
		parseErr      error
	}{
		{
			name: "缺少认证信息",
		},
		{
			name:          "认证头格式错误",
			authorization: "Basic test-token",
		},
		{
			name:          "令牌解析失败",
			authorization: "Bearer invalid-token",
			parseErr:      jwt.ErrTokenMalformed,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)

			assignmentHandler := &fakeAssignmentHandler{}

			engine := New(
				zap.NewNop(),
				&fakeAuthHandler{},
				&fakeUserHandler{},
				&fakeCourseHandler{},
				&fakeEnrollmentHandler{},
				&fakeLessonHandler{},
				&fakeLessonProgressHandler{},
				assignmentHandler,
				&fakeConversationHandler{},
				&fakeTokenParser{
					claims: &token.Claims{
						Role: "teacher",
						RegisteredClaims: jwt.RegisteredClaims{
							Subject: "teacher-123",
						},
					},
					err: test.parseErr,
				},
			)

			request := httptest.NewRequest(
				http.MethodPost,
				"/api/v1/courses/"+courseID+"/assignments",
				nil,
			)

			if test.authorization != "" {
				request.Header.Set(
					"Authorization",
					test.authorization,
				)
			}

			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)

			if recorder.Code != http.StatusUnauthorized {
				t.Fatalf(
					"预期状态码 401，实际为 %d，响应为 %s",
					recorder.Code,
					recorder.Body.String(),
				)
			}

			if assignmentHandler.createCalled {
				t.Fatal("认证失败时，不应调用作业创建处理器")
			}
		})
	}
}

func TestRouter_CreateAssignmentRouteWithToken(
	t *testing.T,
) {
	const courseID = "66666666-6666-6666-6666-666666666666"

	tests := []struct {
		name   string
		userID string
		role   string
	}{
		{
			name:   "教师认证通过",
			userID: "teacher-123",
			role:   "teacher",
		},
		{
			name:   "管理员认证通过",
			userID: "admin-123",
			role:   "admin",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)

			assignmentHandler := &fakeAssignmentHandler{}

			engine := New(
				zap.NewNop(),
				&fakeAuthHandler{},
				&fakeUserHandler{},
				&fakeCourseHandler{},
				&fakeEnrollmentHandler{},
				&fakeLessonHandler{},
				&fakeLessonProgressHandler{},
				assignmentHandler,
				&fakeConversationHandler{},
				&fakeTokenParser{
					claims: &token.Claims{
						Role: test.role,
						RegisteredClaims: jwt.RegisteredClaims{
							Subject: test.userID,
						},
					},
				},
			)

			request := httptest.NewRequest(
				http.MethodPost,
				"/api/v1/courses/"+courseID+"/assignments",
				nil,
			)
			request.Header.Set(
				"Authorization",
				"Bearer test-token",
			)

			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)

			if recorder.Code != http.StatusCreated {
				t.Fatalf(
					"预期状态码 201，实际为 %d，响应为 %s",
					recorder.Code,
					recorder.Body.String(),
				)
			}

			if !assignmentHandler.createCalled {
				t.Fatal("认证通过后，应当调用作业创建处理器")
			}

			if assignmentHandler.receivedUserID != test.userID {
				t.Fatalf(
					"预期用户编号 %s，实际为 %s",
					test.userID,
					assignmentHandler.receivedUserID,
				)
			}

			if assignmentHandler.receivedCourseID != courseID {
				t.Fatalf(
					"预期课程编号 %s，实际为 %s",
					courseID,
					assignmentHandler.receivedCourseID,
				)
			}
		})
	}
}

func TestRouter_GetAssignmentRouteRequiresAuthentication(
	t *testing.T,
) {
	const assignmentID = "77777777-7777-7777-7777-777777777777"

	tests := []struct {
		name          string
		authorization string
		parseErr      error
	}{
		{
			name: "缺少认证信息",
		},
		{
			name:          "认证头格式错误",
			authorization: "Basic test-token",
		},
		{
			name:          "令牌解析失败",
			authorization: "Bearer invalid-token",
			parseErr:      jwt.ErrTokenMalformed,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)

			assignmentHandler := &fakeAssignmentHandler{}

			engine := New(
				zap.NewNop(),
				&fakeAuthHandler{},
				&fakeUserHandler{},
				&fakeCourseHandler{},
				&fakeEnrollmentHandler{},
				&fakeLessonHandler{},
				&fakeLessonProgressHandler{},
				assignmentHandler,
				&fakeConversationHandler{},
				&fakeTokenParser{
					claims: &token.Claims{
						Role: "student",
						RegisteredClaims: jwt.RegisteredClaims{
							Subject: "student-123",
						},
					},
					err: test.parseErr,
				},
			)

			request := httptest.NewRequest(
				http.MethodGet,
				"/api/v1/assignments/"+assignmentID,
				nil,
			)

			if test.authorization != "" {
				request.Header.Set(
					"Authorization",
					test.authorization,
				)
			}

			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)

			if recorder.Code != http.StatusUnauthorized {
				t.Fatalf(
					"预期状态码 401，实际为 %d，响应为 %s",
					recorder.Code,
					recorder.Body.String(),
				)
			}

			if assignmentHandler.getCalled ||
				assignmentHandler.createCalled {
				t.Fatal("认证失败时，不应调用作业处理器")
			}
		})
	}
}

func TestRouter_GetAssignmentRouteWithToken(
	t *testing.T,
) {
	const assignmentID = "77777777-7777-7777-7777-777777777777"

	tests := []struct {
		name   string
		userID string
		role   string
	}{
		{
			name:   "学生认证通过",
			userID: "student-123",
			role:   "student",
		},
		{
			name:   "教师认证通过",
			userID: "teacher-123",
			role:   "teacher",
		},
		{
			name:   "管理员认证通过",
			userID: "admin-123",
			role:   "admin",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)

			assignmentHandler := &fakeAssignmentHandler{}

			engine := New(
				zap.NewNop(),
				&fakeAuthHandler{},
				&fakeUserHandler{},
				&fakeCourseHandler{},
				&fakeEnrollmentHandler{},
				&fakeLessonHandler{},
				&fakeLessonProgressHandler{},
				assignmentHandler,
				&fakeConversationHandler{},
				&fakeTokenParser{
					claims: &token.Claims{
						Role: test.role,
						RegisteredClaims: jwt.RegisteredClaims{
							Subject: test.userID,
						},
					},
				},
			)

			request := httptest.NewRequest(
				http.MethodGet,
				"/api/v1/assignments/"+assignmentID,
				nil,
			)
			request.Header.Set(
				"Authorization",
				"Bearer test-token",
			)

			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)

			if recorder.Code != http.StatusOK {
				t.Fatalf(
					"预期状态码 200，实际为 %d，响应为 %s",
					recorder.Code,
					recorder.Body.String(),
				)
			}

			if !assignmentHandler.getCalled {
				t.Fatal("认证通过后，应当调用作业详情处理器")
			}

			if assignmentHandler.createCalled {
				t.Fatal("详情请求不应调用创建处理器")
			}

			if assignmentHandler.receivedUserID != test.userID {
				t.Fatalf(
					"预期用户编号 %s，实际为 %s",
					test.userID,
					assignmentHandler.receivedUserID,
				)
			}

			if assignmentHandler.receivedAssignmentID != assignmentID {
				t.Fatalf(
					"预期作业编号 %s，实际为 %s",
					assignmentID,
					assignmentHandler.receivedAssignmentID,
				)
			}
		})
	}
}

func TestRouter_ListCourseAssignmentsRouteRequiresAuthentication(t *testing.T) {
	const courseID = "66666666-6666-6666-6666-666666666666"

	tests := []struct {
		name          string
		authorization string
		parseErr      error
	}{
		{
			name: "缺少认证信息",
		},
		{
			name:          "认证头格式错误",
			authorization: "Basic test-token",
		},
		{
			name:          "令牌解析失败",
			authorization: "Bearer invalid-token",
			parseErr:      jwt.ErrTokenMalformed,
		},
		{
			name:          "令牌已经过期",
			authorization: "Bearer expired-token",
			parseErr:      jwt.ErrTokenExpired,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)

			assignmentHandler := &fakeAssignmentHandler{}

			engine := New(
				zap.NewNop(),
				&fakeAuthHandler{},
				&fakeUserHandler{},
				&fakeCourseHandler{},
				&fakeEnrollmentHandler{},
				&fakeLessonHandler{},
				&fakeLessonProgressHandler{},
				assignmentHandler,
				&fakeConversationHandler{},
				&fakeTokenParser{
					claims: &token.Claims{
						Role: "student", // 学生角色。
						RegisteredClaims: jwt.RegisteredClaims{
							Subject: "student-123",
						},
					},
					err: tt.parseErr,
				},
			)

			request := httptest.NewRequest(
				http.MethodGet,
				"/api/v1/courses/"+courseID+"/assignments",
				nil,
			)

			if tt.authorization != "" {
				request.Header.Set(
					"Authorization",
					tt.authorization,
				)
			}

			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)

			if recorder.Code != http.StatusUnauthorized {
				t.Fatalf(
					"预期状态码 401，实际为 %d，响应为 %s",
					recorder.Code,
					recorder.Body.String(),
				)
			}

			if assignmentHandler.listByCourseCalled ||
				assignmentHandler.createCalled ||
				assignmentHandler.getCalled {
				t.Fatal("认证失败时，不应调用任何作业处理方法")
			}
		})
	}
}

func TestRouter_ListCourseAssignmentsRouteWithToken(t *testing.T) {
	const courseID = "66666666-6666-6666-6666-666666666666"

	tests := []struct {
		name   string
		userID string
		role   string
	}{
		{
			name:   "学生认证通过",
			userID: "student-123",
			role:   "student", // 学生。
		},
		{
			name:   "教师认证通过",
			userID: "teacher-123",
			role:   "teacher", // 教师。
		},
		{
			name:   "管理员认证通过",
			userID: "admin-123",
			role:   "admin", // 管理员。
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)

			assignmentHandler := &fakeAssignmentHandler{}

			engine := New(
				zap.NewNop(),
				&fakeAuthHandler{},
				&fakeUserHandler{},
				&fakeCourseHandler{},
				&fakeEnrollmentHandler{},
				&fakeLessonHandler{},
				&fakeLessonProgressHandler{},
				assignmentHandler,
				&fakeConversationHandler{},
				&fakeTokenParser{
					claims: &token.Claims{
						Role: tt.role,
						RegisteredClaims: jwt.RegisteredClaims{
							Subject: tt.userID,
						},
					},
				},
			)

			// 同名查询参数不能覆盖认证用户和路径中的课程编号。
			target := "/api/v1/courses/" + courseID +
				"/assignments?limit=15&offset=5" +
				"&user_id=other-user&course_id=other-course"

			request := httptest.NewRequest(
				http.MethodGet,
				target,
				nil,
			)
			request.Header.Set(
				"Authorization",
				"Bearer test-token",
			)

			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)

			if recorder.Code != http.StatusOK {
				t.Fatalf(
					"预期状态码 200，实际为 %d，响应为 %s",
					recorder.Code,
					recorder.Body.String(),
				)
			}

			if !assignmentHandler.listByCourseCalled {
				t.Fatal("认证通过后，应调用课程作业列表处理器")
			}

			if assignmentHandler.createCalled || assignmentHandler.getCalled {
				t.Fatal("列表请求不应调用创建或详情处理器")
			}

			if assignmentHandler.receivedUserID != tt.userID {
				t.Fatalf(
					"预期用户编号 %s，实际为 %s",
					tt.userID,
					assignmentHandler.receivedUserID,
				)
			}

			if assignmentHandler.receivedCourseID != courseID {
				t.Fatalf(
					"预期课程编号 %s，实际为 %s",
					courseID,
					assignmentHandler.receivedCourseID,
				)
			}

			if assignmentHandler.receivedLimitQuery != "15" ||
				assignmentHandler.receivedOffsetQuery != "5" {
				t.Fatal("分页查询参数没有正确传递到处理器")
			}
		})
	}
}

func TestRouter_UpdateAssignmentRouteRequiresAuthentication(
	t *testing.T,
) {
	const assignmentID = "77777777-7777-7777-7777-777777777777"

	tests := []struct {
		name          string
		authorization string
		parseErr      error
	}{
		{
			name: "缺少认证信息",
		},
		{
			name:          "认证头格式错误",
			authorization: "Basic test-token",
		},
		{
			name:          "令牌解析失败",
			authorization: "Bearer invalid-token",
			parseErr:      jwt.ErrTokenMalformed,
		},
		{
			name:          "令牌已经过期",
			authorization: "Bearer expired-token",
			parseErr:      jwt.ErrTokenExpired,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)

			assignmentHandler := &fakeAssignmentHandler{}

			engine := New(
				zap.NewNop(),
				&fakeAuthHandler{},
				&fakeUserHandler{},
				&fakeCourseHandler{},
				&fakeEnrollmentHandler{},
				&fakeLessonHandler{},
				&fakeLessonProgressHandler{},
				assignmentHandler,
				&fakeConversationHandler{},
				&fakeTokenParser{
					claims: &token.Claims{
						Role: "teacher",
						RegisteredClaims: jwt.RegisteredClaims{
							Subject: "teacher-123",
						},
					},
					err: tt.parseErr,
				},
			)

			request := httptest.NewRequest(
				http.MethodPatch,
				"/api/v1/assignments/"+assignmentID,
				nil,
			)

			if tt.authorization != "" {
				request.Header.Set(
					"Authorization",
					tt.authorization,
				)
			}

			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)

			if recorder.Code != http.StatusUnauthorized {
				t.Fatalf(
					"预期状态码 401，实际为 %d，响应为 %s",
					recorder.Code,
					recorder.Body.String(),
				)
			}

			if assignmentHandler.updateCalled ||
				assignmentHandler.createCalled ||
				assignmentHandler.getCalled ||
				assignmentHandler.listByCourseCalled {
				t.Fatal("认证失败时，不应调用任何作业处理方法")
			}
		})
	}
}

func TestRouter_UpdateAssignmentRouteWithToken(
	t *testing.T,
) {
	const assignmentID = "77777777-7777-7777-7777-777777777777"

	tests := []struct {
		name   string
		userID string
		role   string
	}{
		{
			name:   "学生认证通过",
			userID: "student-123",
			role:   "student",
		},
		{
			name:   "教师认证通过",
			userID: "teacher-123",
			role:   "teacher",
		},
		{
			name:   "管理员认证通过",
			userID: "admin-123",
			role:   "admin",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)

			assignmentHandler := &fakeAssignmentHandler{}

			engine := New(
				zap.NewNop(),
				&fakeAuthHandler{},
				&fakeUserHandler{},
				&fakeCourseHandler{},
				&fakeEnrollmentHandler{},
				&fakeLessonHandler{},
				&fakeLessonProgressHandler{},
				assignmentHandler,
				&fakeConversationHandler{},
				&fakeTokenParser{
					claims: &token.Claims{
						Role: tt.role,
						RegisteredClaims: jwt.RegisteredClaims{
							Subject: tt.userID,
						},
					},
				},
			)

			// 同名查询参数不能覆盖认证用户和路径中的作业编号。
			target := "/api/v1/assignments/" + assignmentID +
				"?user_id=other-user&assignment_id=other-assignment"

			request := httptest.NewRequest(
				http.MethodPatch,
				target,
				nil,
			)
			request.Header.Set(
				"Authorization",
				"Bearer test-token",
			)

			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)

			if recorder.Code != http.StatusOK {
				t.Fatalf(
					"预期状态码 200，实际为 %d，响应为 %s",
					recorder.Code,
					recorder.Body.String(),
				)
			}

			if !assignmentHandler.updateCalled {
				t.Fatal("认证通过后，应当调用作业修改处理器")
			}

			if assignmentHandler.createCalled ||
				assignmentHandler.getCalled ||
				assignmentHandler.listByCourseCalled {
				t.Fatal("修改请求不应调用其他作业处理方法")
			}

			if assignmentHandler.receivedUserID != tt.userID {
				t.Fatalf(
					"预期用户编号 %s，实际为 %s",
					tt.userID,
					assignmentHandler.receivedUserID,
				)
			}

			if assignmentHandler.receivedAssignmentID != assignmentID {
				t.Fatalf(
					"预期作业编号 %s，实际为 %s",
					assignmentID,
					assignmentHandler.receivedAssignmentID,
				)
			}
		})
	}
}

func TestRouter_UpdateAssignmentStatusRouteRequiresAuthentication(
	t *testing.T,
) {
	const assignmentID = "77777777-7777-7777-7777-777777777777"

	tests := []struct {
		name          string
		authorization string
		parseErr      error
	}{
		{
			name: "缺少认证信息",
		},
		{
			name:          "认证头格式错误",
			authorization: "Basic test-token",
		},
		{
			name:          "令牌解析失败",
			authorization: "Bearer invalid-token",
			parseErr:      jwt.ErrTokenMalformed,
		},
		{
			name:          "令牌已经过期",
			authorization: "Bearer expired-token",
			parseErr:      jwt.ErrTokenExpired,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)

			assignmentHandler := &fakeAssignmentHandler{}

			engine := New(
				zap.NewNop(),
				&fakeAuthHandler{},
				&fakeUserHandler{},
				&fakeCourseHandler{},
				&fakeEnrollmentHandler{},
				&fakeLessonHandler{},
				&fakeLessonProgressHandler{},
				assignmentHandler,
				&fakeConversationHandler{},
				&fakeTokenParser{
					claims: &token.Claims{
						Role: "teacher",
						RegisteredClaims: jwt.RegisteredClaims{
							Subject: "teacher-123",
						},
					},
					err: tt.parseErr,
				},
			)

			request := httptest.NewRequest(
				http.MethodPatch,
				"/api/v1/assignments/"+assignmentID+"/status",
				nil,
			)

			if tt.authorization != "" {
				request.Header.Set(
					"Authorization",
					tt.authorization,
				)
			}

			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)

			if recorder.Code != http.StatusUnauthorized {
				t.Fatalf(
					"预期状态码 401，实际为 %d，响应为 %s",
					recorder.Code,
					recorder.Body.String(),
				)
			}

			if assignmentHandler.statusUpdateCalled ||
				assignmentHandler.updateCalled ||
				assignmentHandler.createCalled ||
				assignmentHandler.getCalled ||
				assignmentHandler.listByCourseCalled {
				t.Fatal("认证失败时，不应调用任何作业处理方法")
			}
		})
	}
}

func TestRouter_UpdateAssignmentStatusRouteWithToken(
	t *testing.T,
) {
	const assignmentID = "77777777-7777-7777-7777-777777777777"

	tests := []struct {
		name   string
		userID string
		role   string
	}{
		{
			name:   "学生认证通过",
			userID: "student-123",
			role:   "student",
		},
		{
			name:   "教师认证通过",
			userID: "teacher-123",
			role:   "teacher",
		},
		{
			name:   "管理员认证通过",
			userID: "admin-123",
			role:   "admin",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)

			assignmentHandler := &fakeAssignmentHandler{}

			engine := New(
				zap.NewNop(),
				&fakeAuthHandler{},
				&fakeUserHandler{},
				&fakeCourseHandler{},
				&fakeEnrollmentHandler{},
				&fakeLessonHandler{},
				&fakeLessonProgressHandler{},
				assignmentHandler,
				&fakeConversationHandler{},
				&fakeTokenParser{
					claims: &token.Claims{
						Role: tt.role,
						RegisteredClaims: jwt.RegisteredClaims{
							Subject: tt.userID,
						},
					},
				},
			)

			// 查询参数不能覆盖认证用户或路径中的作业编号。
			target := "/api/v1/assignments/" + assignmentID +
				"/status?user_id=other-user" +
				"&assignment_id=other-assignment"

			request := httptest.NewRequest(
				http.MethodPatch,
				target,
				nil,
			)
			request.Header.Set(
				"Authorization",
				"Bearer test-token",
			)

			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)

			if recorder.Code != http.StatusOK {
				t.Fatalf(
					"预期状态码 200，实际为 %d，响应为 %s",
					recorder.Code,
					recorder.Body.String(),
				)
			}

			if !assignmentHandler.statusUpdateCalled {
				t.Fatal("认证通过后，应调用作业状态处理器")
			}

			if assignmentHandler.updateCalled ||
				assignmentHandler.createCalled ||
				assignmentHandler.getCalled ||
				assignmentHandler.listByCourseCalled {
				t.Fatal("状态请求不应调用其他作业处理方法")
			}

			if assignmentHandler.receivedUserID != tt.userID {
				t.Fatalf(
					"预期用户编号 %s，实际为 %s",
					tt.userID,
					assignmentHandler.receivedUserID,
				)
			}

			if assignmentHandler.receivedAssignmentID != assignmentID {
				t.Fatalf(
					"预期作业编号 %s，实际为 %s",
					assignmentID,
					assignmentHandler.receivedAssignmentID,
				)
			}
		})
	}
}

func TestRouter_SubmitAssignmentRouteRequiresAuthentication(
	t *testing.T,
) {
	const assignmentID = "88888888-8888-4888-8888-888888888888"

	gin.SetMode(gin.TestMode)
	submissionHandler := &fakeSubmissionHandler{}
	engine := New(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		&fakeCourseHandler{},
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeTokenParser{},
		submissionHandler,
	)

	request := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/assignments/"+assignmentID+"/submissions",
		nil,
	)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("预期状态码 401，实际为 %d", recorder.Code)
	}
	if submissionHandler.submitCalled {
		t.Fatal("认证失败时不应调用学生提交处理器")
	}
}

func TestRouter_SubmitAssignmentRouteWithToken(
	t *testing.T,
) {
	const assignmentID = "88888888-8888-4888-8888-888888888888"

	tests := []struct {
		name string

		userID string

		role string
	}{
		{name: "学生认证通过", userID: "student-123", role: "student"},
		{name: "教师认证通过", userID: "teacher-123", role: "teacher"},
		{name: "管理员认证通过", userID: "admin-123", role: "admin"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			submissionHandler := &fakeSubmissionHandler{}
			engine := New(
				zap.NewNop(),
				&fakeAuthHandler{},
				&fakeUserHandler{},
				&fakeCourseHandler{},
				&fakeEnrollmentHandler{},
				&fakeLessonHandler{},
				&fakeLessonProgressHandler{},
				&fakeAssignmentHandler{},
				&fakeConversationHandler{},
				&fakeTokenParser{
					claims: &token.Claims{
						Role: test.role,
						RegisteredClaims: jwt.RegisteredClaims{
							Subject: test.userID,
						},
					},
				},
				submissionHandler,
			)

			request := httptest.NewRequest(
				http.MethodPost,
				"/api/v1/assignments/"+assignmentID+"/submissions",
				nil,
			)
			request.Header.Set("Authorization", "Bearer test-token")
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)

			if recorder.Code != http.StatusCreated {
				t.Fatalf("预期状态码 201，实际为 %d", recorder.Code)
			}
			if !submissionHandler.submitCalled ||
				submissionHandler.receivedUserID != test.userID ||
				submissionHandler.receivedAssignmentID != assignmentID {
				t.Fatal("提交路由没有正确传递认证用户或路径作业编号")
			}
		})
	}
}

func TestRouter_MySubmissionHistoryRouteRequiresAuthentication(
	t *testing.T,
) {
	const assignmentID = "99999999-9999-4999-8999-999999999999"

	gin.SetMode(gin.TestMode)
	submissionHandler := &fakeSubmissionHandler{}
	engine := New(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		&fakeCourseHandler{},
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeTokenParser{},
		submissionHandler,
	)

	request := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/assignments/"+assignmentID+"/submissions/mine",
		nil,
	)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusUnauthorized ||
		submissionHandler.getMineCalled {
		t.Fatal("未认证请求应被拒绝且不调用学生历史处理器")
	}
}

func TestRouter_MySubmissionHistoryRouteWithToken(
	t *testing.T,
) {
	const assignmentID = "99999999-9999-4999-8999-999999999999"

	gin.SetMode(gin.TestMode)
	submissionHandler := &fakeSubmissionHandler{}
	engine := New(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		&fakeCourseHandler{},
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeTokenParser{
			claims: &token.Claims{
				Role: "student",
				RegisteredClaims: jwt.RegisteredClaims{
					Subject: "student-456",
				},
			},
		},
		submissionHandler,
	)

	request := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/assignments/"+assignmentID+
			"/submissions/mine?limit=10&offset=1",
		nil,
	)
	request.Header.Set("Authorization", "Bearer test-token")
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK ||
		!submissionHandler.getMineCalled ||
		submissionHandler.submitCalled ||
		submissionHandler.receivedUserID != "student-456" ||
		submissionHandler.receivedAssignmentID != assignmentID {
		t.Fatal("学生历史路由没有正确认证或传递路径参数")
	}
}

func TestRouter_ManagedSubmissionRoutesRequireAuthentication(
	t *testing.T,
) {
	paths := []string{
		"/api/v1/assignments/33333333-3333-4333-8333-333333333333/submissions",
		"/api/v1/submissions/44444444-4444-4444-8444-444444444444/attempts",
		"/api/v1/submission-attempts/55555555-5555-4555-8555-555555555555",
	}

	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			submissionHandler := &fakeSubmissionHandler{}
			engine := New(
				zap.NewNop(),
				&fakeAuthHandler{},
				&fakeUserHandler{},
				&fakeCourseHandler{},
				&fakeEnrollmentHandler{},
				&fakeLessonHandler{},
				&fakeLessonProgressHandler{},
				&fakeAssignmentHandler{},
				&fakeConversationHandler{},
				&fakeTokenParser{},
				submissionHandler,
			)

			request := httptest.NewRequest(http.MethodGet, path, nil)
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)

			if recorder.Code != http.StatusUnauthorized ||
				submissionHandler.listByAssignmentCalled ||
				submissionHandler.listAttemptsCalled ||
				submissionHandler.getAttemptCalled {
				t.Fatal("未认证请求应被拒绝且不调用管理端提交处理器")
			}
		})
	}
}

func TestRouter_ManagedSubmissionRoutesWithToken(
	t *testing.T,
) {
	tests := []struct {
		name string

		path string

		verify func(*fakeSubmissionHandler) bool
	}{
		{
			name: "作业提交列表",
			path: "/api/v1/assignments/33333333-3333-4333-8333-333333333333/submissions",
			verify: func(fake *fakeSubmissionHandler) bool {
				return fake.listByAssignmentCalled &&
					fake.receivedAssignmentID == "33333333-3333-4333-8333-333333333333"
			},
		},
		{
			name: "逻辑提交历史",
			path: "/api/v1/submissions/44444444-4444-4444-8444-444444444444/attempts",
			verify: func(fake *fakeSubmissionHandler) bool {
				return fake.listAttemptsCalled &&
					fake.receivedSubmissionID == "44444444-4444-4444-8444-444444444444"
			},
		},
		{
			name: "单次提交详情",
			path: "/api/v1/submission-attempts/55555555-5555-4555-8555-555555555555",
			verify: func(fake *fakeSubmissionHandler) bool {
				return fake.getAttemptCalled &&
					fake.receivedAttemptID == "55555555-5555-4555-8555-555555555555"
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			submissionHandler := &fakeSubmissionHandler{}
			engine := New(
				zap.NewNop(),
				&fakeAuthHandler{},
				&fakeUserHandler{},
				&fakeCourseHandler{},
				&fakeEnrollmentHandler{},
				&fakeLessonHandler{},
				&fakeLessonProgressHandler{},
				&fakeAssignmentHandler{},
				&fakeConversationHandler{},
				&fakeTokenParser{
					claims: &token.Claims{
						Role: "teacher",
						RegisteredClaims: jwt.RegisteredClaims{
							Subject: "teacher-789",
						},
					},
				},
				submissionHandler,
			)

			request := httptest.NewRequest(http.MethodGet, test.path, nil)
			request.Header.Set("Authorization", "Bearer test-token")
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)

			if recorder.Code != http.StatusOK ||
				submissionHandler.receivedUserID != "teacher-789" ||
				!test.verify(submissionHandler) {
				t.Fatal("管理端提交路由没有正确认证或传递路径参数")
			}
		})
	}
}

func TestRouter_GradeSubmissionRouteAuthentication(
	t *testing.T,
) {
	const attemptID = "55555555-5555-4555-8555-555555555555"
	path := "/api/v1/submission-attempts/" + attemptID + "/grade"

	t.Run("未认证", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		submissionHandler := &fakeSubmissionHandler{}
		engine := New(
			zap.NewNop(),
			&fakeAuthHandler{},
			&fakeUserHandler{},
			&fakeCourseHandler{},
			&fakeEnrollmentHandler{},
			&fakeLessonHandler{},
			&fakeLessonProgressHandler{},
			&fakeAssignmentHandler{},
			&fakeConversationHandler{},
			&fakeTokenParser{},
			submissionHandler,
		)
		request := httptest.NewRequest(http.MethodPut, path, nil)
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, request)

		if recorder.Code != http.StatusUnauthorized ||
			submissionHandler.gradeAttemptCalled {
			t.Fatal("未认证评分请求应被拦截")
		}
	})

	t.Run("已认证", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		submissionHandler := &fakeSubmissionHandler{}
		engine := New(
			zap.NewNop(),
			&fakeAuthHandler{},
			&fakeUserHandler{},
			&fakeCourseHandler{},
			&fakeEnrollmentHandler{},
			&fakeLessonHandler{},
			&fakeLessonProgressHandler{},
			&fakeAssignmentHandler{},
			&fakeConversationHandler{},
			&fakeTokenParser{
				claims: &token.Claims{
					Role: "teacher",
					RegisteredClaims: jwt.RegisteredClaims{
						Subject: "teacher-grade",
					},
				},
			},
			submissionHandler,
		)
		request := httptest.NewRequest(http.MethodPut, path, nil)
		request.Header.Set("Authorization", "Bearer test-token")
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, request)

		if recorder.Code != http.StatusOK ||
			!submissionHandler.gradeAttemptCalled ||
			submissionHandler.receivedAttemptID != attemptID ||
			submissionHandler.receivedUserID != "teacher-grade" {
			t.Fatal("评分路由没有正确认证或传递路径参数")
		}
	})
}

func TestRouter_PublishGradesRouteAuthentication(
	t *testing.T,
) {
	const assignmentID = "33333333-3333-4333-8333-333333333333"
	path := "/api/v1/assignments/" + assignmentID + "/grades/publish"

	t.Run("未认证", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		submissionHandler := &fakeSubmissionHandler{}
		engine := New(
			zap.NewNop(),
			&fakeAuthHandler{},
			&fakeUserHandler{},
			&fakeCourseHandler{},
			&fakeEnrollmentHandler{},
			&fakeLessonHandler{},
			&fakeLessonProgressHandler{},
			&fakeAssignmentHandler{},
			&fakeConversationHandler{},
			&fakeTokenParser{},
			submissionHandler,
		)
		request := httptest.NewRequest(http.MethodPost, path, nil)
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusUnauthorized ||
			submissionHandler.publishGradesCalled {
			t.Fatal("未认证成绩发布请求应被拦截")
		}
	})

	t.Run("已认证", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		submissionHandler := &fakeSubmissionHandler{}
		engine := New(
			zap.NewNop(),
			&fakeAuthHandler{},
			&fakeUserHandler{},
			&fakeCourseHandler{},
			&fakeEnrollmentHandler{},
			&fakeLessonHandler{},
			&fakeLessonProgressHandler{},
			&fakeAssignmentHandler{},
			&fakeConversationHandler{},
			&fakeTokenParser{
				claims: &token.Claims{
					Role: "teacher",
					RegisteredClaims: jwt.RegisteredClaims{
						Subject: "teacher-publish",
					},
				},
			},
			submissionHandler,
		)
		request := httptest.NewRequest(http.MethodPost, path, nil)
		request.Header.Set("Authorization", "Bearer test-token")
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK ||
			!submissionHandler.publishGradesCalled ||
			submissionHandler.receivedAssignmentID != assignmentID ||
			submissionHandler.receivedUserID != "teacher-publish" {
			t.Fatal("成绩发布路由没有正确认证或传递路径参数")
		}
	})
}

func TestRouter_DownloadAttachmentRouteAuthentication(
	t *testing.T,
) {
	const attachmentID = "88888888-8888-4888-8888-888888888888"
	path := "/api/v1/submission-attachments/" + attachmentID + "/download"

	t.Run("未认证", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		submissionHandler := &fakeSubmissionHandler{}
		engine := New(
			zap.NewNop(),
			&fakeAuthHandler{},
			&fakeUserHandler{},
			&fakeCourseHandler{},
			&fakeEnrollmentHandler{},
			&fakeLessonHandler{},
			&fakeLessonProgressHandler{},
			&fakeAssignmentHandler{},
			&fakeConversationHandler{},
			&fakeTokenParser{},
			submissionHandler,
		)
		request := httptest.NewRequest(http.MethodGet, path, nil)
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusUnauthorized ||
			submissionHandler.downloadAttachmentCalled {
			t.Fatal("未认证附件下载请求应被拦截")
		}
	})

	t.Run("已认证", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		submissionHandler := &fakeSubmissionHandler{}
		engine := New(
			zap.NewNop(),
			&fakeAuthHandler{},
			&fakeUserHandler{},
			&fakeCourseHandler{},
			&fakeEnrollmentHandler{},
			&fakeLessonHandler{},
			&fakeLessonProgressHandler{},
			&fakeAssignmentHandler{},
			&fakeConversationHandler{},
			&fakeTokenParser{
				claims: &token.Claims{
					Role: "student",
					RegisteredClaims: jwt.RegisteredClaims{
						Subject: "student-download",
					},
				},
			},
			submissionHandler,
		)
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Authorization", "Bearer test-token")
		recorder := httptest.NewRecorder()
		engine.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusFound ||
			!submissionHandler.downloadAttachmentCalled ||
			submissionHandler.receivedAttachmentID != attachmentID ||
			submissionHandler.receivedUserID != "student-download" {
			t.Fatal("附件下载路由没有正确认证或传递路径参数")
		}
	})
}

func TestRouter_ConversationRoutesRequireAuthentication(
	t *testing.T,
) {
	const conversationID = "22222222-2222-4222-8222-222222222222"
	const requestID = "request-001"

	tests := []struct {
		name string

		method string

		path string
	}{
		{
			name:   "create_conversation",
			method: http.MethodPost,
			path:   "/api/v1/conversations",
		},
		{
			name:   "list_conversations",
			method: http.MethodGet,
			path:   "/api/v1/conversations?limit=10&offset=20",
		},
		{
			name:   "get_conversation",
			method: http.MethodGet,
			path:   "/api/v1/conversations/" + conversationID,
		},
		{
			name:   "delete_conversation",
			method: http.MethodDelete,
			path:   "/api/v1/conversations/" + conversationID,
		},
		{
			name:   "rename_conversation",
			method: http.MethodPatch,
			path:   "/api/v1/conversations/" + conversationID,
		},
		{
			name:   "ask_conversation",
			method: http.MethodPost,
			path: "/api/v1/conversations/" +
				conversationID +
				"/messages",
		},
		{
			name:   "list_messages",
			method: http.MethodGet,
			path: "/api/v1/conversations/" +
				conversationID +
				"/messages?limit=10&offset=20",
		},
		{
			name:   "get_agent_run",
			method: http.MethodGet,
			path:   "/api/v1/agent-runs/" + requestID,
		},
		{
			name:   "retry_agent_run",
			method: http.MethodPost,
			path:   "/api/v1/agent-runs/" + requestID + "/retries",
		},
	}

	for _, test := range tests {
		test := test

		t.Run(test.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)

			conversationHandler := &fakeConversationHandler{}

			engine := New(
				zap.NewNop(),
				&fakeAuthHandler{},
				&fakeUserHandler{},
				&fakeCourseHandler{},
				&fakeEnrollmentHandler{},
				&fakeLessonHandler{},
				&fakeLessonProgressHandler{},
				&fakeAssignmentHandler{},
				conversationHandler,
				&fakeTokenParser{},
			)

			request := httptest.NewRequest(
				test.method,
				test.path,
				nil,
			)

			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)

			if recorder.Code != http.StatusUnauthorized {
				t.Fatalf(
					"未认证请求预期状态码 401，实际为 %d",
					recorder.Code,
				)
			}

			if conversationHandler.called != "" {
				t.Fatal("未认证请求不应进入会话处理器")
			}
		})
	}
}

func TestRouter_ConversationRoutes(
	t *testing.T,
) {
	const conversationID = "22222222-2222-4222-8222-222222222222"
	const requestID = "request-001"
	const userID = "conversation-route-user"

	tests := []struct {
		name string

		method string

		path string

		expectedOperation string

		expectedStatus int

		expectedConversationID string

		expectedRequestID string

		expectsPagination bool
	}{
		{
			name:              "create_conversation",
			method:            http.MethodPost,
			path:              "/api/v1/conversations",
			expectedOperation: "create",
			expectedStatus:    http.StatusCreated,
		},
		{
			name:              "list_conversations",
			method:            http.MethodGet,
			path:              "/api/v1/conversations?limit=10&offset=20",
			expectedOperation: "list",
			expectedStatus:    http.StatusOK,
			expectsPagination: true,
		},
		{
			name:                   "get_conversation",
			method:                 http.MethodGet,
			path:                   "/api/v1/conversations/" + conversationID,
			expectedOperation:      "get",
			expectedStatus:         http.StatusOK,
			expectedConversationID: conversationID,
		},
		{
			name:                   "delete_conversation",
			method:                 http.MethodDelete,
			path:                   "/api/v1/conversations/" + conversationID,
			expectedOperation:      "delete",
			expectedStatus:         http.StatusOK,
			expectedConversationID: conversationID,
		},
		{
			name:                   "rename_conversation",
			method:                 http.MethodPatch,
			path:                   "/api/v1/conversations/" + conversationID,
			expectedOperation:      "rename",
			expectedStatus:         http.StatusOK,
			expectedConversationID: conversationID,
		},
		{
			name:   "ask_conversation",
			method: http.MethodPost,
			path: "/api/v1/conversations/" +
				conversationID +
				"/messages",
			expectedOperation:      "ask",
			expectedStatus:         http.StatusAccepted,
			expectedConversationID: conversationID,
		},
		{
			name:   "list_messages",
			method: http.MethodGet,
			path: "/api/v1/conversations/" +
				conversationID +
				"/messages?limit=10&offset=20",
			expectedOperation:      "list_messages",
			expectedStatus:         http.StatusOK,
			expectedConversationID: conversationID,
			expectsPagination:      true,
		},
		{
			name:              "get_agent_run",
			method:            http.MethodGet,
			path:              "/api/v1/agent-runs/" + requestID,
			expectedOperation: "get_run",
			expectedStatus:    http.StatusOK,
			expectedRequestID: requestID,
		},
		{
			name:              "retry_agent_run",
			method:            http.MethodPost,
			path:              "/api/v1/agent-runs/" + requestID + "/retries",
			expectedOperation: "retry",
			expectedStatus:    http.StatusAccepted,
			expectedRequestID: requestID,
		},
	}

	for _, test := range tests {
		test := test

		t.Run(test.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)

			conversationHandler := &fakeConversationHandler{}

			engine := New(
				zap.NewNop(),
				&fakeAuthHandler{},
				&fakeUserHandler{},
				&fakeCourseHandler{},
				&fakeEnrollmentHandler{},
				&fakeLessonHandler{},
				&fakeLessonProgressHandler{},
				&fakeAssignmentHandler{},
				conversationHandler,
				&fakeTokenParser{
					claims: &token.Claims{
						Role: "student",
						RegisteredClaims: jwt.RegisteredClaims{
							Subject: userID,
						},
					},
				},
			)

			request := httptest.NewRequest(
				test.method,
				test.path,
				nil,
			)
			request.Header.Set(
				"Authorization",
				"Bearer test-token",
			)

			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)

			if recorder.Code != test.expectedStatus {
				t.Fatalf(
					"预期状态码 %d，实际为 %d",
					test.expectedStatus,
					recorder.Code,
				)
			}

			if conversationHandler.called != test.expectedOperation {
				t.Fatalf(
					"预期调用 %s，实际调用 %s",
					test.expectedOperation,
					conversationHandler.called,
				)
			}

			if conversationHandler.receivedUserID != userID {
				t.Fatal("路由没有传递认证用户上下文")
			}

			if conversationHandler.receivedConversationID !=
				test.expectedConversationID {
				t.Fatalf(
					"会话编号不正确：%s",
					conversationHandler.receivedConversationID,
				)
			}

			if conversationHandler.receivedRequestID !=
				test.expectedRequestID {
				t.Fatalf(
					"请求编号不正确：%s",
					conversationHandler.receivedRequestID,
				)
			}

			if test.expectsPagination &&
				(conversationHandler.receivedLimitQuery != "10" ||
					conversationHandler.receivedOffsetQuery != "20") {
				t.Fatal("分页查询参数没有传递给会话处理器")
			}
		})
	}
}

func TestRouter_AgentRunStreamRouteRequiresAuthentication(t *testing.T) {
	gin.SetMode(gin.TestMode)
	streamHandler := &fakeAgentRunStreamHandler{}
	engine := NewWithAgentRunStream(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		&fakeCourseHandler{},
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		streamHandler,
		&fakeTokenParser{},
	)

	request := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/agent-runs/request-1/stream",
		nil,
	)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusUnauthorized || streamHandler.called {
		t.Fatal("未认证的 AgentRun 流式请求应被认证中间件拦截")
	}
}

func TestRouter_AgentRunStreamRouteWithToken(t *testing.T) {
	const (
		userID    = "stream-route-user"
		requestID = "request-route-1"
	)

	gin.SetMode(gin.TestMode)
	streamHandler := &fakeAgentRunStreamHandler{}
	engine := NewWithAgentRunStream(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		&fakeCourseHandler{},
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		streamHandler,
		&fakeTokenParser{
			claims: &token.Claims{
				Role: "student",
				RegisteredClaims: jwt.RegisteredClaims{
					Subject: userID,
				},
			},
		},
	)

	request := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/agent-runs/"+requestID+"/stream",
		nil,
	)
	request.Header.Set("Authorization", "Bearer test-token")
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK ||
		!streamHandler.called ||
		streamHandler.receivedUserID != userID ||
		streamHandler.receivedRequestID != requestID {
		t.Fatalf("AgentRun 流式路由没有正确认证或传递参数：%+v", streamHandler)
	}
}

func TestRouter_SideInteractionRoutesRequireAuthentication(t *testing.T) {
	sideHandler := &fakeSideInteractionHandler{}
	engine := NewWithAgentRunStreamAndSide(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		&fakeCourseHandler{},
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeAgentRunStreamHandler{},
		sideHandler,
		&fakeTokenParser{},
	)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/side-threads/44444444-4444-4444-8444-444444444444", nil)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusUnauthorized || sideHandler.called != "" {
		t.Fatal("未认证旁路请求应被认证中间件拦截")
	}
}

func TestRouter_SideInteractionRoutesWithToken(t *testing.T) {
	const (
		conversationID = "22222222-2222-4222-8222-222222222222"
		threadID       = "44444444-4444-4444-8444-444444444444"
		interactionID  = "55555555-5555-4555-8555-555555555555"
		requestID      = "side-request"
		userID         = "side-route-user"
	)
	tests := []struct {
		name      string
		method    string
		path      string
		operation string
		status    int
	}{
		{name: "创建线程", method: http.MethodPost, path: "/api/v1/conversations/" + conversationID + "/side-threads", operation: "create_thread", status: http.StatusCreated},
		{name: "线程列表", method: http.MethodGet, path: "/api/v1/conversations/" + conversationID + "/side-threads", operation: "list_threads", status: http.StatusOK},
		{name: "线程详情", method: http.MethodGet, path: "/api/v1/side-threads/" + threadID, operation: "get_thread", status: http.StatusOK},
		{name: "线程删除", method: http.MethodDelete, path: "/api/v1/side-threads/" + threadID, operation: "delete_thread", status: http.StatusOK},
		{name: "创建轮次", method: http.MethodPost, path: "/api/v1/side-threads/" + threadID + "/interactions", operation: "create_interaction", status: http.StatusAccepted},
		{name: "轮次列表", method: http.MethodGet, path: "/api/v1/side-threads/" + threadID + "/interactions", operation: "list_interactions", status: http.StatusOK},
		{name: "轮次详情", method: http.MethodGet, path: "/api/v1/side-interactions/" + interactionID, operation: "get_interaction", status: http.StatusOK},
		{name: "旁路重试", method: http.MethodPost, path: "/api/v1/agent-runs/" + requestID + "/side-retries", operation: "retry_interaction", status: http.StatusAccepted},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sideHandler := &fakeSideInteractionHandler{}
			engine := NewWithAgentRunStreamAndSide(
				zap.NewNop(),
				&fakeAuthHandler{},
				&fakeUserHandler{},
				&fakeCourseHandler{},
				&fakeEnrollmentHandler{},
				&fakeLessonHandler{},
				&fakeLessonProgressHandler{},
				&fakeAssignmentHandler{},
				&fakeConversationHandler{},
				&fakeAgentRunStreamHandler{},
				sideHandler,
				&fakeTokenParser{claims: &token.Claims{Role: "student", RegisteredClaims: jwt.RegisteredClaims{Subject: userID}}},
			)
			request := httptest.NewRequest(test.method, test.path, nil)
			request.Header.Set("Authorization", "Bearer test-token")
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)
			if recorder.Code != test.status || sideHandler.called != test.operation {
				t.Fatalf("旁路路由 %s 接线不正确：%d %s", test.operation, recorder.Code, sideHandler.called)
			}
		})
	}
}

func TestRouter_ReviewSideThreadRoutes(t *testing.T) {
	const (
		conversationID = "22222222-2222-4222-8222-222222222222"
		sessionID      = "66666666-6666-4666-8666-666666666666"
		itemID         = "77777777-7777-4777-8777-777777777777"
		userID         = "side-route-user"
	)
	newEngine := func(sideHandler *fakeSideInteractionHandler, authenticated bool) *gin.Engine {
		parser := &fakeTokenParser{}
		if authenticated {
			parser.claims = &token.Claims{
				Role:             "student",
				RegisteredClaims: jwt.RegisteredClaims{Subject: userID},
			}
		}
		return NewWithAgentRunStreamAndSide(
			zap.NewNop(),
			&fakeAuthHandler{},
			&fakeUserHandler{},
			&fakeCourseHandler{},
			&fakeEnrollmentHandler{},
			&fakeLessonHandler{},
			&fakeLessonProgressHandler{},
			&fakeAssignmentHandler{},
			&fakeConversationHandler{},
			&fakeAgentRunStreamHandler{},
			sideHandler,
			parser,
		)
	}

	// 受控复习入口：路径上的复习会话与题目必须原样落到 Handler 参数上。
	sideHandler := &fakeSideInteractionHandler{}
	engine := newEngine(sideHandler, true)
	request := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/me/review-sessions/"+sessionID+"/items/"+itemID+"/side-threads",
		nil,
	)
	request.Header.Set("Authorization", "Bearer test-token")
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusCreated ||
		sideHandler.called != "create_review_thread" ||
		sideHandler.receivedReviewSessionID != sessionID ||
		sideHandler.receivedReviewItemID != itemID {
		t.Fatalf("复习追问路由接线不正确：%d %+v", recorder.Code, sideHandler)
	}

	// 未认证请求同样要被拦在受控入口之外。
	sideHandler = &fakeSideInteractionHandler{}
	engine = newEngine(sideHandler, false)
	request = httptest.NewRequest(
		http.MethodPost,
		"/api/v1/me/review-sessions/"+sessionID+"/items/"+itemID+"/side-threads",
		nil,
	)
	recorder = httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusUnauthorized || sideHandler.called != "" {
		t.Fatal("未认证的复习追问请求应被认证中间件拦截")
	}

	// 普通旁路入口保持原样：它仍然只认主会话，不会因为新增受控入口而改道。
	sideHandler = &fakeSideInteractionHandler{}
	engine = newEngine(sideHandler, true)
	request = httptest.NewRequest(
		http.MethodPost,
		"/api/v1/conversations/"+conversationID+"/side-threads",
		nil,
	)
	request.Header.Set("Authorization", "Bearer test-token")
	recorder = httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusCreated ||
		sideHandler.called != "create_thread" ||
		sideHandler.receivedConversationID != conversationID ||
		sideHandler.receivedReviewSessionID != "" {
		t.Fatalf("普通旁路入口不应受影响：%d %+v", recorder.Code, sideHandler)
	}
}

func TestRouter_G7MemoryRoutesRequireAuthentication(t *testing.T) {
	gin.SetMode(gin.TestMode)
	pinHandler := &fakeConversationPinHandler{}
	profileHandler := &fakeLearningProfileHandler{}
	learningEventHandler := &fakeLearningEventHandler{}
	engine := NewWithAgentRunStreamAndSideAndHealthAndMemory(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		&fakeCourseHandler{},
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeAgentRunStreamHandler{},
		&fakeSideInteractionHandler{},
		&fakeHealthHandler{},
		pinHandler,
		profileHandler,
		learningEventHandler,
		&fakeTokenParser{},
	)

	paths := []struct {
		method string
		path   string
	}{
		{method: http.MethodGet, path: "/api/v1/conversations/22222222-2222-2222-2222-222222222222/pin"},
		{method: http.MethodPut, path: "/api/v1/conversations/22222222-2222-2222-2222-222222222222/pin"},
		{method: http.MethodDelete, path: "/api/v1/conversations/22222222-2222-2222-2222-222222222222/pin"},
		{method: http.MethodGet, path: "/api/v1/me/learning-profile"},
		{method: http.MethodPatch, path: "/api/v1/me/learning-profile"},
		{method: http.MethodGet, path: "/api/v1/me/learning-events"},
		{method: http.MethodPost, path: "/api/v1/me/learning-events/33333333-3333-3333-3333-333333333333/resolve"},
		{method: http.MethodPost, path: "/api/v1/me/learning-events/33333333-3333-3333-3333-333333333333/restore"},
		{method: http.MethodPost, path: "/api/v1/me/learning-events/33333333-3333-3333-3333-333333333333/dispute"},
		{method: http.MethodDelete, path: "/api/v1/me/learning-events/33333333-3333-3333-3333-333333333333"},
	}

	for _, test := range paths {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			request := httptest.NewRequest(test.method, test.path, nil)
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusUnauthorized {
				t.Fatalf("未认证的 G7 路由应返回 401，实际为 %d", recorder.Code)
			}
		})
	}
}

func TestRouter_G7MemoryRoutesWithToken(t *testing.T) {
	gin.SetMode(gin.TestMode)
	pinHandler := &fakeConversationPinHandler{}
	profileHandler := &fakeLearningProfileHandler{}
	learningEventHandler := &fakeLearningEventHandler{}
	engine := NewWithAgentRunStreamAndSideAndHealthAndMemory(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		&fakeCourseHandler{},
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeAgentRunStreamHandler{},
		&fakeSideInteractionHandler{},
		&fakeHealthHandler{},
		pinHandler,
		profileHandler,
		learningEventHandler,
		&fakeTokenParser{
			claims: &token.Claims{
				Role: "student",
				RegisteredClaims: jwt.RegisteredClaims{
					Subject: "user-123",
				},
			},
		},
	)

	paths := []struct {
		method      string
		path        string
		wantStatus  int
		wantPin     string
		wantProfile string
		wantEvent   string
	}{
		{method: http.MethodGet, path: "/api/v1/conversations/22222222-2222-2222-2222-222222222222/pin", wantStatus: http.StatusOK, wantPin: "get"},
		{method: http.MethodPut, path: "/api/v1/conversations/22222222-2222-2222-2222-222222222222/pin", wantStatus: http.StatusCreated, wantPin: "set"},
		{method: http.MethodDelete, path: "/api/v1/conversations/22222222-2222-2222-2222-222222222222/pin", wantStatus: http.StatusNoContent, wantPin: "remove"},
		{method: http.MethodGet, path: "/api/v1/me/learning-profile", wantStatus: http.StatusOK, wantProfile: "get"},
		{method: http.MethodPatch, path: "/api/v1/me/learning-profile", wantStatus: http.StatusOK, wantProfile: "patch"},
		{method: http.MethodGet, path: "/api/v1/me/learning-events", wantStatus: http.StatusOK, wantEvent: "list"},
		{method: http.MethodPost, path: "/api/v1/me/learning-events/33333333-3333-3333-3333-333333333333/resolve", wantStatus: http.StatusOK, wantEvent: "resolve"},
		{method: http.MethodPost, path: "/api/v1/me/learning-events/33333333-3333-3333-3333-333333333333/restore", wantStatus: http.StatusOK, wantEvent: "restore"},
		{method: http.MethodPost, path: "/api/v1/me/learning-events/33333333-3333-3333-3333-333333333333/dispute", wantStatus: http.StatusOK, wantEvent: "dispute"},
		{method: http.MethodDelete, path: "/api/v1/me/learning-events/33333333-3333-3333-3333-333333333333", wantStatus: http.StatusNoContent, wantEvent: "delete"},
	}

	for _, test := range paths {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			request := httptest.NewRequest(test.method, test.path, nil)
			request.Header.Set("Authorization", "Bearer valid-token")
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)
			if recorder.Code != test.wantStatus {
				t.Fatalf("G7 路由返回 %d，预期 %d", recorder.Code, test.wantStatus)
			}
			if test.wantPin != "" && pinHandler.called != test.wantPin {
				t.Fatalf("Pin 路由没有分发到正确 Handler：%s", pinHandler.called)
			}
			if test.wantPin != "" && pinHandler.conversationID != "22222222-2222-2222-2222-222222222222" {
				t.Fatal("Pin 路由没有传递会话路径参数")
			}
			if test.wantProfile != "" && profileHandler.called != test.wantProfile {
				t.Fatalf("画像路由没有分发到正确 Handler：%s", profileHandler.called)
			}
			if test.wantEvent != "" && learningEventHandler.called != test.wantEvent {
				t.Fatalf("学习事件路由没有分发到正确 Handler：%s", learningEventHandler.called)
			}
			if test.wantEvent != "" && test.wantEvent != "list" &&
				learningEventHandler.eventID != "33333333-3333-3333-3333-333333333333" {
				t.Fatal("学习事件路由没有传递路径事件编号")
			}
		})
	}
}

func TestRouter_ReviewPlanRoutesRequireAuthentication(t *testing.T) {
	gin.SetMode(gin.TestMode)
	reviewPlanHandler := &fakeReviewPlanHandler{}
	engine := NewWithAgentRunStreamAndSideAndHealthAndMemoryAndReviewPlan(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		&fakeCourseHandler{},
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeAgentRunStreamHandler{},
		&fakeSideInteractionHandler{},
		&fakeHealthHandler{},
		&fakeConversationPinHandler{},
		&fakeLearningProfileHandler{},
		&fakeLearningEventHandler{},
		reviewPlanHandler,
		&fakeTokenParser{},
	)

	paths := []struct {
		method string
		path   string
	}{
		{method: http.MethodPost, path: "/api/v1/me/learning-events/33333333-3333-3333-3333-333333333333/review-decision"},
		{method: http.MethodGet, path: "/api/v1/me/reviews/due"},
		{method: http.MethodGet, path: "/api/v1/me/review-plans"},
		{method: http.MethodGet, path: "/api/v1/me/review-plans/44444444-4444-4444-4444-444444444444"},
		{method: http.MethodPost, path: "/api/v1/me/review-plans/44444444-4444-4444-4444-444444444444/pause"},
		{method: http.MethodPost, path: "/api/v1/me/review-plans/44444444-4444-4444-4444-444444444444/resume"},
		{method: http.MethodPost, path: "/api/v1/me/review-plans/44444444-4444-4444-4444-444444444444/snooze"},
		{method: http.MethodDelete, path: "/api/v1/me/review-plans/44444444-4444-4444-4444-444444444444"},
	}

	for _, test := range paths {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			request := httptest.NewRequest(test.method, test.path, nil)
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusUnauthorized {
				t.Fatalf("未认证的复习计划路由应返回 401，实际为 %d", recorder.Code)
			}
			if reviewPlanHandler.called != "" {
				t.Fatalf("未认证请求不得分发到 Handler：%s", reviewPlanHandler.called)
			}
		})
	}
}

func TestRouter_ReviewPlanRoutesWithToken(t *testing.T) {
	gin.SetMode(gin.TestMode)
	reviewPlanHandler := &fakeReviewPlanHandler{}
	engine := NewWithAgentRunStreamAndSideAndHealthAndMemoryAndReviewPlan(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		&fakeCourseHandler{},
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeAgentRunStreamHandler{},
		&fakeSideInteractionHandler{},
		&fakeHealthHandler{},
		&fakeConversationPinHandler{},
		&fakeLearningProfileHandler{},
		&fakeLearningEventHandler{},
		reviewPlanHandler,
		&fakeTokenParser{
			claims: &token.Claims{
				Role: "student",
				RegisteredClaims: jwt.RegisteredClaims{
					Subject: "review-plan-user",
				},
			},
		},
	)

	paths := []struct {
		method    string
		path      string
		operation string
		status    int
	}{
		{method: http.MethodPost, path: "/api/v1/me/learning-events/33333333-3333-3333-3333-333333333333/review-decision", operation: "decide_review", status: http.StatusOK},
		{method: http.MethodGet, path: "/api/v1/me/reviews/due", operation: "list_due", status: http.StatusOK},
		{method: http.MethodGet, path: "/api/v1/me/review-plans", operation: "list", status: http.StatusOK},
		{method: http.MethodGet, path: "/api/v1/me/review-plans/44444444-4444-4444-4444-444444444444", operation: "get", status: http.StatusOK},
		{method: http.MethodPost, path: "/api/v1/me/review-plans/44444444-4444-4444-4444-444444444444/pause", operation: "pause", status: http.StatusOK},
		{method: http.MethodPost, path: "/api/v1/me/review-plans/44444444-4444-4444-4444-444444444444/resume", operation: "resume", status: http.StatusOK},
		{method: http.MethodPost, path: "/api/v1/me/review-plans/44444444-4444-4444-4444-444444444444/snooze", operation: "snooze", status: http.StatusOK},
		{method: http.MethodDelete, path: "/api/v1/me/review-plans/44444444-4444-4444-4444-444444444444", operation: "delete", status: http.StatusNoContent},
	}

	for _, test := range paths {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			request := httptest.NewRequest(test.method, test.path, nil)
			request.Header.Set("Authorization", "Bearer valid-token")
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)
			if recorder.Code != test.status || reviewPlanHandler.called != test.operation {
				t.Fatalf("复习计划路由 %s 接线不正确：%d %s", test.operation, recorder.Code, reviewPlanHandler.called)
			}
			if test.operation == "decide_review" &&
				reviewPlanHandler.eventID != "33333333-3333-3333-3333-333333333333" {
				t.Fatal("复习自评路由没有传递路径事件编号")
			}
			if test.operation != "list" && test.operation != "list_due" &&
				test.operation != "decide_review" &&
				reviewPlanHandler.planID != "44444444-4444-4444-4444-444444444444" {
				t.Fatal("复习计划路由没有传递路径计划编号")
			}
		})
	}
}

type fakeReviewSessionHandler struct {
	called string

	planID string

	sessionID string

	itemID string

	requestID string
}

func (f *fakeReviewSessionHandler) Start(c *gin.Context) {
	f.called = "start"
	f.planID = c.Param("plan_id")
	c.Status(http.StatusAccepted)
}

func (f *fakeReviewSessionHandler) List(c *gin.Context) {
	f.called = "list"
	f.planID = c.Param("plan_id")
	c.Status(http.StatusOK)
}

func (f *fakeReviewSessionHandler) Get(c *gin.Context) {
	f.called = "get"
	f.sessionID = c.Param("session_id")
	c.Status(http.StatusOK)
}

func (f *fakeReviewSessionHandler) SelfAssess(c *gin.Context) {
	f.called = "self_assess"
	f.sessionID = c.Param("session_id")
	c.Status(http.StatusOK)
}

func (f *fakeReviewSessionHandler) Cancel(c *gin.Context) {
	f.called = "cancel"
	f.sessionID = c.Param("session_id")
	c.Status(http.StatusOK)
}

func (f *fakeReviewSessionHandler) SubmitAnswer(c *gin.Context) {
	f.called = "submit_answer"
	f.itemID = c.Param("item_id")
	c.Status(http.StatusAccepted)
}

func (f *fakeReviewSessionHandler) Retry(c *gin.Context) {
	f.called = "retry"
	f.requestID = c.Param("request_id")
	c.Status(http.StatusAccepted)
}

// newReviewSessionRouterFixture 装配带复习会话路由的 Router。
func newReviewSessionRouterFixture(
	reviewSessionHandler ReviewSessionHandler,
	reviewAgentStreamHandler AgentRunStreamHandler,
	tokenParser middleware.TokenParser,
) *gin.Engine {
	gin.SetMode(gin.TestMode)

	return NewWithAgentRunStreamAndSideAndHealthAndMemoryAndReviewPlanAndReviewSession(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		&fakeCourseHandler{},
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeAgentRunStreamHandler{},
		&fakeSideInteractionHandler{},
		&fakeHealthHandler{},
		&fakeConversationPinHandler{},
		&fakeLearningProfileHandler{},
		&fakeLearningEventHandler{},
		&fakeReviewPlanHandler{},
		reviewAgentStreamHandler,
		reviewSessionHandler,
		tokenParser,
	)
}

func TestRouter_ReviewSessionRoutesRequireAuthentication(t *testing.T) {
	reviewSessionHandler := &fakeReviewSessionHandler{}
	engine := newReviewSessionRouterFixture(
		reviewSessionHandler,
		nil,
		&fakeTokenParser{},
	)

	paths := []struct {
		method string
		path   string
	}{
		{method: http.MethodPost, path: "/api/v1/me/review-plans/44444444-4444-4444-4444-444444444444/sessions"},
		{method: http.MethodGet, path: "/api/v1/me/review-plans/44444444-4444-4444-4444-444444444444/sessions"},
		{method: http.MethodGet, path: "/api/v1/me/review-sessions/55555555-5555-5555-5555-555555555555"},
		{method: http.MethodPost, path: "/api/v1/me/review-sessions/55555555-5555-5555-5555-555555555555/self-assessment"},
		{method: http.MethodPost, path: "/api/v1/me/review-sessions/55555555-5555-5555-5555-555555555555/cancel"},
		{method: http.MethodPost, path: "/api/v1/me/review-items/66666666-6666-6666-6666-666666666666/answer"},
		{method: http.MethodPost, path: "/api/v1/agent-runs/request-review-1/review-retries"},
	}

	for _, test := range paths {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			request := httptest.NewRequest(test.method, test.path, nil)
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)

			if recorder.Code != http.StatusUnauthorized {
				t.Fatalf("未认证的复习会话路由应返回 401，实际为 %d", recorder.Code)
			}
			if reviewSessionHandler.called != "" {
				t.Fatalf("未认证请求不得分发到 Handler：%s", reviewSessionHandler.called)
			}
		})
	}
}

func TestRouter_ReviewSessionRoutesWithToken(t *testing.T) {
	const (
		planID    = "44444444-4444-4444-4444-444444444444"
		sessionID = "55555555-5555-5555-5555-555555555555"
		itemID    = "66666666-6666-6666-6666-666666666666"
		requestID = "request-review-1"
	)

	reviewSessionHandler := &fakeReviewSessionHandler{}
	engine := newReviewSessionRouterFixture(
		reviewSessionHandler,
		nil,
		&fakeTokenParser{
			claims: &token.Claims{
				Role: "student",
				RegisteredClaims: jwt.RegisteredClaims{
					Subject: "review-session-user",
				},
			},
		},
	)

	paths := []struct {
		method    string
		path      string
		operation string
		status    int
	}{
		{method: http.MethodPost, path: "/api/v1/me/review-plans/" + planID + "/sessions", operation: "start", status: http.StatusAccepted},
		{method: http.MethodGet, path: "/api/v1/me/review-plans/" + planID + "/sessions", operation: "list", status: http.StatusOK},
		{method: http.MethodGet, path: "/api/v1/me/review-sessions/" + sessionID, operation: "get", status: http.StatusOK},
		{method: http.MethodPost, path: "/api/v1/me/review-sessions/" + sessionID + "/self-assessment", operation: "self_assess", status: http.StatusOK},
		{method: http.MethodPost, path: "/api/v1/me/review-sessions/" + sessionID + "/cancel", operation: "cancel", status: http.StatusOK},
		{method: http.MethodPost, path: "/api/v1/me/review-items/" + itemID + "/answer", operation: "submit_answer", status: http.StatusAccepted},
		{method: http.MethodPost, path: "/api/v1/agent-runs/" + requestID + "/review-retries", operation: "retry", status: http.StatusAccepted},
	}

	for _, test := range paths {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			request := httptest.NewRequest(test.method, test.path, nil)
			request.Header.Set("Authorization", "Bearer valid-token")
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)

			if recorder.Code != test.status ||
				reviewSessionHandler.called != test.operation {
				t.Fatalf(
					"复习会话路由 %s 接线不正确：%d %s",
					test.operation,
					recorder.Code,
					reviewSessionHandler.called,
				)
			}

			switch test.operation {
			case "start", "list":
				if reviewSessionHandler.planID != planID {
					t.Fatal("复习会话路由没有传递路径计划编号")
				}
			case "submit_answer":
				if reviewSessionHandler.itemID != itemID {
					t.Fatal("复习作答路由没有传递路径题目编号")
				}
			case "retry":
				if reviewSessionHandler.requestID != requestID {
					t.Fatal("复习重试路由没有传递路径请求编号")
				}
			default:
				if reviewSessionHandler.sessionID != sessionID {
					t.Fatal("复习会话路由没有传递路径会话编号")
				}
			}
		})
	}
}

// TestRouter_ReviewSessionIsolationFromConversations 验证复习资源不挂普通会话路由。
//
// 复习会话有自己的 conversation_type=review 底层隔离（任务 9）；这一层要保证的是
// 公开入口不重合：普通会话语义不变，复习会话也不能通过会话编号访问。
func TestRouter_ReviewSessionIsolationFromConversations(t *testing.T) {
	conversationHandler := &fakeConversationHandler{}
	reviewSessionHandler := &fakeReviewSessionHandler{}
	gin.SetMode(gin.TestMode)

	engine := NewWithAgentRunStreamAndSideAndHealthAndMemoryAndReviewPlanAndReviewSession(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		&fakeCourseHandler{},
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		conversationHandler,
		&fakeAgentRunStreamHandler{},
		&fakeSideInteractionHandler{},
		&fakeHealthHandler{},
		&fakeConversationPinHandler{},
		&fakeLearningProfileHandler{},
		&fakeLearningEventHandler{},
		&fakeReviewPlanHandler{},
		nil,
		reviewSessionHandler,
		&fakeTokenParser{
			claims: &token.Claims{
				Role: "student",
				RegisteredClaims: jwt.RegisteredClaims{
					Subject: "review-session-user",
				},
			},
		},
	)

	conversationRoutes := []struct {
		method    string
		path      string
		operation string
	}{
		{method: http.MethodPost, path: "/api/v1/conversations", operation: "create"},
		{method: http.MethodGet, path: "/api/v1/conversations", operation: "list"},
		{method: http.MethodGet, path: "/api/v1/conversations/55555555-5555-5555-5555-555555555555", operation: "get"},
		{method: http.MethodDelete, path: "/api/v1/conversations/55555555-5555-5555-5555-555555555555", operation: "delete"},
	}

	for _, test := range conversationRoutes {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			conversationHandler.called = ""
			reviewSessionHandler.called = ""

			request := httptest.NewRequest(test.method, test.path, nil)
			request.Header.Set("Authorization", "Bearer valid-token")
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)

			if conversationHandler.called != test.operation {
				t.Fatalf(
					"普通会话路由被改写：期望 %s，实际 %s",
					test.operation,
					conversationHandler.called,
				)
			}
			if reviewSessionHandler.called != "" {
				t.Fatalf("普通会话路由不得进入复习处理器：%s", reviewSessionHandler.called)
			}
		})
	}

	// 复习会话没有会话编号入口：会话命名空间下不存在复习子资源。
	request := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/conversations/55555555-5555-5555-5555-555555555555/review-sessions",
		nil,
	)
	request.Header.Set("Authorization", "Bearer valid-token")
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusNotFound {
		t.Fatalf("会话命名空间下不应存在复习路由，实际为 %d", recorder.Code)
	}
}

// TestRouter_ReviewAgentStreamPrefersReviewHandler 验证统一流式地址的优先级。
func TestRouter_ReviewAgentStreamPrefersReviewHandler(t *testing.T) {
	const requestID = "request-review-stream"

	genericStreamHandler := &fakeAgentRunStreamHandler{}
	reviewStreamHandler := &fakeAgentRunStreamHandler{}
	engine := newReviewSessionRouterFixture(
		&fakeReviewSessionHandler{},
		reviewStreamHandler,
		&fakeTokenParser{
			claims: &token.Claims{
				Role: "student",
				RegisteredClaims: jwt.RegisteredClaims{
					Subject: "review-stream-user",
				},
			},
		},
	)

	request := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/agent-runs/"+requestID+"/stream",
		nil,
	)
	request.Header.Set("Authorization", "Bearer valid-token")
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK || !reviewStreamHandler.called {
		t.Fatalf("复习分流处理器没有被挂上统一地址：%+v", reviewStreamHandler)
	}
	if reviewStreamHandler.receivedRequestID != requestID {
		t.Fatalf("流式路由没有传递路径请求编号：%+v", reviewStreamHandler)
	}
	if genericStreamHandler.called {
		t.Fatal("分流处理器在场时不应同时挂通用处理器")
	}
}

// fakeSessionLookup 是数据库会话查询的假实现。
type fakeSessionLookup struct {
	principal *repository.AuthSessionPrincipal
	err       error

	calls int

	gotUserID    string
	gotSessionID string
}

// GetSessionForAuth 模拟按用户与会话编号取回会话事实。
func (f *fakeSessionLookup) GetSessionForAuth(
	ctx context.Context,
	userID string,
	sessionID string,
) (*repository.AuthSessionPrincipal, error) {

	f.calls++

	f.gotUserID = userID
	f.gotSessionID = sessionID

	if f.err != nil {
		return nil, f.err
	}

	return f.principal, nil
}

// 会话认证测试使用的编号：中间件要求会话编号是 uuid 文本形式。
const (
	testSessionAuthUserID = "11111111-1111-4111-8111-111111111111"

	testSessionAuthSessionID = "22222222-2222-4222-8222-222222222222"
)

// newSessionAuthClaims 构造一份带会话编号的令牌声明。
func newSessionAuthClaims() *token.Claims {

	return &token.Claims{
		Role: "student",

		SessionID: testSessionAuthSessionID,

		RegisteredClaims: jwt.RegisteredClaims{
			Subject: testSessionAuthUserID,
		},
	}
}

// newActiveSessionPrincipal 构造一条仍然有效、状态正常的会话查询结果。
func newActiveSessionPrincipal() *repository.AuthSessionPrincipal {

	now := time.Now()

	return &repository.AuthSessionPrincipal{
		Session: model.AuthSession{
			ID: testSessionAuthSessionID,

			UserID: testSessionAuthUserID,

			CreatedAt: now.Add(-time.Minute),

			ExpiresAt: now.Add(time.Hour),
		},

		Role: "student",

		Status: model.UserStatusActive,

		ObservedAt: now,
	}
}

// newSessionAuthRouterFixture 用生产入口装配带数据库会话认证的 Router。
func newSessionAuthRouterFixture(
	authHandler AuthHandler,
	userHandler UserHandler,
	tokenParser middleware.TokenParser,
	sessionLookup middleware.SessionLookup,
) (*gin.Engine, error) {

	gin.SetMode(gin.TestMode)

	return NewWithSessionAuth(
		zap.NewNop(),
		authHandler,
		userHandler,
		&fakeCourseHandler{},
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeAgentRunStreamHandler{},
		&fakeSideInteractionHandler{},
		&fakeHealthHandler{},
		&fakeConversationPinHandler{},
		&fakeLearningProfileHandler{},
		&fakeLearningEventHandler{},
		&fakeReviewPlanHandler{},
		nil,
		nil,
		&fakeAIImageHandler{},
		&fakeImageClarificationHandler{},
		tokenParser,
		sessionLookup,
	)
}

// newSessionAuthRouterWithAIImage 用生产入口装配 Router，图片处理器由调用方给出。
//
// 传 nil 用来验证"图片处理器缺失时构造失败"；其余依赖一律用合法假对象，
// 这样构造失败的原因只可能是图片处理器本身。传入假对象时返回值里能取到
// 同一个指针，调用方据此断言三条路由各自接到了哪个方法。日志器、令牌解析器与
// 会话查询都由调用方传入，便于分别构造"令牌无效"和"会话无效"两族用例。
func newSessionAuthRouterWithAIImage(
	logger *zap.Logger,
	imageHandler AIImageHandler,
	tokenParser middleware.TokenParser,
	sessionLookup middleware.SessionLookup,
) (*gin.Engine, error) {

	gin.SetMode(gin.TestMode)

	return NewWithSessionAuth(
		logger,
		&fakeAuthHandler{},
		&fakeUserHandler{},
		&fakeCourseHandler{},
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeAgentRunStreamHandler{},
		&fakeSideInteractionHandler{},
		&fakeHealthHandler{},
		&fakeConversationPinHandler{},
		&fakeLearningProfileHandler{},
		&fakeLearningEventHandler{},
		&fakeReviewPlanHandler{},
		nil,
		nil,
		imageHandler,
		&fakeImageClarificationHandler{},
		tokenParser,
		sessionLookup,
		&fakeSubmissionHandler{},
	)
}

// TestRouterSessionAuth_RejectsMissingDependencies 验证生产入口拒绝空依赖。
//
// 空的会话查询或空的令牌解析器都要在装配时就报错：否则只有请求真正到来时才会因为
// 空指针崩溃，而那时已经没有任何上下文能说明是哪一处装配漏了。
func TestRouterSessionAuth_RejectsMissingDependencies(
	t *testing.T,
) {

	tokenParser := &fakeTokenParser{
		claims: newSessionAuthClaims(),
	}

	sessionLookup := &fakeSessionLookup{
		principal: newActiveSessionPrincipal(),
	}

	cases := []struct {
		name string

		tokenParser middleware.TokenParser

		sessionLookup middleware.SessionLookup

		expectedError bool
	}{
		{
			name: "缺少令牌解析器",

			sessionLookup: sessionLookup,

			expectedError: true,
		},
		{
			name: "缺少会话查询",

			tokenParser: tokenParser,

			expectedError: true,
		},
		{
			name: "两个依赖都缺少",

			expectedError: true,
		},
		{
			name: "依赖齐全",

			tokenParser: tokenParser,

			sessionLookup: sessionLookup,
		},
	}

	for _, test := range cases {

		t.Run(
			test.name,
			func(t *testing.T) {

				engine, err := newSessionAuthRouterFixture(
					&fakeAuthHandler{},
					&fakeUserHandler{},
					test.tokenParser,
					test.sessionLookup,
				)

				if test.expectedError {

					if err == nil {

						t.Fatal(
							"依赖缺失时必须返回装配错误",
						)
					}

					if engine != nil {

						t.Fatal(
							"装配失败时不得返回可用路由",
						)
					}

					return
				}

				if err != nil {

					t.Fatalf(
						"依赖齐全时不应报错，实际 %v",
						err,
					)
				}

				if engine == nil {

					t.Fatal(
						"依赖齐全时必须返回路由",
					)
				}
			},
		)
	}
}

// TestRouterSessionAuth_ProtectedRouteUsesSession 验证受保护路由按库中会话放行。
func TestRouterSessionAuth_ProtectedRouteUsesSession(
	t *testing.T,
) {

	userHandler := &fakeUserHandler{}

	sessionLookup := &fakeSessionLookup{
		principal: newActiveSessionPrincipal(),
	}

	engine, err := newSessionAuthRouterFixture(
		&fakeAuthHandler{},
		userHandler,
		&fakeTokenParser{
			claims: newSessionAuthClaims(),
		},
		sessionLookup,
	)

	if err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/me",
		nil,
	)

	request.Header.Set(
		"Authorization",
		"Bearer session-token",
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {

		t.Fatalf(
			"预期放行，实际状态码 %d",
			recorder.Code,
		)
	}

	if !userHandler.meCalled {

		t.Fatal(
			"放行后必须继续调用业务处理器",
		)
	}

	// 查库用的必须是令牌里的用户与会话编号，而不是任何来自请求体的输入。
	if sessionLookup.calls != 1 {

		t.Fatalf(
			"预期查库 1 次，实际 %d 次",
			sessionLookup.calls,
		)
	}

	if sessionLookup.gotUserID != testSessionAuthUserID ||
		sessionLookup.gotSessionID != testSessionAuthSessionID {

		t.Fatal(
			"查库用的用户与会话编号必须来自令牌声明",
		)
	}
}

// TestRouterSessionAuth_RejectsInvalidSession 验证库中会话无效时拒绝且不触达业务层。
func TestRouterSessionAuth_RejectsInvalidSession(
	t *testing.T,
) {

	now := time.Now()

	cases := []struct {
		name string

		sessionLookup *fakeSessionLookup

		expectedStatus int
		expectedCode   string
	}{
		{
			name: "会话不存在、已撤销或已过期",

			sessionLookup: &fakeSessionLookup{
				err: repository.ErrAuthSessionNotFound,
			},

			expectedStatus: http.StatusUnauthorized,
			expectedCode:   "session_invalid",
		},
		{
			name: "查询结果不属于令牌声明的会话",

			sessionLookup: &fakeSessionLookup{
				principal: &repository.AuthSessionPrincipal{
					Session: model.AuthSession{
						ID: "33333333-3333-4333-8333-333333333333",

						UserID: testSessionAuthUserID,

						ExpiresAt: now.Add(time.Hour),
					},

					Role: "student",

					Status: model.UserStatusActive,

					ObservedAt: now,
				},
			},

			expectedStatus: http.StatusUnauthorized,
			expectedCode:   "session_invalid",
		},
		{
			name: "查询失败必须失败关闭",

			sessionLookup: &fakeSessionLookup{
				err: errors.New("测试用会话查询失败"),
			},

			expectedStatus: http.StatusServiceUnavailable,
			expectedCode:   "auth_unavailable",
		},
	}

	for _, test := range cases {

		t.Run(
			test.name,
			func(t *testing.T) {

				userHandler := &fakeUserHandler{}

				engine, err := newSessionAuthRouterFixture(
					&fakeAuthHandler{},
					userHandler,
					&fakeTokenParser{
						claims: newSessionAuthClaims(),
					},
					test.sessionLookup,
				)

				if err != nil {
					t.Fatal(err)
				}

				request := httptest.NewRequest(
					http.MethodGet,
					"/api/v1/me",
					nil,
				)

				request.Header.Set(
					"Authorization",
					"Bearer session-token",
				)

				recorder := httptest.NewRecorder()

				engine.ServeHTTP(recorder, request)

				if recorder.Code != test.expectedStatus {

					t.Fatalf(
						"预期状态码 %d，实际 %d",
						test.expectedStatus,
						recorder.Code,
					)
				}

				if !strings.Contains(
					recorder.Body.String(),
					test.expectedCode,
				) {

					t.Fatalf(
						"预期错误码 %s，实际响应 %s",
						test.expectedCode,
						recorder.Body.String(),
					)
				}

				if userHandler.meCalled {

					t.Fatal(
						"会话校验失败时不得触达业务处理器",
					)
				}
			},
		)
	}
}

// TestRouterSessionAuth_PublicRoutesStayPublic 验证公开路由不受会话认证影响。
//
// 刷新是公开路由但不是无认证路由：处理器自己校验来源与 CSRF，因此它不能挂在
// 会话认证中间件后面（那是给带访问令牌的请求用的）。
func TestRouterSessionAuth_PublicRoutesStayPublic(
	t *testing.T,
) {

	authHandler := &fakeAuthHandler{}

	sessionLookup := &fakeSessionLookup{
		principal: newActiveSessionPrincipal(),
	}

	engine, err := newSessionAuthRouterFixture(
		authHandler,
		&fakeUserHandler{},
		&fakeTokenParser{
			claims: newSessionAuthClaims(),
		},
		sessionLookup,
	)

	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string

		method string
		path   string

		expectedStatus int
	}{
		{
			name: "注册",

			method: http.MethodPost,
			path:   "/api/v1/auth/register",

			expectedStatus: http.StatusCreated,
		},
		{
			name: "登录",

			method: http.MethodPost,
			path:   "/api/v1/auth/login",

			expectedStatus: http.StatusOK,
		},
		{
			name: "刷新",

			method: http.MethodPost,
			path:   "/api/v1/auth/refresh",

			expectedStatus: http.StatusOK,
		},
		{
			name: "健康检查",

			method: http.MethodGet,
			path:   "/health",

			expectedStatus: http.StatusOK,
		},
	}

	for _, test := range cases {

		t.Run(
			test.name,
			func(t *testing.T) {

				request := httptest.NewRequest(
					test.method,
					test.path,
					nil,
				)

				recorder := httptest.NewRecorder()

				engine.ServeHTTP(recorder, request)

				if recorder.Code != test.expectedStatus {

					t.Fatalf(
						"预期状态码 %d，实际 %d",
						test.expectedStatus,
						recorder.Code,
					)
				}

				if sessionLookup.calls != 0 {

					t.Fatal(
						"公开路由不得查会话",
					)
				}
			},
		)
	}

	if !authHandler.refreshCalled {

		t.Fatal(
			"刷新请求必须到达认证处理器",
		)
	}
}

// TestRouterSessionAuth_RejectsTokenWithoutSessionID 验证没有会话编号的令牌被拒绝。
//
// 旧式令牌只带角色与用户：数据库会话认证必须以会话编号定位会话，因此这类令牌
// 在查库之前就被拒绝，也不该被当成"仅凭签名有效"而放行。
func TestRouterSessionAuth_RejectsTokenWithoutSessionID(
	t *testing.T,
) {

	sessionLookup := &fakeSessionLookup{
		principal: newActiveSessionPrincipal(),
	}

	engine, err := newSessionAuthRouterFixture(
		&fakeAuthHandler{},
		&fakeUserHandler{},
		&fakeTokenParser{
			claims: &token.Claims{
				Role: "student",

				RegisteredClaims: jwt.RegisteredClaims{
					Subject: testSessionAuthUserID,
				},
			},
		},
		sessionLookup,
	)

	if err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/me",
		nil,
	)

	request.Header.Set(
		"Authorization",
		"Bearer legacy-token",
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusUnauthorized {

		t.Fatalf(
			"预期状态码 %d，实际 %d",
			http.StatusUnauthorized,
			recorder.Code,
		)
	}

	if sessionLookup.calls != 0 {

		t.Fatal(
			"没有会话编号的令牌不必查库",
		)
	}
}

// 任务 6 的路由测试：退出与改密码都挂在严格会话认证之后。
//
// 令牌只用来定位会话，放行与否由库中的会话状态决定，因此这里要固定的是两件事：
// 三条新路由确实走严格会话认证，以及撤销一旦提交，下一次请求就必须看到它。请求体
// 校验、错误码映射与 Cookie 清除由 handler、service 包的单测覆盖，不在这里重复。
const (
	testSessionSecurityUserID = "66666666-6666-4666-8666-666666666666"

	testSessionSecuritySessionID = "77777777-7777-4777-8777-777777777777"

	// 同一用户的另一枚令牌：退出当前会话不得牵连它。
	testSessionSecuritySiblingSessionID = "88888888-8888-4888-8888-888888888888"

	testSessionSecurityOtherUserID = "99999999-9999-4999-8999-999999999999"

	testSessionSecurityOtherSessionID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"

	testSessionSecurityToken = "session-security-token"

	testSessionSecuritySiblingToken = "session-security-sibling-token"

	testSessionSecurityOtherToken = "session-security-other-token"
)

// sessionSecurityRoute 描述任务 6 的一条受保护路由。
type sessionSecurityRoute struct {
	name string

	path string

	// handlerCalled 读取该路由应当触达的处理器是否被调用。
	handlerCalled func(*fakeAuthHandler) bool
}

// sessionSecurityRoutes 返回任务 6 新增的三条受保护路由。
func sessionSecurityRoutes() []sessionSecurityRoute {

	return []sessionSecurityRoute{
		{
			name: "退出当前会话",

			path: "/api/v1/auth/logout",

			handlerCalled: func(fake *fakeAuthHandler) bool {

				return fake.logoutCalled
			},
		},
		{
			name: "退出全部会话",

			path: "/api/v1/auth/logout-all",

			handlerCalled: func(fake *fakeAuthHandler) bool {

				return fake.logoutAllCalled
			},
		},
		{
			name: "修改密码",

			path: "/api/v1/me/password",

			handlerCalled: func(fake *fakeAuthHandler) bool {

				return fake.changePasswordCalled
			},
		},
	}
}

// fakeSessionSecurityTokenParser 按令牌原文返回各自的声明。
//
// 退出与改密的验证需要"同一用户的两枚令牌"和"另一个用户的令牌"同时在场，因此解析
// 必须按令牌区分；一律返回同一份声明会让"撤销只影响该会话"无从验证。
type fakeSessionSecurityTokenParser struct {
	claimsByToken map[string]*token.Claims
}

// Parse 返回令牌对应的声明，未知令牌按解析失败处理。
func (f *fakeSessionSecurityTokenParser) Parse(
	tokenString string,
) (*token.Claims, error) {

	claims, known := f.claimsByToken[tokenString]

	if !known {

		return nil, errors.New(
			"测试用未知令牌",
		)
	}

	return claims, nil
}

// newSessionSecurityClaims 构造一份指向指定用户与会话的令牌声明。
func newSessionSecurityClaims(
	userID string,
	sessionID string,
) *token.Claims {

	return &token.Claims{
		Role: "student",

		SessionID: sessionID,

		RegisteredClaims: jwt.RegisteredClaims{
			Subject: userID,
		},
	}
}

// newActiveSessionSecurityPrincipal 构造一条仍然有效的会话查询结果。
func newActiveSessionSecurityPrincipal(
	userID string,
	sessionID string,
) *repository.AuthSessionPrincipal {

	now := time.Now()

	return &repository.AuthSessionPrincipal{
		Session: model.AuthSession{
			ID: sessionID,

			UserID: userID,

			CreatedAt: now.Add(-time.Minute),

			ExpiresAt: now.Add(time.Hour),
		},

		Role: "student",

		Status: model.UserStatusActive,

		ObservedAt: now,
	}
}

// fakeSessionSecurityStore 模拟库中会话的撤销状态。
//
// 撤销就是把行的 revoked_at 写上去，与真实仓储一致：被撤销的会话仍然查得到，由中间件
// 按 revoked_at 拒绝，而不是伪装成"不存在"。测试在单协程内串行访问，不加并发保护。
type fakeSessionSecurityStore struct {
	principals map[string]*repository.AuthSessionPrincipal

	err error
}

// GetSessionForAuth 按会话编号取回会话事实。
//
// 用户与会话对不上时与不存在同样处理：真实查询带 user_id 条件，返回的是"查不到"。
func (f *fakeSessionSecurityStore) GetSessionForAuth(
	ctx context.Context,
	userID string,
	sessionID string,
) (*repository.AuthSessionPrincipal, error) {

	if f.err != nil {

		return nil, f.err
	}

	principal, known := f.principals[sessionID]

	if !known || principal.Session.UserID != userID {

		return nil, repository.ErrAuthSessionNotFound
	}

	// 返回副本：调用方改不动库中状态，下一枚请求读到的仍是库里的值。
	copied := *principal

	return &copied, nil
}

// revoke 把一枚会话标记为已撤销，等同于退出当前会话提交的改动。
func (f *fakeSessionSecurityStore) revoke(
	sessionID string,
) {

	principal, known := f.principals[sessionID]

	if !known {

		return
	}

	revokedAt := time.Now()

	principal.Session.RevokedAt = &revokedAt
}

// revokeAllForUser 撤销一个用户的全部会话，等同于退出全部会话与改密码提交的改动。
func (f *fakeSessionSecurityStore) revokeAllForUser(
	userID string,
) {

	for _, principal := range f.principals {

		if principal.Session.UserID != userID {

			continue
		}

		revokedAt := time.Now()

		principal.Session.RevokedAt = &revokedAt
	}
}

// newSessionSecurityStore 构造三条会话都在有效期内的库状态。
func newSessionSecurityStore() *fakeSessionSecurityStore {

	return &fakeSessionSecurityStore{
		principals: map[string]*repository.AuthSessionPrincipal{
			testSessionSecuritySessionID: newActiveSessionSecurityPrincipal(
				testSessionSecurityUserID,
				testSessionSecuritySessionID,
			),

			testSessionSecuritySiblingSessionID: newActiveSessionSecurityPrincipal(
				testSessionSecurityUserID,
				testSessionSecuritySiblingSessionID,
			),

			testSessionSecurityOtherSessionID: newActiveSessionSecurityPrincipal(
				testSessionSecurityOtherUserID,
				testSessionSecurityOtherSessionID,
			),
		},
	}
}

// newSessionSecurityTokenParser 为三条测试会话各签发一枚可解析的令牌。
func newSessionSecurityTokenParser() *fakeSessionSecurityTokenParser {

	return &fakeSessionSecurityTokenParser{
		claimsByToken: map[string]*token.Claims{
			testSessionSecurityToken: newSessionSecurityClaims(
				testSessionSecurityUserID,
				testSessionSecuritySessionID,
			),

			testSessionSecuritySiblingToken: newSessionSecurityClaims(
				testSessionSecurityUserID,
				testSessionSecuritySiblingSessionID,
			),

			testSessionSecurityOtherToken: newSessionSecurityClaims(
				testSessionSecurityOtherUserID,
				testSessionSecurityOtherSessionID,
			),
		},
	}
}

// requireSessionSecurityStatus 用指定令牌请求 /me 并断言状态码。
func requireSessionSecurityStatus(
	t *testing.T,
	engine *gin.Engine,
	token string,
	expectedStatus int,
) {

	t.Helper()

	request := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/me",
		nil,
	)

	request.Header.Set(
		"Authorization",
		"Bearer "+token,
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(recorder, request)

	if recorder.Code != expectedStatus {

		t.Fatalf(
			"预期 /me 返回 %d，实际 %d",
			expectedStatus,
			recorder.Code,
		)
	}
}

// TestRouterSessionSecurity_RoutesRequireSession 验证三条新路由都要求有效会话。
//
// 放行与否只能由库中的会话决定：没有令牌、令牌有效但会话已撤销、查询失败三种情况都
// 不得触达处理器，只有会话仍然有效时才交出请求。
func TestRouterSessionSecurity_RoutesRequireSession(
	t *testing.T,
) {

	cases := []struct {
		name string

		authorization string

		revokeBefore bool
		lookupError  bool

		expectedStatus int
		expectedCode   string

		expectedCalled bool
	}{
		{
			name: "未带令牌",

			expectedStatus: http.StatusUnauthorized,
			expectedCode:   "missing_token",
		},
		{
			name: "会话已在库中撤销",

			authorization: "Bearer " + testSessionSecurityToken,

			revokeBefore: true,

			expectedStatus: http.StatusUnauthorized,
			expectedCode:   "session_invalid",
		},
		{
			name: "会话查询失败必须失败关闭",

			authorization: "Bearer " + testSessionSecurityToken,

			lookupError: true,

			expectedStatus: http.StatusServiceUnavailable,
			expectedCode:   "auth_unavailable",
		},
		{
			name: "会话有效",

			authorization: "Bearer " + testSessionSecurityToken,

			expectedStatus: http.StatusNoContent,

			expectedCalled: true,
		},
	}

	for _, route := range sessionSecurityRoutes() {

		for _, test := range cases {

			t.Run(
				route.name+" "+test.name,
				func(t *testing.T) {

					authHandler := &fakeAuthHandler{}

					store := newSessionSecurityStore()

					if test.revokeBefore {
						store.revoke(
							testSessionSecuritySessionID,
						)
					}

					if test.lookupError {
						store.err = errors.New(
							"测试用会话查询失败",
						)
					}

					engine, err := newSessionAuthRouterFixture(
						authHandler,
						&fakeUserHandler{},
						newSessionSecurityTokenParser(),
						store,
					)

					if err != nil {
						t.Fatal(err)
					}

					request := httptest.NewRequest(
						http.MethodPost,
						route.path,
						nil,
					)

					if test.authorization != "" {

						request.Header.Set(
							"Authorization",
							test.authorization,
						)
					}

					recorder := httptest.NewRecorder()

					engine.ServeHTTP(recorder, request)

					if recorder.Code != test.expectedStatus {

						t.Fatalf(
							"预期状态码 %d，实际 %d",
							test.expectedStatus,
							recorder.Code,
						)
					}

					if test.expectedCode != "" && !strings.Contains(
						recorder.Body.String(),
						test.expectedCode,
					) {

						t.Fatalf(
							"预期错误码 %s，实际响应 %s",
							test.expectedCode,
							recorder.Body.String(),
						)
					}

					if test.expectedCode != "" && strings.Contains(
						recorder.Body.String(),
						"测试用会话查询失败",
					) {

						t.Fatal(
							"响应不得回显查询失败的细节",
						)
					}

					if called := route.handlerCalled(authHandler); called != test.expectedCalled {

						t.Fatalf(
							"预期触达处理器 %t，实际 %t",
							test.expectedCalled,
							called,
						)
					}
				},
			)
		}
	}
}

// TestRouterSessionSecurity_RevocationTakesEffectImmediately 验证撤销提交后下一次请求即失效。
//
// 三条路由的失效范围各不相同：退出当前会话只撤销这一枚，退出全部会话与改密码撤销该用户
// 的全部会话，其他用户的会话始终不受影响。路由侧不能有任何缓存把旧状态留下来。
func TestRouterSessionSecurity_RevocationTakesEffectImmediately(
	t *testing.T,
) {

	cases := []struct {
		name string

		route sessionSecurityRoute

		commit func(*fakeSessionSecurityStore)

		expectedCurrentSession int
		expectedSiblingSession int
		expectedOtherUser      int
	}{
		{
			name: "退出当前会话",

			route: sessionSecurityRoutes()[0],

			commit: func(store *fakeSessionSecurityStore) {

				store.revoke(
					testSessionSecuritySessionID,
				)
			},

			expectedCurrentSession: http.StatusUnauthorized,
			expectedSiblingSession: http.StatusOK,
			expectedOtherUser:      http.StatusOK,
		},
		{
			name: "退出全部会话",

			route: sessionSecurityRoutes()[1],

			commit: func(store *fakeSessionSecurityStore) {

				store.revokeAllForUser(
					testSessionSecurityUserID,
				)
			},

			expectedCurrentSession: http.StatusUnauthorized,
			expectedSiblingSession: http.StatusUnauthorized,
			expectedOtherUser:      http.StatusOK,
		},
		{
			name: "修改密码",

			route: sessionSecurityRoutes()[2],

			// 改密码在一个事务里更新哈希并撤销该用户的全部会话，对会话状态的影响与
			// 退出全部会话相同：改密之后旧密码换来的令牌不能继续用。
			commit: func(store *fakeSessionSecurityStore) {

				store.revokeAllForUser(
					testSessionSecurityUserID,
				)
			},

			expectedCurrentSession: http.StatusUnauthorized,
			expectedSiblingSession: http.StatusUnauthorized,
			expectedOtherUser:      http.StatusOK,
		},
	}

	for _, test := range cases {

		t.Run(
			test.name,
			func(t *testing.T) {

				authHandler := &fakeAuthHandler{}

				store := newSessionSecurityStore()

				engine, err := newSessionAuthRouterFixture(
					authHandler,
					&fakeUserHandler{},
					newSessionSecurityTokenParser(),
					store,
				)

				if err != nil {
					t.Fatal(err)
				}

				// 撤销之前三枚令牌都能通过，后面的 401 才说明是撤销造成的。
				requireSessionSecurityStatus(
					t,
					engine,
					testSessionSecurityToken,
					http.StatusOK,
				)

				requireSessionSecurityStatus(
					t,
					engine,
					testSessionSecuritySiblingToken,
					http.StatusOK,
				)

				requireSessionSecurityStatus(
					t,
					engine,
					testSessionSecurityOtherToken,
					http.StatusOK,
				)

				request := httptest.NewRequest(
					http.MethodPost,
					test.route.path,
					nil,
				)

				request.Header.Set(
					"Authorization",
					"Bearer "+testSessionSecurityToken,
				)

				recorder := httptest.NewRecorder()

				engine.ServeHTTP(recorder, request)

				if recorder.Code != http.StatusNoContent {

					t.Fatalf(
						"预期 %s 返回 %d，实际 %d",
						test.route.name,
						http.StatusNoContent,
						recorder.Code,
					)
				}

				if called := test.route.handlerCalled(authHandler); !called {

					t.Fatalf(
						"%s 未触达处理器",
						test.route.name,
					)
				}

				// 这一次改动就是接口在库里提交的结果：路由侧没有缓存，下一枚请求必须
				// 立刻看到新状态。
				test.commit(store)

				requireSessionSecurityStatus(
					t,
					engine,
					testSessionSecurityToken,
					test.expectedCurrentSession,
				)

				requireSessionSecurityStatus(
					t,
					engine,
					testSessionSecuritySiblingToken,
					test.expectedSiblingSession,
				)

				requireSessionSecurityStatus(
					t,
					engine,
					testSessionSecurityOtherToken,
					test.expectedOtherUser,
				)
			},
		)
	}
}

// 任务 5 的路由测试：三条 AI 图片接口都挂在严格会话认证之后。
//
// 这里固定三件事：生产入口缺图片处理器时失败关闭；三条路径与方法准确注册且各自
// 接到正确的处理方法；任何一类无效会话都在进入处理器之前被拒。历史构造入口不
// 接受图片处理器，因此它们的路由表里绝不能出现这三条路径。

// testAIImageRouteImageID 是路由参数里使用的图片编号。
const testAIImageRouteImageID = "7c9e6679-7425-40de-944b-e07fc1f90ae7"

// testAIImageRouteRequestID 是测试显式带上的请求编号，用来证明请求编号中间件生效。
const testAIImageRouteRequestID = "ai-image-route-test-request-id"

// aiImageRouteSet 返回路由表里所有以 /api/v1/ai-images 开头的路由。
//
// 键是"方法 空格 路径"：直接比对路由表比"发请求看状态码"更能说明注册形状，
// 因为 404 也可能来自别的分支。
func aiImageRouteSet(engine *gin.Engine) map[string]bool {
	routes := make(map[string]bool)

	for _, route := range engine.Routes() {
		if strings.HasPrefix(route.Path, "/api/v1/ai-images") {
			routes[route.Method+" "+route.Path] = true
		}
	}

	return routes
}

// testAIImageRouteSessionLookup 返回一份"会话有效"的查询替身。
func testAIImageRouteSessionLookup() *fakeSessionLookup {
	return &fakeSessionLookup{
		principal: newActiveSessionPrincipal(),
	}
}

// newAIImageRouteTestFixture 装配生产 Router 并返回图片处理器假对象。
//
// 会话有效、令牌带会话编号，因此请求能走到图片处理器：断言失败时可以直接看
// 假对象记录的方法名与参数，而不必从状态码反推是认证还是路由出了问题。
func newAIImageRouteTestFixture(
	t *testing.T,
	logger *zap.Logger,
	sessionLookup middleware.SessionLookup,
) (*gin.Engine, *fakeAIImageHandler) {
	t.Helper()

	imageHandler := &fakeAIImageHandler{}

	engine, err := newSessionAuthRouterWithAIImage(
		logger,
		imageHandler,
		&fakeTokenParser{
			claims: newSessionAuthClaims(),
		},
		sessionLookup,
	)

	if err != nil {
		t.Fatalf("装配生产 Router 失败：%v", err)
	}

	return engine, imageHandler
}

// TestRouterAIImage_RejectsMissingHandler 验证生产入口缺少图片处理器时失败关闭。
//
// 图片接口是受保护路由，装配漏了就不该启动出半个能力：这里要求返回装配错误
// 而不是可用路由，避免线上出现"接口静默不存在"或"空指针崩溃"两种更糟的结果。
func TestRouterAIImage_RejectsMissingHandler(t *testing.T) {

	engine, err := newSessionAuthRouterWithAIImage(
		zap.NewNop(),
		nil,
		&fakeTokenParser{
			claims: newSessionAuthClaims(),
		},
		testAIImageRouteSessionLookup(),
	)

	if err == nil {
		t.Fatal("缺少图片处理器时必须返回装配错误")
	}

	if engine != nil {
		t.Fatal("装配失败时不得返回可用路由")
	}
}

// TestRouterAIImage_RegistersExactlyThreeRoutes 验证三条图片路由的路径与方法。
func TestRouterAIImage_RegistersExactlyThreeRoutes(t *testing.T) {

	engine, err := newSessionAuthRouterWithAIImage(
		zap.NewNop(),
		&fakeAIImageHandler{},
		&fakeTokenParser{
			claims: newSessionAuthClaims(),
		},
		testAIImageRouteSessionLookup(),
	)

	if err != nil {
		t.Fatal(err)
	}

	routes := aiImageRouteSet(engine)

	expectedRoutes := []string{
		http.MethodDelete + " /api/v1/ai-images/:image_id",
		http.MethodGet + " /api/v1/ai-images/:image_id/preview",
		http.MethodPost + " /api/v1/ai-images",
	}

	if len(routes) != len(expectedRoutes) {
		t.Fatalf(
			"图片路由应为 %d 条，实际 %d 条：%v",
			len(expectedRoutes),
			len(routes),
			routes,
		)
	}

	for _, expectedRoute := range expectedRoutes {
		if !routes[expectedRoute] {
			t.Fatalf(
				"缺少路由 %s，实际 %v",
				expectedRoute,
				routes,
			)
		}
	}
}

// TestRouterAIImage_DispatchesToCorrectHandler 验证三条路由各自接到正确方法。
//
// 状态码由假对象按方法固定：201 只可能来自上传、200 只可能来自预览、
// 202 只可能来自删除。用户编号必须来自会话查询结果，图片编号必须来自路由参数。
func TestRouterAIImage_DispatchesToCorrectHandler(t *testing.T) {

	cases := []struct {
		name string

		method string
		target string

		expectedCalled string
		expectedStatus int

		expectImageID bool
	}{
		{
			name: "上传",

			method: http.MethodPost,
			target: "/api/v1/ai-images",

			expectedCalled: "upload",
			expectedStatus: http.StatusCreated,
		},
		{
			name: "预览",

			method: http.MethodGet,
			target: "/api/v1/ai-images/" +
				testAIImageRouteImageID + "/preview",

			expectedCalled: "preview",
			expectedStatus: http.StatusOK,

			expectImageID: true,
		},
		{
			name: "删除",

			method: http.MethodDelete,
			target: "/api/v1/ai-images/" + testAIImageRouteImageID,

			expectedCalled: "delete",
			expectedStatus: http.StatusAccepted,

			expectImageID: true,
		},
	}

	for _, test := range cases {

		t.Run(
			test.name,
			func(t *testing.T) {

				engine, imageHandler := newAIImageRouteTestFixture(
					t,
					zap.NewNop(),
					testAIImageRouteSessionLookup(),
				)

				request := httptest.NewRequest(
					test.method,
					test.target,
					nil,
				)

				request.Header.Set(
					"Authorization",
					"Bearer session-token",
				)

				recorder := httptest.NewRecorder()

				engine.ServeHTTP(recorder, request)

				if recorder.Code != test.expectedStatus {

					t.Fatalf(
						"预期状态码 %d，实际 %d",
						test.expectedStatus,
						recorder.Code,
					)
				}

				if imageHandler.called != test.expectedCalled {

					t.Fatalf(
						"预期调用 %s，实际 %q",
						test.expectedCalled,
						imageHandler.called,
					)
				}

				if imageHandler.receivedUserID != testSessionAuthUserID {

					t.Fatal(
						"处理器拿到的用户编号必须来自会话查询结果",
					)
				}

				if test.expectImageID &&
					imageHandler.receivedImageID != testAIImageRouteImageID {

					t.Fatalf(
						"路由参数未准确传递，实际 %q",
						imageHandler.receivedImageID,
					)
				}

				if !test.expectImageID &&
					imageHandler.receivedImageID != "" {

					t.Fatalf(
						"上传路由不应带有图片编号参数，实际 %q",
						imageHandler.receivedImageID,
					)
				}
			},
		)
	}
}

// TestRouterAIImage_RejectsRequestsWithoutValidSession 验证四类无效会话被拒。
//
// 拒绝必须发生在处理器之前：每一类都要断言图片处理器一次都没被调用，
// 否则"认证失败但业务已执行"就会变成越权写入口。
func TestRouterAIImage_RejectsRequestsWithoutValidSession(t *testing.T) {

	now := time.Now()

	revokedPrincipal := newActiveSessionPrincipal()
	revokedPrincipal.Session.RevokedAt = &now

	disabledPrincipal := newActiveSessionPrincipal()
	disabledPrincipal.Status = model.UserStatusDisabled

	legacyTokenParser := &fakeTokenParser{
		claims: &token.Claims{
			Role: "student",

			RegisteredClaims: jwt.RegisteredClaims{
				Subject: testSessionAuthUserID,
			},
		},
	}

	cases := []struct {
		name string

		authorization string

		tokenParser middleware.TokenParser

		sessionLookup middleware.SessionLookup

		expectedStatus int
		expectedCode   string
	}{
		{
			name: "无令牌",

			tokenParser: &fakeTokenParser{
				claims: newSessionAuthClaims(),
			},

			sessionLookup: testAIImageRouteSessionLookup(),

			expectedStatus: http.StatusUnauthorized,
			expectedCode:   "missing_token",
		},
		{
			name: "旧式无会话编号令牌",

			authorization: "Bearer legacy-token",

			tokenParser: legacyTokenParser,

			sessionLookup: testAIImageRouteSessionLookup(),

			expectedStatus: http.StatusUnauthorized,
			expectedCode:   "invalid_token",
		},
		{
			name: "会话不存在、已撤销或已过期",

			authorization: "Bearer session-token",

			tokenParser: &fakeTokenParser{
				claims: newSessionAuthClaims(),
			},

			sessionLookup: &fakeSessionLookup{
				err: repository.ErrAuthSessionNotFound,
			},

			expectedStatus: http.StatusUnauthorized,
			expectedCode:   "session_invalid",
		},
		{
			name: "会话已被撤销",

			authorization: "Bearer session-token",

			tokenParser: &fakeTokenParser{
				claims: newSessionAuthClaims(),
			},

			sessionLookup: &fakeSessionLookup{
				principal: revokedPrincipal,
			},

			expectedStatus: http.StatusUnauthorized,
			expectedCode:   "session_invalid",
		},
		{
			name: "用户已被禁用",

			authorization: "Bearer session-token",

			tokenParser: &fakeTokenParser{
				claims: newSessionAuthClaims(),
			},

			sessionLookup: &fakeSessionLookup{
				principal: disabledPrincipal,
			},

			expectedStatus: http.StatusForbidden,
			expectedCode:   "user_disabled",
		},
	}

	for _, test := range cases {

		t.Run(
			test.name,
			func(t *testing.T) {

				imageHandler := &fakeAIImageHandler{}

				engine, err := newSessionAuthRouterWithAIImage(
					zap.NewNop(),
					imageHandler,
					test.tokenParser,
					test.sessionLookup,
				)

				if err != nil {
					t.Fatal(err)
				}

				request := httptest.NewRequest(
					http.MethodPost,
					"/api/v1/ai-images",
					nil,
				)

				if test.authorization != "" {

					request.Header.Set(
						"Authorization",
						test.authorization,
					)
				}

				recorder := httptest.NewRecorder()

				engine.ServeHTTP(recorder, request)

				if recorder.Code != test.expectedStatus {

					t.Fatalf(
						"预期状态码 %d，实际 %d",
						test.expectedStatus,
						recorder.Code,
					)
				}

				if !strings.Contains(
					recorder.Body.String(),
					test.expectedCode,
				) {

					t.Fatalf(
						"预期错误码 %s，实际响应 %s",
						test.expectedCode,
						recorder.Body.String(),
					)
				}

				if imageHandler.called != "" {

					t.Fatalf(
						"会话无效时不得触达图片处理器，实际调用了 %s",
						imageHandler.called,
					)
				}
			},
		)
	}
}

// TestRouterAIImage_RejectsUnsupportedMethods 验证错误方法不误命中图片方法。
//
// 图片只有 POST 上传、GET 预览、DELETE 删除三种组合：把同一个路径换一种方法
// 必须是 404，而不是落到另一条图片路由上。
func TestRouterAIImage_RejectsUnsupportedMethods(t *testing.T) {

	cases := []struct {
		name string

		method string
		target string
	}{
		{
			name: "列表路径不支持 GET",

			method: http.MethodGet,
			target: "/api/v1/ai-images",
		},
		{
			name: "列表路径不支持 DELETE",

			method: http.MethodDelete,
			target: "/api/v1/ai-images",
		},
		{
			name: "预览路径不支持 POST",

			method: http.MethodPost,
			target: "/api/v1/ai-images/" +
				testAIImageRouteImageID + "/preview",
		},
		{
			name: "预览路径不支持 DELETE",

			method: http.MethodDelete,
			target: "/api/v1/ai-images/" +
				testAIImageRouteImageID + "/preview",
		},
		{
			name: "编号路径不支持 GET",

			method: http.MethodGet,
			target: "/api/v1/ai-images/" + testAIImageRouteImageID,
		},
		{
			name: "编号路径不支持 PUT",

			method: http.MethodPut,
			target: "/api/v1/ai-images/" + testAIImageRouteImageID,
		},
	}

	for _, test := range cases {

		t.Run(
			test.name,
			func(t *testing.T) {

				engine, imageHandler := newAIImageRouteTestFixture(
					t,
					zap.NewNop(),
					testAIImageRouteSessionLookup(),
				)

				request := httptest.NewRequest(
					test.method,
					test.target,
					nil,
				)

				request.Header.Set(
					"Authorization",
					"Bearer session-token",
				)

				recorder := httptest.NewRecorder()

				engine.ServeHTTP(recorder, request)

				if recorder.Code != http.StatusNotFound {

					t.Fatalf(
						"预期状态码 %d，实际 %d",
						http.StatusNotFound,
						recorder.Code,
					)
				}

				if imageHandler.called != "" {

					t.Fatalf(
						"错误方法不得命中图片处理器，实际调用了 %s",
						imageHandler.called,
					)
				}
			},
		)
	}
}

// TestRouterAIImage_HistoricalConstructorsDoNotRegisterRoutes 验证历史构造入口
//
//	继续可用且不注册这三条路由。
//
// 历史构造入口不接收图片处理器，因此它们既不能因为新增参数而编译失败，
// 也不能凭空多出图片接口：路由表必须一条 /api/v1/ai-images 都没有，
// 同时 /health 仍然正常响应，证明 Router 本身是可运行的。
func TestRouterAIImage_HistoricalConstructorsDoNotRegisterRoutes(
	t *testing.T,
) {

	appLogger := zap.NewNop()
	authHandler := &fakeAuthHandler{}
	userHandler := &fakeUserHandler{}
	courseHandler := &fakeCourseHandler{}
	enrollmentHandler := &fakeEnrollmentHandler{}
	lessonHandler := &fakeLessonHandler{}
	lessonProgressHandler := &fakeLessonProgressHandler{}
	assignmentHandler := &fakeAssignmentHandler{}
	conversationHandler := &fakeConversationHandler{}
	agentRunStreamHandler := &fakeAgentRunStreamHandler{}
	sideInteractionHandler := &fakeSideInteractionHandler{}
	healthHandler := &fakeHealthHandler{}
	conversationPinHandler := &fakeConversationPinHandler{}
	learningProfileHandler := &fakeLearningProfileHandler{}
	learningEventHandler := &fakeLearningEventHandler{}
	reviewPlanHandler := &fakeReviewPlanHandler{}
	tokenParser := &fakeTokenParser{}

	cases := []struct {
		name string

		build func() *gin.Engine
	}{
		{
			name: "New",

			build: func() *gin.Engine {

				return New(
					appLogger,
					authHandler,
					userHandler,
					courseHandler,
					enrollmentHandler,
					lessonHandler,
					lessonProgressHandler,
					assignmentHandler,
					conversationHandler,
					tokenParser,
				)
			},
		},
		{
			name: "NewWithAgentRunStream",

			build: func() *gin.Engine {

				return NewWithAgentRunStream(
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
					tokenParser,
				)
			},
		},
		{
			name: "NewWithAgentRunStreamAndSide",

			build: func() *gin.Engine {

				return NewWithAgentRunStreamAndSide(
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
					tokenParser,
				)
			},
		},
		{
			name: "NewWithAgentRunStreamAndSideAndHealth",

			build: func() *gin.Engine {

				return NewWithAgentRunStreamAndSideAndHealth(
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
					tokenParser,
				)
			},
		},
		{
			name: "NewWithAgentRunStreamAndSideAndHealthAndMemory",

			build: func() *gin.Engine {

				return NewWithAgentRunStreamAndSideAndHealthAndMemory(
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
					conversationPinHandler,
					learningProfileHandler,
					learningEventHandler,
					tokenParser,
				)
			},
		},
		{
			name: "NewWithAgentRunStreamAndSideAndHealthAndMemoryAndReviewPlan",

			build: func() *gin.Engine {

				return NewWithAgentRunStreamAndSideAndHealthAndMemoryAndReviewPlan(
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
					conversationPinHandler,
					learningProfileHandler,
					learningEventHandler,
					reviewPlanHandler,
					tokenParser,
				)
			},
		},
		{
			name: "NewWithAgentRunStreamAndSideAndHealthAndMemoryAndReviewPlanAndReviewSession",

			build: func() *gin.Engine {

				return NewWithAgentRunStreamAndSideAndHealthAndMemoryAndReviewPlanAndReviewSession(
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
					conversationPinHandler,
					learningProfileHandler,
					learningEventHandler,
					reviewPlanHandler,
					agentRunStreamHandler,
					nil,
					tokenParser,
				)
			},
		},
	}

	for _, test := range cases {

		t.Run(
			test.name,
			func(t *testing.T) {

				engine := test.build()

				if engine == nil {
					t.Fatal("历史构造入口必须返回可用路由")
				}

				routes := aiImageRouteSet(engine)

				if len(routes) != 0 {

					t.Fatalf(
						"历史构造入口不得注册图片路由，实际 %v",
						routes,
					)
				}

				recorder := httptest.NewRecorder()

				engine.ServeHTTP(
					recorder,
					httptest.NewRequest(
						http.MethodGet,
						"/health",
						nil,
					),
				)

				if recorder.Code != http.StatusOK {

					t.Fatalf(
						"历史构造入口仍须正常响应 /health，实际 %d",
						recorder.Code,
					)
				}
			},
		)
	}
}

// TestRouterAIImage_RoutesPassThroughRequestMiddleware 验证图片路由经过既有中间件。
//
// 请求编号中间件把编号写回响应头，请求日志中间件为每个请求写一条 "http request"。
// 两条一起断言，才能说明图片路由是挂在既有中间件之后，而不是绕过去单独注册的。
func TestRouterAIImage_RoutesPassThroughRequestMiddleware(t *testing.T) {

	loggerCore, observedLogs := observer.New(zapcore.DebugLevel)

	engine, _ := newAIImageRouteTestFixture(
		t,
		zap.New(loggerCore),
		testAIImageRouteSessionLookup(),
	)

	request := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/ai-images",
		nil,
	)

	request.Header.Set(
		"Authorization",
		"Bearer session-token",
	)

	request.Header.Set(
		"X-Request-ID",
		testAIImageRouteRequestID,
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusCreated {

		t.Fatalf(
			"预期状态码 %d，实际 %d",
			http.StatusCreated,
			recorder.Code,
		)
	}

	if got := recorder.Header().Get("X-Request-ID"); got != testAIImageRouteRequestID {

		t.Fatalf(
			"请求编号中间件未生效，响应头实际 %q",
			got,
		)
	}

	requestLogs := observedLogs.FilterMessage("http request").All()

	if len(requestLogs) != 1 {

		t.Fatalf(
			"预期 1 条请求日志，实际 %d 条",
			len(requestLogs),
		)
	}

	fields := requestLogs[0].ContextMap()

	if fields["path"] != "/api/v1/ai-images" {

		t.Fatalf(
			"请求日志路径不符，实际 %v",
			fields["path"],
		)
	}

	if fields["request_id"] != testAIImageRouteRequestID {

		t.Fatalf(
			"请求日志未带上请求编号，实际 %v",
			fields["request_id"],
		)
	}
}

// 任务 12 的路由测试：回答图片澄清的接口挂在严格会话认证之后。
//
// 这里固定四件事：生产入口缺澄清处理器时失败关闭；新接口准确注册在
// /api/v1/image-clarifications/:clarification_id/answers 上并把路径参数交给处理器；
// 任何一类无效会话都在进入处理器之前被拒；历史构造入口不接受澄清处理器，因此
// 它们的路由表里绝不能出现这条路径。

// testImageClarificationRouteID 是路由参数里使用的澄清编号。
const testImageClarificationRouteID = "5a7c9e10-2b3d-4c5e-8f90-1a2b3c4d5e6f"

// testImageClarificationRoutePath 是回答澄清接口的注册路径模板。
const testImageClarificationRoutePath = "/api/v1/image-clarifications/:clarification_id/answers"

// testImageClarificationRouteURL 是上面路径模板填好编号后的真实地址。
const testImageClarificationRouteURL = "/api/v1/image-clarifications/" +
	testImageClarificationRouteID + "/answers"

// fakeImageClarificationHandler 记录回答接口被调用的次数与拿到的参数。
//
// 状态码固定 201：路由测试只关心"请求有没有走到这个处理器、带的是哪个编号"，
// 首次回答与幂等重放的状态码差异由处理器自己的测试覆盖。
type fakeImageClarificationHandler struct {
	answerCalled int

	receivedUserID string

	receivedClarificationID string
}

func (f *fakeImageClarificationHandler) Answer(c *gin.Context) {
	f.answerCalled++
	f.receivedUserID = c.GetString("user_id")
	f.receivedClarificationID = c.Param("clarification_id")
	c.Status(http.StatusCreated)
}

// imageClarificationRouteSet 返回路由表里所有以 /api/v1/image-clarifications
// 开头的路由。
//
// 键是"方法 空格 路径"：直接比对路由表比"发请求看状态码"更能说明注册形状，
// 因为 404 也可能来自别的分支。
func imageClarificationRouteSet(engine *gin.Engine) map[string]bool {
	routes := make(map[string]bool)

	for _, route := range engine.Routes() {
		if strings.HasPrefix(
			route.Path,
			"/api/v1/image-clarifications",
		) {
			routes[route.Method+" "+route.Path] = true
		}
	}

	return routes
}

// newSessionAuthRouterWithImageClarification 用生产入口装配 Router，澄清处理器
// 由调用方给出。
//
// 传 nil 用来验证"澄清处理器缺失时构造失败"；其余依赖一律用合法假对象，这样
// 构造失败的原因只可能是澄清处理器本身。传入假对象时返回值里能取到同一个指针，
// 调用方据此断言请求真的走到了回答接口。日志器、令牌解析器与会话查询都由调用方
// 传入，便于分别构造"令牌无效"和"会话无效"两族用例。
func newSessionAuthRouterWithImageClarification(
	logger *zap.Logger,
	clarificationHandler ImageClarificationHandler,
	tokenParser middleware.TokenParser,
	sessionLookup middleware.SessionLookup,
) (*gin.Engine, error) {

	gin.SetMode(gin.TestMode)

	return NewWithSessionAuth(
		logger,
		&fakeAuthHandler{},
		&fakeUserHandler{},
		&fakeCourseHandler{},
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		&fakeConversationHandler{},
		&fakeAgentRunStreamHandler{},
		&fakeSideInteractionHandler{},
		&fakeHealthHandler{},
		&fakeConversationPinHandler{},
		&fakeLearningProfileHandler{},
		&fakeLearningEventHandler{},
		&fakeReviewPlanHandler{},
		nil,
		nil,
		&fakeAIImageHandler{},
		clarificationHandler,
		tokenParser,
		sessionLookup,
		&fakeSubmissionHandler{},
	)
}

// TestRouterImageClarification_RejectsMissingHandler 验证生产入口缺少澄清处理器
// 时失败关闭。
//
// 回答接口是受保护路由上的新能力，装配漏了就不该启动出半个能力：这里要求返回
// 装配错误而不是可用路由，避免线上出现"接口静默 404"或"空指针崩溃"两种更糟的结果。
func TestRouterImageClarification_RejectsMissingHandler(t *testing.T) {

	engine, err := newSessionAuthRouterWithImageClarification(
		zap.NewNop(),
		nil,
		&fakeTokenParser{
			claims: newSessionAuthClaims(),
		},
		testAIImageRouteSessionLookup(),
	)

	if err == nil {
		t.Fatal("缺少澄清处理器时必须返回装配错误")
	}

	if engine != nil {
		t.Fatal("装配失败时不得返回可用路由")
	}
}

// TestRouterImageClarification_RegistersExactlyOneRoute 验证回答接口只注册一条路由。
//
// 路径与方法都要逐字匹配：多注册一条会让同一能力出现第二个入口，方法写错会让
// 处理器永远收不到请求。
func TestRouterImageClarification_RegistersExactlyOneRoute(t *testing.T) {

	engine, err := newSessionAuthRouterWithImageClarification(
		zap.NewNop(),
		&fakeImageClarificationHandler{},
		&fakeTokenParser{
			claims: newSessionAuthClaims(),
		},
		testAIImageRouteSessionLookup(),
	)

	if err != nil {
		t.Fatal(err)
	}

	routes := imageClarificationRouteSet(engine)

	expected := http.MethodPost + " " + testImageClarificationRoutePath

	if len(routes) != 1 {
		t.Fatalf(
			"澄清回答路由应为 1 条，实际 %d 条：%v",
			len(routes),
			routes,
		)
	}

	if !routes[expected] {
		t.Fatalf(
			"缺少路由 %s，实际 %v",
			expected,
			routes,
		)
	}
}

// TestRouterImageClarification_RejectsRequestsWithoutValidSession 验证无效会话
// 在进入处理器之前被拒。
//
// 拒绝必须发生在处理器之前：每一类都要断言回答接口一次都没被调用，否则
// "认证失败但已写入澄清与继续运行"就会变成越权写入口。
func TestRouterImageClarification_RejectsRequestsWithoutValidSession(
	t *testing.T,
) {

	now := time.Now()

	revokedPrincipal := newActiveSessionPrincipal()
	revokedPrincipal.Session.RevokedAt = &now

	disabledPrincipal := newActiveSessionPrincipal()
	disabledPrincipal.Status = model.UserStatusDisabled

	legacyTokenParser := &fakeTokenParser{
		claims: &token.Claims{
			Role: "student",

			RegisteredClaims: jwt.RegisteredClaims{
				Subject: testSessionAuthUserID,
			},
		},
	}

	cases := []struct {
		name string

		authorization string

		tokenParser middleware.TokenParser

		sessionLookup middleware.SessionLookup

		expectedStatus int
		expectedCode   string
	}{
		{
			name: "无令牌",

			tokenParser: &fakeTokenParser{
				claims: newSessionAuthClaims(),
			},

			sessionLookup: testAIImageRouteSessionLookup(),

			expectedStatus: http.StatusUnauthorized,
			expectedCode:   "missing_token",
		},
		{
			name: "旧式无会话编号令牌",

			authorization: "Bearer legacy-token",

			tokenParser: legacyTokenParser,

			sessionLookup: testAIImageRouteSessionLookup(),

			expectedStatus: http.StatusUnauthorized,
			expectedCode:   "invalid_token",
		},
		{
			name: "会话不存在、已撤销或已过期",

			authorization: "Bearer session-token",

			tokenParser: &fakeTokenParser{
				claims: newSessionAuthClaims(),
			},

			sessionLookup: &fakeSessionLookup{
				err: repository.ErrAuthSessionNotFound,
			},

			expectedStatus: http.StatusUnauthorized,
			expectedCode:   "session_invalid",
		},
		{
			name: "会话已被撤销",

			authorization: "Bearer session-token",

			tokenParser: &fakeTokenParser{
				claims: newSessionAuthClaims(),
			},

			sessionLookup: &fakeSessionLookup{
				principal: revokedPrincipal,
			},

			expectedStatus: http.StatusUnauthorized,
			expectedCode:   "session_invalid",
		},
		{
			name: "用户已被禁用",

			authorization: "Bearer session-token",

			tokenParser: &fakeTokenParser{
				claims: newSessionAuthClaims(),
			},

			sessionLookup: &fakeSessionLookup{
				principal: disabledPrincipal,
			},

			expectedStatus: http.StatusForbidden,
			expectedCode:   "user_disabled",
		},
	}

	for _, test := range cases {

		t.Run(
			test.name,
			func(t *testing.T) {

				clarificationHandler := &fakeImageClarificationHandler{}

				engine, err := newSessionAuthRouterWithImageClarification(
					zap.NewNop(),
					clarificationHandler,
					test.tokenParser,
					test.sessionLookup,
				)

				if err != nil {
					t.Fatal(err)
				}

				request := httptest.NewRequest(
					http.MethodPost,
					testImageClarificationRouteURL,
					strings.NewReader(
						`{"request_id":"go-request-001","content":"补充条件"}`,
					),
				)

				if test.authorization != "" {

					request.Header.Set(
						"Authorization",
						test.authorization,
					)
				}

				recorder := httptest.NewRecorder()

				engine.ServeHTTP(recorder, request)

				if recorder.Code != test.expectedStatus {

					t.Fatalf(
						"预期状态码 %d，实际 %d",
						test.expectedStatus,
						recorder.Code,
					)
				}

				if !strings.Contains(
					recorder.Body.String(),
					test.expectedCode,
				) {

					t.Fatalf(
						"预期错误码 %s，实际响应 %s",
						test.expectedCode,
						recorder.Body.String(),
					)
				}

				if clarificationHandler.answerCalled != 0 {

					t.Fatalf(
						"会话无效时不得触达回答接口，实际调用 %d 次",
						clarificationHandler.answerCalled,
					)
				}
			},
		)
	}
}

// TestRouterImageClarification_DispatchesWithPathParameter 验证请求到达回答接口。
//
// 三件事一起断言：编号必须来自路径参数而不是别的来源；用户编号必须来自会话查询
// 结果，请求体里的用户字段不作数；请求编号响应头必须仍然存在，说明这条路由挂在
// 既有中间件之后，而不是绕过去单独注册的。
func TestRouterImageClarification_DispatchesWithPathParameter(t *testing.T) {

	const body = `{"request_id":"go-request-001","content":"补充条件"}`

	clarificationHandler := &fakeImageClarificationHandler{}

	engine, err := newSessionAuthRouterWithImageClarification(
		zap.NewNop(),
		clarificationHandler,
		&fakeTokenParser{
			claims: newSessionAuthClaims(),
		},
		testAIImageRouteSessionLookup(),
	)

	if err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequest(
		http.MethodPost,
		testImageClarificationRouteURL,
		strings.NewReader(body),
	)

	request.Header.Set(
		"Authorization",
		"Bearer session-token",
	)

	request.Header.Set(
		"X-Request-ID",
		testAIImageRouteRequestID,
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusCreated {

		t.Fatalf(
			"预期状态码 %d，实际 %d",
			http.StatusCreated,
			recorder.Code,
		)
	}

	if clarificationHandler.answerCalled != 1 {

		t.Fatalf(
			"回答接口应被调用 1 次，实际 %d 次",
			clarificationHandler.answerCalled,
		)
	}

	if clarificationHandler.receivedClarificationID !=
		testImageClarificationRouteID {

		t.Fatalf(
			"路由参数未准确传递，实际 %q",
			clarificationHandler.receivedClarificationID,
		)
	}

	if clarificationHandler.receivedUserID != testSessionAuthUserID {

		t.Fatalf(
			"处理器拿到的用户编号必须来自会话查询结果，实际 %q",
			clarificationHandler.receivedUserID,
		)
	}

	if got := recorder.Header().Get("X-Request-ID"); got !=
		testAIImageRouteRequestID {

		t.Fatalf(
			"请求编号中间件未生效，响应头实际 %q",
			got,
		)
	}
}

// TestRouterImageClarification_HistoricalConstructorsDoNotRegisterRoute 验证历史
// 构造入口不注册回答接口。
//
// 历史入口不接受澄清处理器，也没有会话认证：它们一旦注册这条路径，就会出现一个
// 认证方式与生产入口不同的第二入口。这里逐个入口断言路径不存在。
func TestRouterImageClarification_HistoricalConstructorsDoNotRegisterRoute(
	t *testing.T,
) {

	appLogger := zap.NewNop()
	authHandler := &fakeAuthHandler{}
	userHandler := &fakeUserHandler{}
	courseHandler := &fakeCourseHandler{}
	enrollmentHandler := &fakeEnrollmentHandler{}
	lessonHandler := &fakeLessonHandler{}
	lessonProgressHandler := &fakeLessonProgressHandler{}
	assignmentHandler := &fakeAssignmentHandler{}
	conversationHandler := &fakeConversationHandler{}
	agentRunStreamHandler := &fakeAgentRunStreamHandler{}
	sideInteractionHandler := &fakeSideInteractionHandler{}
	healthHandler := &fakeHealthHandler{}
	conversationPinHandler := &fakeConversationPinHandler{}
	learningProfileHandler := &fakeLearningProfileHandler{}
	learningEventHandler := &fakeLearningEventHandler{}
	reviewPlanHandler := &fakeReviewPlanHandler{}
	tokenParser := &fakeTokenParser{}

	cases := []struct {
		name string

		build func() *gin.Engine
	}{
		{
			name: "New",

			build: func() *gin.Engine {

				return New(
					appLogger,
					authHandler,
					userHandler,
					courseHandler,
					enrollmentHandler,
					lessonHandler,
					lessonProgressHandler,
					assignmentHandler,
					conversationHandler,
					tokenParser,
				)
			},
		},
		{
			name: "NewWithAgentRunStream",

			build: func() *gin.Engine {

				return NewWithAgentRunStream(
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
					tokenParser,
				)
			},
		},
		{
			name: "NewWithAgentRunStreamAndSide",

			build: func() *gin.Engine {

				return NewWithAgentRunStreamAndSide(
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
					tokenParser,
				)
			},
		},
		{
			name: "NewWithAgentRunStreamAndSideAndHealth",

			build: func() *gin.Engine {

				return NewWithAgentRunStreamAndSideAndHealth(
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
					tokenParser,
				)
			},
		},
		{
			name: "NewWithAgentRunStreamAndSideAndHealthAndMemory",

			build: func() *gin.Engine {

				return NewWithAgentRunStreamAndSideAndHealthAndMemory(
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
					conversationPinHandler,
					learningProfileHandler,
					learningEventHandler,
					tokenParser,
				)
			},
		},
		{
			name: "NewWithAgentRunStreamAndSideAndHealthAndMemoryAndReviewPlan",

			build: func() *gin.Engine {

				return NewWithAgentRunStreamAndSideAndHealthAndMemoryAndReviewPlan(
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
					conversationPinHandler,
					learningProfileHandler,
					learningEventHandler,
					reviewPlanHandler,
					tokenParser,
				)
			},
		},
		{
			name: "NewWithAgentRunStreamAndSideAndHealthAndMemoryAndReviewPlanAndReviewSession",

			build: func() *gin.Engine {

				return NewWithAgentRunStreamAndSideAndHealthAndMemoryAndReviewPlanAndReviewSession(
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
					conversationPinHandler,
					learningProfileHandler,
					learningEventHandler,
					reviewPlanHandler,
					nil,
					nil,
					tokenParser,
				)
			},
		},
	}

	for _, test := range cases {

		t.Run(
			test.name,
			func(t *testing.T) {

				engine := test.build()

				if routes := imageClarificationRouteSet(engine); len(routes) != 0 {

					t.Fatalf(
						"历史构造入口不得注册澄清回答路由，实际 %v",
						routes,
					)
				}
			},
		)
	}
}

// fakeInternalImageAccessHandler 记录内部图片访问端点的命中次数。
type fakeInternalImageAccessHandler struct {
	calls int
}

func (f *fakeInternalImageAccessHandler) CheckAccess(c *gin.Context) {
	f.calls++

	c.JSON(
		http.StatusOK,
		gin.H{
			"observed_at": "test",

			"images": []any{},
		},
	)
}

func TestRegisterInternalImageAccess_RequiresSharedCredential(
	t *testing.T,
) {
	gin.SetMode(gin.TestMode)

	handler := &fakeInternalImageAccessHandler{}

	engine := gin.New()

	RegisterInternalImageAccess(engine, handler, "router-test-secret")

	// 无凭据：401 且不进入处理器。
	request := httptest.NewRequest(
		http.MethodPost,
		"/internal/v1/agent-run-image-access",
		strings.NewReader(`{}`),
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf(
			"无凭据必须 401：实际 %d，响应=%q",
			recorder.Code,
			recorder.Body.String(),
		)
	}

	if handler.calls != 0 {
		t.Fatal("无凭据不得进入处理器")
	}

	// 正确凭据：进入处理器。
	authorizedRequest := httptest.NewRequest(
		http.MethodPost,
		"/internal/v1/agent-run-image-access",
		strings.NewReader(`{}`),
	)

	authorizedRequest.Header.Set(
		middleware.InternalCredentialHeader,
		"router-test-secret",
	)

	authorizedRecorder := httptest.NewRecorder()

	engine.ServeHTTP(authorizedRecorder, authorizedRequest)

	if authorizedRecorder.Code != http.StatusOK {
		t.Fatalf(
			"正确凭据应命中处理器：实际 %d，响应=%q",
			authorizedRecorder.Code,
			authorizedRecorder.Body.String(),
		)
	}

	if handler.calls != 1 {
		t.Fatalf("正确凭据应进入处理器一次：实际 %d", handler.calls)
	}
}

func TestRegisterInternalImageAccess_SkipsNilHandler(
	t *testing.T,
) {
	gin.SetMode(gin.TestMode)

	engine := gin.New()

	RegisterInternalImageAccess(engine, nil, "router-test-secret")

	for _, route := range engine.Routes() {
		if route.Path == "/internal/v1/agent-run-image-access" {
			t.Fatalf("处理器为空时不得注册路由，实际注册 %v", route)
		}
	}

	request := httptest.NewRequest(
		http.MethodPost,
		"/internal/v1/agent-run-image-access",
		strings.NewReader(`{}`),
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusNotFound {
		t.Fatalf(
			"未注册路径应 404：实际 %d",
			recorder.Code,
		)
	}
}

func TestRegisterInternalImageAccess_EmptySecretFailsClosed(
	t *testing.T,
) {
	gin.SetMode(gin.TestMode)

	handler := &fakeInternalImageAccessHandler{}

	engine := gin.New()

	RegisterInternalImageAccess(engine, handler, "")

	request := httptest.NewRequest(
		http.MethodPost,
		"/internal/v1/agent-run-image-access",
		strings.NewReader(`{}`),
	)

	request.Header.Set(
		middleware.InternalCredentialHeader,
		"anything",
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf(
			"未配置凭据必须 401：实际 %d",
			recorder.Code,
		)
	}

	if handler.calls != 0 {
		t.Fatal("未配置凭据不得进入处理器")
	}
}

// ---------------------------------------------------------------------------
// 任务 15 补修：本次入口在**真实 SessionAuth 中间件**下的会话门禁
// ---------------------------------------------------------------------------

// task15EntryPointFixture 用**生产入口** NewWithSessionAuth 装配路由，并把
// 会话处理器与流式处理器交回调用方，便于断言"请求是否真的触达处理器"。
//
// sessionLookup 是**明确标注的会话查询替身**：它只负责返回"库里那条会话现在
// 长什么样"，认证判定仍然由真实的 middleware.SessionAuth 完成。
func task15EntryPointFixture(
	t *testing.T,
	sessionLookup middleware.SessionLookup,
) (*gin.Engine, *fakeConversationHandler, *fakeAgentRunStreamHandler) {
	t.Helper()

	gin.SetMode(gin.TestMode)

	conversationHandler := &fakeConversationHandler{}
	streamHandler := &fakeAgentRunStreamHandler{}

	engine, err := NewWithSessionAuth(
		zap.NewNop(),
		&fakeAuthHandler{},
		&fakeUserHandler{},
		&fakeCourseHandler{},
		&fakeEnrollmentHandler{},
		&fakeLessonHandler{},
		&fakeLessonProgressHandler{},
		&fakeAssignmentHandler{},
		conversationHandler,
		streamHandler,
		&fakeSideInteractionHandler{},
		&fakeHealthHandler{},
		&fakeConversationPinHandler{},
		&fakeLearningProfileHandler{},
		&fakeLearningEventHandler{},
		&fakeReviewPlanHandler{},
		nil,
		nil,
		&fakeAIImageHandler{},
		&fakeImageClarificationHandler{},
		&fakeTokenParser{claims: newSessionAuthClaims()},
		sessionLookup,
	)
	if err != nil {
		t.Fatalf("生产入口装配失败：%v", err)
	}

	return engine, conversationHandler, streamHandler
}

// task15EntryPointRoutes 列出本次任务实际新增/改动的入口路由。
func task15EntryPointRoutes() []struct {
	name string

	method string

	path string

	// 期望触达的会话处理器方法名；空串表示该路由属于流式处理器。
	wantOperation string

	// 期望的成功状态码。
	wantStatus int
} {
	const conversationID = "44444444-4444-4444-8444-444444444444"
	const requestID = "55555555-5555-4555-8555-555555555555"

	return []struct {
		name string

		method string

		path string

		wantOperation string

		wantStatus int
	}{
		{
			name:          "提问",
			method:        http.MethodPost,
			path:          "/api/v1/conversations/" + conversationID + "/messages",
			wantOperation: "ask",
			wantStatus:    http.StatusAccepted,
		},
		{
			name:          "消息历史",
			method:        http.MethodGet,
			path:          "/api/v1/conversations/" + conversationID + "/messages?limit=10&offset=20",
			wantOperation: "list_messages",
			wantStatus:    http.StatusOK,
		},
		{
			name:          "运行详情",
			method:        http.MethodGet,
			path:          "/api/v1/agent-runs/" + requestID,
			wantOperation: "get_run",
			wantStatus:    http.StatusOK,
		},
		{
			name:          "主线重试",
			method:        http.MethodPost,
			path:          "/api/v1/agent-runs/" + requestID + "/retries",
			wantOperation: "retry",
			wantStatus:    http.StatusAccepted,
		},
		{
			name:          "主回答流式",
			method:        http.MethodPost,
			path:          "/api/v1/agent-runs/" + requestID + "/stream",
			wantOperation: "",
			wantStatus:    http.StatusOK,
		},
	}
}

// TestRouterSessionAuth_Task15EntryPointsRequireSession 断言本次任务的五个入口
// 都挂在**真实数据库会话认证**之下：未带令牌、会话失效、会话查询失败三种情形
// 一律在处理器之前被拦下，只有有效会话才放行并带上正确的身份。
func TestRouterSessionAuth_Task15EntryPointsRequireSession(t *testing.T) {
	cases := []struct {
		name string

		authorization string

		sessionLookup middleware.SessionLookup

		wantStatus int

		wantCode string

		wantCalled bool
	}{
		{
			name: "未带令牌",

			sessionLookup: &fakeSessionLookup{principal: newActiveSessionPrincipal()},

			wantStatus: http.StatusUnauthorized,
			wantCode:   "missing_token",
		},
		{
			name: "会话已不存在或已撤销",

			authorization: "Bearer task15-entry-token",

			sessionLookup: &fakeSessionLookup{err: repository.ErrAuthSessionNotFound},

			wantStatus: http.StatusUnauthorized,
			wantCode:   "session_invalid",
		},
		{
			name: "会话查询失败必须失败关闭",

			authorization: "Bearer task15-entry-token",

			sessionLookup: &fakeSessionLookup{err: errors.New("测试用会话查询失败")},

			wantStatus: http.StatusServiceUnavailable,
			wantCode:   "auth_unavailable",
		},
		{
			name: "会话有效",

			authorization: "Bearer task15-entry-token",

			sessionLookup: &fakeSessionLookup{principal: newActiveSessionPrincipal()},

			wantCalled: true,
		},
	}

	for _, route := range task15EntryPointRoutes() {
		for _, testCase := range cases {
			t.Run(route.name+" "+testCase.name, func(t *testing.T) {
				engine, conversationHandler, streamHandler :=
					task15EntryPointFixture(t, testCase.sessionLookup)

				request := httptest.NewRequest(route.method, route.path, nil)
				if testCase.authorization != "" {
					request.Header.Set("Authorization", testCase.authorization)
				}

				recorder := httptest.NewRecorder()
				engine.ServeHTTP(recorder, request)

				// 先断言"是否触达处理器"，再断言状态码：顺序反了会把
				// "认证没拦住但处理器恰好返回了同样的码"这种缺陷放过去。
				if route.wantOperation == "" {
					if streamHandler.called != testCase.wantCalled {
						t.Fatalf(
							"流式处理器触达情况不符：期望 %t，实际 %t",
							testCase.wantCalled,
							streamHandler.called,
						)
					}
				} else if (conversationHandler.called == route.wantOperation) != testCase.wantCalled {
					t.Fatalf(
						"会话处理器触达情况不符：期望 %t，实际调用了 %q",
						testCase.wantCalled,
						conversationHandler.called,
					)
				}

				if testCase.wantCalled {
					if recorder.Code != route.wantStatus {
						t.Fatalf(
							"有效会话必须放行到处理器：期望 %d，实际 %d",
							route.wantStatus,
							recorder.Code,
						)
					}

					if route.wantOperation == "" {
						if streamHandler.receivedUserID != testSessionAuthUserID {
							t.Fatalf(
								"流式处理器必须拿到令牌声明的用户：%q",
								streamHandler.receivedUserID,
							)
						}
					} else if conversationHandler.receivedUserID != testSessionAuthUserID {
						t.Fatalf(
							"会话处理器必须拿到令牌声明的用户：%q",
							conversationHandler.receivedUserID,
						)
					}

					return
				}

				if recorder.Code != testCase.wantStatus {
					t.Fatalf(
						"状态码不符：期望 %d，实际 %d（%s）",
						testCase.wantStatus,
						recorder.Code,
						recorder.Body.String(),
					)
				}
				if !strings.Contains(recorder.Body.String(), testCase.wantCode) {
					t.Fatalf(
						"错误码不符：期望 %q，实际 %s",
						testCase.wantCode,
						recorder.Body.String(),
					)
				}
				if strings.Contains(recorder.Body.String(), "测试用会话查询失败") {
					t.Fatal("响应不得回显会话查询失败的细节")
				}
			})
		}
	}
}
