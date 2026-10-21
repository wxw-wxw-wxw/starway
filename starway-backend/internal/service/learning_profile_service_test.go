package service

import (
	"context" // 为画像业务测试提供上下文。
	"errors"  // 验证画像字段和权限哨兵错误。
	"reflect" // 比较画像更新前后的仓储输入。
	"testing" // 提供 Go 测试能力。

	"github.com/wxw-wxw-wxw/starway/internal/cache"      // 断言画像变更失效正确用户的缓存。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造用户和画像测试模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 验证画像仓储的部分更新输入。
)

const learningProfileServiceUserID = "11111111-1111-1111-1111-111111111111"

type learningProfileServiceFakeUserReader struct {
	user *model.User

	err error

	called bool
}

func (f *learningProfileServiceFakeUserReader) GetByID(
	ctx context.Context,
	userID string,
) (*model.User, error) {
	f.called = true
	if f.err != nil {
		return nil, f.err
	}
	return f.user, nil
}

type learningProfileServiceFakeStore struct {
	profile *model.LearningProfile

	getErr error

	createErr error

	patchErr error

	getCalled bool

	createCalled bool

	patchCalled bool

	receivedUserID string

	receivedExpectedVersion int

	receivedPatch repository.LearningProfilePatch
}

func (f *learningProfileServiceFakeStore) GetByUserID(
	ctx context.Context,
	userID string,
) (*model.LearningProfile, error) {
	f.getCalled = true
	f.receivedUserID = userID
	return f.profile, f.getErr
}

func (f *learningProfileServiceFakeStore) Create(
	ctx context.Context,
	userID string,
) (*model.LearningProfile, error) {
	f.createCalled = true
	f.receivedUserID = userID
	if f.createErr != nil {
		return nil, f.createErr
	}
	return &model.LearningProfile{
		UserID:  userID,
		Version: 1,
	}, nil
}

func (f *learningProfileServiceFakeStore) Patch(
	ctx context.Context,
	userID string,
	expectedVersion int,
	patch repository.LearningProfilePatch,
) (*model.LearningProfile, error) {
	f.patchCalled = true
	f.receivedUserID = userID
	f.receivedExpectedVersion = expectedVersion
	f.receivedPatch = patch
	if f.patchErr != nil {
		return nil, f.patchErr
	}
	return f.profile, nil
}

func newLearningProfileServiceFixture() (
	*LearningProfileService,
	*learningProfileServiceFakeUserReader,
	*learningProfileServiceFakeStore,
) {
	users := &learningProfileServiceFakeUserReader{
		user: &model.User{
			ID:     learningProfileServiceUserID,
			Role:   model.UserRoleStudent,
			Status: model.UserStatusActive,
		},
	}
	store := &learningProfileServiceFakeStore{
		profile: &model.LearningProfile{
			UserID:                 learningProfileServiceUserID,
			DetailLevel:            model.LearningProfileDetailLevelStandard,
			GuidanceMode:           model.LearningProfileGuidanceModeHintFirst,
			PersonalizationEnabled: true,
			Version:                2,
		},
	}
	return NewLearningProfileService(users, store), users, store
}

func TestLearningProfileService_GetProfile_ReturnsStoredProfile(t *testing.T) {
	service, users, store := newLearningProfileServiceFixture()
	cacheSpy := &contextCacheSpy{}
	service = NewLearningProfileService(users, store, cacheSpy)
	profile, err := service.GetProfile(
		context.Background(),
		learningProfileServiceUserID,
	)
	if err != nil || profile != store.profile {
		t.Fatalf("读取画像结果不正确：profile=%+v, err=%v", profile, err)
	}
	if !users.called || !store.getCalled || store.createCalled {
		t.Fatal("读取已存在画像应只查询仓储，不应创建")
	}
	if len(cacheSpy.sets) != 1 {
		t.Fatalf("数据库读取到已保存画像后应写入一份缓存，实际 %d 次", len(cacheSpy.sets))
	}
	set := cacheSpy.sets[0]
	value, ok := set.value.(cache.LearningProfileContextCache)
	if !ok || set.key.Scope.UserID != learningProfileServiceUserID ||
		set.key.DataVersion != int64(profile.Version) || value.Version != profile.Version ||
		set.ttl != cache.DefaultProfileCacheTTL {
		t.Fatalf("画像缓存作用域、版本、TTL 或 DTO 不正确：%+v", set)
	}
}

func TestLearningProfileService_GetProfile_UsesNonPersistentDefaults(t *testing.T) {
	service, _, store := newLearningProfileServiceFixture()
	cacheSpy := &contextCacheSpy{}
	service.contextCache = cacheSpy
	store.getErr = repository.ErrLearningProfileNotFound

	profile, err := service.GetProfile(
		context.Background(),
		learningProfileServiceUserID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if profile.UserID != learningProfileServiceUserID ||
		profile.Version != 0 ||
		profile.DetailLevel != model.LearningProfileDetailLevelStandard ||
		profile.GuidanceMode != model.LearningProfileGuidanceModeHintFirst ||
		!profile.PersonalizationEnabled {
		t.Fatal("画像缺失时返回的安全默认值不正确")
	}
	if store.createCalled {
		t.Fatal("读取缺失画像不应创建持久化记录")
	}
	if len(cacheSpy.sets) != 0 {
		t.Fatal("未持久化的版本 0 默认画像不应写入缓存")
	}
}

func TestLearningProfileService_Patch_NormalizesAndDelegates(t *testing.T) {
	service, users, store := newLearningProfileServiceFixture()
	stage := "  university  "
	goal := "  学好力学  "
	detailLevel := model.LearningProfileDetailLevelDetailed
	direct := true
	patch := LearningProfilePatch{
		EducationStage: &OptionalLearningProfileText{Value: &stage},
		GradeLevel:     &OptionalLearningProfileText{},
		LearningGoal:   &OptionalLearningProfileText{Value: &goal},
		DetailLevel:    &detailLevel,
		PreferExamples: &direct,
	}

	profile, err := service.PatchProfile(
		context.Background(),
		learningProfileServiceUserID,
		4,
		patch,
	)
	if err != nil || profile != store.profile {
		t.Fatalf("更新画像结果不正确：profile=%+v, err=%v", profile, err)
	}
	if !users.called || !store.patchCalled || store.createCalled {
		t.Fatal("更新已有画像应校验用户后调用部分更新")
	}
	if store.receivedExpectedVersion != 4 || store.receivedUserID != learningProfileServiceUserID {
		t.Fatal("画像更新没有传递认证用户和预期版本")
	}
	wantStage := "university"
	wantGoal := "学好力学"
	want := repository.LearningProfilePatch{
		EducationStage: &repository.OptionalLearningProfileString{
			Value: &wantStage,
		},
		GradeLevel: &repository.OptionalLearningProfileString{},
		LearningGoal: &repository.OptionalLearningProfileString{
			Value: &wantGoal,
		},
		DetailLevel:    &detailLevel,
		PreferExamples: &direct,
	}
	if !reflect.DeepEqual(store.receivedPatch, want) {
		t.Fatalf("画像文本清理或显式清空没有正确传递：%+v", store.receivedPatch)
	}
}

func TestLearningProfileService_Patch_CreatesOnlyOnExplicitFirstUpdate(t *testing.T) {
	service, _, store := newLearningProfileServiceFixture()
	personalizationEnabled := false
	profile, err := service.PatchProfile(
		context.Background(),
		learningProfileServiceUserID,
		0,
		LearningProfilePatch{
			PersonalizationEnabled: &personalizationEnabled,
		},
	)
	if err != nil || profile != store.profile {
		t.Fatalf("首次显式更新画像失败：profile=%+v, err=%v", profile, err)
	}
	if !store.createCalled || !store.patchCalled || store.receivedExpectedVersion != 1 {
		t.Fatal("版本 0 的首次画像更新应先创建默认记录，再按创建版本更新")
	}
	if store.receivedPatch.PersonalizationEnabled == nil || *store.receivedPatch.PersonalizationEnabled {
		t.Fatal("首次画像更新没有保留用户主动关闭个性化的选择")
	}

	service, _, store = newLearningProfileServiceFixture()
	store.createErr = repository.ErrLearningProfileAlreadyExists
	profile, err = service.PatchProfile(
		context.Background(),
		learningProfileServiceUserID,
		0,
		LearningProfilePatch{
			PersonalizationEnabled: &personalizationEnabled,
		},
	)
	if !errors.Is(err, repository.ErrLearningProfileVersionConflict) || profile != nil {
		t.Fatal("并发首次画像更新应返回版本冲突")
	}
}

func TestLearningProfileService_Patch_InvalidatesAfterSuccessfulWrites(t *testing.T) {
	_, users, store := newLearningProfileServiceFixture()
	cacheSpy := &contextCacheSpy{err: errors.New("Redis unavailable")}
	service := NewLearningProfileService(users, store, cacheSpy)
	personalizationEnabled := false
	store.patchErr = errors.New("profile patch failed")

	_, err := service.PatchProfile(
		context.Background(),
		learningProfileServiceUserID,
		0,
		LearningProfilePatch{PersonalizationEnabled: &personalizationEnabled},
	)
	if err == nil || !store.createCalled || !store.patchCalled {
		t.Fatal("首次画像写入后，Patch 失败仍应返回数据库错误")
	}
	if len(cacheSpy.scopes) != 1 ||
		cacheSpy.scopes[0].Kind != cache.ContextCacheKindProfile ||
		cacheSpy.scopes[0].UserID != learningProfileServiceUserID {
		t.Fatalf("默认画像创建成功后应立即失效用户缓存：%+v", cacheSpy.scopes)
	}
}

func TestLearningProfileService_Patch_WritesUpdatedProfileCache(t *testing.T) {
	service, users, store := newLearningProfileServiceFixture()
	cacheSpy := &contextCacheSpy{}
	service = NewLearningProfileService(users, store, cacheSpy)
	personalizationEnabled := false
	profile, err := service.PatchProfile(
		context.Background(),
		learningProfileServiceUserID,
		1,
		LearningProfilePatch{PersonalizationEnabled: &personalizationEnabled},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(cacheSpy.scopes) != 1 || len(cacheSpy.sets) != 1 {
		t.Fatalf("数据库画像更新后应先失效再写入新版本缓存：invalidations=%d sets=%d", len(cacheSpy.scopes), len(cacheSpy.sets))
	}
	set := cacheSpy.sets[0]
	value, ok := set.value.(cache.LearningProfileContextCache)
	if !ok || set.key.DataVersion != int64(profile.Version) || value.Version != profile.Version ||
		value.PersonalizationEnabled != profile.PersonalizationEnabled {
		t.Fatalf("画像更新缓存没有使用数据库返回的新版本和新字段：%+v", set)
	}
}

func TestLearningProfileService_Patch_RejectsInvalidFieldsBeforeRepository(t *testing.T) {
	invalidDetailLevel := "unlimited"
	textWithNullByte := "学习目标\x00内容"
	longStage := ""
	for range 51 {
		longStage += "中"
	}
	tests := []struct {
		name  string
		patch LearningProfilePatch
	}{
		{
			name: "无效详细度",
			patch: LearningProfilePatch{
				DetailLevel: &invalidDetailLevel,
			},
		},
		{
			name: "超长学段",
			patch: LearningProfilePatch{
				EducationStage: &OptionalLearningProfileText{
					Value: &longStage,
				},
			},
		},
		{
			name: "文本包含空字符",
			patch: LearningProfilePatch{
				LearningGoal: &OptionalLearningProfileText{
					Value: &textWithNullByte,
				},
			},
		},
		{
			name:  "空更新",
			patch: LearningProfilePatch{},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, users, store := newLearningProfileServiceFixture()
			_, err := service.PatchProfile(
				context.Background(),
				learningProfileServiceUserID,
				1,
				test.patch,
			)
			want := ErrInvalidLearningProfileField
			if test.name == "空更新" {
				want = repository.ErrLearningProfileEmptyPatch
			}
			if !errors.Is(err, want) {
				t.Fatalf("预期错误 %v，实际为 %v", want, err)
			}
			if users.called || store.patchCalled || store.createCalled {
				t.Fatal("无效画像更新不应读取用户或调用仓储")
			}
		})
	}
}

func TestLearningProfileService_Patch_RejectsInvalidVersion(t *testing.T) {
	service, users, store := newLearningProfileServiceFixture()
	value := false
	_, err := service.PatchProfile(
		context.Background(),
		learningProfileServiceUserID,
		-1,
		LearningProfilePatch{
			PersonalizationEnabled: &value,
		},
	)
	if !errors.Is(err, ErrInvalidLearningProfileVersion) {
		t.Fatal("画像版本为负数时应返回无效版本错误")
	}
	if users.called || store.patchCalled || store.createCalled {
		t.Fatal("画像版本无效时不应访问用户或画像仓储")
	}
}

func TestLearningProfileService_RejectsInactiveUser(t *testing.T) {
	users := &learningProfileServiceFakeUserReader{
		user: &model.User{
			ID:     learningProfileServiceUserID,
			Role:   model.UserRoleStudent,
			Status: model.UserStatusDisabled,
		},
	}
	store := &learningProfileServiceFakeStore{}
	service := NewLearningProfileService(users, store)
	_, err := service.GetProfile(
		context.Background(),
		learningProfileServiceUserID,
	)
	if !errors.Is(err, ErrUserDisabled) || store.getCalled {
		t.Fatal("禁用用户不应读取学习画像")
	}
}

func TestLearningProfileService_AllowsTeacher(t *testing.T) {
	users := &learningProfileServiceFakeUserReader{
		user: &model.User{
			ID:     learningProfileServiceUserID,
			Role:   model.UserRoleTeacher,
			Status: model.UserStatusActive,
		},
	}
	store := &learningProfileServiceFakeStore{
		profile: &model.LearningProfile{
			UserID: learningProfileServiceUserID,
		},
	}
	service := NewLearningProfileService(users, store)
	_, err := service.GetProfile(
		context.Background(),
		learningProfileServiceUserID,
	)
	if err != nil || !store.getCalled {
		t.Fatal("活跃教师用户应允许查询学习画像")
	}
}
