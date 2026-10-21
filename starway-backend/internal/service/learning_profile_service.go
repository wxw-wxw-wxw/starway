package service

import (
	"context"      // 传递学习画像业务请求的取消信号和超时。
	"errors"       // 定义画像字段和版本错误。
	"math"         // 限制画像版本在 PostgreSQL INTEGER 的有效范围内。
	"strings"      // 清理用户主动填写的画像文本。
	"unicode/utf8" // 按 Unicode 字符数校验中英文长度。

	"github.com/wxw-wxw-wxw/starway/internal/cache"      // 画像写入成功后失效用户画像缓存。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 使用用户和学习画像模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 调用画像仓储并复用稳定错误。
)

var (
	// ErrInvalidLearningProfileField 表示画像字段内容或枚举值无效。
	ErrInvalidLearningProfileField = errors.New("invalid learning profile field")

	// ErrInvalidLearningProfileVersion 表示画像预期版本无效。
	ErrInvalidLearningProfileVersion = errors.New("invalid learning profile version")
)

// OptionalLearningProfileText 区分不修改文本与明确清空文本。
type OptionalLearningProfileText struct {
	Value *string
}

// LearningProfilePatch 表示仅更新用户明确提供的画像字段。
type LearningProfilePatch struct {
	EducationStage *OptionalLearningProfileText

	GradeLevel *OptionalLearningProfileText

	PrimarySubject *OptionalLearningProfileText

	LearningGoal *OptionalLearningProfileText

	DetailLevel *string

	GuidanceMode *string

	PreferExamples *bool

	PreferFormulas *bool

	PreferVisuals *bool

	ProactiveCorrection *bool

	ReviewReminders *bool

	PersonalizationEnabled *bool
}

// LearningProfileUserReader 定义画像业务需要的用户查询能力。
type LearningProfileUserReader interface {
	GetByID(
		ctx context.Context,
		userID string,
	) (*model.User, error)
}

// LearningProfileStore 定义画像业务层需要的数据访问能力。
type LearningProfileStore interface {
	GetByUserID(
		ctx context.Context,
		userID string,
	) (*model.LearningProfile, error)

	Create(
		ctx context.Context,
		userID string,
	) (*model.LearningProfile, error)

	Patch(
		ctx context.Context,
		userID string,
		expectedVersion int,
		patch repository.LearningProfilePatch,
	) (*model.LearningProfile, error)
}

// LearningProfileService 负责用户画像权限、默认值和更新校验。
type LearningProfileService struct {
	userReader LearningProfileUserReader

	store LearningProfileStore

	contextCache cache.ContextCache
}

// NewLearningProfileService 创建学习画像业务服务。
func NewLearningProfileService(
	userReader LearningProfileUserReader,
	store LearningProfileStore,
	contextCaches ...cache.ContextCache,
) *LearningProfileService {
	profileService := &LearningProfileService{
		userReader: userReader,
		store:      store,
	}
	if len(contextCaches) > 0 {
		profileService.contextCache = contextCaches[0]
	}
	return profileService
}

// GetProfile 查询画像；记录不存在时返回安全默认值但不写入数据库。
func (s *LearningProfileService) GetProfile(
	ctx context.Context,
	userID string,
) (*model.LearningProfile, error) {
	user, err := s.getActiveLearningProfileUser(
		ctx,
		userID,
	)
	if err != nil {
		return nil, err
	}

	profile, err := s.store.GetByUserID(
		ctx,
		user.ID,
	)
	if errors.Is(err, repository.ErrLearningProfileNotFound) {
		return defaultLearningProfile(user.ID), nil
	}
	if err == nil && profile != nil {
		cache.SetBestEffort(
			ctx,
			s.contextCache,
			cache.ContextCacheKey{
				Scope: cache.ContextCacheScope{
					Kind:   cache.ContextCacheKindProfile,
					UserID: user.ID,
				},
				DataVersion: int64(profile.Version),
			},
			learningProfileCacheValue(profile),
		)
	}
	return profile, err
}

// PatchProfile 更新用户明确提供的画像字段并检查预期版本。
func (s *LearningProfileService) PatchProfile(
	ctx context.Context,
	userID string,
	expectedVersion int,
	patch LearningProfilePatch,
) (*model.LearningProfile, error) {
	if expectedVersion < 0 || expectedVersion >= math.MaxInt32 {
		return nil, ErrInvalidLearningProfileVersion
	}

	normalized, err := normalizeLearningProfilePatch(patch)
	if err != nil {
		return nil, err
	}
	if isLearningProfilePatchEmpty(normalized) {
		return nil, repository.ErrLearningProfileEmptyPatch
	}

	user, err := s.getActiveLearningProfileUser(
		ctx,
		userID,
	)
	if err != nil {
		return nil, err
	}

	if expectedVersion == 0 {
		profile, err := s.store.Create(
			ctx,
			user.ID,
		)
		if errors.Is(err, repository.ErrLearningProfileAlreadyExists) {
			return nil, repository.ErrLearningProfileVersionConflict
		}
		if err != nil {
			return nil, err
		}
		cache.InvalidateScopeBestEffort(
			ctx,
			s.contextCache,
			cache.ContextCacheScope{
				Kind:   cache.ContextCacheKindProfile,
				UserID: user.ID,
			},
		)
		expectedVersion = profile.Version
	}

	profile, err := s.store.Patch(
		ctx,
		user.ID,
		expectedVersion,
		normalized,
	)
	if err != nil {
		return nil, err
	}
	cache.InvalidateScopeBestEffort(
		ctx,
		s.contextCache,
		cache.ContextCacheScope{
			Kind:   cache.ContextCacheKindProfile,
			UserID: user.ID,
		},
	)
	cache.SetBestEffort(
		ctx,
		s.contextCache,
		cache.ContextCacheKey{
			Scope: cache.ContextCacheScope{
				Kind:   cache.ContextCacheKindProfile,
				UserID: user.ID,
			},
			DataVersion: int64(profile.Version),
		},
		learningProfileCacheValue(profile),
	)
	return profile, nil
}

func learningProfileCacheValue(
	profile *model.LearningProfile,
) cache.LearningProfileContextCache {
	return cache.LearningProfileContextCache{
		UserID:                 profile.UserID,
		EducationStage:         profile.EducationStage,
		GradeLevel:             profile.GradeLevel,
		PrimarySubject:         profile.PrimarySubject,
		LearningGoal:           profile.LearningGoal,
		DetailLevel:            profile.DetailLevel,
		GuidanceMode:           profile.GuidanceMode,
		PreferExamples:         profile.PreferExamples,
		PreferFormulas:         profile.PreferFormulas,
		PreferVisuals:          profile.PreferVisuals,
		ProactiveCorrection:    profile.ProactiveCorrection,
		ReviewReminders:        profile.ReviewReminders,
		PersonalizationEnabled: profile.PersonalizationEnabled,
		Version:                profile.Version,
	}
}

func (s *LearningProfileService) getActiveLearningProfileUser(
	ctx context.Context,
	userID string,
) (*model.User, error) {
	if s == nil || s.userReader == nil || s.store == nil {
		return nil, ErrAIConversationForbidden
	}

	user, err := s.userReader.GetByID(
		ctx,
		userID,
	)
	if err != nil {
		return nil, err
	}
	if user == nil {
		return nil, repository.ErrUserNotFound
	}
	if user.Status != model.UserStatusActive {
		return nil, ErrUserDisabled
	}
	if user.Role != model.UserRoleStudent &&
		user.Role != model.UserRoleTeacher {
		return nil, ErrAIConversationForbidden
	}

	return user, nil
}

func defaultLearningProfile(
	userID string,
) *model.LearningProfile {
	return &model.LearningProfile{
		UserID:                 userID,
		DetailLevel:            model.LearningProfileDetailLevelStandard,
		GuidanceMode:           model.LearningProfileGuidanceModeHintFirst,
		PersonalizationEnabled: true,
	}
}

func normalizeLearningProfilePatch(
	patch LearningProfilePatch,
) (repository.LearningProfilePatch, error) {
	educationStage, err := normalizeLearningProfileText(
		patch.EducationStage,
		50,
	)
	if err != nil {
		return repository.LearningProfilePatch{}, err
	}
	gradeLevel, err := normalizeLearningProfileText(
		patch.GradeLevel,
		50,
	)
	if err != nil {
		return repository.LearningProfilePatch{}, err
	}
	primarySubject, err := normalizeLearningProfileText(
		patch.PrimarySubject,
		100,
	)
	if err != nil {
		return repository.LearningProfilePatch{}, err
	}
	learningGoal, err := normalizeLearningProfileText(
		patch.LearningGoal,
		1000,
	)
	if err != nil {
		return repository.LearningProfilePatch{}, err
	}

	if patch.DetailLevel != nil &&
		*patch.DetailLevel != model.LearningProfileDetailLevelConcise &&
		*patch.DetailLevel != model.LearningProfileDetailLevelStandard &&
		*patch.DetailLevel != model.LearningProfileDetailLevelDetailed {
		return repository.LearningProfilePatch{}, ErrInvalidLearningProfileField
	}
	if patch.GuidanceMode != nil &&
		*patch.GuidanceMode != model.LearningProfileGuidanceModeHintFirst &&
		*patch.GuidanceMode != model.LearningProfileGuidanceModeDirect {
		return repository.LearningProfilePatch{}, ErrInvalidLearningProfileField
	}

	return repository.LearningProfilePatch{
		EducationStage:         educationStage,
		GradeLevel:             gradeLevel,
		PrimarySubject:         primarySubject,
		LearningGoal:           learningGoal,
		DetailLevel:            patch.DetailLevel,
		GuidanceMode:           patch.GuidanceMode,
		PreferExamples:         patch.PreferExamples,
		PreferFormulas:         patch.PreferFormulas,
		PreferVisuals:          patch.PreferVisuals,
		ProactiveCorrection:    patch.ProactiveCorrection,
		ReviewReminders:        patch.ReviewReminders,
		PersonalizationEnabled: patch.PersonalizationEnabled,
	}, nil
}

func normalizeLearningProfileText(
	patch *OptionalLearningProfileText,
	maxLength int,
) (*repository.OptionalLearningProfileString, error) {
	if patch == nil {
		return nil, nil
	}
	if patch.Value == nil {
		return &repository.OptionalLearningProfileString{}, nil
	}
	if !utf8.ValidString(*patch.Value) ||
		strings.IndexByte(*patch.Value, 0) >= 0 {
		return nil, ErrInvalidLearningProfileField
	}

	value := strings.TrimSpace(*patch.Value)
	if value == "" {
		return &repository.OptionalLearningProfileString{}, nil
	}
	if utf8.RuneCountInString(value) > maxLength {
		return nil, ErrInvalidLearningProfileField
	}

	return &repository.OptionalLearningProfileString{
		Value: &value,
	}, nil
}

func isLearningProfilePatchEmpty(
	patch repository.LearningProfilePatch,
) bool {
	return patch.EducationStage == nil &&
		patch.GradeLevel == nil &&
		patch.PrimarySubject == nil &&
		patch.LearningGoal == nil &&
		patch.DetailLevel == nil &&
		patch.GuidanceMode == nil &&
		patch.PreferExamples == nil &&
		patch.PreferFormulas == nil &&
		patch.PreferVisuals == nil &&
		patch.ProactiveCorrection == nil &&
		patch.ReviewReminders == nil &&
		patch.PersonalizationEnabled == nil
}
