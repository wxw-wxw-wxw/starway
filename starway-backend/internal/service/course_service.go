package service

import (
	"context"
	"encoding/hex"
	"errors"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/wxw-wxw-wxw/starway/internal/cache" // 为已发布课程分页列表旁路读写共享缓存。
	"github.com/wxw-wxw-wxw/starway/internal/distributedlock"
	"github.com/wxw-wxw-wxw/starway/internal/model"
	"github.com/wxw-wxw-wxw/starway/internal/repository"
	"go.uber.org/zap"
	"golang.org/x/sync/singleflight"
)

const (
	// DefaultCourseListLimit 是课程列表默认返回数量。
	DefaultCourseListLimit = 20

	// MaxCourseListLimit 是课程列表单次最多返回数量。
	MaxCourseListLimit = 100

	publishedCourseListInvalidationTimeout = 500 * time.Millisecond
)

// ErrCourseDetailsUpdateForbidden 表示当前用户无权修改课程基本信息。
var ErrCourseDetailsUpdateForbidden = errors.New(
	"course details update forbidden",
)

// ErrArchivedCourseUpdate 表示已归档课程不能继续编辑。
var ErrArchivedCourseUpdate = errors.New(
	"archived course cannot be updated",
)

// ErrEmptyCourseUpdate 表示请求中没有提供任何可更新字段。
var ErrEmptyCourseUpdate = errors.New(
	"empty course update",
)

// ErrInvalidCourseUpdatedAt 表示课程更新时间为空或无效。
var ErrInvalidCourseUpdatedAt = errors.New(
	"invalid course updated_at",
)

// ErrCourseStatusUpdateForbidden 表示当前用户无权修改课程状态。
var ErrCourseStatusUpdateForbidden = errors.New(
	"course status update forbidden",
)

// ErrInvalidCourseTargetStatus 表示请求设置的目标状态不受支持。
var ErrInvalidCourseTargetStatus = errors.New(
	"invalid course target status",
)

// ErrInvalidCourseStatusTransition 表示课程当前状态不能转换到目标状态。
var ErrInvalidCourseStatusTransition = errors.New(
	"invalid course status transition",
)

// ErrCourseAccessForbidden 表示当前用户无权查看指定课程。
var ErrCourseAccessForbidden = errors.New(
	"course access forbidden",
)

// ErrInvalidCourseID 表示课程 ID 格式不正确。
var ErrInvalidCourseID = errors.New(
	"invalid course ID",
)

// ErrCourseCreationForbidden 表示当前用户无权创建课程。
var ErrCourseCreationForbidden = errors.New(
	"course creation forbidden",
)

// ErrCourseListingForbidden 表示当前用户无权查看教师课程列表。
var ErrCourseListingForbidden = errors.New(
	"course listing forbidden",
)

// ErrInvalidCourseTitle 表示课程标题不符合要求。
var ErrInvalidCourseTitle = errors.New(
	"invalid course title",
)

// ErrInvalidCourseCapacity 表示课程容量不符合要求。
var ErrInvalidCourseCapacity = errors.New(
	"invalid course capacity",
)

// ErrInvalidCoursePagination 表示课程列表分页参数不符合要求。
var ErrInvalidCoursePagination = errors.New(
	"invalid course pagination",
)

// UpdateCourseDetailsInput 表示课程基本信息更新请求。
type UpdateCourseDetailsInput struct {
	ExpectedUpdatedAt time.Time

	TitleProvided bool
	Title         *string

	DescriptionProvided bool
	Description         *string

	CapacityProvided bool
	Capacity         *int
}

// CourseUserReader 定义 CourseService 查询当前用户所需要的能力。
type CourseUserReader interface {
	GetByID(
		ctx context.Context,
		userID string,
	) (*model.User, error)
}

// CourseRepository 定义 CourseService 所需要的课程数据访问能力。
type CourseRepository interface {
	Create(
		ctx context.Context,
		teacherID string,
		title string,
		description *string,
		capacity *int,
	) (*model.Course, error)

	GetByID(
		ctx context.Context,
		courseID string,
	) (*model.Course, error)

	UpdateStatus(
		ctx context.Context,
		courseID string,
		expectedStatus string,
		newStatus string,
	) (*model.Course, error)

	UpdateDetails(
		ctx context.Context,
		courseID string,
		expectedUpdatedAt time.Time,
		title string,
		description *string,
		capacity *int,
	) (*model.Course, error)

	ListByTeacher(
		ctx context.Context,
		teacherID string,
		limit int,
		offset int,
	) ([]model.Course, error)

	ListPublished(
		ctx context.Context,
		limit int,
		offset int,
	) ([]model.Course, error)

	SearchPublished(
		ctx context.Context,
		search model.CourseSearch,
		limit int,
		offset int,
	) ([]model.Course, error)

	ListPublishedAfter(context.Context, *model.CourseSearch, int, model.PublishedCoursePosition) ([]model.Course, error)
}

// CourseService 负责课程相关的业务逻辑。
type CourseService struct {
	userReader       CourseUserReader
	courseRepository CourseRepository

	// 普通列表与搜索共享课程查询额度。用户状态校验仍在每次请求上执行。
	publishedCourseListCache   cache.PublishedCourseListCache
	publishedCourseListLease   *distributedlock.RedisLeaseLock
	publishedCourseListFlights singleflight.Group
	publishedCourseListSlots   chan struct{}
	publishedCourseSearchSlots chan struct{}
	publishedCourseListCircuit publishedCourseListCacheCircuit
	teacherNames               teacherNameBloom
	courseUUIDs                courseUUIDBloom
	searchMisses               recentSearchMisses
	logger                     *zap.Logger
	invalidationFailures       atomic.Uint64
}

// NewCourseService 创建课程业务服务。
//
// 缓存是可选依赖；未注入时列表在实例内合并、限并发查询 PostgreSQL。
func NewCourseService(
	userReader CourseUserReader,
	courseRepository CourseRepository,
	publishedCourseListCaches ...cache.PublishedCourseListCache,
) *CourseService {

	var publishedCourseListCache cache.PublishedCourseListCache
	if len(publishedCourseListCaches) > 0 {
		publishedCourseListCache = publishedCourseListCaches[0]
	}

	return NewCourseServiceWithPublishedListCache(userReader, courseRepository, publishedCourseListCache, nil)
}

// NewCourseServiceWithPublishedListCache 创建带课程列表缓存和失效日志的课程服务。
func NewCourseServiceWithPublishedListCache(
	userReader CourseUserReader,
	courseRepository CourseRepository,
	publishedCourseListCache cache.PublishedCourseListCache,
	logger *zap.Logger,
	leaseLocks ...*distributedlock.RedisLeaseLock,
) *CourseService {
	service := &CourseService{
		userReader:                 userReader,
		courseRepository:           courseRepository,
		publishedCourseListCache:   publishedCourseListCache,
		publishedCourseListSlots:   make(chan struct{}, publishedCourseListMaxQueries),
		publishedCourseSearchSlots: make(chan struct{}, publishedCourseSearchMaxQueries),
		logger:                     logger,
	}
	if _, supportsLease := publishedCourseListCache.(leasedPublishedCourseListCache); supportsLease && len(leaseLocks) > 0 {
		service.publishedCourseListLease = leaseLocks[0]
	}
	return service
}

// CreateCourse 验证当前用户和课程信息，并创建一门草稿课程。
func (s *CourseService) CreateCourse(
	ctx context.Context,
	userID string,
	title string,
	description *string,
	capacity *int,
) (*model.Course, error) {

	user, err := s.getActiveUser(
		ctx,
		userID,
	)

	if err != nil {
		return nil, err
	}

	if user.Role != model.UserRoleTeacher {
		return nil, ErrCourseCreationForbidden
	}

	title, err = normalizeCourseTitle(
		title,
	)

	if err != nil {
		return nil, err
	}

	description = normalizeCourseDescription(
		description,
	)

	if err := validateCourseCapacity(
		capacity,
	); err != nil {

		return nil, err
	}

	course, err := s.courseRepository.Create(
		ctx,
		user.ID,
		title,
		description,
		capacity,
	)

	if err != nil {
		return nil, err
	}

	return course, nil
}

// GetCourse 查询一门课程，并检查当前用户是否有权查看。
func (s *CourseService) GetCourse(
	ctx context.Context,
	userID string,
	courseID string,
) (*model.Course, error) {

	if !isValidCourseID(
		courseID,
	) {
		return nil, ErrInvalidCourseID
	}

	user, absent, err := s.authorizeCourseUUIDSearch(ctx, userID, courseID, false)

	if err != nil {
		return nil, err
	}
	if absent {
		return nil, repository.ErrCourseNotFound
	}

	course, err := s.courseRepository.GetByID(
		ctx,
		courseID,
	)

	if err != nil {
		return nil, err
	}

	if !canViewCourse(
		user,
		course,
	) {
		return nil, ErrCourseAccessForbidden
	}

	return course, nil
}

// UpdateCourseStatus 检查权限和状态转换规则，并修改课程状态。
func (s *CourseService) UpdateCourseStatus(
	ctx context.Context,
	userID string,
	courseID string,
	newStatus string,
) (*model.Course, error) {

	if !isValidCourseID(
		courseID,
	) {
		return nil, ErrInvalidCourseID
	}

	newStatus = strings.TrimSpace(
		newStatus,
	)

	if !isAllowedCourseTargetStatus(
		newStatus,
	) {
		return nil, ErrInvalidCourseTargetStatus
	}

	user, err := s.getActiveUser(
		ctx,
		userID,
	)

	if err != nil {
		return nil, err
	}

	course, err := s.courseRepository.GetByID(
		ctx,
		courseID,
	)

	if err != nil {
		return nil, err
	}

	if !canManageCourse(
		user,
		course,
	) {
		return nil, ErrCourseStatusUpdateForbidden
	}

	// 相同状态直接返回，使重复请求保持幂等。
	if course.Status == newStatus {
		return course, nil
	}

	if !canTransitionCourseStatus(
		course.Status,
		newStatus,
	) {
		return nil, ErrInvalidCourseStatusTransition
	}

	updatedCourse, err := s.courseRepository.UpdateStatus(
		ctx,
		course.ID,
		course.Status,
		newStatus,
	)

	if err != nil {
		return nil, err
	}

	// 只有公开列表真的变化才失效：草稿直接归档不会出现在公开列表里，不必切换代号。
	if course.Status == model.CourseStatusPublished ||
		newStatus == model.CourseStatusPublished {

		s.invalidatePublishedCourseListBestEffort(ctx, course.ID)
	}

	return updatedCourse, nil
}

// UpdateCourseDetails 检查权限、课程状态和字段内容，并更新课程基本信息。
func (s *CourseService) UpdateCourseDetails(
	ctx context.Context,
	userID string,
	courseID string,
	input UpdateCourseDetailsInput,
) (*model.Course, error) {

	if !isValidCourseID(
		courseID,
	) {
		return nil, ErrInvalidCourseID
	}

	if !input.TitleProvided &&
		!input.DescriptionProvided &&
		!input.CapacityProvided {

		return nil, ErrEmptyCourseUpdate
	}

	if input.ExpectedUpdatedAt.IsZero() {
		return nil, ErrInvalidCourseUpdatedAt
	}

	user, err := s.getActiveUser(
		ctx,
		userID,
	)

	if err != nil {
		return nil, err
	}

	course, err := s.courseRepository.GetByID(
		ctx,
		courseID,
	)

	if err != nil {
		return nil, err
	}

	if !canManageCourse(
		user,
		course,
	) {
		return nil, ErrCourseDetailsUpdateForbidden
	}

	if course.Status == model.CourseStatusArchived {
		return nil, ErrArchivedCourseUpdate
	}

	title := course.Title

	if input.TitleProvided {

		if input.Title == nil {
			return nil, ErrInvalidCourseTitle
		}

		title, err = normalizeCourseTitle(
			*input.Title,
		)

		if err != nil {
			return nil, err
		}
	}

	description := course.Description

	if input.DescriptionProvided {
		description = normalizeCourseDescription(
			input.Description,
		)
	}

	capacity := course.Capacity

	if input.CapacityProvided {

		if err := validateCourseCapacity(
			input.Capacity,
		); err != nil {

			return nil, err
		}

		capacity = input.Capacity
	}

	updatedCourse, err := s.courseRepository.UpdateDetails(
		ctx,
		course.ID,
		input.ExpectedUpdatedAt,
		title,
		description,
		capacity,
	)

	if err != nil {
		return nil, err
	}

	// 草稿内容不会出现在公开列表里，只有已发布课程的修改才需要失效。
	if course.Status == model.CourseStatusPublished {

		s.invalidatePublishedCourseListBestEffort(ctx, course.ID)
	}

	return updatedCourse, nil
}

// ListMyCourses 查询当前教师创建的课程。
func (s *CourseService) ListMyCourses(
	ctx context.Context,
	userID string,
	limit int,
	offset int,
) ([]model.Course, error) {

	user, err := s.getActiveUser(
		ctx,
		userID,
	)

	if err != nil {
		return nil, err
	}

	if user.Role != model.UserRoleTeacher {
		return nil, ErrCourseListingForbidden
	}

	limit, offset, err = normalizeCoursePagination(
		limit,
		offset,
	)

	if err != nil {
		return nil, err
	}

	return s.courseRepository.ListByTeacher(
		ctx,
		user.ID,
		limit,
		offset,
	)
}

// ListPublishedCourses 查询当前用户可以查看的已发布课程。
//
// 每个请求独立校验用户和分页参数，再参与课程列表的缓存读或合并回源。
func (s *CourseService) ListPublishedCourses(
	ctx context.Context,
	userID string,
	limit int,
	offset int,
) ([]model.Course, error) {

	// 用户状态是权限真相：命中缓存也必须先完成这一步。
	_, err := s.getActiveUser(
		ctx,
		userID,
	)

	if err != nil {
		return nil, err
	}

	limit, offset, err = normalizePublishedCoursePagination(
		limit,
		offset,
	)

	if err != nil {
		return nil, err
	}

	return s.readPublishedCourseList(ctx, cache.PublishedCourseListPage{
		Limit:  limit,
		Offset: offset,
	})
}

// ErrInvalidCourseSearch 表示课程广场的搜索字段或关键词无效。
var ErrInvalidCourseSearch = errors.New("invalid course search")

// SearchPublishedCourses 按课程名或教师信息查询可在课程广场展示的课程。
func (s *CourseService) SearchPublishedCourses(
	ctx context.Context,
	userID string,
	search model.CourseSearch,
	limit int,
	offset int,
) ([]model.Course, error) {
	limit, offset, err := normalizePublishedCoursePagination(limit, offset)
	if err != nil {
		return nil, err
	}
	search, err = normalizeCourseSearch(search)
	if err != nil {
		return nil, err
	}
	return s.searchPublishedCourses(ctx, userID, search, limit, offset, nil)
}

func normalizeCourseSearch(search model.CourseSearch) (model.CourseSearch, error) {
	search.Keyword = strings.TrimSpace(search.Keyword)
	switch search.Field {
	case model.CourseSearchByName, model.CourseSearchByTeacherName:
		if search.Keyword == "" || !utf8.ValidString(search.Keyword) ||
			strings.ContainsRune(search.Keyword, 0) || utf8.RuneCountInString(search.Keyword) > 120 {
			return model.CourseSearch{}, ErrInvalidCourseSearch
		}
	case model.CourseSearchByTeacherID:
		if !isValidCourseID(search.Keyword) {
			return model.CourseSearch{}, ErrInvalidCourseSearch
		}
		search.Keyword = strings.ToLower(search.Keyword)
	default:
		return model.CourseSearch{}, ErrInvalidCourseSearch
	}
	if search.Field == model.CourseSearchByTeacherName && search.Match == "" {
		search.Match = model.TeacherNameMatchExact
	}
	if search.Match != "" && (search.Field != model.CourseSearchByTeacherName ||
		(search.Match != model.TeacherNameMatchExact && search.Match != model.TeacherNameMatchPartial)) {
		return model.CourseSearch{}, ErrInvalidCourseSearch
	}
	return search, nil
}

func (s *CourseService) searchPublishedCourses(
	ctx context.Context, userID string, search model.CourseSearch, limit, offset int, after *model.PublishedCoursePosition,
) ([]model.Course, error) {
	switch {
	case search.Field == model.CourseSearchByTeacherName && search.Match == model.TeacherNameMatchExact:
		absent, err := s.authorizeExactTeacherSearch(ctx, userID, search.Keyword)
		if err != nil {
			return nil, err
		}
		if absent {
			return []model.Course{}, nil
		}
	case search.Field == model.CourseSearchByTeacherName && search.Match == model.TeacherNameMatchPartial:
		generation, _, err := s.activeTeacherNameSearchState(ctx, userID)
		if err != nil {
			return nil, err
		}
		if after == nil {
			return s.searchPublishedByName(ctx, search, limit, offset, generation)
		}
	case search.Field == model.CourseSearchByName && search.Match == "":
		if _, err := s.getActiveUser(ctx, userID); err != nil {
			return nil, err
		}
		if after == nil {
			return s.searchPublishedByName(ctx, search, limit, offset, "")
		}
	case search.Field == model.CourseSearchByTeacherID && search.Match == "":
		_, absent, err := s.authorizeCourseUUIDSearch(ctx, userID, search.Keyword, true)
		if err != nil {
			return nil, err
		}
		if absent {
			return []model.Course{}, nil
		}
	}
	if after != nil {
		return s.readPublishedCoursesAfter(ctx, &search, limit, *after)
	}
	return s.withPublishedCourseSearchQuery(ctx, func(queryCtx context.Context) ([]model.Course, error) {
		return s.courseRepository.SearchPublished(queryCtx, search, limit, offset)
	})
}

// normalizeCourseTitle 去除标题两侧空格并校验字符长度。
func normalizeCourseTitle(
	title string,
) (string, error) {

	title = strings.TrimSpace(
		title,
	)

	titleLength := utf8.RuneCountInString(
		title,
	)

	if titleLength < 1 ||
		titleLength > 120 {

		return "", ErrInvalidCourseTitle
	}

	return title, nil
}

// normalizeCourseDescription 去除描述两侧空格，空描述转换为 nil。
func normalizeCourseDescription(
	description *string,
) *string {

	if description == nil {
		return nil
	}

	trimmedDescription := strings.TrimSpace(
		*description,
	)

	if trimmedDescription == "" {
		return nil
	}

	return &trimmedDescription
}

// validateCourseCapacity 校验课程容量必须大于零。
func validateCourseCapacity(
	capacity *int,
) error {

	if capacity != nil &&
		*capacity <= 0 {

		return ErrInvalidCourseCapacity
	}

	return nil
}

// isAllowedCourseTargetStatus 判断状态是否可以作为修改目标。
func isAllowedCourseTargetStatus(
	status string,
) bool {

	return status == model.CourseStatusPublished ||
		status == model.CourseStatusArchived
}

// canManageCourse 判断用户是否可以管理指定课程。
func canManageCourse(
	user *model.User,
	course *model.Course,
) bool {

	if user.Role == model.UserRoleAdmin {
		return true
	}

	return user.Role == model.UserRoleTeacher &&
		user.ID == course.TeacherID
}

// canTransitionCourseStatus 判断课程状态转换是否合法。
func canTransitionCourseStatus(
	currentStatus string,
	newStatus string,
) bool {

	switch currentStatus {

	case model.CourseStatusDraft:

		return newStatus == model.CourseStatusPublished ||
			newStatus == model.CourseStatusArchived

	case model.CourseStatusPublished:

		return newStatus == model.CourseStatusArchived

	default:
		return false
	}
}

// canViewCourse 判断当前用户是否可以查看指定课程。
func canViewCourse(
	user *model.User,
	course *model.Course,
) bool {

	switch course.Status {

	case model.CourseStatusPublished:
		return true

	case model.CourseStatusDraft,
		model.CourseStatusArchived:

		if user.Role == model.UserRoleAdmin {
			return true
		}

		return user.Role == model.UserRoleTeacher &&
			user.ID == course.TeacherID

	default:
		return false
	}
}

// isValidCourseID 判断课程 ID 是否符合 UUID 字符串格式。
func isValidCourseID(
	courseID string,
) bool {

	if len(courseID) != 36 {
		return false
	}

	hyphenPositions := []int{
		8,
		13,
		18,
		23,
	}

	for _, position := range hyphenPositions {

		if courseID[position] != '-' {
			return false
		}
	}

	// 只跳过四个固定位置的分隔符，其余位置必须保留并接受校验。
	hexValue := courseID[:8] +
		courseID[9:13] +
		courseID[14:18] +
		courseID[19:23] +
		courseID[24:]

	_, err := hex.DecodeString(
		hexValue,
	)

	return err == nil
}

// getActiveUser 查询用户并确认用户状态正常。
func (s *CourseService) getActiveUser(
	ctx context.Context,
	userID string,
) (*model.User, error) {

	user, err := s.userReader.GetByID(
		ctx,
		userID,
	)

	if err != nil {
		return nil, err
	}

	if user.Status != model.UserStatusActive {
		return nil, ErrUserDisabled
	}

	return user, nil
}

// invalidatePublishedCourseListBestEffort 在数据库写入成功后尽力切换共享代号。
//
// 数据库已经确认写入成功，客户端断开后仍可在独立时限内尝试切代。
// 切代失败时保留数据库写入结果，由旧页面的 TTL 兜底。
func (s *CourseService) invalidatePublishedCourseListBestEffort(
	ctx context.Context,
	courseID string,
) {
	if s == nil || s.publishedCourseListCache == nil {
		return
	}

	invalidationCtx, cancel := context.WithTimeout(
		context.WithoutCancel(ctx),
		publishedCourseListInvalidationTimeout,
	)
	defer cancel()

	err := s.publishedCourseListCache.Invalidate(invalidationCtx)
	if err == nil {
		return
	}

	failures := s.invalidationFailures.Add(1)
	if s.logger != nil {
		reason := "cache_error"
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(invalidationCtx.Err(), context.DeadlineExceeded) {
			reason = "deadline_exceeded"
		}
		s.logger.Warn(
			"published course list cache invalidation failed",
			zap.String("course_id", courseID),
			zap.String("reason", reason),
			zap.Uint64("failure_count", failures),
		)
	}
}

// normalizeCoursePagination 校验并规范化课程列表分页参数。
func normalizeCoursePagination(
	limit int,
	offset int,
) (int, int, error) {

	if limit == 0 {
		limit = DefaultCourseListLimit
	}

	if limit < 1 ||
		limit > MaxCourseListLimit ||
		offset < 0 {

		return 0, 0, ErrInvalidCoursePagination
	}

	return limit, offset, nil
}
