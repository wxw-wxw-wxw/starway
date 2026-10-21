package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/wxw-wxw-wxw/starway/internal/middleware"
	"github.com/wxw-wxw-wxw/starway/internal/model"
	"github.com/wxw-wxw-wxw/starway/internal/repository"
	"github.com/wxw-wxw-wxw/starway/internal/service"
)

type fakeEnrollmentHandlerService struct {
	enrollCalled bool

	receivedUserID   string
	receivedCourseID string

	enrollment *model.CourseEnrollment
	err        error

	listMyCoursesCalled bool

	receivedListUserID string
	receivedLimit      int
	receivedOffset     int

	enrolledCourses []model.EnrolledCourse
	listErr         error
}

func (f *fakeEnrollmentHandlerService) EnrollCourse(
	ctx context.Context,
	userID string,
	courseID string,
) (*model.CourseEnrollment, error) {

	f.enrollCalled = true
	f.receivedUserID = userID
	f.receivedCourseID = courseID

	if f.err != nil {
		return nil, f.err
	}

	return f.enrollment, nil
}

func (f *fakeEnrollmentHandlerService) ListMyCourses(
	ctx context.Context,
	userID string,
	limit int,
	offset int,
) ([]model.EnrolledCourse, error) {

	f.listMyCoursesCalled = true
	f.receivedListUserID = userID
	f.receivedLimit = limit
	f.receivedOffset = offset

	if f.listErr != nil {
		return nil, f.listErr
	}

	return f.enrolledCourses, nil
}

func performEnrollCourseRequest(
	t *testing.T,
	enrollmentHandler *EnrollmentHandler,
	target string,
	userID any,
) *httptest.ResponseRecorder {

	t.Helper()

	gin.SetMode(
		gin.TestMode,
	)

	engine := gin.New()

	engine.POST(
		"/courses/:course_id/enrollments",
		func(c *gin.Context) {

			if userID != nil {
				c.Set(
					middleware.ContextUserID,
					userID,
				)
			}

			enrollmentHandler.Enroll(c)
		},
	)

	request := httptest.NewRequest(
		http.MethodPost,
		target,
		nil,
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	return recorder
}

func performListEnrolledCoursesRequest(
	t *testing.T,
	enrollmentHandler *EnrollmentHandler,
	target string,
	userID any,
) *httptest.ResponseRecorder {

	t.Helper()

	gin.SetMode(
		gin.TestMode,
	)

	engine := gin.New()

	engine.GET(
		"/enrollments/mine",
		func(c *gin.Context) {

			if userID != nil {
				c.Set(
					middleware.ContextUserID,
					userID,
				)
			}

			enrollmentHandler.ListMine(c)
		},
	)

	request := httptest.NewRequest(
		http.MethodGet,
		target,
		nil,
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	return recorder
}

func TestEnrollmentHandler_Enroll_Success(
	t *testing.T,
) {

	const courseID = "22222222-2222-2222-2222-222222222222"

	createdAt := time.Date(
		2026,
		time.August,
		29,
		18,
		0,
		0,
		0,
		time.UTC,
	)

	updatedAt := createdAt.Add(
		time.Minute,
	)

	enrollmentService := &fakeEnrollmentHandlerService{
		enrollment: &model.CourseEnrollment{
			ID:        "enrollment-123",
			CourseID:  courseID,
			StudentID: "student-123",
			Status:    model.EnrollmentStatusActive,
			CreatedAt: createdAt,
			UpdatedAt: updatedAt,
		},
	}

	enrollmentHandler := NewEnrollmentHandler(
		enrollmentService,
		zap.NewNop(),
	)

	recorder := performEnrollCourseRequest(
		t,
		enrollmentHandler,
		"/courses/"+courseID+"/enrollments",
		"student-123",
	)

	if recorder.Code != http.StatusCreated {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusCreated,
			recorder.Code,
		)
	}

	if !enrollmentService.enrollCalled {
		t.Fatal(
			"expected EnrollCourse to be called",
		)
	}

	if enrollmentService.receivedUserID !=
		"student-123" {

		t.Fatalf(
			"expected student ID student-123, got %s",
			enrollmentService.receivedUserID,
		)
	}

	if enrollmentService.receivedCourseID != courseID {
		t.Fatalf(
			"expected course ID %s, got %s",
			courseID,
			enrollmentService.receivedCourseID,
		)
	}

	var response enrollmentResponse

	if err := json.Unmarshal(
		recorder.Body.Bytes(),
		&response,
	); err != nil {

		t.Fatal(err)
	}

	if response.ID != "enrollment-123" {
		t.Fatalf(
			"expected enrollment ID enrollment-123, got %s",
			response.ID,
		)
	}

	if response.CourseID != courseID {
		t.Fatalf(
			"expected course ID %s, got %s",
			courseID,
			response.CourseID,
		)
	}

	if response.StudentID != "student-123" {
		t.Fatalf(
			"expected student ID student-123, got %s",
			response.StudentID,
		)
	}

	if response.Status != model.EnrollmentStatusActive {
		t.Fatalf(
			"expected active status, got %s",
			response.Status,
		)
	}

	if !response.CreatedAt.Equal(
		createdAt,
	) {
		t.Fatal(
			"unexpected created time",
		)
	}

	if !response.UpdatedAt.Equal(
		updatedAt,
	) {
		t.Fatal(
			"unexpected updated time",
		)
	}
}

func TestEnrollmentHandler_Enroll_MissingContext(
	t *testing.T,
) {

	enrollmentService := &fakeEnrollmentHandlerService{}

	enrollmentHandler := NewEnrollmentHandler(
		enrollmentService,
		zap.NewNop(),
	)

	recorder := performEnrollCourseRequest(
		t,
		enrollmentHandler,
		"/courses/22222222-2222-2222-2222-222222222222/enrollments",
		nil,
	)

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusInternalServerError,
			recorder.Code,
		)
	}

	if enrollmentService.enrollCalled {
		t.Fatal(
			"EnrollCourse must not be called without user context",
		)
	}

	var response errorResponse

	if err := json.Unmarshal(
		recorder.Body.Bytes(),
		&response,
	); err != nil {

		t.Fatal(err)
	}

	if response.Code != "missing_context" {
		t.Fatalf(
			"expected missing_context, got %s",
			response.Code,
		)
	}
}

func TestEnrollmentHandler_Enroll_ServiceErrors(
	t *testing.T,
) {

	tests := []struct {
		name           string
		err            error
		expectedStatus int
		expectedCode   string
	}{
		{
			name:           "invalid_course_id",
			err:            service.ErrInvalidCourseID,
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_course_id",
		},
		{
			name:           "enrollment_forbidden",
			err:            service.ErrCourseEnrollmentForbidden,
			expectedStatus: http.StatusForbidden,
			expectedCode:   "course_enrollment_forbidden",
		},
		{
			name:           "user_disabled",
			err:            service.ErrUserDisabled,
			expectedStatus: http.StatusForbidden,
			expectedCode:   "user_disabled",
		},
		{
			name:           "user_not_found",
			err:            repository.ErrUserNotFound,
			expectedStatus: http.StatusNotFound,
			expectedCode:   "user_not_found",
		},
		{
			name:           "course_not_found",
			err:            repository.ErrCourseNotFound,
			expectedStatus: http.StatusNotFound,
			expectedCode:   "course_not_found",
		},
		{
			name:           "course_not_open",
			err:            repository.ErrCourseNotOpenForEnrollment,
			expectedStatus: http.StatusConflict,
			expectedCode:   "course_not_open_for_enrollment",
		},
		{
			name:           "already_enrolled",
			err:            repository.ErrEnrollmentAlreadyExists,
			expectedStatus: http.StatusConflict,
			expectedCode:   "enrollment_already_exists",
		},
		{
			name:           "capacity_reached",
			err:            repository.ErrCourseCapacityReached,
			expectedStatus: http.StatusConflict,
			expectedCode:   "course_capacity_reached",
		},
		{
			name: "internal_error",
			err: errors.New(
				"unexpected enrollment error",
			),
			expectedStatus: http.StatusInternalServerError,
			expectedCode:   "internal_error",
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			enrollmentService :=
				&fakeEnrollmentHandlerService{
					err: test.err,
				}

			enrollmentHandler := NewEnrollmentHandler(
				enrollmentService,
				zap.NewNop(),
			)

			recorder := performEnrollCourseRequest(
				t,
				enrollmentHandler,
				"/courses/22222222-2222-2222-2222-222222222222/enrollments",
				"student-123",
			)

			if recorder.Code != test.expectedStatus {
				t.Fatalf(
					"expected status %d, got %d",
					test.expectedStatus,
					recorder.Code,
				)
			}

			if !enrollmentService.enrollCalled {
				t.Fatal(
					"expected EnrollCourse to be called",
				)
			}

			var response errorResponse

			if err := json.Unmarshal(
				recorder.Body.Bytes(),
				&response,
			); err != nil {

				t.Fatal(err)
			}

			if response.Code != test.expectedCode {
				t.Fatalf(
					"expected code %s, got %s",
					test.expectedCode,
					response.Code,
				)
			}
		})
	}
}

func TestEnrollmentHandler_ListMine_Success(
	t *testing.T,
) {

	enrollmentCreatedAt := time.Date(
		2026,
		time.August,
		29,
		18,
		0,
		0,
		0,
		time.UTC,
	)

	courseCreatedAt := enrollmentCreatedAt.Add(
		-time.Hour,
	)

	enrollmentService := &fakeEnrollmentHandlerService{
		enrolledCourses: []model.EnrolledCourse{
			{
				Enrollment: model.CourseEnrollment{
					ID:        "enrollment-1",
					CourseID:  "course-1",
					StudentID: "student-123",
					Status:    model.EnrollmentStatusActive,
					CreatedAt: enrollmentCreatedAt,
					UpdatedAt: enrollmentCreatedAt,
				},
				Course: model.Course{
					ID:        "course-1",
					TeacherID: "teacher-1",
					Title:     "Go Backend",
					Status:    model.CourseStatusPublished,
					CreatedAt: courseCreatedAt,
					UpdatedAt: courseCreatedAt,
				},
			},
		},
	}

	enrollmentHandler := NewEnrollmentHandler(
		enrollmentService,
		zap.NewNop(),
	)

	recorder := performListEnrolledCoursesRequest(
		t,
		enrollmentHandler,
		"/enrollments/mine?limit=10&offset=5",
		"student-123",
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusOK,
			recorder.Code,
		)
	}

	if !enrollmentService.listMyCoursesCalled {
		t.Fatal(
			"expected ListMyCourses to be called",
		)
	}

	if enrollmentService.receivedListUserID !=
		"student-123" {

		t.Fatalf(
			"expected student ID student-123, got %s",
			enrollmentService.receivedListUserID,
		)
	}

	if enrollmentService.receivedLimit != 10 ||
		enrollmentService.receivedOffset != 5 {

		t.Fatal(
			"unexpected pagination passed to service",
		)
	}

	var response enrolledCourseListResponse

	if err := json.Unmarshal(
		recorder.Body.Bytes(),
		&response,
	); err != nil {
		t.Fatal(err)
	}

	if len(response.Items) != 1 {
		t.Fatalf(
			"expected 1 enrolled course, got %d",
			len(response.Items),
		)
	}

	if response.Items[0].Enrollment.ID !=
		"enrollment-1" {

		t.Fatalf(
			"expected enrollment ID enrollment-1, got %s",
			response.Items[0].Enrollment.ID,
		)
	}

	if response.Items[0].Course.ID != "course-1" {
		t.Fatalf(
			"expected course ID course-1, got %s",
			response.Items[0].Course.ID,
		)
	}

	if response.Limit != 10 ||
		response.Offset != 5 {

		t.Fatal(
			"unexpected response pagination",
		)
	}
}

func TestEnrollmentHandler_ListMine_EmptyUsesDefaultLimit(
	t *testing.T,
) {

	enrollmentService := &fakeEnrollmentHandlerService{}

	enrollmentHandler := NewEnrollmentHandler(
		enrollmentService,
		zap.NewNop(),
	)

	recorder := performListEnrolledCoursesRequest(
		t,
		enrollmentHandler,
		"/enrollments/mine",
		"student-123",
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusOK,
			recorder.Code,
		)
	}

	if enrollmentService.receivedLimit != 0 {
		t.Fatalf(
			"expected handler to pass limit 0, got %d",
			enrollmentService.receivedLimit,
		)
	}

	var response enrolledCourseListResponse

	if err := json.Unmarshal(
		recorder.Body.Bytes(),
		&response,
	); err != nil {
		t.Fatal(err)
	}

	if response.Items == nil {
		t.Fatal(
			"expected items to be an empty array, got null",
		)
	}

	if len(response.Items) != 0 {
		t.Fatalf(
			"expected empty items, got %d",
			len(response.Items),
		)
	}

	if response.Limit != service.DefaultCourseListLimit {
		t.Fatalf(
			"expected default limit %d, got %d",
			service.DefaultCourseListLimit,
			response.Limit,
		)
	}
}

func TestEnrollmentHandler_ListMine_InvalidQuery(
	t *testing.T,
) {

	tests := []struct {
		name   string
		target string
	}{
		{
			name:   "invalid_limit",
			target: "/enrollments/mine?limit=abc",
		},
		{
			name:   "invalid_offset",
			target: "/enrollments/mine?offset=abc",
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			enrollmentService :=
				&fakeEnrollmentHandlerService{}

			enrollmentHandler := NewEnrollmentHandler(
				enrollmentService,
				zap.NewNop(),
			)

			recorder :=
				performListEnrolledCoursesRequest(
					t,
					enrollmentHandler,
					test.target,
					"student-123",
				)

			if recorder.Code != http.StatusBadRequest {
				t.Fatalf(
					"expected status %d, got %d",
					http.StatusBadRequest,
					recorder.Code,
				)
			}

			if enrollmentService.listMyCoursesCalled {
				t.Fatal(
					"ListMyCourses must not be called for invalid query",
				)
			}

			var response errorResponse

			if err := json.Unmarshal(
				recorder.Body.Bytes(),
				&response,
			); err != nil {
				t.Fatal(err)
			}

			if response.Code != "invalid_pagination" {
				t.Fatalf(
					"expected invalid_pagination, got %s",
					response.Code,
				)
			}
		})
	}
}

func TestEnrollmentHandler_ListMine_MissingContext(
	t *testing.T,
) {

	enrollmentService := &fakeEnrollmentHandlerService{}

	enrollmentHandler := NewEnrollmentHandler(
		enrollmentService,
		zap.NewNop(),
	)

	recorder := performListEnrolledCoursesRequest(
		t,
		enrollmentHandler,
		"/enrollments/mine",
		nil,
	)

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusInternalServerError,
			recorder.Code,
		)
	}

	if enrollmentService.listMyCoursesCalled {
		t.Fatal(
			"ListMyCourses must not be called without user context",
		)
	}
}

func TestEnrollmentHandler_ListMine_ServiceErrors(
	t *testing.T,
) {

	tests := []struct {
		name           string
		err            error
		expectedStatus int
		expectedCode   string
	}{
		{
			name:           "invalid_pagination",
			err:            service.ErrInvalidCoursePagination,
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_pagination",
		},
		{
			name:           "listing_forbidden",
			err:            service.ErrEnrollmentListingForbidden,
			expectedStatus: http.StatusForbidden,
			expectedCode:   "enrollment_listing_forbidden",
		},
		{
			name:           "user_disabled",
			err:            service.ErrUserDisabled,
			expectedStatus: http.StatusForbidden,
			expectedCode:   "user_disabled",
		},
		{
			name:           "user_not_found",
			err:            repository.ErrUserNotFound,
			expectedStatus: http.StatusNotFound,
			expectedCode:   "user_not_found",
		},
		{
			name: "internal_error",
			err: errors.New(
				"unexpected enrolled course list error",
			),
			expectedStatus: http.StatusInternalServerError,
			expectedCode:   "internal_error",
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			enrollmentService :=
				&fakeEnrollmentHandlerService{
					listErr: test.err,
				}

			enrollmentHandler := NewEnrollmentHandler(
				enrollmentService,
				zap.NewNop(),
			)

			recorder :=
				performListEnrolledCoursesRequest(
					t,
					enrollmentHandler,
					"/enrollments/mine",
					"student-123",
				)

			if recorder.Code != test.expectedStatus {
				t.Fatalf(
					"expected status %d, got %d",
					test.expectedStatus,
					recorder.Code,
				)
			}

			if !enrollmentService.listMyCoursesCalled {
				t.Fatal(
					"expected ListMyCourses to be called",
				)
			}

			var response errorResponse

			if err := json.Unmarshal(
				recorder.Body.Bytes(),
				&response,
			); err != nil {
				t.Fatal(err)
			}

			if response.Code != test.expectedCode {
				t.Fatalf(
					"expected code %s, got %s",
					test.expectedCode,
					response.Code,
				)
			}
		})
	}
}
