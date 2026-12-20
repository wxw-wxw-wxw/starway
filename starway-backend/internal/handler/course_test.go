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

type fakeCourseHandlerService struct {
	createCalled bool

	receivedUserID      string
	receivedTitle       string
	receivedDescription *string
	receivedCapacity    *int

	course *model.Course
	err    error

	getCalled bool

	receivedGetUserID   string
	receivedGetCourseID string

	getCourse *model.Course
	getErr    error

	listMyCalled        bool
	listPublishedCalled bool
	receivedSearch      model.CourseSearch

	receivedListUserID string
	receivedLimit      int
	receivedOffset     int
	receivedCursor     string
	nextCursor         string

	courses          []model.Course
	listMyErr        error
	listPublishedErr error

	updateStatusCalled bool

	receivedUpdateUserID   string
	receivedUpdateCourseID string
	receivedUpdateStatus   string

	updatedCourse   *model.Course
	updateStatusErr error

	updateDetailsCalled bool

	receivedUpdateDetailsUserID   string
	receivedUpdateDetailsCourseID string
	receivedUpdateDetailsInput    service.UpdateCourseDetailsInput

	updatedDetailsCourse *model.Course
	updateDetailsErr     error
}

func (f *fakeCourseHandlerService) CreateCourse(
	ctx context.Context,
	userID string,
	title string,
	description *string,
	capacity *int,
) (*model.Course, error) {

	f.createCalled = true
	f.receivedUserID = userID
	f.receivedTitle = title
	f.receivedDescription = description
	f.receivedCapacity = capacity

	if f.err != nil {
		return nil, f.err
	}

	return f.course, nil
}

func (f *fakeCourseHandlerService) GetCourse(
	ctx context.Context,
	userID string,
	courseID string,
) (*model.Course, error) {

	f.getCalled = true
	f.receivedGetUserID = userID
	f.receivedGetCourseID = courseID

	if f.getErr != nil {
		return nil, f.getErr
	}

	return f.getCourse, nil
}

func (f *fakeCourseHandlerService) UpdateCourseStatus(
	ctx context.Context,
	userID string,
	courseID string,
	newStatus string,
) (*model.Course, error) {

	f.updateStatusCalled = true
	f.receivedUpdateUserID = userID
	f.receivedUpdateCourseID = courseID
	f.receivedUpdateStatus = newStatus

	if f.updateStatusErr != nil {
		return nil, f.updateStatusErr
	}

	return f.updatedCourse, nil
}

func (f *fakeCourseHandlerService) UpdateCourseDetails(
	ctx context.Context,
	userID string,
	courseID string,
	input service.UpdateCourseDetailsInput,
) (*model.Course, error) {

	f.updateDetailsCalled = true
	f.receivedUpdateDetailsUserID = userID
	f.receivedUpdateDetailsCourseID = courseID
	f.receivedUpdateDetailsInput = input

	if f.updateDetailsErr != nil {
		return nil, f.updateDetailsErr
	}

	return f.updatedDetailsCourse, nil
}

func (f *fakeCourseHandlerService) ListMyCourses(
	ctx context.Context,
	userID string,
	limit int,
	offset int,
) ([]model.Course, error) {

	f.listMyCalled = true
	f.receivedListUserID = userID
	f.receivedLimit = limit
	f.receivedOffset = offset

	if f.listMyErr != nil {
		return nil, f.listMyErr
	}

	return f.courses, nil
}

func (f *fakeCourseHandlerService) ListPublishedCoursePage(
	_ context.Context,
	userID string,
	search *model.CourseSearch,
	limit int,
	offset int,
	cursor string,
) (service.PublishedCoursePage, error) {
	if search == nil {
		f.listPublishedCalled = true
	} else {
		f.receivedSearch = *search
	}
	f.receivedListUserID = userID
	f.receivedLimit = limit
	f.receivedOffset = offset
	f.receivedCursor = cursor

	return service.PublishedCoursePage{Courses: f.courses, NextCursor: f.nextCursor}, f.listPublishedErr
}

func performCreateCourseRequest(
	t *testing.T,
	courseHandler *CourseHandler,
	body string,
	userID any,
) *httptest.ResponseRecorder {

	t.Helper()

	gin.SetMode(
		gin.TestMode,
	)

	engine := gin.New()

	engine.POST(
		"/courses",
		func(c *gin.Context) {

			if userID != nil {
				c.Set(
					middleware.ContextUserID,
					userID,
				)
			}

			courseHandler.Create(c)
		},
	)

	request := httptest.NewRequest(
		http.MethodPost,
		"/courses",
		strings.NewReader(body),
	)

	request.Header.Set(
		"Content-Type",
		"application/json",
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	return recorder
}

func performCourseListRequest(
	t *testing.T,
	courseHandler *CourseHandler,
	target string,
	userID any,
	mine bool,
) *httptest.ResponseRecorder {

	t.Helper()

	gin.SetMode(
		gin.TestMode,
	)

	engine := gin.New()

	route := "/courses"
	handlerFunction := courseHandler.ListPublished

	if mine {
		route = "/courses/mine"
		handlerFunction = courseHandler.ListMine
	}

	engine.GET(
		route,
		func(c *gin.Context) {

			if userID != nil {
				c.Set(
					middleware.ContextUserID,
					userID,
				)
			}

			handlerFunction(c)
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

func performGetCourseRequest(
	t *testing.T,
	courseHandler *CourseHandler,
	target string,
	userID any,
) *httptest.ResponseRecorder {

	t.Helper()

	gin.SetMode(
		gin.TestMode,
	)

	engine := gin.New()

	engine.GET(
		"/courses/:course_id",
		func(c *gin.Context) {

			if userID != nil {
				c.Set(
					middleware.ContextUserID,
					userID,
				)
			}

			courseHandler.Get(c)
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

func performUpdateCourseStatusRequest(
	t *testing.T,
	courseHandler *CourseHandler,
	target string,
	body string,
	userID any,
) *httptest.ResponseRecorder {

	t.Helper()

	gin.SetMode(
		gin.TestMode,
	)

	engine := gin.New()

	engine.PATCH(
		"/courses/:course_id/status",
		func(c *gin.Context) {

			if userID != nil {
				c.Set(
					middleware.ContextUserID,
					userID,
				)
			}

			courseHandler.UpdateStatus(c)
		},
	)

	request := httptest.NewRequest(
		http.MethodPatch,
		target,
		strings.NewReader(body),
	)

	request.Header.Set(
		"Content-Type",
		"application/json",
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	return recorder
}

func performUpdateCourseDetailsRequest(
	t *testing.T,
	courseHandler *CourseHandler,
	target string,
	body string,
	userID any,
) *httptest.ResponseRecorder {

	t.Helper()

	gin.SetMode(
		gin.TestMode,
	)

	engine := gin.New()

	engine.PATCH(
		"/courses/:course_id",
		func(c *gin.Context) {

			if userID != nil {
				c.Set(
					middleware.ContextUserID,
					userID,
				)
			}

			courseHandler.Update(c)
		},
	)

	request := httptest.NewRequest(
		http.MethodPatch,
		target,
		strings.NewReader(body),
	)

	request.Header.Set(
		"Content-Type",
		"application/json",
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	return recorder
}

func TestCourseHandler_Create_Success(
	t *testing.T,
) {

	createdAt := time.Date(
		2026,
		time.August,
		25,
		10,
		0,
		0,
		0,
		time.UTC,
	)

	description := "Go 后端课程"
	capacity := 30

	courseService := &fakeCourseHandlerService{
		course: &model.Course{
			ID:          "course-123",
			TeacherID:   "teacher-123",
			Title:       "Go Backend",
			Description: &description,
			Status:      model.CourseStatusDraft,
			Capacity:    &capacity,
			CreatedAt:   createdAt,
			UpdatedAt:   createdAt,
		},
	}

	courseHandler := NewCourseHandler(
		courseService,
		zap.NewNop(),
	)

	recorder := performCreateCourseRequest(
		t,
		courseHandler,
		`{
			"title": "  Go Backend  ",
			"description": "  Go 后端课程  ",
			"capacity": 30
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

	if !courseService.createCalled {
		t.Fatal(
			"expected CreateCourse to be called",
		)
	}

	if courseService.receivedUserID != "teacher-123" {
		t.Fatalf(
			"expected user ID teacher-123, got %s",
			courseService.receivedUserID,
		)
	}

	if courseService.receivedTitle != "  Go Backend  " {
		t.Fatalf(
			"unexpected title received by service: %q",
			courseService.receivedTitle,
		)
	}

	if courseService.receivedDescription == nil ||
		*courseService.receivedDescription != "  Go 后端课程  " {

		t.Fatal(
			"unexpected description received by service",
		)
	}

	if courseService.receivedCapacity == nil ||
		*courseService.receivedCapacity != 30 {

		t.Fatal(
			"unexpected capacity received by service",
		)
	}

	var response courseResponse

	if err := json.Unmarshal(
		recorder.Body.Bytes(),
		&response,
	); err != nil {

		t.Fatal(err)
	}

	if response.ID != "course-123" {
		t.Fatalf(
			"expected course ID course-123, got %s",
			response.ID,
		)
	}

	if response.TeacherID != "teacher-123" {
		t.Fatalf(
			"expected teacher ID teacher-123, got %s",
			response.TeacherID,
		)
	}

	if response.Title != "Go Backend" {
		t.Fatalf(
			"expected title Go Backend, got %s",
			response.Title,
		)
	}

	if response.Status != model.CourseStatusDraft {
		t.Fatalf(
			"expected draft status, got %s",
			response.Status,
		)
	}

	if response.Capacity == nil ||
		*response.Capacity != 30 {

		t.Fatal(
			"unexpected response capacity",
		)
	}
}

func TestCourseHandler_Create_InvalidJSON(
	t *testing.T,
) {

	courseService := &fakeCourseHandlerService{}

	courseHandler := NewCourseHandler(
		courseService,
		zap.NewNop(),
	)

	recorder := performCreateCourseRequest(
		t,
		courseHandler,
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

	if courseService.createCalled {
		t.Fatal(
			"CreateCourse must not be called for invalid JSON",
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

func TestCourseHandler_Create_MissingContext(
	t *testing.T,
) {

	tests := []struct {
		name   string
		userID any
	}{
		{
			name:   "missing",
			userID: nil,
		},
		{
			name:   "wrong_type",
			userID: 123,
		},
		{
			name:   "empty",
			userID: "",
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			courseService := &fakeCourseHandlerService{}

			courseHandler := NewCourseHandler(
				courseService,
				zap.NewNop(),
			)

			recorder := performCreateCourseRequest(
				t,
				courseHandler,
				`{"title":"Go Backend"}`,
				test.userID,
			)

			if recorder.Code != http.StatusInternalServerError {
				t.Fatalf(
					"expected status %d, got %d",
					http.StatusInternalServerError,
					recorder.Code,
				)
			}

			if courseService.createCalled {
				t.Fatal(
					"CreateCourse must not be called without valid context",
				)
			}
		})
	}
}

func TestCourseHandler_Create_ServiceErrors(
	t *testing.T,
) {

	tests := []struct {
		name           string
		err            error
		expectedStatus int
		expectedCode   string
	}{
		{
			name:           "invalid_title",
			err:            service.ErrInvalidCourseTitle,
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_course_title",
		},
		{
			name:           "invalid_capacity",
			err:            service.ErrInvalidCourseCapacity,
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_course_capacity",
		},
		{
			name:           "creation_forbidden",
			err:            service.ErrCourseCreationForbidden,
			expectedStatus: http.StatusForbidden,
			expectedCode:   "course_creation_forbidden",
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
			name:           "teacher_not_found",
			err:            repository.ErrCourseTeacherNotFound,
			expectedStatus: http.StatusNotFound,
			expectedCode:   "user_not_found",
		},
		{
			name: "internal_error",
			err: errors.New(
				"unexpected service error",
			),
			expectedStatus: http.StatusInternalServerError,
			expectedCode:   "internal_error",
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			courseService := &fakeCourseHandlerService{
				err: test.err,
			}

			courseHandler := NewCourseHandler(
				courseService,
				zap.NewNop(),
			)

			recorder := performCreateCourseRequest(
				t,
				courseHandler,
				`{"title":"Go Backend"}`,
				"teacher-123",
			)

			if recorder.Code != test.expectedStatus {
				t.Fatalf(
					"expected status %d, got %d",
					test.expectedStatus,
					recorder.Code,
				)
			}

			if !courseService.createCalled {
				t.Fatal(
					"expected CreateCourse to be called",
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

func TestCourseHandler_ListPublished_Success(
	t *testing.T,
) {

	courseService := &fakeCourseHandlerService{
		courses: []model.Course{
			{
				ID:        "course-1",
				TeacherID: "teacher-1",
				Title:     "Go Backend",
				Status:    model.CourseStatusPublished,
			},
			{
				ID:        "course-2",
				TeacherID: "teacher-2",
				Title:     "AI Agent",
				Status:    model.CourseStatusPublished,
			},
		},
	}

	courseHandler := NewCourseHandler(
		courseService,
		zap.NewNop(),
	)

	recorder := performCourseListRequest(
		t,
		courseHandler,
		"/courses?limit=10&offset=5",
		"student-123",
		false,
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusOK,
			recorder.Code,
		)
	}

	if !courseService.listPublishedCalled {
		t.Fatal(
			"expected ListPublishedCourses to be called",
		)
	}

	if courseService.receivedListUserID != "student-123" {
		t.Fatalf(
			"expected user ID student-123, got %s",
			courseService.receivedListUserID,
		)
	}

	if courseService.receivedLimit != 10 {
		t.Fatalf(
			"expected limit 10, got %d",
			courseService.receivedLimit,
		)
	}

	if courseService.receivedOffset != 5 {
		t.Fatalf(
			"expected offset 5, got %d",
			courseService.receivedOffset,
		)
	}

	var response courseListResponse

	if err := json.Unmarshal(
		recorder.Body.Bytes(),
		&response,
	); err != nil {
		t.Fatal(err)
	}

	if len(response.Items) != 2 {
		t.Fatalf(
			"expected 2 courses, got %d",
			len(response.Items),
		)
	}

	if response.Items[0].ID != "course-1" {
		t.Fatalf(
			"expected first course course-1, got %s",
			response.Items[0].ID,
		)
	}

	if response.Limit != 10 ||
		response.Offset != 5 {

		t.Fatal(
			"unexpected response pagination",
		)
	}
}

func TestCourseHandler_ListPublished_RoutesSearchWithPagination(t *testing.T) {
	courseService := &fakeCourseHandlerService{}
	handler := NewCourseHandler(courseService, zap.NewNop())
	response := performCourseListRequest(t, handler, "/courses?search_by=teacher_name&q=Chen&match=partial&limit=20&offset=40", "student-123", false)
	wantSearch := model.CourseSearch{Field: model.CourseSearchByTeacherName, Keyword: "Chen", Match: model.TeacherNameMatchPartial}
	if response.Code != http.StatusOK || courseService.listPublishedCalled ||
		courseService.receivedSearch != wantSearch || courseService.receivedListUserID != "student-123" ||
		courseService.receivedLimit != 20 || courseService.receivedOffset != 40 {
		t.Fatalf("unexpected search request or response: status=%d service=%+v", response.Code, courseService)
	}
	var body courseListResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Items == nil || len(body.Items) != 0 || body.Offset != 40 {
		t.Fatalf("expected a paginated empty search result, got %+v", body)
	}
}

func TestCourseHandler_ListPublished_CursorContract(t *testing.T) {
	fake := &fakeCourseHandlerService{nextCursor: "next-page"}
	handler := NewCourseHandler(fake, zap.NewNop())
	response := performCourseListRequest(t, handler, "/courses?limit=20&cursor=some-page&search_by=course_name&q=Go", "student-123", false)
	var page courseListResponse
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || fake.receivedCursor != "some-page" || fake.receivedSearch.Keyword != "Go" || page.NextCursor != "next-page" {
		t.Fatalf("cursor request or response not propagated: %d / %+v / %+v", response.Code, fake, page)
	}

	// Both paths are rejected before the concrete service needs a repository or an account lookup.
	handler = NewCourseHandler(service.NewCourseService(nil, nil), zap.NewNop())
	for target, code := range map[string]string{
		"/courses?limit=20&offset=400":                   "course_cursor_required",
		"/courses?cursor=some-page&offset=0":             "invalid_course_cursor",
		"/courses?cursor=":                               "invalid_course_cursor",
		"/courses?cursor=not-a-valid-course-cursor":      "invalid_course_cursor",
		"/courses?search_by=course_name&q=Go&offset=400": "course_cursor_required",
	} {
		response := performCourseListRequest(t, handler, target, "student-123", false)
		var body errorResponse
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if response.Code != http.StatusBadRequest || body.Code != code {
			t.Errorf("%s: got %d / %s, want HTTP 400 / %s", target, response.Code, body.Code, code)
		}
	}
}

func TestCourseHandler_ListPublished_OverloadedReturnsRetryableResponse(t *testing.T) {
	courseService := &fakeCourseHandlerService{listPublishedErr: service.ErrPublishedCourseListBusy}
	handler := NewCourseHandler(courseService, zap.NewNop())
	response := performCourseListRequest(t, handler, "/courses", "student-123", false)

	if response.Code != http.StatusServiceUnavailable || response.Header().Get("Retry-After") != "1" {
		t.Fatalf("expected HTTP 503 with Retry-After, got %d with %v", response.Code, response.Header())
	}
	var body errorResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Code != "course_list_busy" {
		t.Fatalf("unexpected error code %q", body.Code)
	}
}

func TestCourseHandler_ListPublished_EmptyUsesDefaultLimit(
	t *testing.T,
) {

	courseService := &fakeCourseHandlerService{
		courses: nil,
	}

	courseHandler := NewCourseHandler(
		courseService,
		zap.NewNop(),
	)

	recorder := performCourseListRequest(
		t,
		courseHandler,
		"/courses",
		"student-123",
		false,
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusOK,
			recorder.Code,
		)
	}

	if courseService.receivedLimit != 0 {
		t.Fatalf(
			"expected handler to pass limit 0, got %d",
			courseService.receivedLimit,
		)
	}

	var response courseListResponse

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

func TestCourseHandler_ListMine_Success(
	t *testing.T,
) {

	courseService := &fakeCourseHandlerService{
		courses: []model.Course{
			{
				ID:        "course-1",
				TeacherID: "teacher-123",
				Title:     "Draft Course",
				Status:    model.CourseStatusDraft,
			},
		},
	}

	courseHandler := NewCourseHandler(
		courseService,
		zap.NewNop(),
	)

	recorder := performCourseListRequest(
		t,
		courseHandler,
		"/courses/mine?limit=15&offset=2",
		"teacher-123",
		true,
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusOK,
			recorder.Code,
		)
	}

	if !courseService.listMyCalled {
		t.Fatal(
			"expected ListMyCourses to be called",
		)
	}

	if courseService.listPublishedCalled {
		t.Fatal(
			"ListPublishedCourses must not be called",
		)
	}

	if courseService.receivedListUserID != "teacher-123" {
		t.Fatalf(
			"expected teacher ID teacher-123, got %s",
			courseService.receivedListUserID,
		)
	}

	if courseService.receivedLimit != 15 ||
		courseService.receivedOffset != 2 {

		t.Fatal(
			"unexpected pagination passed to service",
		)
	}
}

func TestCourseHandler_List_InvalidQuery(
	t *testing.T,
) {

	tests := []struct {
		name   string
		target string
		mine   bool
	}{
		{
			name:   "published_invalid_limit",
			target: "/courses?limit=abc",
			mine:   false,
		},
		{
			name:   "mine_invalid_offset",
			target: "/courses/mine?offset=abc",
			mine:   true,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			courseService := &fakeCourseHandlerService{}

			courseHandler := NewCourseHandler(
				courseService,
				zap.NewNop(),
			)

			recorder := performCourseListRequest(
				t,
				courseHandler,
				test.target,
				"user-123",
				test.mine,
			)

			if recorder.Code != http.StatusBadRequest {
				t.Fatalf(
					"expected status %d, got %d",
					http.StatusBadRequest,
					recorder.Code,
				)
			}

			if courseService.listMyCalled ||
				courseService.listPublishedCalled {

				t.Fatal(
					"course list service must not be called",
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

func TestCourseHandler_List_MissingContext(
	t *testing.T,
) {

	tests := []struct {
		name   string
		target string
		mine   bool
	}{
		{
			name:   "published",
			target: "/courses",
			mine:   false,
		},
		{
			name:   "mine",
			target: "/courses/mine",
			mine:   true,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			courseService := &fakeCourseHandlerService{}

			courseHandler := NewCourseHandler(
				courseService,
				zap.NewNop(),
			)

			recorder := performCourseListRequest(
				t,
				courseHandler,
				test.target,
				nil,
				test.mine,
			)

			if recorder.Code != http.StatusInternalServerError {
				t.Fatalf(
					"expected status %d, got %d",
					http.StatusInternalServerError,
					recorder.Code,
				)
			}

			if courseService.listMyCalled ||
				courseService.listPublishedCalled {

				t.Fatal(
					"course list service must not be called",
				)
			}
		})
	}
}

func TestCourseHandler_List_ServiceErrors(
	t *testing.T,
) {

	tests := []struct {
		name           string
		mine           bool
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
			name:           "invalid_course_search",
			err:            service.ErrInvalidCourseSearch,
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_course_search",
		},
		{
			name:           "listing_forbidden",
			mine:           true,
			err:            service.ErrCourseListingForbidden,
			expectedStatus: http.StatusForbidden,
			expectedCode:   "course_listing_forbidden",
		},
		{
			name:           "user_disabled",
			err:            service.ErrUserDisabled,
			expectedStatus: http.StatusForbidden,
			expectedCode:   "user_disabled",
		},
		{
			name:           "user_not_found",
			mine:           true,
			err:            repository.ErrUserNotFound,
			expectedStatus: http.StatusNotFound,
			expectedCode:   "user_not_found",
		},
		{
			name: "internal_error",
			err: errors.New(
				"unexpected list error",
			),
			expectedStatus: http.StatusInternalServerError,
			expectedCode:   "internal_error",
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			courseService := &fakeCourseHandlerService{}

			target := "/courses"

			if test.mine {
				target = "/courses/mine"
				courseService.listMyErr = test.err
			} else {
				courseService.listPublishedErr = test.err
			}

			courseHandler := NewCourseHandler(
				courseService,
				zap.NewNop(),
			)

			recorder := performCourseListRequest(
				t,
				courseHandler,
				target,
				"user-123",
				test.mine,
			)

			if recorder.Code != test.expectedStatus {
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

func TestCourseHandler_Get_Success(
	t *testing.T,
) {

	const courseID = "11111111-1111-1111-1111-111111111111"

	description := "Go 后端工程课程"
	capacity := 30

	courseService := &fakeCourseHandlerService{
		getCourse: &model.Course{
			ID:          courseID,
			TeacherID:   "teacher-123",
			Title:       "Go Backend",
			Description: &description,
			Status:      model.CourseStatusPublished,
			Capacity:    &capacity,
		},
	}

	courseHandler := NewCourseHandler(
		courseService,
		zap.NewNop(),
	)

	recorder := performGetCourseRequest(
		t,
		courseHandler,
		"/courses/"+courseID,
		"student-123",
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusOK,
			recorder.Code,
		)
	}

	if !courseService.getCalled {
		t.Fatal(
			"expected GetCourse to be called",
		)
	}

	if courseService.receivedGetUserID != "student-123" {
		t.Fatalf(
			"expected user ID student-123, got %s",
			courseService.receivedGetUserID,
		)
	}

	if courseService.receivedGetCourseID != courseID {
		t.Fatalf(
			"expected course ID %s, got %s",
			courseID,
			courseService.receivedGetCourseID,
		)
	}

	var response courseResponse

	if err := json.Unmarshal(
		recorder.Body.Bytes(),
		&response,
	); err != nil {
		t.Fatal(err)
	}

	if response.ID != courseID {
		t.Fatalf(
			"expected course ID %s, got %s",
			courseID,
			response.ID,
		)
	}

	if response.Title != "Go Backend" {
		t.Fatalf(
			"expected title Go Backend, got %s",
			response.Title,
		)
	}

	if response.Status != model.CourseStatusPublished {
		t.Fatalf(
			"expected published status, got %s",
			response.Status,
		)
	}

	if response.Description == nil ||
		*response.Description != description {

		t.Fatal(
			"unexpected course description",
		)
	}

	if response.Capacity == nil ||
		*response.Capacity != 30 {

		t.Fatal(
			"unexpected course capacity",
		)
	}
}

func TestCourseHandler_Get_MissingContext(
	t *testing.T,
) {

	courseService := &fakeCourseHandlerService{}

	courseHandler := NewCourseHandler(
		courseService,
		zap.NewNop(),
	)

	recorder := performGetCourseRequest(
		t,
		courseHandler,
		"/courses/11111111-1111-1111-1111-111111111111",
		nil,
	)

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusInternalServerError,
			recorder.Code,
		)
	}

	if courseService.getCalled {
		t.Fatal(
			"GetCourse must not be called without user context",
		)
	}
}

func TestCourseHandler_Get_ServiceErrors(
	t *testing.T,
) {

	const validCourseID = "11111111-1111-1111-1111-111111111111"

	tests := []struct {
		name           string
		courseID       string
		err            error
		expectedStatus int
		expectedCode   string
	}{
		{
			name:           "invalid_course_id",
			courseID:       "not-a-uuid",
			err:            service.ErrInvalidCourseID,
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_course_id",
		},
		{
			name:           "access_forbidden",
			courseID:       validCourseID,
			err:            service.ErrCourseAccessForbidden,
			expectedStatus: http.StatusForbidden,
			expectedCode:   "course_access_forbidden",
		},
		{
			name:           "user_disabled",
			courseID:       validCourseID,
			err:            service.ErrUserDisabled,
			expectedStatus: http.StatusForbidden,
			expectedCode:   "user_disabled",
		},
		{
			name:           "course_not_found",
			courseID:       validCourseID,
			err:            repository.ErrCourseNotFound,
			expectedStatus: http.StatusNotFound,
			expectedCode:   "course_not_found",
		},
		{
			name:           "user_not_found",
			courseID:       validCourseID,
			err:            repository.ErrUserNotFound,
			expectedStatus: http.StatusNotFound,
			expectedCode:   "user_not_found",
		},
		{
			name:     "internal_error",
			courseID: validCourseID,
			err: errors.New(
				"unexpected get course error",
			),
			expectedStatus: http.StatusInternalServerError,
			expectedCode:   "internal_error",
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			courseService := &fakeCourseHandlerService{
				getErr: test.err,
			}

			courseHandler := NewCourseHandler(
				courseService,
				zap.NewNop(),
			)

			recorder := performGetCourseRequest(
				t,
				courseHandler,
				"/courses/"+test.courseID,
				"user-123",
			)

			if recorder.Code != test.expectedStatus {
				t.Fatalf(
					"expected status %d, got %d",
					test.expectedStatus,
					recorder.Code,
				)
			}

			if !courseService.getCalled {
				t.Fatal(
					"expected GetCourse to be called",
				)
			}

			if courseService.receivedGetCourseID != test.courseID {
				t.Fatalf(
					"expected course ID %s, got %s",
					test.courseID,
					courseService.receivedGetCourseID,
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

func TestCourseHandler_UpdateStatus_Success(
	t *testing.T,
) {

	const courseID = "11111111-1111-1111-1111-111111111111"

	updatedCourse := &model.Course{
		ID:        courseID,
		TeacherID: "teacher-123",
		Title:     "Go Backend",
		Status:    model.CourseStatusPublished,
	}

	courseService := &fakeCourseHandlerService{
		updatedCourse: updatedCourse,
	}

	courseHandler := NewCourseHandler(
		courseService,
		zap.NewNop(),
	)

	recorder := performUpdateCourseStatusRequest(
		t,
		courseHandler,
		"/courses/"+courseID+"/status",
		`{"status":"  published  "}`,
		"teacher-123",
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusOK,
			recorder.Code,
		)
	}

	if !courseService.updateStatusCalled {
		t.Fatal(
			"expected UpdateCourseStatus to be called",
		)
	}

	if courseService.receivedUpdateUserID != "teacher-123" {
		t.Fatalf(
			"expected user ID teacher-123, got %s",
			courseService.receivedUpdateUserID,
		)
	}

	if courseService.receivedUpdateCourseID != courseID {
		t.Fatalf(
			"expected course ID %s, got %s",
			courseID,
			courseService.receivedUpdateCourseID,
		)
	}

	if courseService.receivedUpdateStatus != "  published  " {
		t.Fatalf(
			"unexpected status received by service: %q",
			courseService.receivedUpdateStatus,
		)
	}

	var response courseResponse

	if err := json.Unmarshal(
		recorder.Body.Bytes(),
		&response,
	); err != nil {
		t.Fatal(err)
	}

	if response.ID != courseID {
		t.Fatalf(
			"expected course ID %s, got %s",
			courseID,
			response.ID,
		)
	}

	if response.Status != model.CourseStatusPublished {
		t.Fatalf(
			"expected published status, got %s",
			response.Status,
		)
	}
}

func TestCourseHandler_UpdateStatus_InvalidJSON(
	t *testing.T,
) {

	courseService := &fakeCourseHandlerService{}

	courseHandler := NewCourseHandler(
		courseService,
		zap.NewNop(),
	)

	recorder := performUpdateCourseStatusRequest(
		t,
		courseHandler,
		"/courses/11111111-1111-1111-1111-111111111111/status",
		`{"status":`,
		"teacher-123",
	)

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusBadRequest,
			recorder.Code,
		)
	}

	if courseService.updateStatusCalled {
		t.Fatal(
			"UpdateCourseStatus must not be called for invalid JSON",
		)
	}
}

func TestCourseHandler_UpdateStatus_MissingContext(
	t *testing.T,
) {

	courseService := &fakeCourseHandlerService{}

	courseHandler := NewCourseHandler(
		courseService,
		zap.NewNop(),
	)

	recorder := performUpdateCourseStatusRequest(
		t,
		courseHandler,
		"/courses/11111111-1111-1111-1111-111111111111/status",
		`{"status":"published"}`,
		nil,
	)

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusInternalServerError,
			recorder.Code,
		)
	}

	if courseService.updateStatusCalled {
		t.Fatal(
			"UpdateCourseStatus must not be called without user context",
		)
	}
}

func TestCourseHandler_UpdateStatus_ServiceErrors(
	t *testing.T,
) {

	const validCourseID = "11111111-1111-1111-1111-111111111111"

	tests := []struct {
		name           string
		courseID       string
		status         string
		err            error
		expectedStatus int
		expectedCode   string
	}{
		{
			name:           "invalid_course_id",
			courseID:       "not-a-uuid",
			status:         model.CourseStatusPublished,
			err:            service.ErrInvalidCourseID,
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_course_id",
		},
		{
			name:           "invalid_target_status",
			courseID:       validCourseID,
			status:         "deleted",
			err:            service.ErrInvalidCourseTargetStatus,
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_course_target_status",
		},
		{
			name:           "update_forbidden",
			courseID:       validCourseID,
			status:         model.CourseStatusPublished,
			err:            service.ErrCourseStatusUpdateForbidden,
			expectedStatus: http.StatusForbidden,
			expectedCode:   "course_status_update_forbidden",
		},
		{
			name:           "user_disabled",
			courseID:       validCourseID,
			status:         model.CourseStatusPublished,
			err:            service.ErrUserDisabled,
			expectedStatus: http.StatusForbidden,
			expectedCode:   "user_disabled",
		},
		{
			name:           "course_not_found",
			courseID:       validCourseID,
			status:         model.CourseStatusPublished,
			err:            repository.ErrCourseNotFound,
			expectedStatus: http.StatusNotFound,
			expectedCode:   "course_not_found",
		},
		{
			name:           "user_not_found",
			courseID:       validCourseID,
			status:         model.CourseStatusPublished,
			err:            repository.ErrUserNotFound,
			expectedStatus: http.StatusNotFound,
			expectedCode:   "user_not_found",
		},
		{
			name:           "invalid_transition",
			courseID:       validCourseID,
			status:         model.CourseStatusPublished,
			err:            service.ErrInvalidCourseStatusTransition,
			expectedStatus: http.StatusConflict,
			expectedCode:   "invalid_course_status_transition",
		},
		{
			name:           "status_conflict",
			courseID:       validCourseID,
			status:         model.CourseStatusPublished,
			err:            repository.ErrCourseStatusConflict,
			expectedStatus: http.StatusConflict,
			expectedCode:   "course_status_conflict",
		},
		{
			name:     "internal_error",
			courseID: validCourseID,
			status:   model.CourseStatusPublished,
			err: errors.New(
				"unexpected update status error",
			),
			expectedStatus: http.StatusInternalServerError,
			expectedCode:   "internal_error",
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			courseService := &fakeCourseHandlerService{
				updateStatusErr: test.err,
			}

			courseHandler := NewCourseHandler(
				courseService,
				zap.NewNop(),
			)

			body := `{"status":"` +
				test.status +
				`"}`

			recorder := performUpdateCourseStatusRequest(
				t,
				courseHandler,
				"/courses/"+test.courseID+"/status",
				body,
				"user-123",
			)

			if recorder.Code != test.expectedStatus {
				t.Fatalf(
					"expected status %d, got %d",
					test.expectedStatus,
					recorder.Code,
				)
			}

			if !courseService.updateStatusCalled {
				t.Fatal(
					"expected UpdateCourseStatus to be called",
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

func TestCourseHandler_Update_Success(
	t *testing.T,
) {

	const courseID = "11111111-1111-1111-1111-111111111111"

	expectedUpdatedAt := time.Date(
		2026,
		time.August,
		28,
		10,
		0,
		0,
		0,
		time.UTC,
	)

	description := "更新后的课程描述"
	capacity := 50

	updatedCourse := &model.Course{
		ID:          courseID,
		TeacherID:   "teacher-123",
		Title:       "Go Backend Updated",
		Description: &description,
		Status:      model.CourseStatusPublished,
		Capacity:    &capacity,
		UpdatedAt:   expectedUpdatedAt.Add(time.Minute),
	}

	courseService := &fakeCourseHandlerService{
		updatedDetailsCourse: updatedCourse,
	}

	courseHandler := NewCourseHandler(
		courseService,
		zap.NewNop(),
	)

	recorder := performUpdateCourseDetailsRequest(
		t,
		courseHandler,
		"/courses/"+courseID,
		`{
			"expected_updated_at": "2026-08-28T10:00:00Z",
			"title": "  Go Backend Updated  ",
			"description": "  更新后的课程描述  ",
			"capacity": 50
		}`,
		"teacher-123",
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusOK,
			recorder.Code,
		)
	}

	if !courseService.updateDetailsCalled {
		t.Fatal(
			"expected UpdateCourseDetails to be called",
		)
	}

	if courseService.receivedUpdateDetailsUserID !=
		"teacher-123" {

		t.Fatalf(
			"expected user ID teacher-123, got %s",
			courseService.receivedUpdateDetailsUserID,
		)
	}

	if courseService.receivedUpdateDetailsCourseID !=
		courseID {

		t.Fatalf(
			"expected course ID %s, got %s",
			courseID,
			courseService.receivedUpdateDetailsCourseID,
		)
	}

	input := courseService.receivedUpdateDetailsInput

	if !input.ExpectedUpdatedAt.Equal(
		expectedUpdatedAt,
	) {
		t.Fatal(
			"unexpected expected_updated_at",
		)
	}

	if !input.TitleProvided ||
		input.Title == nil ||
		*input.Title != "  Go Backend Updated  " {

		t.Fatal(
			"unexpected title input",
		)
	}

	if !input.DescriptionProvided ||
		input.Description == nil ||
		*input.Description != "  更新后的课程描述  " {

		t.Fatal(
			"unexpected description input",
		)
	}

	if !input.CapacityProvided ||
		input.Capacity == nil ||
		*input.Capacity != 50 {

		t.Fatal(
			"unexpected capacity input",
		)
	}

	var response courseResponse

	if err := json.Unmarshal(
		recorder.Body.Bytes(),
		&response,
	); err != nil {

		t.Fatal(err)
	}

	if response.ID != courseID {
		t.Fatalf(
			"expected course ID %s, got %s",
			courseID,
			response.ID,
		)
	}

	if response.Title != "Go Backend Updated" {
		t.Fatalf(
			"expected updated title, got %s",
			response.Title,
		)
	}
}

func TestCourseHandler_Update_DistinguishesMissingAndNull(
	t *testing.T,
) {

	courseService := &fakeCourseHandlerService{
		updatedDetailsCourse: &model.Course{
			ID:     "11111111-1111-1111-1111-111111111111",
			Title:  "Original Course",
			Status: model.CourseStatusDraft,
		},
	}

	courseHandler := NewCourseHandler(
		courseService,
		zap.NewNop(),
	)

	recorder := performUpdateCourseDetailsRequest(
		t,
		courseHandler,
		"/courses/11111111-1111-1111-1111-111111111111",
		`{
			"expected_updated_at": "2026-08-28T10:00:00Z",
			"description": null,
			"capacity": null
		}`,
		"teacher-123",
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusOK,
			recorder.Code,
		)
	}

	input := courseService.receivedUpdateDetailsInput

	if input.TitleProvided {
		t.Fatal(
			"title must be marked as missing",
		)
	}

	if !input.DescriptionProvided {
		t.Fatal(
			"description must be marked as provided",
		)
	}

	if input.Description != nil {
		t.Fatal(
			"description must be nil",
		)
	}

	if !input.CapacityProvided {
		t.Fatal(
			"capacity must be marked as provided",
		)
	}

	if input.Capacity != nil {
		t.Fatal(
			"capacity must be nil",
		)
	}
}

func TestCourseHandler_Update_InvalidRequest(
	t *testing.T,
) {

	tests := []struct {
		name string
		body string
	}{
		{
			name: "invalid_json",
			body: `{"title":`,
		},
		{
			name: "invalid_updated_at",
			body: `{
				"expected_updated_at": "not-a-time",
				"title": "Go Backend"
			}`,
		},
		{
			name: "title_number",
			body: `{
				"expected_updated_at": "2026-08-28T10:00:00Z",
				"title": 123
			}`,
		},
		{
			name: "description_boolean",
			body: `{
				"expected_updated_at": "2026-08-28T10:00:00Z",
				"description": true
			}`,
		},
		{
			name: "capacity_string",
			body: `{
				"expected_updated_at": "2026-08-28T10:00:00Z",
				"capacity": "30"
			}`,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			courseService := &fakeCourseHandlerService{}

			courseHandler := NewCourseHandler(
				courseService,
				zap.NewNop(),
			)

			recorder := performUpdateCourseDetailsRequest(
				t,
				courseHandler,
				"/courses/11111111-1111-1111-1111-111111111111",
				test.body,
				"teacher-123",
			)

			if recorder.Code != http.StatusBadRequest {
				t.Fatalf(
					"expected status %d, got %d",
					http.StatusBadRequest,
					recorder.Code,
				)
			}

			if courseService.updateDetailsCalled {
				t.Fatal(
					"UpdateCourseDetails must not be called",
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
		})
	}
}

func TestCourseHandler_Update_MissingContext(
	t *testing.T,
) {

	courseService := &fakeCourseHandlerService{}

	courseHandler := NewCourseHandler(
		courseService,
		zap.NewNop(),
	)

	recorder := performUpdateCourseDetailsRequest(
		t,
		courseHandler,
		"/courses/11111111-1111-1111-1111-111111111111",
		`{
			"expected_updated_at": "2026-08-28T10:00:00Z",
			"title": "Updated Course"
		}`,
		nil,
	)

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf(
			"expected status %d, got %d",
			http.StatusInternalServerError,
			recorder.Code,
		)
	}

	if courseService.updateDetailsCalled {
		t.Fatal(
			"UpdateCourseDetails must not be called without user context",
		)
	}
}

func TestCourseHandler_Update_ServiceErrors(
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
			name:           "empty_update",
			err:            service.ErrEmptyCourseUpdate,
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "empty_course_update",
		},
		{
			name:           "invalid_updated_at",
			err:            service.ErrInvalidCourseUpdatedAt,
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_course_updated_at",
		},
		{
			name:           "invalid_title",
			err:            service.ErrInvalidCourseTitle,
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_course_title",
		},
		{
			name:           "invalid_capacity",
			err:            service.ErrInvalidCourseCapacity,
			expectedStatus: http.StatusBadRequest,
			expectedCode:   "invalid_course_capacity",
		},
		{
			name:           "update_forbidden",
			err:            service.ErrCourseDetailsUpdateForbidden,
			expectedStatus: http.StatusForbidden,
			expectedCode:   "course_details_update_forbidden",
		},
		{
			name:           "user_disabled",
			err:            service.ErrUserDisabled,
			expectedStatus: http.StatusForbidden,
			expectedCode:   "user_disabled",
		},
		{
			name:           "course_not_found",
			err:            repository.ErrCourseNotFound,
			expectedStatus: http.StatusNotFound,
			expectedCode:   "course_not_found",
		},
		{
			name:           "user_not_found",
			err:            repository.ErrUserNotFound,
			expectedStatus: http.StatusNotFound,
			expectedCode:   "user_not_found",
		},
		{
			name:           "archived_course",
			err:            service.ErrArchivedCourseUpdate,
			expectedStatus: http.StatusConflict,
			expectedCode:   "archived_course_update",
		},
		{
			name:           "update_conflict",
			err:            repository.ErrCourseUpdateConflict,
			expectedStatus: http.StatusConflict,
			expectedCode:   "course_update_conflict",
		},
		{
			name:           "capacity_below_enrollment",
			err:            repository.ErrCourseCapacityBelowEnrollment,
			expectedStatus: http.StatusConflict,
			expectedCode:   "course_capacity_below_enrollment",
		},
		{
			name: "internal_error",
			err: errors.New(
				"unexpected update details error",
			),
			expectedStatus: http.StatusInternalServerError,
			expectedCode:   "internal_error",
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			courseService := &fakeCourseHandlerService{
				updateDetailsErr: test.err,
			}

			courseHandler := NewCourseHandler(
				courseService,
				zap.NewNop(),
			)

			recorder := performUpdateCourseDetailsRequest(
				t,
				courseHandler,
				"/courses/11111111-1111-1111-1111-111111111111",
				`{
					"expected_updated_at": "2026-08-28T10:00:00Z",
					"title": "Updated Course"
				}`,
				"user-123",
			)

			if recorder.Code != test.expectedStatus {
				t.Fatalf(
					"expected status %d, got %d",
					test.expectedStatus,
					recorder.Code,
				)
			}

			if !courseService.updateDetailsCalled {
				t.Fatal(
					"expected UpdateCourseDetails to be called",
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
