package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/wxw-wxw-wxw/starway/internal/middleware"
	"github.com/wxw-wxw-wxw/starway/internal/model"
	"github.com/wxw-wxw-wxw/starway/internal/repository"
	"github.com/wxw-wxw-wxw/starway/internal/service"
)

type fakeLessonHandlerService struct {
	createCalled bool

	receivedCreateUserID   string
	receivedCreateCourseID string
	receivedCreateInput    service.CreateLessonInput

	lesson    *model.Lesson
	createErr error

	listCalled bool

	receivedListUserID   string
	receivedListCourseID string

	lessons []model.Lesson
	listErr error
}

func (f *fakeLessonHandlerService) CreateLesson(
	ctx context.Context,
	userID string,
	courseID string,
	input service.CreateLessonInput,
) (*model.Lesson, error) {

	f.createCalled = true
	f.receivedCreateUserID = userID
	f.receivedCreateCourseID = courseID
	f.receivedCreateInput = input

	if f.createErr != nil {
		return nil, f.createErr
	}

	return f.lesson, nil
}

func (f *fakeLessonHandlerService) ListCourseLessons(
	ctx context.Context,
	userID string,
	courseID string,
) ([]model.Lesson, error) {

	f.listCalled = true
	f.receivedListUserID = userID
	f.receivedListCourseID = courseID

	if f.listErr != nil {
		return nil, f.listErr
	}

	return f.lessons, nil
}

func performLessonHandlerRequest(
	t *testing.T,
	lessonHandler *LessonHandler,
	method string,
	target string,
	body string,
	userID any,
) *httptest.ResponseRecorder {

	t.Helper()

	gin.SetMode(
		gin.TestMode,
	)

	engine := gin.New()

	engine.POST(
		"/courses/:course_id/lessons",
		func(c *gin.Context) {

			if userID != nil {
				c.Set(
					middleware.ContextUserID,
					userID,
				)
			}

			lessonHandler.Create(c)
		},
	)

	engine.GET(
		"/courses/:course_id/lessons",
		func(c *gin.Context) {

			if userID != nil {
				c.Set(
					middleware.ContextUserID,
					userID,
				)
			}

			lessonHandler.List(c)
		},
	)

	request := httptest.NewRequest(
		method,
		target,
		strings.NewReader(body),
	)

	if method == http.MethodPost {
		request.Header.Set(
			"Content-Type",
			"application/json",
		)
	}

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	return recorder
}

func TestLessonHandler_Create(
	t *testing.T,
) {

	const courseID = "33333333-3333-3333-3333-333333333333"

	createdAt := time.Date(
		2026,
		time.August,
		31,
		10,
		0,
		0,
		0,
		time.UTC,
	)

	description := "Go 项目结构介绍"
	videoURL := "https://example.com/video"
	durationSeconds := 600

	lessonService := &fakeLessonHandlerService{
		lesson: &model.Lesson{
			ID:              "lesson-123",
			CourseID:        courseID,
			Title:           "Go 项目结构",
			Description:     &description,
			VideoURL:        &videoURL,
			Position:        1,
			DurationSeconds: &durationSeconds,
			CreatedAt:       createdAt,
			UpdatedAt:       createdAt,
		},
	}

	lessonHandler := NewLessonHandler(
		lessonService,
		zap.NewNop(),
	)

	recorder := performLessonHandlerRequest(
		t,
		lessonHandler,
		http.MethodPost,
		"/courses/"+courseID+"/lessons",
		`{
			"title": "Go 项目结构",
			"description": "Go 项目结构介绍",
			"video_url": "https://example.com/video",
			"position": 1,
			"duration_seconds": 600
		}`,
		"teacher-123",
	)

	if recorder.Code != http.StatusCreated {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusCreated,
			recorder.Code,
		)
	}

	if !lessonService.createCalled {
		t.Fatal(
			"expected CreateLesson to be called",
		)
	}

	if lessonService.receivedCreateUserID !=
		"teacher-123" {

		t.Fatal(
			"unexpected user ID",
		)
	}

	if lessonService.receivedCreateCourseID !=
		courseID {

		t.Fatal(
			"unexpected course ID",
		)
	}

	input := lessonService.receivedCreateInput

	if input.Title != "Go 项目结构" ||
		input.Position != 1 {

		t.Fatal(
			"unexpected lesson input",
		)
	}

	if input.Description == nil ||
		*input.Description != description {

		t.Fatal(
			"unexpected description",
		)
	}

	if input.VideoURL == nil ||
		*input.VideoURL != videoURL {

		t.Fatal(
			"unexpected video URL",
		)
	}

	if input.DurationSeconds == nil ||
		*input.DurationSeconds != durationSeconds {

		t.Fatal(
			"unexpected duration",
		)
	}

	var response lessonResponse

	if err := json.Unmarshal(
		recorder.Body.Bytes(),
		&response,
	); err != nil {
		t.Fatal(err)
	}

	if response.ID != "lesson-123" ||
		response.CourseID != courseID {

		t.Fatal(
			"unexpected lesson response",
		)
	}

	if !response.CreatedAt.Equal(
		createdAt,
	) {
		t.Fatal(
			"unexpected created time",
		)
	}
}

func TestLessonHandler_Create_InvalidJSON(
	t *testing.T,
) {

	lessonService := &fakeLessonHandlerService{}

	lessonHandler := NewLessonHandler(
		lessonService,
		zap.NewNop(),
	)

	recorder := performLessonHandlerRequest(
		t,
		lessonHandler,
		http.MethodPost,
		"/courses/33333333-3333-3333-3333-333333333333/lessons",
		`{"title":`,
		"teacher-123",
	)

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusBadRequest,
			recorder.Code,
		)
	}

	if lessonService.createCalled {
		t.Fatal(
			"CreateLesson must not be called",
		)
	}

	var response errorResponse

	if err := json.Unmarshal(
		recorder.Body.Bytes(),
		&response,
	); err != nil {
		t.Fatal(err)
	}

	if response.Code != "invalid_request" {
		t.Fatalf(
			"expected invalid_request, got %s",
			response.Code,
		)
	}
}

func TestLessonHandler_List(
	t *testing.T,
) {

	const courseID = "33333333-3333-3333-3333-333333333333"

	lessonService := &fakeLessonHandlerService{
		lessons: []model.Lesson{
			{
				ID:       "lesson-1",
				CourseID: courseID,
				Title:    "First Lesson",
				Position: 1,
			},
			{
				ID:       "lesson-2",
				CourseID: courseID,
				Title:    "Second Lesson",
				Position: 2,
			},
		},
	}

	lessonHandler := NewLessonHandler(
		lessonService,
		zap.NewNop(),
	)

	recorder := performLessonHandlerRequest(
		t,
		lessonHandler,
		http.MethodGet,
		"/courses/"+courseID+"/lessons",
		"",
		"student-123",
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusOK,
			recorder.Code,
		)
	}

	if !lessonService.listCalled {
		t.Fatal(
			"expected ListCourseLessons to be called",
		)
	}

	if lessonService.receivedListUserID !=
		"student-123" ||
		lessonService.receivedListCourseID !=
			courseID {

		t.Fatal(
			"unexpected list arguments",
		)
	}

	var response lessonListResponse

	if err := json.Unmarshal(
		recorder.Body.Bytes(),
		&response,
	); err != nil {
		t.Fatal(err)
	}

	if len(response.Items) != 2 {
		t.Fatalf(
			"expected 2 lessons, got %d",
			len(response.Items),
		)
	}

	if response.Items[0].ID != "lesson-1" ||
		response.Items[1].ID != "lesson-2" {

		t.Fatal(
			"unexpected lesson order",
		)
	}
}

func TestLessonHandler_List_Empty(
	t *testing.T,
) {

	lessonHandler := NewLessonHandler(
		&fakeLessonHandlerService{},
		zap.NewNop(),
	)

	recorder := performLessonHandlerRequest(
		t,
		lessonHandler,
		http.MethodGet,
		"/courses/33333333-3333-3333-3333-333333333333/lessons",
		"",
		"student-123",
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusOK,
			recorder.Code,
		)
	}

	var response lessonListResponse

	if err := json.Unmarshal(
		recorder.Body.Bytes(),
		&response,
	); err != nil {
		t.Fatal(err)
	}

	if response.Items == nil {
		t.Fatal(
			"expected empty array, got null",
		)
	}

	if len(response.Items) != 0 {
		t.Fatalf(
			"expected no lessons, got %d",
			len(response.Items),
		)
	}
}

func TestLessonHandler_MissingContext(
	t *testing.T,
) {

	tests := []struct {
		name   string
		method string
		body   string
	}{
		{
			name:   "create",
			method: http.MethodPost,
			body: `{
				"title": "Lesson",
				"position": 1
			}`,
		},
		{
			name:   "list",
			method: http.MethodGet,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			lessonService :=
				&fakeLessonHandlerService{}

			lessonHandler := NewLessonHandler(
				lessonService,
				zap.NewNop(),
			)

			recorder :=
				performLessonHandlerRequest(
					t,
					lessonHandler,
					test.method,
					"/courses/33333333-3333-3333-3333-333333333333/lessons",
					test.body,
					nil,
				)

			if recorder.Code !=
				http.StatusInternalServerError {

				t.Fatalf(
					"expected status %d, got %d",
					http.StatusInternalServerError,
					recorder.Code,
				)
			}

			if lessonService.createCalled ||
				lessonService.listCalled {

				t.Fatal(
					"lesson service must not be called",
				)
			}
		})
	}
}

func TestLessonHandler_ServiceErrors(
	t *testing.T,
) {

	tests := []struct {
		name           string
		method         string
		err            error
		expectedStatus int
		expectedCode   string
	}{
		{
			name:           "create_invalid_course_id",
			method:         http.MethodPost,
			err:            service.ErrInvalidCourseID,
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_course_id",
		},
		{
			name:           "create_invalid_title",
			method:         http.MethodPost,
			err:            service.ErrInvalidLessonTitle,
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_lesson_title",
		},
		{
			name:           "create_invalid_position",
			method:         http.MethodPost,
			err:            service.ErrInvalidLessonPosition,
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_lesson_position",
		},
		{
			name:           "create_invalid_duration",
			method:         http.MethodPost,
			err:            service.ErrInvalidLessonDuration,
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_lesson_duration",
		},
		{
			name:           "create_forbidden",
			method:         http.MethodPost,
			err:            service.ErrLessonCreationForbidden,
			expectedStatus: http.StatusForbidden,
			expectedCode:   "lesson_creation_forbidden",
		},
		{
			name:           "list_forbidden",
			method:         http.MethodGet,
			err:            service.ErrLessonAccessForbidden,
			expectedStatus: http.StatusForbidden,
			expectedCode:   "lesson_access_forbidden",
		},
		{
			name:           "user_disabled",
			method:         http.MethodGet,
			err:            service.ErrUserDisabled,
			expectedStatus: http.StatusForbidden,
			expectedCode:   "user_disabled",
		},
		{
			name:           "course_not_found",
			method:         http.MethodGet,
			err:            repository.ErrCourseNotFound,
			expectedStatus: http.StatusNotFound,
			expectedCode:   "course_not_found",
		},
		{
			name:           "user_not_found",
			method:         http.MethodGet,
			err:            repository.ErrUserNotFound,
			expectedStatus: http.StatusNotFound,
			expectedCode:   "user_not_found",
		},
		{
			name:   "archived_course",
			method: http.MethodPost,
			err: service.
				ErrArchivedCourseLessonCreation,
			expectedStatus: http.StatusConflict,
			expectedCode: "archived_course_" +
				"lesson_creation",
		},
		{
			name:           "position_conflict",
			method:         http.MethodPost,
			err:            repository.ErrLessonPositionConflict,
			expectedStatus: http.StatusConflict,
			expectedCode:   "lesson_position_conflict",
		},
		{
			name:   "internal_error",
			method: http.MethodGet,
			err: errors.New(
				"unexpected lesson error",
			),
			expectedStatus: http.StatusInternalServerError,
			expectedCode:   "internal_error",
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			lessonService :=
				&fakeLessonHandlerService{}

			body := ""

			if test.method == http.MethodPost {

				lessonService.createErr = test.err

				body = `{
					"title": "Lesson",
					"position": 1
				}`
			} else {
				lessonService.listErr = test.err
			}

			lessonHandler := NewLessonHandler(
				lessonService,
				zap.NewNop(),
			)

			recorder :=
				performLessonHandlerRequest(
					t,
					lessonHandler,
					test.method,
					"/courses/33333333-3333-3333-3333-333333333333/lessons",
					body,
					"user-123",
				)

			if recorder.Code !=
				test.expectedStatus {

				t.Fatalf(
					"expected status %d, got %d",
					test.expectedStatus,
					recorder.Code,
				)
			}

			var response errorResponse

			if err := json.Unmarshal(
				recorder.Body.Bytes(),
				&response,
			); err != nil {
				t.Fatal(err)
			}

			if response.Code !=
				test.expectedCode {

				t.Fatalf(
					"expected code %s, got %s",
					test.expectedCode,
					response.Code,
				)
			}
		})
	}
}
