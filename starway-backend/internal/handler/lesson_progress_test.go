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

type fakeLessonProgressHandlerService struct {
	updateCalled bool
	getCalled    bool

	receivedUserID   string
	receivedLessonID string
	receivedInput    service.UpdateLessonProgressInput

	progress  *model.LessonProgress
	updateErr error
	getErr    error
}

func (f *fakeLessonProgressHandlerService) UpdateProgress(
	ctx context.Context,
	userID string,
	lessonID string,
	input service.UpdateLessonProgressInput,
) (*model.LessonProgress, error) {

	f.updateCalled = true
	f.receivedUserID = userID
	f.receivedLessonID = lessonID
	f.receivedInput = input

	if f.updateErr != nil {
		return nil, f.updateErr
	}

	return f.progress, nil
}

func (f *fakeLessonProgressHandlerService) GetProgress(
	ctx context.Context,
	userID string,
	lessonID string,
) (*model.LessonProgress, error) {

	f.getCalled = true
	f.receivedUserID = userID
	f.receivedLessonID = lessonID

	if f.getErr != nil {
		return nil, f.getErr
	}

	return f.progress, nil
}

func performLessonProgressHandlerRequest(
	t *testing.T,
	progressHandler *LessonProgressHandler,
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

	engine.PUT(
		"/lessons/:lesson_id/progress",
		func(c *gin.Context) {

			if userID != nil {
				c.Set(
					middleware.ContextUserID,
					userID,
				)
			}

			progressHandler.Update(c)
		},
	)

	engine.GET(
		"/lessons/:lesson_id/progress",
		func(c *gin.Context) {

			if userID != nil {
				c.Set(
					middleware.ContextUserID,
					userID,
				)
			}

			progressHandler.Get(c)
		},
	)

	request := httptest.NewRequest(
		method,
		target,
		strings.NewReader(body),
	)

	if method == http.MethodPut {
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

func TestLessonProgressHandler_Update(
	t *testing.T,
) {

	const lessonID = "44444444-4444-4444-4444-444444444444"

	createdAt := time.Date(
		2026,
		time.September,
		3,
		14,
		0,
		0,
		0,
		time.UTC,
	)

	progressService :=
		&fakeLessonProgressHandlerService{
			progress: &model.LessonProgress{
				ID:              "progress-123",
				LessonID:        lessonID,
				StudentID:       "student-123",
				ProgressSeconds: 120,
				CreatedAt:       createdAt,
				UpdatedAt:       createdAt,
			},
		}

	progressHandler := NewLessonProgressHandler(
		progressService,
		zap.NewNop(),
	)

	recorder :=
		performLessonProgressHandlerRequest(
			t,
			progressHandler,
			http.MethodPut,
			"/lessons/"+lessonID+"/progress",
			`{
				"progress_seconds": 120,
				"completed": false
			}`,
			"student-123",
		)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusOK,
			recorder.Code,
		)
	}

	if !progressService.updateCalled {
		t.Fatal(
			"expected UpdateProgress to be called",
		)
	}

	if progressService.receivedUserID !=
		"student-123" {

		t.Fatal(
			"unexpected user ID",
		)
	}

	if progressService.receivedLessonID !=
		lessonID {

		t.Fatal(
			"unexpected lesson ID",
		)
	}

	if progressService.receivedInput.ProgressSeconds != 120 {
		t.Fatal(
			"unexpected progress seconds",
		)
	}

	if progressService.receivedInput.Completed {
		t.Fatal(
			"expected incomplete input",
		)
	}

	var response lessonProgressResponse

	if err := json.Unmarshal(
		recorder.Body.Bytes(),
		&response,
	); err != nil {
		t.Fatal(err)
	}

	if response.ID != "progress-123" ||
		response.LessonID != lessonID ||
		response.StudentID != "student-123" {

		t.Fatal(
			"unexpected progress response",
		)
	}

	if response.ProgressSeconds != 120 {
		t.Fatal(
			"unexpected response progress seconds",
		)
	}

	if response.Completed {
		t.Fatal(
			"expected incomplete response",
		)
	}

	if response.CompletedAt != nil {
		t.Fatal(
			"expected nil completion time",
		)
	}
}

func TestLessonProgressHandler_Update_ZeroProgress(
	t *testing.T,
) {

	progressService :=
		&fakeLessonProgressHandlerService{
			progress: &model.LessonProgress{},
		}

	progressHandler := NewLessonProgressHandler(
		progressService,
		zap.NewNop(),
	)

	recorder :=
		performLessonProgressHandlerRequest(
			t,
			progressHandler,
			http.MethodPut,
			"/lessons/44444444-4444-4444-4444-444444444444/progress",
			`{"progress_seconds": 0}`,
			"student-123",
		)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusOK,
			recorder.Code,
		)
	}

	if !progressService.updateCalled {
		t.Fatal(
			"expected zero progress to be accepted",
		)
	}

	if progressService.receivedInput.ProgressSeconds != 0 {
		t.Fatal(
			"expected zero progress",
		)
	}
}

func TestLessonProgressHandler_Get(
	t *testing.T,
) {

	const lessonID = "44444444-4444-4444-4444-444444444444"

	completedAt := time.Date(
		2026,
		time.September,
		3,
		15,
		0,
		0,
		0,
		time.UTC,
	)

	progressService :=
		&fakeLessonProgressHandlerService{
			progress: &model.LessonProgress{
				ID:              "progress-123",
				LessonID:        lessonID,
				StudentID:       "student-123",
				ProgressSeconds: 600,
				CompletedAt:     &completedAt,
				CreatedAt:       completedAt,
				UpdatedAt:       completedAt,
			},
		}

	progressHandler := NewLessonProgressHandler(
		progressService,
		zap.NewNop(),
	)

	recorder :=
		performLessonProgressHandlerRequest(
			t,
			progressHandler,
			http.MethodGet,
			"/lessons/"+lessonID+"/progress",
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

	if !progressService.getCalled {
		t.Fatal(
			"expected GetProgress to be called",
		)
	}

	if progressService.receivedUserID !=
		"student-123" ||
		progressService.receivedLessonID !=
			lessonID {

		t.Fatal(
			"unexpected progress query arguments",
		)
	}

	var response lessonProgressResponse

	if err := json.Unmarshal(
		recorder.Body.Bytes(),
		&response,
	); err != nil {
		t.Fatal(err)
	}

	if !response.Completed {
		t.Fatal(
			"expected completed response",
		)
	}

	if response.CompletedAt == nil ||
		!response.CompletedAt.Equal(
			completedAt,
		) {

		t.Fatal(
			"unexpected completion time",
		)
	}
}

func TestLessonProgressHandler_Update_InvalidRequest(
	t *testing.T,
) {

	tests := []struct {
		name string
		body string
	}{
		{
			name: "invalid_json",
			body: `{"progress_seconds":`,
		},
		{
			name: "missing_progress_seconds",
			body: `{}`,
		},
		{
			name: "null_progress_seconds",
			body: `{"progress_seconds": null}`,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			progressService :=
				&fakeLessonProgressHandlerService{}

			progressHandler :=
				NewLessonProgressHandler(
					progressService,
					zap.NewNop(),
				)

			recorder :=
				performLessonProgressHandlerRequest(
					t,
					progressHandler,
					http.MethodPut,
					"/lessons/44444444-4444-4444-4444-444444444444/progress",
					test.body,
					"student-123",
				)

			if recorder.Code !=
				http.StatusBadRequest {

				t.Fatalf(
					"expected status %d, got %d",
					http.StatusBadRequest,
					recorder.Code,
				)
			}

			if progressService.updateCalled {
				t.Fatal(
					"UpdateProgress must not be called",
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
				"invalid_request" {

				t.Fatalf(
					"expected invalid_request, got %s",
					response.Code,
				)
			}
		})
	}
}

func TestLessonProgressHandler_MissingContext(
	t *testing.T,
) {

	tests := []struct {
		name   string
		method string
		body   string
	}{
		{
			name:   "update",
			method: http.MethodPut,
			body: `{
				"progress_seconds": 30
			}`,
		},
		{
			name:   "get",
			method: http.MethodGet,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			progressService :=
				&fakeLessonProgressHandlerService{}

			progressHandler :=
				NewLessonProgressHandler(
					progressService,
					zap.NewNop(),
				)

			recorder :=
				performLessonProgressHandlerRequest(
					t,
					progressHandler,
					test.method,
					"/lessons/44444444-4444-4444-4444-444444444444/progress",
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

			if progressService.updateCalled ||
				progressService.getCalled {

				t.Fatal(
					"progress service must not be called",
				)
			}
		})
	}
}

func TestLessonProgressHandler_ServiceErrors(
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
			name:           "invalid_lesson_id",
			method:         http.MethodPut,
			err:            service.ErrInvalidLessonID,
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_lesson_id",
		},
		{
			name:           "invalid_progress_seconds",
			method:         http.MethodPut,
			err:            service.ErrInvalidProgressSeconds,
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_progress_seconds",
		},
		{
			name:           "forbidden",
			method:         http.MethodPut,
			err:            service.ErrLessonProgressForbidden,
			expectedStatus: http.StatusForbidden,
			expectedCode:   "lesson_progress_forbidden",
		},
		{
			name:           "unavailable",
			method:         http.MethodGet,
			err:            service.ErrLessonProgressUnavailable,
			expectedStatus: http.StatusForbidden,
			expectedCode:   "lesson_progress_unavailable",
		},
		{
			name:           "user_disabled",
			method:         http.MethodGet,
			err:            service.ErrUserDisabled,
			expectedStatus: http.StatusForbidden,
			expectedCode:   "user_disabled",
		},
		{
			name:           "lesson_not_found",
			method:         http.MethodGet,
			err:            repository.ErrLessonNotFound,
			expectedStatus: http.StatusNotFound,
			expectedCode:   "lesson_not_found",
		},
		{
			name:           "progress_not_found",
			method:         http.MethodGet,
			err:            repository.ErrLessonProgressNotFound,
			expectedStatus: http.StatusNotFound,
			expectedCode:   "lesson_progress_not_found",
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
			name:   "internal_error",
			method: http.MethodGet,
			err: errors.New(
				"unexpected progress error",
			),
			expectedStatus: http.StatusInternalServerError,
			expectedCode:   "internal_error",
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			progressService :=
				&fakeLessonProgressHandlerService{}

			body := ""

			if test.method == http.MethodPut {

				progressService.updateErr =
					test.err

				body = `{
					"progress_seconds": 30
				}`
			} else {
				progressService.getErr =
					test.err
			}

			progressHandler :=
				NewLessonProgressHandler(
					progressService,
					zap.NewNop(),
				)

			recorder :=
				performLessonProgressHandlerRequest(
					t,
					progressHandler,
					test.method,
					"/lessons/44444444-4444-4444-4444-444444444444/progress",
					body,
					"student-123",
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
