package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/wxw-wxw-wxw/starway/internal/cache" // 断言课程列表缓存被调用的时机与内容。
	"github.com/wxw-wxw-wxw/starway/internal/model"
	"github.com/wxw-wxw-wxw/starway/internal/repository"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// courseServiceStepLog 记录课程服务测试中假依赖被调用的顺序。
//
// 零值可用，nil 接收者上也安全，方便不关心顺序的用例忽略它。
// 本记录器只在单线程用例中使用；如果将来有并发用例复用它，必须先加互斥锁。
type courseServiceStepLog struct {
	steps []string
}

// 假依赖被调用的步骤名，用来断言调用顺序。
const (
	stepCourseGetActiveUser = "getActiveUser"

	stepCourseCacheLookup = "cache.Lookup"

	stepCourseCacheStore = "cache.Store"

	stepCourseCacheInvalidate = "cache.Invalidate"

	stepCourseListPublished = "repository.ListPublished"

	stepCourseUpdateStatus = "repository.UpdateStatus"

	stepCourseUpdateDetails = "repository.UpdateDetails"

	stepCourseCreate = "repository.Create"
)

// record 追加一步。
func (l *courseServiceStepLog) record(
	step string,
) {

	if l == nil {
		return
	}

	l.steps = append(
		l.steps,
		step,
	)
}

// requireSteps 断言实际步骤序列与预期完全一致。
func (l *courseServiceStepLog) requireSteps(
	t *testing.T,
	expected []string,
) {

	t.Helper()

	actual := []string{}

	if l != nil {
		actual = l.steps
	}

	if len(actual) != len(expected) {
		t.Fatalf(
			"步骤数量不符：期望 %v，实际 %v",
			expected,
			actual,
		)
	}

	for index := range expected {

		if actual[index] != expected[index] {
			t.Fatalf(
				"步骤顺序不符：期望 %v，实际 %v",
				expected,
				actual,
			)
		}
	}
}

type fakeCourseUserReader struct {
	getByIDCalled  bool
	receivedUserID string

	user *model.User
	err  error

	// steps 记录调用轨迹，用来断言用户校验发生在缓存读取之前。
	steps *courseServiceStepLog
}

func (f *fakeCourseUserReader) GetByID(
	ctx context.Context,
	userID string,
) (*model.User, error) {

	f.steps.record(
		stepCourseGetActiveUser,
	)

	f.getByIDCalled = true
	f.receivedUserID = userID

	if f.err != nil {
		return nil, f.err
	}

	return f.user, nil
}

// fakePublishedCourseListStore 记录一次回填的完整参数。
type fakePublishedCourseListStore struct {
	page       cache.PublishedCourseListPage
	generation string
	courses    []model.Course
}

// fakePublishedCourseListCache 记录服务层对已发布课程列表缓存的调用。
type fakePublishedCourseListCache struct {
	// steps 记录调用轨迹，用来断言「先回源再回填」与「写库成功后才失效」。
	steps *courseServiceStepLog

	lookupResult cache.PublishedCourseListLookup
	lookupErr    error

	lookups []cache.PublishedCourseListPage

	storeErr error

	stores []fakePublishedCourseListStore

	invalidateErr    error
	invalidateHook   func(context.Context) error
	invalidateCalled bool
	invalidates      int
}

// 编译期确认替身满足服务层依赖的缓存接口。
var _ cache.PublishedCourseListCache = (*fakePublishedCourseListCache)(nil)

func (f *fakePublishedCourseListCache) Lookup(
	ctx context.Context,
	page cache.PublishedCourseListPage,
) (cache.PublishedCourseListLookup, error) {

	f.steps.record(
		stepCourseCacheLookup,
	)

	f.lookups = append(
		f.lookups,
		page,
	)

	// 与真实适配器一致：调用方上下文已经结束时返回原上下文错误。
	if ctx != nil && ctx.Err() != nil {
		return cache.PublishedCourseListLookup{}, ctx.Err()
	}

	if f.lookupErr != nil {
		return cache.PublishedCourseListLookup{}, f.lookupErr
	}

	return f.lookupResult, nil
}

func (f *fakePublishedCourseListCache) Store(
	_ context.Context,
	page cache.PublishedCourseListPage,
	generation string,
	courses []model.Course,
) error {

	f.steps.record(
		stepCourseCacheStore,
	)

	f.stores = append(
		f.stores,
		fakePublishedCourseListStore{
			page:       page,
			generation: generation,
			courses:    courses,
		},
	)

	return f.storeErr
}

func (f *fakePublishedCourseListCache) Invalidate(
	ctx context.Context,
) error {

	f.steps.record(
		stepCourseCacheInvalidate,
	)

	f.invalidateCalled = true
	f.invalidates++

	if f.invalidateHook != nil {
		return f.invalidateHook(ctx)
	}
	return f.invalidateErr
}

type fakeCourseRepository struct {
	// steps 记录调用轨迹，用来断言「先校验用户再查库」与「写库成功后才失效」。
	steps *courseServiceStepLog

	createCalled bool

	receivedTeacherID   string
	receivedTitle       string
	receivedDescription *string
	receivedCapacity    *int

	course *model.Course
	err    error

	getByIDCalled    bool
	receivedCourseID string
	getByIDErr       error

	listByTeacherCalled   bool
	listPublishedCalled   bool
	listPublishedCalls    int
	receivedListTeacherID string
	receivedLimit         int
	receivedOffset        int

	courses          []model.Course
	listByTeacherErr error
	listPublishedErr error
	searchPublished  func(context.Context, model.CourseSearch, int, int) ([]model.Course, error)

	updateStatusCalled bool
	updateStatusCalls  int

	receivedUpdateCourseID string
	receivedExpectedStatus string
	receivedNewStatus      string

	updatedCourse    *model.Course
	updateStatusErr  error
	afterStatusWrite func()

	updateDetailsCalled bool
	updateDetailsCalls  int

	receivedUpdateDetailsCourseID string
	receivedExpectedUpdatedAt     time.Time
	receivedUpdateTitle           string
	receivedUpdateDescription     *string
	receivedUpdateCapacity        *int

	updatedDetailsCourse *model.Course
	updateDetailsErr     error
}

func (f *fakeCourseRepository) SearchPublished(
	ctx context.Context, search model.CourseSearch, limit int, offset int,
) ([]model.Course, error) {
	if f.searchPublished == nil {
		return nil, errors.New("unexpected published course search")
	}
	return f.searchPublished(ctx, search, limit, offset)
}

func (f *fakeCourseRepository) ListPublishedAfter(context.Context, *model.CourseSearch, int, model.PublishedCoursePosition) ([]model.Course, error) {
	return nil, errors.New("unexpected published course cursor")
}

func (f *fakeCourseRepository) Create(
	ctx context.Context,
	teacherID string,
	title string,
	description *string,
	capacity *int,
) (*model.Course, error) {

	f.steps.record(
		stepCourseCreate,
	)

	f.createCalled = true

	f.receivedTeacherID = teacherID
	f.receivedTitle = title
	f.receivedDescription = description
	f.receivedCapacity = capacity

	if f.err != nil {
		return nil, f.err
	}

	return f.course, nil
}

func (f *fakeCourseRepository) GetByID(
	ctx context.Context,
	courseID string,
) (*model.Course, error) {

	f.getByIDCalled = true
	f.receivedCourseID = courseID

	if f.getByIDErr != nil {
		return nil, f.getByIDErr
	}

	return f.course, nil
}

func (f *fakeCourseRepository) UpdateStatus(
	ctx context.Context,
	courseID string,
	expectedStatus string,
	newStatus string,
) (*model.Course, error) {

	f.steps.record(
		stepCourseUpdateStatus,
	)

	f.updateStatusCalled = true
	f.updateStatusCalls++

	f.receivedUpdateCourseID = courseID
	f.receivedExpectedStatus = expectedStatus
	f.receivedNewStatus = newStatus

	if f.updateStatusErr != nil {
		return nil, f.updateStatusErr
	}

	if f.afterStatusWrite != nil {
		f.afterStatusWrite()
	}
	return f.updatedCourse, nil
}

func (f *fakeCourseRepository) UpdateDetails(
	ctx context.Context,
	courseID string,
	expectedUpdatedAt time.Time,
	title string,
	description *string,
	capacity *int,
) (*model.Course, error) {

	f.steps.record(
		stepCourseUpdateDetails,
	)

	f.updateDetailsCalled = true
	f.updateDetailsCalls++

	f.receivedUpdateDetailsCourseID = courseID
	f.receivedExpectedUpdatedAt = expectedUpdatedAt
	f.receivedUpdateTitle = title
	f.receivedUpdateDescription = description
	f.receivedUpdateCapacity = capacity

	if f.updateDetailsErr != nil {
		return nil, f.updateDetailsErr
	}

	return f.updatedDetailsCourse, nil
}

func (f *fakeCourseRepository) ListByTeacher(
	ctx context.Context,
	teacherID string,
	limit int,
	offset int,
) ([]model.Course, error) {

	f.listByTeacherCalled = true
	f.receivedListTeacherID = teacherID
	f.receivedLimit = limit
	f.receivedOffset = offset

	if f.listByTeacherErr != nil {
		return nil, f.listByTeacherErr
	}

	return f.courses, nil
}

func (f *fakeCourseRepository) ListPublished(
	ctx context.Context,
	limit int,
	offset int,
) ([]model.Course, error) {

	f.steps.record(
		stepCourseListPublished,
	)

	f.listPublishedCalled = true
	f.listPublishedCalls++

	f.receivedLimit = limit
	f.receivedOffset = offset

	if f.listPublishedErr != nil {
		return nil, f.listPublishedErr
	}

	return f.courses, nil
}

func TestCourseService_CreateCourse(
	t *testing.T,
) {

	expectedCourse := &model.Course{
		ID:        "course-123",
		TeacherID: "teacher-123",
		Title:     "Go Backend",
		Status:    model.CourseStatusDraft,
	}

	userReader := &fakeCourseUserReader{
		user: &model.User{
			ID:     "teacher-123",
			Role:   model.UserRoleTeacher,
			Status: model.UserStatusActive,
		},
	}

	courseCreator := &fakeCourseRepository{
		course: expectedCourse,
	}

	courseService := NewCourseService(
		userReader,
		courseCreator,
	)

	description := "  Go 后端工程课程  "

	capacity := 30

	course, err := courseService.CreateCourse(
		context.Background(),
		"teacher-123",
		"  Go Backend  ",
		&description,
		&capacity,
	)

	if err != nil {
		t.Fatal(err)
	}

	if !userReader.getByIDCalled {
		t.Fatal(
			"expected user GetByID to be called",
		)
	}

	if userReader.receivedUserID != "teacher-123" {
		t.Fatalf(
			"expected user ID teacher-123, got %s",
			userReader.receivedUserID,
		)
	}

	if !courseCreator.createCalled {
		t.Fatal(
			"expected course Create to be called",
		)
	}

	if courseCreator.receivedTeacherID != "teacher-123" {
		t.Fatalf(
			"expected teacher ID teacher-123, got %s",
			courseCreator.receivedTeacherID,
		)
	}

	if courseCreator.receivedTitle != "Go Backend" {
		t.Fatalf(
			"expected trimmed title, got %s",
			courseCreator.receivedTitle,
		)
	}

	if courseCreator.receivedDescription == nil ||
		*courseCreator.receivedDescription != "Go 后端工程课程" {

		t.Fatal(
			"expected trimmed description",
		)
	}

	if courseCreator.receivedCapacity == nil ||
		*courseCreator.receivedCapacity != 30 {

		t.Fatal(
			"unexpected course capacity",
		)
	}

	if course != expectedCourse {
		t.Fatal(
			"expected service to return repository course",
		)
	}
}

func TestCourseService_CreateCourse_EmptyDescription(
	t *testing.T,
) {

	userReader := activeTeacherReader()

	courseCreator := &fakeCourseRepository{
		course: &model.Course{},
	}

	courseService := NewCourseService(
		userReader,
		courseCreator,
	)

	description := "   "

	_, err := courseService.CreateCourse(
		context.Background(),
		"teacher-123",
		"Go Backend",
		&description,
		nil,
	)

	if err != nil {
		t.Fatal(err)
	}

	if courseCreator.receivedDescription != nil {
		t.Fatal(
			"expected empty description to become nil",
		)
	}
}

func TestCourseService_CreateCourse_ForbiddenRole(
	t *testing.T,
) {

	tests := []struct {
		name string
		role string
	}{
		{
			name: "student",
			role: model.UserRoleStudent,
		},
		{
			name: "admin",
			role: model.UserRoleAdmin,
		},
	}

	for _, test := range tests {

		t.Run(
			test.name,
			func(t *testing.T) {

				userReader := &fakeCourseUserReader{
					user: &model.User{
						ID:     "user-123",
						Role:   test.role,
						Status: model.UserStatusActive,
					},
				}

				courseCreator := &fakeCourseRepository{}

				courseService := NewCourseService(
					userReader,
					courseCreator,
				)

				_, err := courseService.CreateCourse(
					context.Background(),
					"user-123",
					"Go Backend",
					nil,
					nil,
				)

				if !errors.Is(
					err,
					ErrCourseCreationForbidden,
				) {
					t.Fatalf(
						"expected ErrCourseCreationForbidden, got %v",
						err,
					)
				}

				if courseCreator.createCalled {
					t.Fatal(
						"course Create must not be called",
					)
				}
			},
		)
	}
}

func TestCourseService_CreateCourse_UserDisabled(
	t *testing.T,
) {

	userReader := &fakeCourseUserReader{
		user: &model.User{
			ID:     "teacher-123",
			Role:   model.UserRoleTeacher,
			Status: model.UserStatusDisabled,
		},
	}

	courseCreator := &fakeCourseRepository{}

	courseService := NewCourseService(
		userReader,
		courseCreator,
	)

	_, err := courseService.CreateCourse(
		context.Background(),
		"teacher-123",
		"Go Backend",
		nil,
		nil,
	)

	if !errors.Is(
		err,
		ErrUserDisabled,
	) {
		t.Fatalf(
			"expected ErrUserDisabled, got %v",
			err,
		)
	}

	if courseCreator.createCalled {
		t.Fatal(
			"course Create must not be called",
		)
	}
}

func TestCourseService_CreateCourse_InvalidTitle(
	t *testing.T,
) {

	tests := []struct {
		name  string
		title string
	}{
		{
			name:  "empty",
			title: "",
		},
		{
			name:  "whitespace",
			title: "   ",
		},
		{
			name: "too_long",
			title: strings.Repeat(
				"课",
				121,
			),
		},
	}

	for _, test := range tests {

		t.Run(
			test.name,
			func(t *testing.T) {

				courseCreator := &fakeCourseRepository{}

				courseService := NewCourseService(
					activeTeacherReader(),
					courseCreator,
				)

				_, err := courseService.CreateCourse(
					context.Background(),
					"teacher-123",
					test.title,
					nil,
					nil,
				)

				if !errors.Is(
					err,
					ErrInvalidCourseTitle,
				) {
					t.Fatalf(
						"expected ErrInvalidCourseTitle, got %v",
						err,
					)
				}

				if courseCreator.createCalled {
					t.Fatal(
						"course Create must not be called",
					)
				}
			},
		)
	}
}

func TestCourseService_CreateCourse_InvalidCapacity(
	t *testing.T,
) {

	tests := []struct {
		name     string
		capacity int
	}{
		{
			name:     "zero",
			capacity: 0,
		},
		{
			name:     "negative",
			capacity: -1,
		},
	}

	for _, test := range tests {

		t.Run(
			test.name,
			func(t *testing.T) {

				courseCreator := &fakeCourseRepository{}

				courseService := NewCourseService(
					activeTeacherReader(),
					courseCreator,
				)

				_, err := courseService.CreateCourse(
					context.Background(),
					"teacher-123",
					"Go Backend",
					nil,
					&test.capacity,
				)

				if !errors.Is(
					err,
					ErrInvalidCourseCapacity,
				) {
					t.Fatalf(
						"expected ErrInvalidCourseCapacity, got %v",
						err,
					)
				}

				if courseCreator.createCalled {
					t.Fatal(
						"course Create must not be called",
					)
				}
			},
		)
	}
}

func TestCourseService_CreateCourse_UserReaderError(
	t *testing.T,
) {

	expectedErr := errors.New(
		"get user failed",
	)

	userReader := &fakeCourseUserReader{
		err: expectedErr,
	}

	courseCreator := &fakeCourseRepository{}

	courseService := NewCourseService(
		userReader,
		courseCreator,
	)

	_, err := courseService.CreateCourse(
		context.Background(),
		"teacher-123",
		"Go Backend",
		nil,
		nil,
	)

	if !errors.Is(
		err,
		expectedErr,
	) {
		t.Fatalf(
			"expected user reader error, got %v",
			err,
		)
	}

	if courseCreator.createCalled {
		t.Fatal(
			"course Create must not be called",
		)
	}
}

func TestCourseService_CreateCourse_CreatorError(
	t *testing.T,
) {

	expectedErr := errors.New(
		"create course failed",
	)

	courseCreator := &fakeCourseRepository{
		err: expectedErr,
	}

	courseService := NewCourseService(
		activeTeacherReader(),
		courseCreator,
	)

	_, err := courseService.CreateCourse(
		context.Background(),
		"teacher-123",
		"Go Backend",
		nil,
		nil,
	)

	if !errors.Is(
		err,
		expectedErr,
	) {
		t.Fatalf(
			"expected course creator error, got %v",
			err,
		)
	}
}

func activeTeacherReader() *fakeCourseUserReader {

	return &fakeCourseUserReader{
		user: &model.User{
			ID:     "teacher-123",
			Role:   model.UserRoleTeacher,
			Status: model.UserStatusActive,
		},
	}
}

func TestCourseService_ListMyCourses(t *testing.T) {

	expectedCourses := []model.Course{
		{
			ID:        "course-123",
			TeacherID: "teacher-123",
			Title:     "Go Backend",
		},
	}

	courseRepository := &fakeCourseRepository{
		courses: expectedCourses,
	}

	courseService := NewCourseService(
		activeTeacherReader(),
		courseRepository,
	)

	courses, err := courseService.ListMyCourses(
		context.Background(),
		"teacher-123",
		15,
		5,
	)

	if err != nil {
		t.Fatal(err)
	}

	if !courseRepository.listByTeacherCalled {
		t.Fatal("expected ListByTeacher to be called")
	}

	if courseRepository.receivedListTeacherID != "teacher-123" {
		t.Fatalf(
			"expected teacher ID teacher-123, got %s",
			courseRepository.receivedListTeacherID,
		)
	}

	if courseRepository.receivedLimit != 15 {
		t.Fatalf(
			"expected limit 15, got %d",
			courseRepository.receivedLimit,
		)
	}

	if courseRepository.receivedOffset != 5 {
		t.Fatalf(
			"expected offset 5, got %d",
			courseRepository.receivedOffset,
		)
	}

	if len(courses) != 1 ||
		courses[0].ID != "course-123" {

		t.Fatal("unexpected course list")
	}
}

func TestCourseService_ListMyCourses_DefaultLimit(t *testing.T) {

	courseRepository := &fakeCourseRepository{
		courses: []model.Course{},
	}

	courseService := NewCourseService(
		activeTeacherReader(),
		courseRepository,
	)

	_, err := courseService.ListMyCourses(
		context.Background(),
		"teacher-123",
		0,
		0,
	)

	if err != nil {
		t.Fatal(err)
	}

	if courseRepository.receivedLimit != DefaultCourseListLimit {
		t.Fatalf(
			"expected default limit %d, got %d",
			DefaultCourseListLimit,
			courseRepository.receivedLimit,
		)
	}
}

func TestCourseService_ListMyCourses_ForbiddenRole(t *testing.T) {

	tests := []struct {
		name string
		role string
	}{
		{
			name: "student",
			role: model.UserRoleStudent,
		},
		{
			name: "admin",
			role: model.UserRoleAdmin,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			userReader := &fakeCourseUserReader{
				user: &model.User{
					ID:     "user-123",
					Role:   test.role,
					Status: model.UserStatusActive,
				},
			}

			courseRepository := &fakeCourseRepository{}

			courseService := NewCourseService(
				userReader,
				courseRepository,
			)

			_, err := courseService.ListMyCourses(
				context.Background(),
				"user-123",
				20,
				0,
			)

			if !errors.Is(
				err,
				ErrCourseListingForbidden,
			) {
				t.Fatalf(
					"expected ErrCourseListingForbidden, got %v",
					err,
				)
			}

			if courseRepository.listByTeacherCalled {
				t.Fatal("ListByTeacher must not be called")
			}
		})
	}
}

func TestCourseService_ListMyCourses_UserDisabled(t *testing.T) {

	userReader := &fakeCourseUserReader{
		user: &model.User{
			ID:     "teacher-123",
			Role:   model.UserRoleTeacher,
			Status: model.UserStatusDisabled,
		},
	}

	courseRepository := &fakeCourseRepository{}

	courseService := NewCourseService(
		userReader,
		courseRepository,
	)

	_, err := courseService.ListMyCourses(
		context.Background(),
		"teacher-123",
		20,
		0,
	)

	if !errors.Is(
		err,
		ErrUserDisabled,
	) {
		t.Fatalf(
			"expected ErrUserDisabled, got %v",
			err,
		)
	}

	if courseRepository.listByTeacherCalled {
		t.Fatal("ListByTeacher must not be called")
	}
}

func TestCourseService_ListMyCourses_InvalidPagination(t *testing.T) {

	tests := []struct {
		name   string
		limit  int
		offset int
	}{
		{
			name:   "negative_limit",
			limit:  -1,
			offset: 0,
		},
		{
			name:   "limit_too_large",
			limit:  MaxCourseListLimit + 1,
			offset: 0,
		},
		{
			name:   "negative_offset",
			limit:  20,
			offset: -1,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			courseRepository := &fakeCourseRepository{}

			courseService := NewCourseService(
				activeTeacherReader(),
				courseRepository,
			)

			_, err := courseService.ListMyCourses(
				context.Background(),
				"teacher-123",
				test.limit,
				test.offset,
			)

			if !errors.Is(
				err,
				ErrInvalidCoursePagination,
			) {
				t.Fatalf(
					"expected ErrInvalidCoursePagination, got %v",
					err,
				)
			}

			if courseRepository.listByTeacherCalled {
				t.Fatal("ListByTeacher must not be called")
			}
		})
	}
}

func TestCourseService_ListMyCourses_RepositoryError(t *testing.T) {

	expectedErr := errors.New(
		"list teacher courses failed",
	)

	courseRepository := &fakeCourseRepository{
		listByTeacherErr: expectedErr,
	}

	courseService := NewCourseService(
		activeTeacherReader(),
		courseRepository,
	)

	_, err := courseService.ListMyCourses(
		context.Background(),
		"teacher-123",
		20,
		0,
	)

	if !errors.Is(
		err,
		expectedErr,
	) {
		t.Fatalf(
			"expected repository error, got %v",
			err,
		)
	}
}

func TestCourseService_ListPublishedCourses(t *testing.T) {

	roles := []string{
		model.UserRoleStudent,
		model.UserRoleTeacher,
		model.UserRoleAdmin,
	}

	for _, role := range roles {

		t.Run(role, func(t *testing.T) {

			userReader := &fakeCourseUserReader{
				user: &model.User{
					ID:     "user-123",
					Role:   role,
					Status: model.UserStatusActive,
				},
			}

			courseRepository := &fakeCourseRepository{
				courses: []model.Course{
					{
						ID:     "course-123",
						Title:  "Go Backend",
						Status: model.CourseStatusPublished,
					},
				},
			}

			courseService := NewCourseService(
				userReader,
				courseRepository,
			)

			courses, err := courseService.ListPublishedCourses(
				context.Background(),
				"user-123",
				0,
				4,
			)

			if err != nil {
				t.Fatal(err)
			}

			if !courseRepository.listPublishedCalled {
				t.Fatal("expected ListPublished to be called")
			}

			if courseRepository.receivedLimit != DefaultCourseListLimit {
				t.Fatalf(
					"expected default limit %d, got %d",
					DefaultCourseListLimit,
					courseRepository.receivedLimit,
				)
			}

			if courseRepository.receivedOffset != 4 {
				t.Fatalf(
					"expected offset 4, got %d",
					courseRepository.receivedOffset,
				)
			}

			if len(courses) != 1 ||
				courses[0].ID != "course-123" {

				t.Fatal("unexpected published course list")
			}
		})
	}
}

func TestCourseService_ListPublishedCourses_UserDisabled(t *testing.T) {

	userReader := &fakeCourseUserReader{
		user: &model.User{
			ID:     "student-123",
			Role:   model.UserRoleStudent,
			Status: model.UserStatusDisabled,
		},
	}

	courseRepository := &fakeCourseRepository{}

	courseService := NewCourseService(
		userReader,
		courseRepository,
	)

	_, err := courseService.ListPublishedCourses(
		context.Background(),
		"student-123",
		20,
		0,
	)

	if !errors.Is(
		err,
		ErrUserDisabled,
	) {
		t.Fatalf(
			"expected ErrUserDisabled, got %v",
			err,
		)
	}

	if courseRepository.listPublishedCalled {
		t.Fatal("ListPublished must not be called")
	}
}

func TestCourseService_ListPublishedCourses_InvalidPagination(
	t *testing.T,
) {

	courseRepository := &fakeCourseRepository{}

	courseService := NewCourseService(
		activeTeacherReader(),
		courseRepository,
	)

	_, err := courseService.ListPublishedCourses(
		context.Background(),
		"teacher-123",
		MaxCourseListLimit+1,
		0,
	)

	if !errors.Is(
		err,
		ErrInvalidCoursePagination,
	) {
		t.Fatalf(
			"expected ErrInvalidCoursePagination, got %v",
			err,
		)
	}

	if courseRepository.listPublishedCalled {
		t.Fatal("ListPublished must not be called")
	}
}

func TestCourseService_ListPublishedCourses_RepositoryError(
	t *testing.T,
) {

	expectedErr := errors.New(
		"list published courses failed",
	)

	courseRepository := &fakeCourseRepository{
		listPublishedErr: expectedErr,
	}

	courseService := NewCourseService(
		activeTeacherReader(),
		courseRepository,
	)

	_, err := courseService.ListPublishedCourses(
		context.Background(),
		"teacher-123",
		20,
		0,
	)

	if !errors.Is(
		err,
		expectedErr,
	) {
		t.Fatalf(
			"expected repository error, got %v",
			err,
		)
	}
}

const testCourseID = "11111111-1111-1111-1111-111111111111"

func TestCourseService_GetCourse_Published(t *testing.T) {

	roles := []string{
		model.UserRoleStudent,
		model.UserRoleTeacher,
		model.UserRoleAdmin,
	}

	for _, role := range roles {

		t.Run(role, func(t *testing.T) {

			expectedCourse := &model.Course{
				ID:        testCourseID,
				TeacherID: "owner-123",
				Title:     "Go Backend",
				Status:    model.CourseStatusPublished,
			}

			userReader := &fakeCourseUserReader{
				user: &model.User{
					ID:     "viewer-123",
					Role:   role,
					Status: model.UserStatusActive,
				},
			}

			courseRepository := &fakeCourseRepository{
				course: expectedCourse,
			}

			courseService := NewCourseService(
				userReader,
				courseRepository,
			)

			course, err := courseService.GetCourse(
				context.Background(),
				"viewer-123",
				testCourseID,
			)

			if err != nil {
				t.Fatal(err)
			}

			if !courseRepository.getByIDCalled {
				t.Fatal("expected course GetByID to be called")
			}

			if courseRepository.receivedCourseID != testCourseID {
				t.Fatalf(
					"expected course ID %s, got %s",
					testCourseID,
					courseRepository.receivedCourseID,
				)
			}

			if course != expectedCourse {
				t.Fatal("expected service to return repository course")
			}
		})
	}
}

func TestCourseService_GetCourse_OwnerCanViewPrivateCourse(
	t *testing.T,
) {

	statuses := []string{
		model.CourseStatusDraft,
		model.CourseStatusArchived,
	}

	for _, status := range statuses {

		t.Run(status, func(t *testing.T) {

			expectedCourse := &model.Course{
				ID:        testCourseID,
				TeacherID: "teacher-123",
				Status:    status,
			}

			courseRepository := &fakeCourseRepository{
				course: expectedCourse,
			}

			courseService := NewCourseService(
				activeTeacherReader(),
				courseRepository,
			)

			course, err := courseService.GetCourse(
				context.Background(),
				"teacher-123",
				testCourseID,
			)

			if err != nil {
				t.Fatal(err)
			}

			if course != expectedCourse {
				t.Fatal("expected owner to receive private course")
			}
		})
	}
}

func TestCourseService_GetCourse_AdminCanViewPrivateCourse(
	t *testing.T,
) {

	expectedCourse := &model.Course{
		ID:        testCourseID,
		TeacherID: "teacher-123",
		Status:    model.CourseStatusDraft,
	}

	userReader := &fakeCourseUserReader{
		user: &model.User{
			ID:     "admin-123",
			Role:   model.UserRoleAdmin,
			Status: model.UserStatusActive,
		},
	}

	courseRepository := &fakeCourseRepository{
		course: expectedCourse,
	}

	courseService := NewCourseService(
		userReader,
		courseRepository,
	)

	course, err := courseService.GetCourse(
		context.Background(),
		"admin-123",
		testCourseID,
	)

	if err != nil {
		t.Fatal(err)
	}

	if course != expectedCourse {
		t.Fatal("expected admin to receive private course")
	}
}

func TestCourseService_GetCourse_PrivateCourseForbidden(
	t *testing.T,
) {

	tests := []struct {
		name   string
		userID string
		role   string
		status string
	}{
		{
			name:   "student_draft",
			userID: "student-123",
			role:   model.UserRoleStudent,
			status: model.CourseStatusDraft,
		},
		{
			name:   "student_archived",
			userID: "student-123",
			role:   model.UserRoleStudent,
			status: model.CourseStatusArchived,
		},
		{
			name:   "other_teacher_draft",
			userID: "other-teacher-123",
			role:   model.UserRoleTeacher,
			status: model.CourseStatusDraft,
		},
		{
			name:   "other_teacher_archived",
			userID: "other-teacher-123",
			role:   model.UserRoleTeacher,
			status: model.CourseStatusArchived,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			userReader := &fakeCourseUserReader{
				user: &model.User{
					ID:     test.userID,
					Role:   test.role,
					Status: model.UserStatusActive,
				},
			}

			courseRepository := &fakeCourseRepository{
				course: &model.Course{
					ID:        testCourseID,
					TeacherID: "owner-123",
					Status:    test.status,
				},
			}

			courseService := NewCourseService(
				userReader,
				courseRepository,
			)

			_, err := courseService.GetCourse(
				context.Background(),
				test.userID,
				testCourseID,
			)

			if !errors.Is(
				err,
				ErrCourseAccessForbidden,
			) {
				t.Fatalf(
					"expected ErrCourseAccessForbidden, got %v",
					err,
				)
			}
		})
	}
}

func TestCourseService_GetCourse_InvalidCourseID(
	t *testing.T,
) {

	tests := []string{
		"",
		"course-123",
		"11111111111111111111111111111111",
		"11111111-1111-1111-1111-11111111111z",
	}

	for _, courseID := range tests {

		t.Run(courseID, func(t *testing.T) {

			userReader := activeTeacherReader()
			courseRepository := &fakeCourseRepository{}

			courseService := NewCourseService(
				userReader,
				courseRepository,
			)

			_, err := courseService.GetCourse(
				context.Background(),
				"teacher-123",
				courseID,
			)

			if !errors.Is(
				err,
				ErrInvalidCourseID,
			) {
				t.Fatalf(
					"expected ErrInvalidCourseID, got %v",
					err,
				)
			}

			if userReader.getByIDCalled {
				t.Fatal("user GetByID must not be called")
			}

			if courseRepository.getByIDCalled {
				t.Fatal("course GetByID must not be called")
			}
		})
	}
}

func TestCourseService_GetCourse_UserDisabled(
	t *testing.T,
) {

	userReader := &fakeCourseUserReader{
		user: &model.User{
			ID:     "student-123",
			Role:   model.UserRoleStudent,
			Status: model.UserStatusDisabled,
		},
	}

	courseRepository := &fakeCourseRepository{}

	courseService := NewCourseService(
		userReader,
		courseRepository,
	)

	_, err := courseService.GetCourse(
		context.Background(),
		"student-123",
		testCourseID,
	)

	if !errors.Is(
		err,
		ErrUserDisabled,
	) {
		t.Fatalf(
			"expected ErrUserDisabled, got %v",
			err,
		)
	}

	if courseRepository.getByIDCalled {
		t.Fatal("course GetByID must not be called")
	}
}

func TestCourseService_GetCourse_UserReaderError(
	t *testing.T,
) {

	expectedErr := errors.New(
		"get user failed",
	)

	userReader := &fakeCourseUserReader{
		err: expectedErr,
	}

	courseRepository := &fakeCourseRepository{}

	courseService := NewCourseService(
		userReader,
		courseRepository,
	)

	_, err := courseService.GetCourse(
		context.Background(),
		"user-123",
		testCourseID,
	)

	if !errors.Is(
		err,
		expectedErr,
	) {
		t.Fatalf(
			"expected user reader error, got %v",
			err,
		)
	}

	if courseRepository.getByIDCalled {
		t.Fatal("course GetByID must not be called")
	}
}

func TestCourseService_GetCourse_RepositoryError(
	t *testing.T,
) {

	expectedErr := errors.New(
		"get course failed",
	)

	courseRepository := &fakeCourseRepository{
		getByIDErr: expectedErr,
	}

	courseService := NewCourseService(
		activeTeacherReader(),
		courseRepository,
	)

	_, err := courseService.GetCourse(
		context.Background(),
		"teacher-123",
		testCourseID,
	)

	if !errors.Is(
		err,
		expectedErr,
	) {
		t.Fatalf(
			"expected repository error, got %v",
			err,
		)
	}
}

func TestCourseService_UpdateCourseStatus_AllowedTransitions(
	t *testing.T,
) {

	tests := []struct {
		name            string
		currentStatus   string
		requestedStatus string
		expectedStatus  string
	}{
		{
			name:            "draft_to_published",
			currentStatus:   model.CourseStatusDraft,
			requestedStatus: "  published  ",
			expectedStatus:  model.CourseStatusPublished,
		},
		{
			name:            "draft_to_archived",
			currentStatus:   model.CourseStatusDraft,
			requestedStatus: model.CourseStatusArchived,
			expectedStatus:  model.CourseStatusArchived,
		},
		{
			name:            "published_to_archived",
			currentStatus:   model.CourseStatusPublished,
			requestedStatus: model.CourseStatusArchived,
			expectedStatus:  model.CourseStatusArchived,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			currentCourse := &model.Course{
				ID:        testCourseID,
				TeacherID: "teacher-123",
				Status:    test.currentStatus,
			}

			updatedCourse := &model.Course{
				ID:        testCourseID,
				TeacherID: "teacher-123",
				Status:    test.expectedStatus,
			}

			courseRepository := &fakeCourseRepository{
				course:        currentCourse,
				updatedCourse: updatedCourse,
			}

			courseService := NewCourseService(
				activeTeacherReader(),
				courseRepository,
			)

			course, err := courseService.UpdateCourseStatus(
				context.Background(),
				"teacher-123",
				testCourseID,
				test.requestedStatus,
			)

			if err != nil {
				t.Fatal(err)
			}

			if !courseRepository.updateStatusCalled {
				t.Fatal(
					"expected UpdateStatus to be called",
				)
			}

			if courseRepository.receivedUpdateCourseID !=
				testCourseID {

				t.Fatalf(
					"expected course ID %s, got %s",
					testCourseID,
					courseRepository.receivedUpdateCourseID,
				)
			}

			if courseRepository.receivedExpectedStatus !=
				test.currentStatus {

				t.Fatalf(
					"expected current status %s, got %s",
					test.currentStatus,
					courseRepository.receivedExpectedStatus,
				)
			}

			if courseRepository.receivedNewStatus !=
				test.expectedStatus {

				t.Fatalf(
					"expected new status %s, got %s",
					test.expectedStatus,
					courseRepository.receivedNewStatus,
				)
			}

			if course != updatedCourse {
				t.Fatal(
					"expected updated repository course",
				)
			}
		})
	}
}

func TestCourseService_UpdateCourseStatus_Admin(
	t *testing.T,
) {

	currentCourse := &model.Course{
		ID:        testCourseID,
		TeacherID: "teacher-123",
		Status:    model.CourseStatusDraft,
	}

	updatedCourse := &model.Course{
		ID:        testCourseID,
		TeacherID: "teacher-123",
		Status:    model.CourseStatusPublished,
	}

	userReader := &fakeCourseUserReader{
		user: &model.User{
			ID:     "admin-123",
			Role:   model.UserRoleAdmin,
			Status: model.UserStatusActive,
		},
	}

	courseRepository := &fakeCourseRepository{
		course:        currentCourse,
		updatedCourse: updatedCourse,
	}

	courseService := NewCourseService(
		userReader,
		courseRepository,
	)

	course, err := courseService.UpdateCourseStatus(
		context.Background(),
		"admin-123",
		testCourseID,
		model.CourseStatusPublished,
	)

	if err != nil {
		t.Fatal(err)
	}

	if !courseRepository.updateStatusCalled {
		t.Fatal(
			"expected admin update to call UpdateStatus",
		)
	}

	if course != updatedCourse {
		t.Fatal(
			"expected updated course",
		)
	}
}

func TestCourseService_UpdateCourseStatus_Forbidden(
	t *testing.T,
) {

	tests := []struct {
		name   string
		userID string
		role   string
	}{
		{
			name:   "student",
			userID: "student-123",
			role:   model.UserRoleStudent,
		},
		{
			name:   "other_teacher",
			userID: "other-teacher-123",
			role:   model.UserRoleTeacher,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			userReader := &fakeCourseUserReader{
				user: &model.User{
					ID:     test.userID,
					Role:   test.role,
					Status: model.UserStatusActive,
				},
			}

			courseRepository := &fakeCourseRepository{
				course: &model.Course{
					ID:        testCourseID,
					TeacherID: "owner-123",
					Status:    model.CourseStatusDraft,
				},
			}

			courseService := NewCourseService(
				userReader,
				courseRepository,
			)

			_, err := courseService.UpdateCourseStatus(
				context.Background(),
				test.userID,
				testCourseID,
				model.CourseStatusPublished,
			)

			if !errors.Is(
				err,
				ErrCourseStatusUpdateForbidden,
			) {
				t.Fatalf(
					"expected ErrCourseStatusUpdateForbidden, got %v",
					err,
				)
			}

			if courseRepository.updateStatusCalled {
				t.Fatal(
					"UpdateStatus must not be called",
				)
			}
		})
	}
}

func TestCourseService_UpdateCourseStatus_InvalidCourseID(
	t *testing.T,
) {

	userReader := activeTeacherReader()
	courseRepository := &fakeCourseRepository{}

	courseService := NewCourseService(
		userReader,
		courseRepository,
	)

	_, err := courseService.UpdateCourseStatus(
		context.Background(),
		"teacher-123",
		"not-a-uuid",
		model.CourseStatusPublished,
	)

	if !errors.Is(
		err,
		ErrInvalidCourseID,
	) {
		t.Fatalf(
			"expected ErrInvalidCourseID, got %v",
			err,
		)
	}

	if userReader.getByIDCalled ||
		courseRepository.getByIDCalled ||
		courseRepository.updateStatusCalled {

		t.Fatal(
			"dependencies must not be called for invalid course ID",
		)
	}
}

func TestCourseService_UpdateCourseStatus_InvalidTargetStatus(
	t *testing.T,
) {

	tests := []struct {
		name   string
		status string
	}{
		{
			name:   "empty",
			status: "",
		},
		{
			name:   "draft",
			status: model.CourseStatusDraft,
		},
		{
			name:   "unknown",
			status: "deleted",
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			userReader := activeTeacherReader()
			courseRepository := &fakeCourseRepository{}

			courseService := NewCourseService(
				userReader,
				courseRepository,
			)

			_, err := courseService.UpdateCourseStatus(
				context.Background(),
				"teacher-123",
				testCourseID,
				test.status,
			)

			if !errors.Is(
				err,
				ErrInvalidCourseTargetStatus,
			) {
				t.Fatalf(
					"expected ErrInvalidCourseTargetStatus, got %v",
					err,
				)
			}

			if userReader.getByIDCalled ||
				courseRepository.getByIDCalled ||
				courseRepository.updateStatusCalled {

				t.Fatal(
					"dependencies must not be called for invalid target status",
				)
			}
		})
	}
}

func TestCourseService_UpdateCourseStatus_InvalidTransition(
	t *testing.T,
) {

	courseRepository := &fakeCourseRepository{
		course: &model.Course{
			ID:        testCourseID,
			TeacherID: "teacher-123",
			Status:    model.CourseStatusArchived,
		},
	}

	courseService := NewCourseService(
		activeTeacherReader(),
		courseRepository,
	)

	_, err := courseService.UpdateCourseStatus(
		context.Background(),
		"teacher-123",
		testCourseID,
		model.CourseStatusPublished,
	)

	if !errors.Is(
		err,
		ErrInvalidCourseStatusTransition,
	) {
		t.Fatalf(
			"expected ErrInvalidCourseStatusTransition, got %v",
			err,
		)
	}

	if courseRepository.updateStatusCalled {
		t.Fatal(
			"UpdateStatus must not be called",
		)
	}
}

func TestCourseService_UpdateCourseStatus_Idempotent(
	t *testing.T,
) {

	statuses := []string{
		model.CourseStatusPublished,
		model.CourseStatusArchived,
	}

	for _, status := range statuses {

		t.Run(status, func(t *testing.T) {

			currentCourse := &model.Course{
				ID:        testCourseID,
				TeacherID: "teacher-123",
				Status:    status,
			}

			courseRepository := &fakeCourseRepository{
				course: currentCourse,
			}

			courseService := NewCourseService(
				activeTeacherReader(),
				courseRepository,
			)

			course, err := courseService.UpdateCourseStatus(
				context.Background(),
				"teacher-123",
				testCourseID,
				status,
			)

			if err != nil {
				t.Fatal(err)
			}

			if course != currentCourse {
				t.Fatal(
					"expected current course",
				)
			}

			if courseRepository.updateStatusCalled {
				t.Fatal(
					"UpdateStatus must not be called for same status",
				)
			}
		})
	}
}

func TestCourseService_UpdateCourseStatus_UserDisabled(
	t *testing.T,
) {

	userReader := &fakeCourseUserReader{
		user: &model.User{
			ID:     "teacher-123",
			Role:   model.UserRoleTeacher,
			Status: model.UserStatusDisabled,
		},
	}

	courseRepository := &fakeCourseRepository{}

	courseService := NewCourseService(
		userReader,
		courseRepository,
	)

	_, err := courseService.UpdateCourseStatus(
		context.Background(),
		"teacher-123",
		testCourseID,
		model.CourseStatusPublished,
	)

	if !errors.Is(
		err,
		ErrUserDisabled,
	) {
		t.Fatalf(
			"expected ErrUserDisabled, got %v",
			err,
		)
	}

	if courseRepository.getByIDCalled ||
		courseRepository.updateStatusCalled {

		t.Fatal(
			"course repository must not be called",
		)
	}
}

func TestCourseService_UpdateCourseStatus_GetCourseError(
	t *testing.T,
) {

	expectedErr := errors.New(
		"get course failed",
	)

	courseRepository := &fakeCourseRepository{
		getByIDErr: expectedErr,
	}

	courseService := NewCourseService(
		activeTeacherReader(),
		courseRepository,
	)

	_, err := courseService.UpdateCourseStatus(
		context.Background(),
		"teacher-123",
		testCourseID,
		model.CourseStatusPublished,
	)

	if !errors.Is(
		err,
		expectedErr,
	) {
		t.Fatalf(
			"expected get course error, got %v",
			err,
		)
	}

	if courseRepository.updateStatusCalled {
		t.Fatal(
			"UpdateStatus must not be called",
		)
	}
}

func TestCourseService_UpdateCourseStatus_UpdateError(
	t *testing.T,
) {

	expectedErr := errors.New(
		"update status failed",
	)

	courseRepository := &fakeCourseRepository{
		course: &model.Course{
			ID:        testCourseID,
			TeacherID: "teacher-123",
			Status:    model.CourseStatusDraft,
		},
		updateStatusErr: expectedErr,
	}

	courseService := NewCourseService(
		activeTeacherReader(),
		courseRepository,
	)

	_, err := courseService.UpdateCourseStatus(
		context.Background(),
		"teacher-123",
		testCourseID,
		model.CourseStatusPublished,
	)

	if !errors.Is(
		err,
		expectedErr,
	) {
		t.Fatalf(
			"expected update status error, got %v",
			err,
		)
	}
}

func TestCourseService_UpdateCourseDetails(
	t *testing.T,
) {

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

	oldDescription := "Old description"
	oldCapacity := 20

	currentCourse := &model.Course{
		ID:          testCourseID,
		TeacherID:   "teacher-123",
		Title:       "Old Course",
		Description: &oldDescription,
		Status:      model.CourseStatusPublished,
		Capacity:    &oldCapacity,
		UpdatedAt:   expectedUpdatedAt,
	}

	updatedCourse := &model.Course{
		ID:        testCourseID,
		TeacherID: "teacher-123",
		Title:     "Updated Course",
		Status:    model.CourseStatusPublished,
	}

	courseRepository := &fakeCourseRepository{
		course:               currentCourse,
		updatedDetailsCourse: updatedCourse,
	}

	courseService := NewCourseService(
		activeTeacherReader(),
		courseRepository,
	)

	title := "  Updated Course  "
	description := "  Updated description  "
	capacity := 50

	course, err := courseService.UpdateCourseDetails(
		context.Background(),
		"teacher-123",
		testCourseID,
		UpdateCourseDetailsInput{
			ExpectedUpdatedAt:   expectedUpdatedAt,
			TitleProvided:       true,
			Title:               &title,
			DescriptionProvided: true,
			Description:         &description,
			CapacityProvided:    true,
			Capacity:            &capacity,
		},
	)

	if err != nil {
		t.Fatal(err)
	}

	if !courseRepository.updateDetailsCalled {
		t.Fatal(
			"expected UpdateDetails to be called",
		)
	}

	if courseRepository.receivedUpdateDetailsCourseID != testCourseID {
		t.Fatalf(
			"expected course ID %s, got %s",
			testCourseID,
			courseRepository.receivedUpdateDetailsCourseID,
		)
	}

	if !courseRepository.receivedExpectedUpdatedAt.Equal(
		expectedUpdatedAt,
	) {
		t.Fatal(
			"unexpected expected updated_at",
		)
	}

	if courseRepository.receivedUpdateTitle != "Updated Course" {
		t.Fatalf(
			"expected trimmed title, got %s",
			courseRepository.receivedUpdateTitle,
		)
	}

	if courseRepository.receivedUpdateDescription == nil ||
		*courseRepository.receivedUpdateDescription !=
			"Updated description" {

		t.Fatal(
			"expected trimmed description",
		)
	}

	if courseRepository.receivedUpdateCapacity == nil ||
		*courseRepository.receivedUpdateCapacity != 50 {

		t.Fatal(
			"unexpected updated capacity",
		)
	}

	if course != updatedCourse {
		t.Fatal(
			"expected updated repository course",
		)
	}
}

func TestCourseService_UpdateCourseDetails_ClearNullableFields(
	t *testing.T,
) {

	expectedUpdatedAt := time.Date(
		2026,
		time.August,
		28,
		11,
		0,
		0,
		0,
		time.UTC,
	)

	description := "Original description"
	capacity := 30

	courseRepository := &fakeCourseRepository{
		course: &model.Course{
			ID:          testCourseID,
			TeacherID:   "teacher-123",
			Title:       "Original Course",
			Description: &description,
			Status:      model.CourseStatusDraft,
			Capacity:    &capacity,
			UpdatedAt:   expectedUpdatedAt,
		},
		updatedDetailsCourse: &model.Course{
			ID:    testCourseID,
			Title: "Original Course",
		},
	}

	courseService := NewCourseService(
		activeTeacherReader(),
		courseRepository,
	)

	_, err := courseService.UpdateCourseDetails(
		context.Background(),
		"teacher-123",
		testCourseID,
		UpdateCourseDetailsInput{
			ExpectedUpdatedAt:   expectedUpdatedAt,
			DescriptionProvided: true,
			Description:         nil,
			CapacityProvided:    true,
			Capacity:            nil,
		},
	)

	if err != nil {
		t.Fatal(err)
	}

	if courseRepository.receivedUpdateTitle != "Original Course" {
		t.Fatalf(
			"expected original title, got %s",
			courseRepository.receivedUpdateTitle,
		)
	}

	if courseRepository.receivedUpdateDescription != nil {
		t.Fatal(
			"expected description to be cleared",
		)
	}

	if courseRepository.receivedUpdateCapacity != nil {
		t.Fatal(
			"expected capacity to be cleared",
		)
	}
}

func TestCourseService_UpdateCourseDetails_Admin(
	t *testing.T,
) {

	expectedUpdatedAt := time.Date(
		2026,
		time.August,
		28,
		12,
		0,
		0,
		0,
		time.UTC,
	)

	userReader := &fakeCourseUserReader{
		user: &model.User{
			ID:     "admin-123",
			Role:   model.UserRoleAdmin,
			Status: model.UserStatusActive,
		},
	}

	courseRepository := &fakeCourseRepository{
		course: &model.Course{
			ID:        testCourseID,
			TeacherID: "teacher-123",
			Title:     "Original Course",
			Status:    model.CourseStatusDraft,
			UpdatedAt: expectedUpdatedAt,
		},
		updatedDetailsCourse: &model.Course{
			ID:    testCourseID,
			Title: "Admin Updated Course",
		},
	}

	courseService := NewCourseService(
		userReader,
		courseRepository,
	)

	title := "Admin Updated Course"

	_, err := courseService.UpdateCourseDetails(
		context.Background(),
		"admin-123",
		testCourseID,
		UpdateCourseDetailsInput{
			ExpectedUpdatedAt: expectedUpdatedAt,
			TitleProvided:     true,
			Title:             &title,
		},
	)

	if err != nil {
		t.Fatal(err)
	}

	if !courseRepository.updateDetailsCalled {
		t.Fatal(
			"expected admin update to call UpdateDetails",
		)
	}
}

func TestCourseService_UpdateCourseDetails_Forbidden(
	t *testing.T,
) {

	tests := []struct {
		name   string
		userID string
		role   string
	}{
		{
			name:   "student",
			userID: "student-123",
			role:   model.UserRoleStudent,
		},
		{
			name:   "other_teacher",
			userID: "other-teacher-123",
			role:   model.UserRoleTeacher,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			expectedUpdatedAt := time.Date(
				2026,
				time.August,
				28,
				13,
				0,
				0,
				0,
				time.UTC,
			)

			userReader := &fakeCourseUserReader{
				user: &model.User{
					ID:     test.userID,
					Role:   test.role,
					Status: model.UserStatusActive,
				},
			}

			courseRepository := &fakeCourseRepository{
				course: &model.Course{
					ID:        testCourseID,
					TeacherID: "owner-123",
					Title:     "Original Course",
					Status:    model.CourseStatusDraft,
					UpdatedAt: expectedUpdatedAt,
				},
			}

			courseService := NewCourseService(
				userReader,
				courseRepository,
			)

			title := "Forbidden Update"

			_, err := courseService.UpdateCourseDetails(
				context.Background(),
				test.userID,
				testCourseID,
				UpdateCourseDetailsInput{
					ExpectedUpdatedAt: expectedUpdatedAt,
					TitleProvided:     true,
					Title:             &title,
				},
			)

			if !errors.Is(
				err,
				ErrCourseDetailsUpdateForbidden,
			) {
				t.Fatalf(
					"expected ErrCourseDetailsUpdateForbidden, got %v",
					err,
				)
			}

			if courseRepository.updateDetailsCalled {
				t.Fatal(
					"UpdateDetails must not be called",
				)
			}
		})
	}
}

func TestCourseService_UpdateCourseDetails_Archived(
	t *testing.T,
) {

	roles := []string{
		model.UserRoleTeacher,
		model.UserRoleAdmin,
	}

	for _, role := range roles {

		t.Run(role, func(t *testing.T) {

			userID := "teacher-123"

			if role == model.UserRoleAdmin {
				userID = "admin-123"
			}

			expectedUpdatedAt := time.Date(
				2026,
				time.August,
				28,
				14,
				0,
				0,
				0,
				time.UTC,
			)

			userReader := &fakeCourseUserReader{
				user: &model.User{
					ID:     userID,
					Role:   role,
					Status: model.UserStatusActive,
				},
			}

			courseRepository := &fakeCourseRepository{
				course: &model.Course{
					ID:        testCourseID,
					TeacherID: "teacher-123",
					Title:     "Archived Course",
					Status:    model.CourseStatusArchived,
					UpdatedAt: expectedUpdatedAt,
				},
			}

			courseService := NewCourseService(
				userReader,
				courseRepository,
			)

			title := "Cannot Update"

			_, err := courseService.UpdateCourseDetails(
				context.Background(),
				userID,
				testCourseID,
				UpdateCourseDetailsInput{
					ExpectedUpdatedAt: expectedUpdatedAt,
					TitleProvided:     true,
					Title:             &title,
				},
			)

			if !errors.Is(
				err,
				ErrArchivedCourseUpdate,
			) {
				t.Fatalf(
					"expected ErrArchivedCourseUpdate, got %v",
					err,
				)
			}

			if courseRepository.updateDetailsCalled {
				t.Fatal(
					"archived course must not be updated",
				)
			}
		})
	}
}

func TestCourseService_UpdateCourseDetails_InvalidRequest(
	t *testing.T,
) {

	validTime := time.Date(
		2026,
		time.August,
		28,
		15,
		0,
		0,
		0,
		time.UTC,
	)

	title := "Updated Course"

	tests := []struct {
		name     string
		courseID string
		input    UpdateCourseDetailsInput
		expected error
	}{
		{
			name:     "invalid_course_id",
			courseID: "not-a-uuid",
			input: UpdateCourseDetailsInput{
				ExpectedUpdatedAt: validTime,
				TitleProvided:     true,
				Title:             &title,
			},
			expected: ErrInvalidCourseID,
		},
		{
			name:     "empty_update",
			courseID: testCourseID,
			input: UpdateCourseDetailsInput{
				ExpectedUpdatedAt: validTime,
			},
			expected: ErrEmptyCourseUpdate,
		},
		{
			name:     "missing_updated_at",
			courseID: testCourseID,
			input: UpdateCourseDetailsInput{
				TitleProvided: true,
				Title:         &title,
			},
			expected: ErrInvalidCourseUpdatedAt,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			userReader := activeTeacherReader()
			courseRepository := &fakeCourseRepository{}

			courseService := NewCourseService(
				userReader,
				courseRepository,
			)

			_, err := courseService.UpdateCourseDetails(
				context.Background(),
				"teacher-123",
				test.courseID,
				test.input,
			)

			if !errors.Is(
				err,
				test.expected,
			) {
				t.Fatalf(
					"expected %v, got %v",
					test.expected,
					err,
				)
			}

			if userReader.getByIDCalled ||
				courseRepository.getByIDCalled ||
				courseRepository.updateDetailsCalled {

				t.Fatal(
					"dependencies must not be called for invalid request",
				)
			}
		})
	}
}

func TestCourseService_UpdateCourseDetails_InvalidFields(
	t *testing.T,
) {

	expectedUpdatedAt := time.Date(
		2026,
		time.August,
		28,
		16,
		0,
		0,
		0,
		time.UTC,
	)

	emptyTitle := "   "
	longTitle := strings.Repeat(
		"课",
		121,
	)
	zeroCapacity := 0
	negativeCapacity := -1

	tests := []struct {
		name     string
		input    UpdateCourseDetailsInput
		expected error
	}{
		{
			name: "null_title",
			input: UpdateCourseDetailsInput{
				ExpectedUpdatedAt: expectedUpdatedAt,
				TitleProvided:     true,
				Title:             nil,
			},
			expected: ErrInvalidCourseTitle,
		},
		{
			name: "empty_title",
			input: UpdateCourseDetailsInput{
				ExpectedUpdatedAt: expectedUpdatedAt,
				TitleProvided:     true,
				Title:             &emptyTitle,
			},
			expected: ErrInvalidCourseTitle,
		},
		{
			name: "long_title",
			input: UpdateCourseDetailsInput{
				ExpectedUpdatedAt: expectedUpdatedAt,
				TitleProvided:     true,
				Title:             &longTitle,
			},
			expected: ErrInvalidCourseTitle,
		},
		{
			name: "zero_capacity",
			input: UpdateCourseDetailsInput{
				ExpectedUpdatedAt: expectedUpdatedAt,
				CapacityProvided:  true,
				Capacity:          &zeroCapacity,
			},
			expected: ErrInvalidCourseCapacity,
		},
		{
			name: "negative_capacity",
			input: UpdateCourseDetailsInput{
				ExpectedUpdatedAt: expectedUpdatedAt,
				CapacityProvided:  true,
				Capacity:          &negativeCapacity,
			},
			expected: ErrInvalidCourseCapacity,
		},
	}

	for _, test := range tests {

		t.Run(test.name, func(t *testing.T) {

			courseRepository := &fakeCourseRepository{
				course: &model.Course{
					ID:        testCourseID,
					TeacherID: "teacher-123",
					Title:     "Original Course",
					Status:    model.CourseStatusDraft,
					UpdatedAt: expectedUpdatedAt,
				},
			}

			courseService := NewCourseService(
				activeTeacherReader(),
				courseRepository,
			)

			_, err := courseService.UpdateCourseDetails(
				context.Background(),
				"teacher-123",
				testCourseID,
				test.input,
			)

			if !errors.Is(
				err,
				test.expected,
			) {
				t.Fatalf(
					"expected %v, got %v",
					test.expected,
					err,
				)
			}

			if courseRepository.updateDetailsCalled {
				t.Fatal(
					"UpdateDetails must not be called for invalid fields",
				)
			}
		})
	}
}

func TestCourseService_UpdateCourseDetails_UpdateError(
	t *testing.T,
) {

	expectedErr := errors.New(
		"update details failed",
	)

	expectedUpdatedAt := time.Date(
		2026,
		time.August,
		28,
		17,
		0,
		0,
		0,
		time.UTC,
	)

	courseRepository := &fakeCourseRepository{
		course: &model.Course{
			ID:        testCourseID,
			TeacherID: "teacher-123",
			Title:     "Original Course",
			Status:    model.CourseStatusDraft,
			UpdatedAt: expectedUpdatedAt,
		},
		updateDetailsErr: expectedErr,
	}

	courseService := NewCourseService(
		activeTeacherReader(),
		courseRepository,
	)

	title := "Updated Course"

	_, err := courseService.UpdateCourseDetails(
		context.Background(),
		"teacher-123",
		testCourseID,
		UpdateCourseDetailsInput{
			ExpectedUpdatedAt: expectedUpdatedAt,
			TitleProvided:     true,
			Title:             &title,
		},
	)

	if !errors.Is(
		err,
		expectedErr,
	) {
		t.Fatalf(
			"expected repository error, got %v",
			err,
		)
	}
}

// courseCacheTestGeneration 是缓存替身返回的共享代号。
const courseCacheTestGeneration = "q83vJd9kT1mQpXb2Lr7ZsA"

// courseCacheTestFixture 组合已发布列表缓存用例需要的替身与顺序记录器。
type courseCacheTestFixture struct {
	steps            *courseServiceStepLog
	userReader       *fakeCourseUserReader
	courseRepository *fakeCourseRepository
	publishedCache   *fakePublishedCourseListCache
	service          *CourseService
}

// newCourseCacheTestFixture 构造注入了缓存替身的课程服务。
//
// 默认依赖是启用状态的教师与空仓储，各用例只覆盖自己关心的字段。
func newCourseCacheTestFixture() *courseCacheTestFixture {

	steps := &courseServiceStepLog{}

	userReader := &fakeCourseUserReader{
		user: &model.User{
			ID:     "teacher-123",
			Role:   model.UserRoleTeacher,
			Status: model.UserStatusActive,
		},
		steps: steps,
	}

	courseRepository := &fakeCourseRepository{
		steps: steps,
	}

	publishedCache := &fakePublishedCourseListCache{
		steps: steps,
	}

	return &courseCacheTestFixture{
		steps:            steps,
		userReader:       userReader,
		courseRepository: courseRepository,
		publishedCache:   publishedCache,
		service: NewCourseService(
			userReader,
			courseRepository,
			publishedCache,
		),
	}
}

func TestCourseService_ListPublishedCourses_WithoutCacheUsesRepository(
	t *testing.T,
) {

	steps := &courseServiceStepLog{}

	userReader := &fakeCourseUserReader{
		user: &model.User{
			ID:     "teacher-123",
			Role:   model.UserRoleTeacher,
			Status: model.UserStatusActive,
		},
		steps: steps,
	}

	courseRepository := &fakeCourseRepository{
		courses: []model.Course{
			{
				ID:     "course-123",
				Title:  "Go Backend",
				Status: model.CourseStatusPublished,
			},
		},
		steps: steps,
	}

	// 不传缓存：列表读取必须保持原有的「先校验用户、再查仓储」路径。
	courseService := NewCourseService(
		userReader,
		courseRepository,
	)

	courses, err := courseService.ListPublishedCourses(
		context.Background(),
		"teacher-123",
		DefaultCourseListLimit,
		0,
	)

	if err != nil {
		t.Fatal(err)
	}

	if len(courses) != 1 || courses[0].ID != "course-123" {
		t.Fatal("unexpected published course list")
	}

	steps.requireSteps(
		t,
		[]string{
			stepCourseGetActiveUser,
			stepCourseListPublished,
		},
	)
}

func TestCourseService_ListPublishedCourses_ExplicitNilCacheUsesRepository(
	t *testing.T,
) {

	courseRepository := &fakeCourseRepository{
		courses: []model.Course{
			{
				ID:     "course-123",
				Status: model.CourseStatusPublished,
			},
		},
	}

	// 显式传入 nil 与不传缓存等价：仍然直接查 PostgreSQL。
	courseService := NewCourseService(
		activeTeacherReader(),
		courseRepository,
		nil,
	)

	courses, err := courseService.ListPublishedCourses(
		context.Background(),
		"teacher-123",
		DefaultCourseListLimit,
		0,
	)

	if err != nil {
		t.Fatal(err)
	}

	if len(courses) != 1 || courseRepository.listPublishedCalls != 1 {
		t.Fatalf(
			"nil 缓存必须直接回源仓储：courses=%d calls=%d",
			len(courses),
			courseRepository.listPublishedCalls,
		)
	}
}

func TestCourseService_SearchPublishedCoursesValidatesSearchAndKeepsItOutOfListCache(t *testing.T) {
	fixture := newCourseCacheTestFixture()
	var calls int
	fixture.courseRepository.searchPublished = func(
		ctx context.Context, search model.CourseSearch, limit int, offset int,
	) ([]model.Course, error) {
		calls++
		if search.Field != model.CourseSearchByName || search.Keyword != "计算机" || limit != DefaultCourseListLimit || offset != 20 {
			t.Fatalf("unexpected repository search: %+v %d %d", search, limit, offset)
		}
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			t.Fatal("search should use the published course query timeout")
		}
		return []model.Course{}, nil
	}
	for _, search := range []model.CourseSearch{
		{Field: "unknown", Keyword: "计算机"},
		{Field: model.CourseSearchByName, Keyword: "   "},
		{Field: model.CourseSearchByTeacherName, Keyword: "某老师\x00"},
		{Field: model.CourseSearchByTeacherID, Keyword: "教师短号"},
		{Field: model.CourseSearchByTeacherName, Keyword: "某老师", Match: "prefix"},
		{Field: model.CourseSearchByName, Keyword: "数学", Match: model.TeacherNameMatchExact},
	} {
		if _, err := fixture.service.SearchPublishedCourses(t.Context(), "teacher-123", search, 0, 20); !errors.Is(err, ErrInvalidCourseSearch) {
			t.Fatalf("expected invalid search for %+v, got %v", search, err)
		}
	}
	search := model.CourseSearch{Field: model.CourseSearchByName, Keyword: " 计算机 "}
	if _, err := fixture.service.SearchPublishedCourses(t.Context(), "teacher-123", search, 0, 20); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || len(fixture.publishedCache.lookups) != 0 || len(fixture.publishedCache.stores) != 0 {
		t.Fatalf("expected one search query and zero touches to the published list cache, search queries=%d", calls)
	}
}

func TestCourseService_ListPublishedCourses_CacheHitSkipsRepository(
	t *testing.T,
) {

	fixture := newCourseCacheTestFixture()

	fixture.publishedCache.lookupResult = cache.PublishedCourseListLookup{
		Generation: courseCacheTestGeneration,
		Hit:        true,
		Courses: []model.Course{
			{
				ID:     "cached-course",
				Title:  "Cached Title",
				Status: model.CourseStatusPublished,
			},
		},
	}

	fixture.courseRepository.courses = []model.Course{
		{
			ID:     "course-from-database",
			Status: model.CourseStatusPublished,
		},
	}

	courses, err := fixture.service.ListPublishedCourses(
		context.Background(),
		"teacher-123",
		5,
		10,
	)

	if err != nil {
		t.Fatal(err)
	}

	if len(courses) != 1 || courses[0].ID != "cached-course" {
		t.Fatalf("命中缓存时必须返回缓存内容：%+v", courses)
	}

	if fixture.courseRepository.listPublishedCalls != 0 {
		t.Fatal("命中缓存时不得访问课程仓储")
	}

	if len(fixture.publishedCache.lookups) != 1 {
		t.Fatalf(
			"应恰好读取一次缓存：%+v",
			fixture.publishedCache.lookups,
		)
	}

	expectedPage := cache.PublishedCourseListPage{
		Limit:  5,
		Offset: 10,
	}

	if fixture.publishedCache.lookups[0] != expectedPage {
		t.Fatalf(
			"缓存分页参数不符：%+v",
			fixture.publishedCache.lookups[0],
		)
	}

	fixture.steps.requireSteps(
		t,
		[]string{
			stepCourseGetActiveUser,
			stepCourseCacheLookup,
		},
	)
}

func TestCourseService_ListPublishedCourses_CacheHitEmptyPage(
	t *testing.T,
) {

	fixture := newCourseCacheTestFixture()

	// 命中空页：Hit 为 true 但课程为空，必须返回长度为零的非 nil 切片。
	fixture.publishedCache.lookupResult = cache.PublishedCourseListLookup{
		Generation: courseCacheTestGeneration,
		Hit:        true,
	}

	courses, err := fixture.service.ListPublishedCourses(
		context.Background(),
		"teacher-123",
		DefaultCourseListLimit,
		0,
	)

	if err != nil {
		t.Fatal(err)
	}

	if courses == nil {
		t.Fatal("命中空页必须返回非 nil 空切片")
	}

	if len(courses) != 0 {
		t.Fatalf("命中空页不应返回课程：%+v", courses)
	}

	if fixture.courseRepository.listPublishedCalls != 0 {
		t.Fatal("命中空页时不得访问课程仓储")
	}
}

func TestCourseService_ListPublishedCourses_DefaultLimitReachesCacheAndRepository(
	t *testing.T,
) {

	fixture := newCourseCacheTestFixture()

	fixture.publishedCache.lookupResult = cache.PublishedCourseListLookup{
		Generation: courseCacheTestGeneration,
	}

	fixture.courseRepository.courses = []model.Course{
		{
			ID:     "course-123",
			Status: model.CourseStatusPublished,
		},
	}

	if _, err := fixture.service.ListPublishedCourses(
		context.Background(),
		"teacher-123",
		0,
		0,
	); err != nil {

		t.Fatal(err)
	}

	if len(fixture.publishedCache.lookups) != 2 ||
		fixture.publishedCache.lookups[0].Limit != DefaultCourseListLimit ||
		fixture.publishedCache.lookups[1] != fixture.publishedCache.lookups[0] {

		t.Fatalf(
			"缓存必须收到规范化后的默认分页：%+v",
			fixture.publishedCache.lookups,
		)
	}

	if fixture.courseRepository.receivedLimit != DefaultCourseListLimit {
		t.Fatalf(
			"仓储必须收到规范化后的默认分页：%d",
			fixture.courseRepository.receivedLimit,
		)
	}
}

func TestCourseService_ListPublishedCourses_UserDisabledSkipsCache(
	t *testing.T,
) {

	steps := &courseServiceStepLog{}

	userReader := &fakeCourseUserReader{
		user: &model.User{
			ID:     "teacher-123",
			Role:   model.UserRoleTeacher,
			Status: model.UserStatusDisabled,
		},
		steps: steps,
	}

	courseRepository := &fakeCourseRepository{
		steps: steps,
	}

	publishedCache := &fakePublishedCourseListCache{
		steps: steps,
	}

	courseService := NewCourseService(
		userReader,
		courseRepository,
		publishedCache,
	)

	if _, err := courseService.ListPublishedCourses(
		context.Background(),
		"teacher-123",
		DefaultCourseListLimit,
		0,
	); !errors.Is(err, ErrUserDisabled) {

		t.Fatalf("expected ErrUserDisabled, got %v", err)
	}

	if len(publishedCache.lookups) != 0 {
		t.Fatal("用户禁用时不得读取缓存")
	}

	if courseRepository.listPublishedCalls != 0 {
		t.Fatal("用户禁用时不得访问课程仓储")
	}
}

func TestCourseService_ListPublishedCourses_UserReaderErrorSkipsCache(
	t *testing.T,
) {

	expectedErr := errors.New("user lookup failed")

	steps := &courseServiceStepLog{}

	userReader := &fakeCourseUserReader{
		err:   expectedErr,
		steps: steps,
	}

	courseRepository := &fakeCourseRepository{
		steps: steps,
	}

	publishedCache := &fakePublishedCourseListCache{
		steps: steps,
	}

	courseService := NewCourseService(
		userReader,
		courseRepository,
		publishedCache,
	)

	if _, err := courseService.ListPublishedCourses(
		context.Background(),
		"teacher-123",
		DefaultCourseListLimit,
		0,
	); !errors.Is(err, expectedErr) {

		t.Fatalf("expected user reader error, got %v", err)
	}

	if len(publishedCache.lookups) != 0 {
		t.Fatal("用户查询失败时不得读取缓存")
	}

	if courseRepository.listPublishedCalls != 0 {
		t.Fatal("用户查询失败时不得访问课程仓储")
	}
}

func TestCourseService_ListPublishedCourses_InvalidPaginationSkipsCache(
	t *testing.T,
) {

	fixture := newCourseCacheTestFixture()

	if _, err := fixture.service.ListPublishedCourses(
		context.Background(),
		"teacher-123",
		MaxCourseListLimit+1,
		0,
	); !errors.Is(err, ErrInvalidCoursePagination) {

		t.Fatalf("expected ErrInvalidCoursePagination, got %v", err)
	}

	// 用户校验先于分页校验，因此这一步必须已经发生。
	if !fixture.userReader.getByIDCalled {
		t.Fatal("分页校验之前必须先完成用户校验")
	}

	if len(fixture.publishedCache.lookups) != 0 {
		t.Fatal("分页非法时不得读取缓存")
	}

	if fixture.courseRepository.listPublishedCalls != 0 {
		t.Fatal("分页非法时不得访问课程仓储")
	}
}

func TestCourseService_ListPublishedCourses_CacheMissStoresWithLookupGeneration(
	t *testing.T,
) {

	fixture := newCourseCacheTestFixture()

	fixture.publishedCache.lookupResult = cache.PublishedCourseListLookup{
		Generation: courseCacheTestGeneration,
	}

	databaseCourses := []model.Course{
		{
			ID:     "course-123",
			Title:  "Go Backend",
			Status: model.CourseStatusPublished,
		},
	}

	fixture.courseRepository.courses = databaseCourses

	courses, err := fixture.service.ListPublishedCourses(
		context.Background(),
		"teacher-123",
		DefaultCourseListLimit,
		20,
	)

	if err != nil {
		t.Fatal(err)
	}

	if len(courses) != 1 || courses[0].ID != "course-123" {
		t.Fatalf("未命中时必须返回数据库结果：%+v", courses)
	}

	if fixture.courseRepository.listPublishedCalls != 1 {
		t.Fatalf(
			"未命中时应恰好回源一次：%d",
			fixture.courseRepository.listPublishedCalls,
		)
	}

	if len(fixture.publishedCache.stores) != 1 {
		t.Fatalf(
			"数据库成功后应回填一次：%+v",
			fixture.publishedCache.stores,
		)
	}

	stored := fixture.publishedCache.stores[0]

	expectedPage := cache.PublishedCourseListPage{
		Limit:  DefaultCourseListLimit,
		Offset: 20,
	}

	if stored.generation != courseCacheTestGeneration {
		t.Fatalf(
			"回填必须使用 Lookup 返回的原代号：%s",
			stored.generation,
		)
	}

	if stored.page != expectedPage {
		t.Fatalf("回填分页参数不符：%+v", stored.page)
	}

	if len(stored.courses) != 1 || stored.courses[0].ID != "course-123" {
		t.Fatalf("回填内容必须是数据库结果：%+v", stored.courses)
	}

	fixture.steps.requireSteps(
		t,
		[]string{
			stepCourseGetActiveUser,
			stepCourseCacheLookup,
			stepCourseCacheLookup,
			stepCourseListPublished,
			stepCourseCacheStore,
		},
	)
}

func TestCourseService_ListPublishedCourses_RepositoryErrorSkipsStore(
	t *testing.T,
) {

	fixture := newCourseCacheTestFixture()

	expectedErr := errors.New("course list query failed")

	fixture.publishedCache.lookupResult = cache.PublishedCourseListLookup{
		Generation: courseCacheTestGeneration,
	}

	fixture.courseRepository.listPublishedErr = expectedErr

	if _, err := fixture.service.ListPublishedCourses(
		context.Background(),
		"teacher-123",
		DefaultCourseListLimit,
		0,
	); !errors.Is(err, expectedErr) {

		t.Fatalf("expected repository error, got %v", err)
	}

	if len(fixture.publishedCache.stores) != 0 {
		t.Fatal("数据库读取失败时不得回填缓存")
	}

	fixture.steps.requireSteps(
		t,
		[]string{
			stepCourseGetActiveUser,
			stepCourseCacheLookup,
			stepCourseCacheLookup,
			stepCourseListPublished,
		},
	)
}

func TestCourseService_ListPublishedCourses_StoreErrorKeepsRepositoryResult(
	t *testing.T,
) {

	fixture := newCourseCacheTestFixture()

	fixture.publishedCache.lookupResult = cache.PublishedCourseListLookup{
		Generation: courseCacheTestGeneration,
	}

	fixture.publishedCache.storeErr = errors.New("redis unavailable")

	fixture.courseRepository.courses = []model.Course{
		{
			ID:     "course-123",
			Status: model.CourseStatusPublished,
		},
	}

	courses, err := fixture.service.ListPublishedCourses(
		context.Background(),
		"teacher-123",
		DefaultCourseListLimit,
		0,
	)

	if err != nil {
		t.Fatalf("回填失败不得影响本次响应：%v", err)
	}

	if len(courses) != 1 || courses[0].ID != "course-123" {
		t.Fatalf("回填失败时仍应返回数据库结果：%+v", courses)
	}

	if len(fixture.publishedCache.stores) != 1 {
		t.Fatal("回填失败前应确实尝试过一次回填")
	}
}

func TestCourseService_ListPublishedCourses_RedisUnavailableFallsBack(
	t *testing.T,
) {

	fixture := newCourseCacheTestFixture()

	fixture.publishedCache.lookupErr = cache.ErrPublishedCourseListCacheUnavailable

	fixture.courseRepository.courses = []model.Course{
		{
			ID:     "course-123",
			Status: model.CourseStatusPublished,
		},
	}

	courses, err := fixture.service.ListPublishedCourses(
		context.Background(),
		"teacher-123",
		DefaultCourseListLimit,
		0,
	)

	if err != nil {
		t.Fatalf("缓存不可用不得变成业务错误：%v", err)
	}

	if len(courses) != 1 || courses[0].ID != "course-123" {
		t.Fatalf("缓存不可用时应回源数据库：%+v", courses)
	}

	if fixture.courseRepository.listPublishedCalls != 1 {
		t.Fatalf(
			"缓存不可用时应回源一次：%d",
			fixture.courseRepository.listPublishedCalls,
		)
	}

	if len(fixture.publishedCache.stores) != 0 {
		t.Fatal("没有可信代号时不得回填")
	}

	fixture.steps.requireSteps(
		t,
		[]string{
			stepCourseGetActiveUser,
			stepCourseCacheLookup,
			stepCourseListPublished,
		},
	)
}

func TestCourseService_ListPublishedCourses_CallerCanceledStopsRepository(
	t *testing.T,
) {

	fixture := newCourseCacheTestFixture()

	ctx, cancel := context.WithCancel(
		context.Background(),
	)

	cancel()

	if _, err := fixture.service.ListPublishedCourses(
		ctx,
		"teacher-123",
		DefaultCourseListLimit,
		0,
	); !errors.Is(err, context.Canceled) {

		t.Fatalf("expected context.Canceled, got %v", err)
	}

	if fixture.courseRepository.listPublishedCalls != 0 {
		t.Fatal("调用方取消后不得访问课程仓储")
	}

	if len(fixture.publishedCache.lookups) != 0 || len(fixture.publishedCache.stores) != 0 {
		t.Fatal("调用方取消后不得读取或回填缓存")
	}

	fixture.steps.requireSteps(
		t,
		[]string{
			stepCourseGetActiveUser,
		},
	)
}

func TestCourseService_ListPublishedCourses_CallerDeadlineExceededStopsRepository(
	t *testing.T,
) {

	fixture := newCourseCacheTestFixture()

	ctx, cancel := context.WithDeadline(
		context.Background(),
		time.Now().Add(-time.Second),
	)

	defer cancel()

	if _, err := fixture.service.ListPublishedCourses(
		ctx,
		"teacher-123",
		DefaultCourseListLimit,
		0,
	); !errors.Is(err, context.DeadlineExceeded) {

		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}

	if fixture.courseRepository.listPublishedCalls != 0 {
		t.Fatal("调用方超时后不得访问课程仓储")
	}

	if len(fixture.publishedCache.lookups) != 0 || len(fixture.publishedCache.stores) != 0 {
		t.Fatal("调用方超时后不得读取或回填缓存")
	}
}

// newCourseWriteTestFixture 构造写路径用例需要的替身。
//
// 仓储的 GetByID 返回传入课程，更新成功后也返回同一门课程。
func newCourseWriteTestFixture(
	course *model.Course,
) *courseCacheTestFixture {

	fixture := newCourseCacheTestFixture()

	fixture.courseRepository.course = course
	fixture.courseRepository.updatedCourse = course
	fixture.courseRepository.updatedDetailsCourse = course

	return fixture
}

// courseWriteTestUpdatedAt 是课程基本信息更新用例使用的期望更新时间。
func courseWriteTestUpdatedAt() time.Time {

	return time.Date(
		2026,
		time.September,
		22,
		10,
		0,
		0,
		0,
		time.UTC,
	)
}

func TestCourseService_UpdateCourseStatus_PublishInvalidatesCache(
	t *testing.T,
) {

	course := &model.Course{
		ID:        testCourseID,
		TeacherID: "teacher-123",
		Status:    model.CourseStatusDraft,
	}

	fixture := newCourseWriteTestFixture(course)

	updatedCourse, err := fixture.service.UpdateCourseStatus(
		context.Background(),
		"teacher-123",
		testCourseID,
		model.CourseStatusPublished,
	)

	if err != nil {
		t.Fatal(err)
	}

	if updatedCourse != course {
		t.Fatal("expected updated course")
	}

	if fixture.courseRepository.updateStatusCalls != 1 {
		t.Fatalf(
			"发布应恰好写库一次：%d",
			fixture.courseRepository.updateStatusCalls,
		)
	}

	if fixture.courseRepository.receivedNewStatus != model.CourseStatusPublished {
		t.Fatalf(
			"意外的新状态：%s",
			fixture.courseRepository.receivedNewStatus,
		)
	}

	if fixture.publishedCache.invalidates != 1 {
		t.Fatalf(
			"发布成功后应失效一次：%d",
			fixture.publishedCache.invalidates,
		)
	}

	// 失效必须发生在数据库写入成功之后。
	fixture.steps.requireSteps(
		t,
		[]string{
			stepCourseGetActiveUser,
			stepCourseUpdateStatus,
			stepCourseCacheInvalidate,
		},
	)
}

func TestCourseService_UpdateCourseStatus_ArchiveInvalidatesCache(
	t *testing.T,
) {

	course := &model.Course{
		ID:        testCourseID,
		TeacherID: "teacher-123",
		Status:    model.CourseStatusPublished,
	}

	fixture := newCourseWriteTestFixture(course)

	if _, err := fixture.service.UpdateCourseStatus(
		context.Background(),
		"teacher-123",
		testCourseID,
		model.CourseStatusArchived,
	); err != nil {

		t.Fatal(err)
	}

	if fixture.courseRepository.updateStatusCalls != 1 {
		t.Fatalf(
			"归档应恰好写库一次：%d",
			fixture.courseRepository.updateStatusCalls,
		)
	}

	if fixture.publishedCache.invalidates != 1 {
		t.Fatalf(
			"已发布课程归档后应失效一次：%d",
			fixture.publishedCache.invalidates,
		)
	}

	fixture.steps.requireSteps(
		t,
		[]string{
			stepCourseGetActiveUser,
			stepCourseUpdateStatus,
			stepCourseCacheInvalidate,
		},
	)
}

func TestCourseService_UpdateCourseStatus_DraftArchiveSkipsInvalidation(
	t *testing.T,
) {

	course := &model.Course{
		ID:        testCourseID,
		TeacherID: "teacher-123",
		Status:    model.CourseStatusDraft,
	}

	fixture := newCourseWriteTestFixture(course)

	if _, err := fixture.service.UpdateCourseStatus(
		context.Background(),
		"teacher-123",
		testCourseID,
		model.CourseStatusArchived,
	); err != nil {

		t.Fatal(err)
	}

	if fixture.courseRepository.updateStatusCalls != 1 {
		t.Fatalf(
			"草稿归档仍应写库一次：%d",
			fixture.courseRepository.updateStatusCalls,
		)
	}

	// 草稿从未出现在公开列表里，归档不需要切换代号。
	if fixture.publishedCache.invalidateCalled {
		t.Fatal("草稿直接归档不得失效公开列表缓存")
	}

	fixture.steps.requireSteps(
		t,
		[]string{
			stepCourseGetActiveUser,
			stepCourseUpdateStatus,
		},
	)
}

func TestCourseService_UpdateCourseStatus_IdempotentSkipsInvalidation(
	t *testing.T,
) {

	statuses := []string{
		model.CourseStatusPublished,
		model.CourseStatusArchived,
	}

	for _, status := range statuses {

		t.Run(status, func(t *testing.T) {

			course := &model.Course{
				ID:        testCourseID,
				TeacherID: "teacher-123",
				Status:    status,
			}

			fixture := newCourseWriteTestFixture(course)

			if _, err := fixture.service.UpdateCourseStatus(
				context.Background(),
				"teacher-123",
				testCourseID,
				status,
			); err != nil {

				t.Fatal(err)
			}

			if fixture.courseRepository.updateStatusCalls != 0 {
				t.Fatal("相同状态不得写库")
			}

			if fixture.publishedCache.invalidateCalled {
				t.Fatal("相同状态不得失效公开列表缓存")
			}

			fixture.steps.requireSteps(
				t,
				[]string{
					stepCourseGetActiveUser,
				},
			)
		})
	}
}

func TestCourseService_UpdateCourseDetails_PublishedInvalidatesCache(
	t *testing.T,
) {

	course := &model.Course{
		ID:        testCourseID,
		TeacherID: "teacher-123",
		Status:    model.CourseStatusPublished,
	}

	fixture := newCourseWriteTestFixture(course)

	title := "Updated Course"

	if _, err := fixture.service.UpdateCourseDetails(
		context.Background(),
		"teacher-123",
		testCourseID,
		UpdateCourseDetailsInput{
			ExpectedUpdatedAt: courseWriteTestUpdatedAt(),
			TitleProvided:     true,
			Title:             &title,
		},
	); err != nil {

		t.Fatal(err)
	}

	if fixture.courseRepository.updateDetailsCalls != 1 {
		t.Fatalf(
			"修改已发布课程应恰好写库一次：%d",
			fixture.courseRepository.updateDetailsCalls,
		)
	}

	if fixture.publishedCache.invalidates != 1 {
		t.Fatalf(
			"修改已发布课程后应失效一次：%d",
			fixture.publishedCache.invalidates,
		)
	}

	fixture.steps.requireSteps(
		t,
		[]string{
			stepCourseGetActiveUser,
			stepCourseUpdateDetails,
			stepCourseCacheInvalidate,
		},
	)
}

func TestCourseService_UpdateCourseDetails_DraftSkipsInvalidation(
	t *testing.T,
) {

	course := &model.Course{
		ID:        testCourseID,
		TeacherID: "teacher-123",
		Status:    model.CourseStatusDraft,
	}

	fixture := newCourseWriteTestFixture(course)

	title := "Updated Draft"

	if _, err := fixture.service.UpdateCourseDetails(
		context.Background(),
		"teacher-123",
		testCourseID,
		UpdateCourseDetailsInput{
			ExpectedUpdatedAt: courseWriteTestUpdatedAt(),
			TitleProvided:     true,
			Title:             &title,
		},
	); err != nil {

		t.Fatal(err)
	}

	if fixture.courseRepository.updateDetailsCalls != 1 {
		t.Fatalf(
			"修改草稿仍应写库一次：%d",
			fixture.courseRepository.updateDetailsCalls,
		)
	}

	if fixture.publishedCache.invalidateCalled {
		t.Fatal("修改草稿不得失效公开列表缓存")
	}

	fixture.steps.requireSteps(
		t,
		[]string{
			stepCourseGetActiveUser,
			stepCourseUpdateDetails,
		},
	)
}

func TestCourseService_UpdateCourseStatus_RepositoryErrorSkipsInvalidation(
	t *testing.T,
) {

	course := &model.Course{
		ID:        testCourseID,
		TeacherID: "teacher-123",
		Status:    model.CourseStatusDraft,
	}

	expectedErr := errors.New("course status update failed")

	fixture := newCourseWriteTestFixture(course)

	fixture.courseRepository.updateStatusErr = expectedErr

	if _, err := fixture.service.UpdateCourseStatus(
		context.Background(),
		"teacher-123",
		testCourseID,
		model.CourseStatusPublished,
	); !errors.Is(err, expectedErr) {

		t.Fatalf("expected repository error, got %v", err)
	}

	if fixture.publishedCache.invalidateCalled {
		t.Fatal("数据库写入失败时不得失效")
	}

	fixture.steps.requireSteps(
		t,
		[]string{
			stepCourseGetActiveUser,
			stepCourseUpdateStatus,
		},
	)
}

func TestCourseService_UpdateCourseStatus_InvalidateErrorKeepsSuccess(
	t *testing.T,
) {

	course := &model.Course{
		ID:        testCourseID,
		TeacherID: "teacher-123",
		Status:    model.CourseStatusDraft,
	}

	fixture := newCourseWriteTestFixture(course)

	fixture.publishedCache.invalidateErr = cache.ErrPublishedCourseListCacheUnavailable

	updatedCourse, err := fixture.service.UpdateCourseStatus(
		context.Background(),
		"teacher-123",
		testCourseID,
		model.CourseStatusPublished,
	)

	if err != nil {
		t.Fatalf("失效失败不得翻转数据库成功结果：%v", err)
	}

	if updatedCourse != course {
		t.Fatal("expected updated course")
	}

	if fixture.publishedCache.invalidates != 1 {
		t.Fatal("失效失败前应确实尝试过一次失效")
	}
}

func TestCourseService_UpdateCourseStatus_InvalidatesAfterCallerCancellation(t *testing.T) {
	fixture := newCourseWriteTestFixture(&model.Course{
		ID:        testCourseID,
		TeacherID: "teacher-123",
		Status:    model.CourseStatusPublished,
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fixture.courseRepository.afterStatusWrite = cancel
	fixture.publishedCache.invalidateHook = func(invalidationCtx context.Context) error {
		if ctx.Err() != context.Canceled {
			t.Fatal("请求应在数据库写成功后、切代前取消")
		}
		if err := invalidationCtx.Err(); err != nil {
			t.Fatalf("切代不应继承原请求的取消信号：%v", err)
		}
		if _, ok := invalidationCtx.Deadline(); !ok {
			t.Fatal("切代应有独立截止时间")
		}
		return nil
	}

	_, err := fixture.service.UpdateCourseStatus(ctx, "teacher-123", testCourseID, model.CourseStatusArchived)
	if err != nil || fixture.publishedCache.invalidates != 1 {
		t.Fatalf("数据库写成功后应尝试切代一次，err=%v，切代次数=%d", err, fixture.publishedCache.invalidates)
	}
}

func TestCourseService_UpdateCourseStatus_InvalidationTimeoutPreservesSuccessAndLogsFailure(t *testing.T) {
	course := &model.Course{
		ID:        testCourseID,
		TeacherID: "teacher-123",
		Status:    model.CourseStatusDraft,
	}
	fixture := newCourseWriteTestFixture(course)
	core, logs := observer.New(zap.WarnLevel)
	fixture.service = NewCourseServiceWithPublishedListCache(
		fixture.userReader, fixture.courseRepository, fixture.publishedCache, zap.New(core),
	)

	fixture.publishedCache.invalidateHook = func(invalidationCtx context.Context) error {
		deadline, ok := invalidationCtx.Deadline()
		if !ok || time.Until(deadline) > publishedCourseListInvalidationTimeout {
			t.Fatal("Redis 切代必须受到独立时限约束")
		}
		<-invalidationCtx.Done()
		return invalidationCtx.Err()
	}

	updatedCourse, err := fixture.service.UpdateCourseStatus(
		t.Context(), "teacher-123", testCourseID, model.CourseStatusPublished,
	)
	if err != nil || updatedCourse != course || fixture.publishedCache.invalidates != 1 {
		t.Fatalf("切代超时应保留写入结果且只尝试一次，err=%v，切代次数=%d", err, fixture.publishedCache.invalidates)
	}

	entries := logs.FilterMessage("published course list cache invalidation failed").All()
	if len(entries) != 1 {
		t.Fatalf("预期一条切代失败日志，实际为 %d", len(entries))
	}
	fields := entries[0].ContextMap()
	if fields["course_id"] != testCourseID ||
		fields["reason"] != "deadline_exceeded" ||
		fields["failure_count"] != uint64(1) {
		t.Fatalf("切代失败日志字段不符：%v", fields)
	}
}

func TestCourseService_UpdateCourseDetails_InvalidateErrorKeepsSuccess(
	t *testing.T,
) {

	course := &model.Course{
		ID:        testCourseID,
		TeacherID: "teacher-123",
		Status:    model.CourseStatusPublished,
	}

	fixture := newCourseWriteTestFixture(course)

	fixture.publishedCache.invalidateErr = cache.ErrPublishedCourseListCacheUnavailable

	title := "Updated Course"

	updatedCourse, err := fixture.service.UpdateCourseDetails(
		context.Background(),
		"teacher-123",
		testCourseID,
		UpdateCourseDetailsInput{
			ExpectedUpdatedAt: courseWriteTestUpdatedAt(),
			TitleProvided:     true,
			Title:             &title,
		},
	)

	if err != nil {
		t.Fatalf("失效失败不得翻转数据库成功结果：%v", err)
	}

	if updatedCourse != course {
		t.Fatal("expected updated course")
	}

	if fixture.publishedCache.invalidates != 1 {
		t.Fatal("失效失败前应确实尝试过一次失效")
	}
}

func TestCourseService_WriteValidationFailuresSkipInvalidation(
	t *testing.T,
) {

	t.Run("非法课程编号", func(t *testing.T) {

		course := &model.Course{
			ID:        testCourseID,
			TeacherID: "teacher-123",
			Status:    model.CourseStatusDraft,
		}

		fixture := newCourseWriteTestFixture(course)

		if _, err := fixture.service.UpdateCourseStatus(
			context.Background(),
			"teacher-123",
			"not-a-course-id",
			model.CourseStatusPublished,
		); !errors.Is(err, ErrInvalidCourseID) {

			t.Fatalf("expected ErrInvalidCourseID, got %v", err)
		}

		if fixture.publishedCache.invalidateCalled {
			t.Fatal("编号非法时不得失效")
		}

		fixture.steps.requireSteps(
			t,
			[]string{},
		)
	})

	t.Run("非法目标状态", func(t *testing.T) {

		course := &model.Course{
			ID:        testCourseID,
			TeacherID: "teacher-123",
			Status:    model.CourseStatusDraft,
		}

		fixture := newCourseWriteTestFixture(course)

		if _, err := fixture.service.UpdateCourseStatus(
			context.Background(),
			"teacher-123",
			testCourseID,
			"deleted",
		); !errors.Is(err, ErrInvalidCourseTargetStatus) {

			t.Fatalf("expected ErrInvalidCourseTargetStatus, got %v", err)
		}

		if fixture.publishedCache.invalidateCalled {
			t.Fatal("目标状态非法时不得失效")
		}

		fixture.steps.requireSteps(
			t,
			[]string{},
		)
	})

	t.Run("无权修改他人课程", func(t *testing.T) {

		course := &model.Course{
			ID:        testCourseID,
			TeacherID: "teacher-999",
			Status:    model.CourseStatusDraft,
		}

		fixture := newCourseWriteTestFixture(course)

		if _, err := fixture.service.UpdateCourseStatus(
			context.Background(),
			"teacher-123",
			testCourseID,
			model.CourseStatusPublished,
		); !errors.Is(err, ErrCourseStatusUpdateForbidden) {

			t.Fatalf(
				"expected ErrCourseStatusUpdateForbidden, got %v",
				err,
			)
		}

		if fixture.courseRepository.updateStatusCalls != 0 {
			t.Fatal("权限校验失败时不得写库")
		}

		if fixture.publishedCache.invalidateCalled {
			t.Fatal("权限校验失败时不得失效")
		}
	})

	t.Run("已归档课程不可编辑", func(t *testing.T) {

		course := &model.Course{
			ID:        testCourseID,
			TeacherID: "teacher-123",
			Status:    model.CourseStatusArchived,
		}

		fixture := newCourseWriteTestFixture(course)

		title := "Updated Archived"

		if _, err := fixture.service.UpdateCourseDetails(
			context.Background(),
			"teacher-123",
			testCourseID,
			UpdateCourseDetailsInput{
				ExpectedUpdatedAt: courseWriteTestUpdatedAt(),
				TitleProvided:     true,
				Title:             &title,
			},
		); !errors.Is(err, ErrArchivedCourseUpdate) {

			t.Fatalf("expected ErrArchivedCourseUpdate, got %v", err)
		}

		if fixture.courseRepository.updateDetailsCalls != 0 {
			t.Fatal("归档课程被拒时不得写库")
		}

		if fixture.publishedCache.invalidateCalled {
			t.Fatal("归档课程被拒时不得失效")
		}
	})

	t.Run("空更新请求", func(t *testing.T) {

		course := &model.Course{
			ID:        testCourseID,
			TeacherID: "teacher-123",
			Status:    model.CourseStatusPublished,
		}

		fixture := newCourseWriteTestFixture(course)

		if _, err := fixture.service.UpdateCourseDetails(
			context.Background(),
			"teacher-123",
			testCourseID,
			UpdateCourseDetailsInput{
				ExpectedUpdatedAt: courseWriteTestUpdatedAt(),
			},
		); !errors.Is(err, ErrEmptyCourseUpdate) {

			t.Fatalf("expected ErrEmptyCourseUpdate, got %v", err)
		}

		if fixture.publishedCache.invalidateCalled {
			t.Fatal("空更新请求不得失效")
		}
	})
}

func TestCourseService_CreateCourse_SkipsInvalidation(
	t *testing.T,
) {

	fixture := newCourseCacheTestFixture()

	createdCourse := &model.Course{
		ID:        testCourseID,
		TeacherID: "teacher-123",
		Title:     "New Draft",
		Status:    model.CourseStatusDraft,
	}

	fixture.courseRepository.course = createdCourse

	course, err := fixture.service.CreateCourse(
		context.Background(),
		"teacher-123",
		"New Draft",
		nil,
		nil,
	)

	if err != nil {
		t.Fatal(err)
	}

	if course != createdCourse {
		t.Fatal("expected created course")
	}

	// 新建课程一定是草稿，不可能改变公开列表。
	if fixture.publishedCache.invalidateCalled {
		t.Fatal("新建草稿不得失效公开列表缓存")
	}

	fixture.steps.requireSteps(
		t,
		[]string{
			stepCourseGetActiveUser,
			stepCourseCreate,
		},
	)
}

func TestCourseService_UpdateCourseDetails_CapacityConflictDoesNotInvalidate(
	t *testing.T,
) {
	course := &model.Course{
		ID:        testCourseID,
		TeacherID: "teacher-123",
		Title:     "Original Course",
		Status:    model.CourseStatusPublished,
	}

	fixture := newCourseWriteTestFixture(course)
	fixture.courseRepository.updateDetailsErr =
		repository.ErrCourseCapacityBelowEnrollment

	capacity := 1
	updated, err := fixture.service.UpdateCourseDetails(
		context.Background(),
		"teacher-123",
		testCourseID,
		UpdateCourseDetailsInput{
			ExpectedUpdatedAt: courseWriteTestUpdatedAt(),
			CapacityProvided:  true,
			Capacity:          &capacity,
		},
	)

	if updated != nil ||
		!errors.Is(err, repository.ErrCourseCapacityBelowEnrollment) {
		t.Fatalf("expected capacity conflict, got course=%v, err=%v", updated, err)
	}
	if fixture.courseRepository.updateDetailsCalls != 1 {
		t.Fatal("expected one repository update attempt")
	}
	if fixture.publishedCache.invalidateCalled {
		t.Fatal("failed capacity update must not invalidate published list")
	}
}
