package service

import (
	"context" // 限定集成测试与清理操作的执行时长。
	"errors"  // 断言仓储未命中时的错误语义。
	"os"      // 读取独立的测试 Redis 连接地址。
	"strconv" // 生成互不冲突的测试命名空间与分页键。
	"strings" // 守卫清理列表不越出测试命名空间。
	"sync"    // 保护两个实例共享的内存课程状态。
	"testing" // 编写可选择运行的真实 Redis 集成测试。
	"time"    // 设置 Redis 超时并限定测试时长。

	"github.com/redis/go-redis/v9" // 创建两个独立客户端并回收测试键。

	"github.com/wxw-wxw-wxw/starway/internal/cache" // 构造真实的课程列表缓存适配器。
	"github.com/wxw-wxw-wxw/starway/internal/model" // 断言公开课程字段。
)

// 集成测试使用的固定标识：课程编号必须是合法 UUID。
const (
	integrationCourseTeacherID = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"

	integrationCourseStudentID = "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"

	integrationCoursePublishID = "22222222-2222-2222-2222-222222222222"

	integrationCourseDetailsID = "33333333-3333-3333-3333-333333333333"

	integrationCourseArchiveID = "44444444-4444-4444-4444-444444444444"
)

// integrationCourseStore 模拟两个实例共同连接的那一个 PostgreSQL。
type integrationCourseStore struct {
	mutex sync.Mutex

	courses []model.Course
}

// add 写入一门课程，模拟数据库里已经存在的数据。
func (s *integrationCourseStore) add(
	course model.Course,
) {

	s.mutex.Lock()
	defer s.mutex.Unlock()

	s.courses = append(
		s.courses,
		course,
	)
}

// ListPublished 只返回已发布课程，顺序与写入一致。
func (s *integrationCourseStore) ListPublished() []model.Course {

	s.mutex.Lock()
	defer s.mutex.Unlock()

	published := make([]model.Course, 0, len(s.courses))

	for index := range s.courses {

		if s.courses[index].Status == model.CourseStatusPublished {
			published = append(
				published,
				s.courses[index],
			)
		}
	}

	return published
}

// getByID 返回一门课程的副本，找不到时返回错误。
func (s *integrationCourseStore) getByID(
	courseID string,
) (*model.Course, error) {

	s.mutex.Lock()
	defer s.mutex.Unlock()

	for index := range s.courses {

		if s.courses[index].ID == courseID {
			course := s.courses[index]

			return &course, nil
		}
	}

	return nil, errors.New("course not found")
}

// updateStatus 按期望状态做条件更新，未命中时返回错误。
func (s *integrationCourseStore) updateStatus(
	courseID string,
	expectedStatus string,
	newStatus string,
) (*model.Course, error) {

	s.mutex.Lock()
	defer s.mutex.Unlock()

	for index := range s.courses {

		if s.courses[index].ID != courseID {
			continue
		}

		if s.courses[index].Status != expectedStatus {
			return nil, ErrInvalidCourseStatusTransition
		}

		s.courses[index].Status = newStatus

		updated := s.courses[index]

		return &updated, nil
	}

	return nil, errors.New("course not found")
}

// updateDetails 覆盖课程基本信息。
func (s *integrationCourseStore) updateDetails(
	courseID string,
	title string,
	description *string,
	capacity *int,
) (*model.Course, error) {

	s.mutex.Lock()
	defer s.mutex.Unlock()

	for index := range s.courses {

		if s.courses[index].ID != courseID {
			continue
		}

		s.courses[index].Title = title
		s.courses[index].Description = description
		s.courses[index].Capacity = capacity

		updated := s.courses[index]

		return &updated, nil
	}

	return nil, errors.New("course not found")
}

// integrationCourseRepository 是单个实例看到的课程仓储视图。
//
// 两个视图共享同一份内存状态（模拟两个 Go 实例连接同一个 PostgreSQL），
// 但读取计数各自独立：跨实例用例必须分别证明「B 命中缓存不回源」与
// 「B 在失效后恰好回源一次」，不能只凭一个全局总计数形成空证明。
type integrationCourseRepository struct {
	store *integrationCourseStore

	mutex sync.Mutex

	listPublishedCalls int

	updateStatusCalls int

	updateDetailsCalls int
}

// ListPublishedCalls 返回本实例的回源次数。
func (r *integrationCourseRepository) ListPublishedCalls() int {

	r.mutex.Lock()
	defer r.mutex.Unlock()

	return r.listPublishedCalls
}

// UpdateStatusCalls 返回本实例的状态写入次数。
func (r *integrationCourseRepository) UpdateStatusCalls() int {

	r.mutex.Lock()
	defer r.mutex.Unlock()

	return r.updateStatusCalls
}

func (r *integrationCourseRepository) Create(
	_ context.Context,
	teacherID string,
	title string,
	_ *string,
	_ *int,
) (*model.Course, error) {

	return &model.Course{
		ID:        testCourseID,
		TeacherID: teacherID,
		Title:     title,
		Status:    model.CourseStatusDraft,
	}, nil
}

func (r *integrationCourseRepository) GetByID(
	_ context.Context,
	courseID string,
) (*model.Course, error) {

	return r.store.getByID(
		courseID,
	)
}

func (r *integrationCourseRepository) UpdateStatus(
	_ context.Context,
	courseID string,
	expectedStatus string,
	newStatus string,
) (*model.Course, error) {

	r.mutex.Lock()
	r.updateStatusCalls++
	r.mutex.Unlock()

	return r.store.updateStatus(
		courseID,
		expectedStatus,
		newStatus,
	)
}

func (r *integrationCourseRepository) UpdateDetails(
	_ context.Context,
	courseID string,
	_ time.Time,
	title string,
	description *string,
	capacity *int,
) (*model.Course, error) {

	r.mutex.Lock()
	r.updateDetailsCalls++
	r.mutex.Unlock()

	return r.store.updateDetails(
		courseID,
		title,
		description,
		capacity,
	)
}

func (r *integrationCourseRepository) ListByTeacher(
	_ context.Context,
	_ string,
	_ int,
	_ int,
) ([]model.Course, error) {

	return nil, nil
}

func (r *integrationCourseRepository) SearchPublished(
	context.Context, model.CourseSearch, int, int,
) ([]model.Course, error) {
	return nil, errors.New("unexpected search in course cache fixture")
}

func (r *integrationCourseRepository) ListPublishedAfter(context.Context, *model.CourseSearch, int, model.PublishedCoursePosition) ([]model.Course, error) {
	return nil, errors.New("unexpected cursor in course cache fixture")
}

func (r *integrationCourseRepository) ListPublished(
	_ context.Context,
	_ int,
	_ int,
) ([]model.Course, error) {

	r.mutex.Lock()
	r.listPublishedCalls++
	r.mutex.Unlock()

	return r.store.ListPublished(), nil
}

// integrationCourseUserReader 按用户编号返回启用状态的用户。
type integrationCourseUserReader struct{}

func (*integrationCourseUserReader) GetByID(
	_ context.Context,
	userID string,
) (*model.User, error) {

	role := model.UserRoleStudent

	if userID == integrationCourseTeacherID {
		role = model.UserRoleTeacher
	}

	return &model.User{
		ID:     userID,
		Role:   role,
		Status: model.UserStatusActive,
	}, nil
}

// integrationCourseScenario 是单个跨实例场景的夹具。
//
// 每个场景拥有独立的课程状态：上一个场景的写操作不会残留到下一个场景的断言里。
// 场景内两个实例共享同一份状态（模拟两个 Go 实例连接同一个 PostgreSQL），但各自
// 持有独立的仓储视图，因此回源次数可以分别观察，不会只凭一个全局计数形成空证明。
type integrationCourseScenario struct {
	store *integrationCourseStore

	repositoryA *integrationCourseRepository
	repositoryB *integrationCourseRepository

	serviceA *CourseService
	serviceB *CourseService
}

// newIntegrationCourseScenario 建立场景夹具并写入初始课程。
//
// Redis 状态不会随场景重置，所以这里先切换一次共享代号，让本场景从干净缓存开始。
// 这一步属于夹具准备，不经过被测的服务写路径，也不进仓储计数。
func newIntegrationCourseScenario(
	ctx context.Context,
	t *testing.T,
	userReader CourseUserReader,
	cacheA cache.PublishedCourseListCache,
	cacheB cache.PublishedCourseListCache,
	courses ...model.Course,
) *integrationCourseScenario {

	t.Helper()

	if err := cacheB.Invalidate(ctx); err != nil {
		t.Fatal(err)
	}

	store := &integrationCourseStore{}

	for _, course := range courses {
		store.add(course)
	}

	repositoryA := &integrationCourseRepository{
		store: store,
	}
	repositoryB := &integrationCourseRepository{
		store: store,
	}

	return &integrationCourseScenario{
		store:       store,
		repositoryA: repositoryA,
		repositoryB: repositoryB,
		serviceA: NewCourseService(
			userReader,
			repositoryA,
			cacheA,
		),
		serviceB: NewCourseService(
			userReader,
			repositoryB,
			cacheB,
		),
	}
}

// recordIntegrationCourseKeys 记录当前代号下的精确键，供清理阶段逐个删除。
//
// 服务层不暴露共享代号，因此这里从 Redis 读回当前代号再换算出页面键：
// 只按固定前缀拼装本测试命名空间下的键，不做任何枚举或通配扫描。
func recordIntegrationCourseKeys(
	ctx context.Context,
	t *testing.T,
	client *redis.Client,
	namespace string,
	knownKeys map[string]struct{},
) {

	t.Helper()

	generationKey := namespace + ":generation"
	knownKeys[generationKey] = struct{}{}

	generation, err := client.Get(
		ctx,
		generationKey,
	).Result()

	if err != nil {
		// 代号还没建立时不存在页面键。
		return
	}

	pageKey := namespace + ":generation:" + generation +
		":limit:" + strconv.Itoa(DefaultCourseListLimit) + ":offset:0"

	knownKeys[pageKey] = struct{}{}
}

// TestCourseService_PublishedCacheRedisIntegration 在真实 Redis 上验证跨实例语义。
//
// 两个独立客户端、两个独立缓存适配器与两个独立 CourseService 模拟两个 Go 实例：
// 只使用随机测试命名空间，只删除自己记录过的精确键，不执行 FLUSHDB、不枚举通配键，
// 也不触碰 G7 上下文缓存与 G8 限流键。
func TestCourseService_PublishedCacheRedisIntegration(
	t *testing.T,
) {

	redisURL := os.Getenv("TEST_REDIS_URL")
	if redisURL == "" {
		t.Skip("未设置 TEST_REDIS_URL，跳过真实 Redis 集成测试")
	}

	options, err := redis.ParseURL(
		redisURL,
	)
	if err != nil {
		t.Fatal("解析 TEST_REDIS_URL 失败，请检查是否为有效 Redis URL")
	}

	options.DialTimeout = 2 * time.Second
	options.ReadTimeout = 2 * time.Second
	options.WriteTimeout = 2 * time.Second

	clientA := redis.NewClient(options)
	clientB := redis.NewClient(options)

	t.Cleanup(func() {
		_ = clientA.Close()
		_ = clientB.Close()
	})

	namespace := "starway:g8:test:courses:published:svc:v1:" +
		strconv.FormatInt(time.Now().UnixNano(), 10)

	if namespace == cache.DefaultPublishedCourseListCacheNamespace {
		t.Fatal("集成测试不得使用生产默认命名空间")
	}

	// 只记录本测试确实创建过的键；清理时先校验前缀再按精确键删除。
	knownKeys := make(map[string]struct{})

	t.Cleanup(func() {

		keys := make([]string, 0, len(knownKeys))

		for key := range knownKeys {

			if !strings.HasPrefix(key, namespace+":") {
				t.Errorf("拒绝删除测试命名空间之外的键：%s", key)

				continue
			}

			keys = append(
				keys,
				key,
			)
		}

		if len(keys) == 0 {
			return
		}

		cleanupContext, cleanupCancel := context.WithTimeout(
			context.Background(),
			3*time.Second,
		)
		defer cleanupCancel()

		if err := clientA.Del(
			cleanupContext,
			keys...,
		).Err(); err != nil {

			t.Errorf("清理测试键失败：%v", err)
		}
	})

	ctx, cancel := context.WithTimeout(
		context.Background(),
		30*time.Second,
	)
	defer cancel()

	for name, client := range map[string]*redis.Client{
		"A": clientA,
		"B": clientB,
	} {

		if err := client.Ping(ctx).Err(); err != nil {
			t.Fatalf("客户端 %s 连接 TEST_REDIS_URL 指向的 Redis 失败：%v", name, err)
		}
	}

	cacheA, err := cache.NewRedisPublishedCourseListCache(
		clientA,
		namespace,
	)
	if err != nil {
		t.Fatal(err)
	}

	cacheB, err := cache.NewRedisPublishedCourseListCache(
		clientB,
		namespace,
	)
	if err != nil {
		t.Fatal(err)
	}

	userReader := &integrationCourseUserReader{}

	readPublished := func(
		t *testing.T,
		service *CourseService,
		client *redis.Client,
	) []model.Course {

		t.Helper()

		courses, err := service.ListPublishedCourses(
			ctx,
			integrationCourseStudentID,
			DefaultCourseListLimit,
			0,
		)
		if err != nil {
			t.Fatal(err)
		}

		recordIntegrationCourseKeys(
			ctx,
			t,
			client,
			namespace,
			knownKeys,
		)

		return courses
	}

	t.Run("发布", func(t *testing.T) {

		scenario := newIntegrationCourseScenario(
			ctx,
			t,
			userReader,
			cacheA,
			cacheB,
			model.Course{
				ID:        integrationCoursePublishID,
				TeacherID: integrationCourseTeacherID,
				Title:     "Integration Draft Course",
				Status:    model.CourseStatusDraft,
			},
		)

		// A 首次读取未命中：回源一次并写入空页。
		if courses := readPublished(t, scenario.serviceA, clientA); len(courses) != 0 {
			t.Fatalf("初始已发布列表必须为空：%+v", courses)
		}

		if scenario.repositoryA.ListPublishedCalls() != 1 {
			t.Fatalf(
				"A 首次读取应回源一次：%d",
				scenario.repositoryA.ListPublishedCalls(),
			)
		}

		// B 连续读取两次都命中 A 写入的缓存：B 的回源次数必须保持为零。
		for attempt := 0; attempt < 2; attempt++ {

			if courses := readPublished(t, scenario.serviceB, clientB); len(courses) != 0 {
				t.Fatalf("命中空页时必须返回空列表：%+v", courses)
			}
		}

		if scenario.repositoryB.ListPublishedCalls() != 0 {
			t.Fatalf(
				"变更前 B 必须命中缓存而不回源：%d",
				scenario.repositoryB.ListPublishedCalls(),
			)
		}

		// A 发布草稿：写库一次并切换共享代号。
		if _, err := scenario.serviceA.UpdateCourseStatus(
			ctx,
			integrationCourseTeacherID,
			integrationCoursePublishID,
			model.CourseStatusPublished,
		); err != nil {

			t.Fatal(err)
		}

		if scenario.repositoryA.UpdateStatusCalls() != 1 {
			t.Fatalf(
				"A 发布应写库一次：%d",
				scenario.repositoryA.UpdateStatusCalls(),
			)
		}

		recordIntegrationCourseKeys(
			ctx,
			t,
			clientA,
			namespace,
			knownKeys,
		)

		// B 下次读取必须回源恰好一次，并看到刚发布的课程。
		courses := readPublished(t, scenario.serviceB, clientB)

		if scenario.repositoryB.ListPublishedCalls() != 1 {
			t.Fatalf(
				"失效后 B 应恰好回源一次：%d",
				scenario.repositoryB.ListPublishedCalls(),
			)
		}

		if len(courses) != 1 || courses[0].ID != integrationCoursePublishID {
			t.Fatalf("B 应看到新发布的课程：%+v", courses)
		}
	})

	t.Run("修改已发布课程", func(t *testing.T) {

		scenario := newIntegrationCourseScenario(
			ctx,
			t,
			userReader,
			cacheA,
			cacheB,
			model.Course{
				ID:        integrationCourseDetailsID,
				TeacherID: integrationCourseTeacherID,
				Title:     "Integration Old Title",
				Status:    model.CourseStatusPublished,
			},
		)

		// B 先回源一次，再让第二次读取命中缓存里的旧标题。
		readPublished(t, scenario.serviceB, clientB)

		before := scenario.repositoryB.ListPublishedCalls()

		courses := readPublished(t, scenario.serviceB, clientB)

		if scenario.repositoryB.ListPublishedCalls() != before {
			t.Fatalf(
				"变更前 B 必须命中缓存：%d -> %d",
				before,
				scenario.repositoryB.ListPublishedCalls(),
			)
		}

		if titleOf(courses, integrationCourseDetailsID) != "Integration Old Title" {
			t.Fatalf("B 缓存里应是旧标题：%+v", courses)
		}

		// A 修改已发布课程：写库一次并切换共享代号。
		newTitle := "Integration New Title"

		if _, err := scenario.serviceA.UpdateCourseDetails(
			ctx,
			integrationCourseTeacherID,
			integrationCourseDetailsID,
			UpdateCourseDetailsInput{
				ExpectedUpdatedAt: time.Now(),
				TitleProvided:     true,
				Title:             &newTitle,
			},
		); err != nil {

			t.Fatal(err)
		}

		recordIntegrationCourseKeys(
			ctx,
			t,
			clientA,
			namespace,
			knownKeys,
		)

		courses = readPublished(t, scenario.serviceB, clientB)

		if scenario.repositoryB.ListPublishedCalls() != before+1 {
			t.Fatalf(
				"失效后 B 应恰好回源一次：%d -> %d",
				before,
				scenario.repositoryB.ListPublishedCalls(),
			)
		}

		if titleOf(courses, integrationCourseDetailsID) != newTitle {
			t.Fatalf("B 应看到新标题：%+v", courses)
		}
	})

	t.Run("归档", func(t *testing.T) {

		scenario := newIntegrationCourseScenario(
			ctx,
			t,
			userReader,
			cacheA,
			cacheB,
			model.Course{
				ID:        integrationCourseArchiveID,
				TeacherID: integrationCourseTeacherID,
				Title:     "Integration Archived Candidate",
				Status:    model.CourseStatusPublished,
			},
		)

		readPublished(t, scenario.serviceB, clientB)

		before := scenario.repositoryB.ListPublishedCalls()

		courses := readPublished(t, scenario.serviceB, clientB)

		if scenario.repositoryB.ListPublishedCalls() != before {
			t.Fatalf(
				"变更前 B 必须命中缓存：%d -> %d",
				before,
				scenario.repositoryB.ListPublishedCalls(),
			)
		}

		if containsCourse(courses, integrationCourseArchiveID) == false {
			t.Fatalf("B 缓存里应包含待归档课程：%+v", courses)
		}

		// A 归档已发布课程：写库一次并切换共享代号。
		if _, err := scenario.serviceA.UpdateCourseStatus(
			ctx,
			integrationCourseTeacherID,
			integrationCourseArchiveID,
			model.CourseStatusArchived,
		); err != nil {

			t.Fatal(err)
		}

		recordIntegrationCourseKeys(
			ctx,
			t,
			clientA,
			namespace,
			knownKeys,
		)

		courses = readPublished(t, scenario.serviceB, clientB)

		if scenario.repositoryB.ListPublishedCalls() != before+1 {
			t.Fatalf(
				"失效后 B 应恰好回源一次：%d -> %d",
				before,
				scenario.repositoryB.ListPublishedCalls(),
			)
		}

		// 本场景的课程状态里只有这一门已发布课程：归档后必须读到真正的空列表，
		// 而不是「列表里少了一门课」。
		if len(courses) != 0 {
			t.Fatalf("归档后 B 必须读到空列表：%+v", courses)
		}
	})
}

// titleOf 返回指定课程在当前列表里的标题。
func titleOf(
	courses []model.Course,
	courseID string,
) string {

	for index := range courses {

		if courses[index].ID == courseID {
			return courses[index].Title
		}
	}

	return ""
}

// containsCourse 判断当前列表是否包含指定课程。
func containsCourse(
	courses []model.Course,
	courseID string,
) bool {

	for index := range courses {

		if courses[index].ID == courseID {
			return true
		}
	}

	return false
}
