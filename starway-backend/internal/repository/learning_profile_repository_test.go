package repository

import (
	"context" // 为用户学习画像仓储测试提供数据库操作上下文。
	"errors"  // 判断仓储返回的稳定错误。
	"reflect" // 比较并发更新前后的画像状态。
	"testing" // 提供 Go 测试能力。
	"time"    // 限制并发测试的最长运行时间。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 使用画像字段的标准枚举值。
)

func TestLearningProfileRepository_GetByUserID_NotFound(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	repository := NewLearningProfileRepository(pool)

	profile, err := repository.GetByUserID(
		context.Background(),
		fixture.userID,
	)
	if !errors.Is(err, ErrLearningProfileNotFound) || profile != nil {
		t.Fatal("未创建画像时应返回稳定的不存在错误")
	}

	var profileCount int
	err = pool.QueryRow(
		context.Background(),
		"SELECT count(*) FROM user_learning_profiles WHERE user_id = $1::uuid",
		fixture.userID,
	).Scan(&profileCount)
	if err != nil {
		t.Fatal(err)
	}
	if profileCount != 0 {
		t.Fatal("读取不存在的画像不应隐式创建数据库记录")
	}
}

func TestLearningProfileRepository_Create_DefaultsAndConflicts(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	repository := NewLearningProfileRepository(pool)

	profile, err := repository.Create(
		context.Background(),
		fixture.userID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if profile.UserID != fixture.userID || profile.Version != 1 {
		t.Fatal("新画像的用户或初始版本不正确")
	}
	if profile.DetailLevel != model.LearningProfileDetailLevelStandard ||
		profile.GuidanceMode != model.LearningProfileGuidanceModeHintFirst {
		t.Fatal("新画像的回答详细度或引导模式默认值不正确")
	}
	if profile.EducationStage != nil ||
		profile.GradeLevel != nil ||
		profile.PrimarySubject != nil ||
		profile.LearningGoal != nil {
		t.Fatal("新画像的可选文本字段应为空")
	}
	if profile.PreferExamples ||
		profile.PreferFormulas ||
		profile.PreferVisuals ||
		profile.ProactiveCorrection ||
		profile.ReviewReminders ||
		!profile.PersonalizationEnabled {
		t.Fatal("新画像的布尔默认值不正确")
	}
	if profile.CreatedAt.IsZero() || profile.UpdatedAt.IsZero() {
		t.Fatal("新画像创建时间或更新时间没有生成")
	}

	duplicate, err := repository.Create(
		context.Background(),
		fixture.userID,
	)
	if !errors.Is(err, ErrLearningProfileAlreadyExists) || duplicate != nil {
		t.Fatal("重复创建画像应返回已存在错误")
	}

	missing, err := repository.Create(
		context.Background(),
		missingAISchemaUUID,
	)
	if !errors.Is(err, ErrUserNotFound) || missing != nil {
		t.Fatal("为不存在的用户创建画像应返回用户不存在错误")
	}
}

func TestLearningProfileRepository_Patch_PreservesAndClearsFields(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	repository := NewLearningProfileRepository(pool)
	created, err := repository.Create(
		context.Background(),
		fixture.userID,
	)
	if err != nil {
		t.Fatal(err)
	}

	educationStage := "university"
	gradeLevel := "year_2"
	primarySubject := "physics"
	learningGoal := "理解力学基础"
	detailLevel := model.LearningProfileDetailLevelConcise
	guidanceMode := model.LearningProfileGuidanceModeDirect
	preferExamples := true
	preferFormulas := true
	preferVisuals := true
	proactiveCorrection := true
	reviewReminders := true
	personalizationEnabled := true
	firstPatch, err := repository.Patch(
		context.Background(),
		fixture.userID,
		created.Version,
		LearningProfilePatch{
			EducationStage: &OptionalLearningProfileString{
				Value: &educationStage,
			},
			GradeLevel: &OptionalLearningProfileString{
				Value: &gradeLevel,
			},
			PrimarySubject: &OptionalLearningProfileString{
				Value: &primarySubject,
			},
			LearningGoal: &OptionalLearningProfileString{
				Value: &learningGoal,
			},
			DetailLevel:            &detailLevel,
			GuidanceMode:           &guidanceMode,
			PreferExamples:         &preferExamples,
			PreferFormulas:         &preferFormulas,
			PreferVisuals:          &preferVisuals,
			ProactiveCorrection:    &proactiveCorrection,
			ReviewReminders:        &reviewReminders,
			PersonalizationEnabled: &personalizationEnabled,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if firstPatch.Version != created.Version+1 {
		t.Fatal("画像更新后版本没有递增")
	}
	if firstPatch.EducationStage == nil ||
		*firstPatch.EducationStage != educationStage ||
		firstPatch.GradeLevel == nil ||
		*firstPatch.GradeLevel != gradeLevel ||
		firstPatch.PrimarySubject == nil ||
		*firstPatch.PrimarySubject != primarySubject ||
		firstPatch.LearningGoal == nil ||
		*firstPatch.LearningGoal != learningGoal ||
		firstPatch.DetailLevel != detailLevel ||
		firstPatch.GuidanceMode != guidanceMode ||
		!firstPatch.PreferExamples ||
		!firstPatch.PreferFormulas ||
		!firstPatch.PreferVisuals ||
		!firstPatch.ProactiveCorrection ||
		!firstPatch.ReviewReminders ||
		!firstPatch.PersonalizationEnabled {
		t.Fatal("画像显式提供的字段没有正确保存")
	}
	if firstPatch.UpdatedAt.Before(created.UpdatedAt) ||
		firstPatch.UpdatedAt.Equal(created.UpdatedAt) {
		t.Fatal("画像更新后更新时间应递增")
	}

	detailLevel = model.LearningProfileDetailLevelDetailed
	guidanceMode = model.LearningProfileGuidanceModeHintFirst
	preferExamples = false
	preferFormulas = false
	preferVisuals = false
	proactiveCorrection = false
	reviewReminders = false
	personalizationEnabled = false
	secondPatch, err := repository.Patch(
		context.Background(),
		fixture.userID,
		firstPatch.Version,
		LearningProfilePatch{
			EducationStage:         &OptionalLearningProfileString{},
			DetailLevel:            &detailLevel,
			GuidanceMode:           &guidanceMode,
			PreferExamples:         &preferExamples,
			PreferFormulas:         &preferFormulas,
			PreferVisuals:          &preferVisuals,
			ProactiveCorrection:    &proactiveCorrection,
			ReviewReminders:        &reviewReminders,
			PersonalizationEnabled: &personalizationEnabled,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if secondPatch.EducationStage != nil {
		t.Fatal("显式清空教育阶段后字段应为空")
	}
	if secondPatch.GradeLevel == nil ||
		*secondPatch.GradeLevel != gradeLevel ||
		secondPatch.PrimarySubject == nil ||
		*secondPatch.PrimarySubject != primarySubject ||
		secondPatch.LearningGoal == nil ||
		*secondPatch.LearningGoal != learningGoal {
		t.Fatal("未提供的可选文本字段不应被清空")
	}
	if secondPatch.DetailLevel != detailLevel ||
		secondPatch.GuidanceMode != guidanceMode ||
		secondPatch.PreferExamples ||
		secondPatch.PreferFormulas ||
		secondPatch.PreferVisuals ||
		secondPatch.ProactiveCorrection ||
		secondPatch.ReviewReminders ||
		secondPatch.PersonalizationEnabled {
		t.Fatal("显式提供的枚举和 false 布尔值没有生效")
	}
}

func TestLearningProfileRepository_Patch_RejectsEmptyAndStaleVersion(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	repository := NewLearningProfileRepository(pool)
	created, err := repository.Create(
		context.Background(),
		fixture.userID,
	)
	if err != nil {
		t.Fatal(err)
	}

	profile, err := repository.Patch(
		context.Background(),
		fixture.userID,
		created.Version,
		LearningProfilePatch{},
	)
	if !errors.Is(err, ErrLearningProfileEmptyPatch) || profile != nil {
		t.Fatal("空画像更新应返回空更新错误")
	}

	detailLevel := model.LearningProfileDetailLevelDetailed
	profile, err = repository.Patch(
		context.Background(),
		fixture.userID,
		created.Version+1,
		LearningProfilePatch{
			DetailLevel: &detailLevel,
		},
	)
	if !errors.Is(err, ErrLearningProfileVersionConflict) || profile != nil {
		t.Fatal("过期版本更新应返回版本冲突")
	}

	stored, err := repository.GetByUserID(
		context.Background(),
		fixture.userID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stored, created) {
		t.Fatal("空更新或过期版本不应修改画像")
	}
}

func TestLearningProfileRepository_Patch_NotFound(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	repository := NewLearningProfileRepository(pool)
	detailLevel := model.LearningProfileDetailLevelDetailed

	profile, err := repository.Patch(
		context.Background(),
		fixture.userID,
		1,
		LearningProfilePatch{
			DetailLevel: &detailLevel,
		},
	)
	if !errors.Is(err, ErrLearningProfileNotFound) || profile != nil {
		t.Fatal("更新不存在的画像应返回画像不存在错误")
	}
}

func TestLearningProfileRepository_Patch_Concurrent(t *testing.T) {
	pool := setupTestDB(t)
	fixture := createAIConversationSchemaFixture(t, pool)
	repository := NewLearningProfileRepository(pool)
	created, err := repository.Create(
		context.Background(),
		fixture.userID,
	)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(
		context.Background(),
		10*time.Second,
	)
	defer cancel()

	type patchResult struct {
		detailLevel string
		profile     *model.LearningProfile
		err         error
	}

	start := make(chan struct{})
	results := make(chan patchResult, 2)
	for _, value := range []string{
		model.LearningProfileDetailLevelConcise,
		model.LearningProfileDetailLevelDetailed,
	} {
		go func(value string) {
			<-start

			profile, err := repository.Patch(
				ctx,
				fixture.userID,
				created.Version,
				LearningProfilePatch{
					DetailLevel: &value,
				},
			)
			results <- patchResult{
				detailLevel: value,
				profile:     profile,
				err:         err,
			}
		}(value)
	}

	close(start)
	received := []patchResult{
		<-results,
		<-results,
	}

	successCount := 0
	conflictCount := 0
	var winningDetailLevel string
	for _, result := range received {
		switch {
		case result.err == nil:
			successCount++
			if result.profile == nil || result.profile.Version != created.Version+1 {
				t.Fatal("画像更新成功时返回的版本不正确")
			}
			winningDetailLevel = result.detailLevel
		case errors.Is(result.err, ErrLearningProfileVersionConflict):
			conflictCount++
			if result.profile != nil {
				t.Fatal("版本冲突时不应返回画像")
			}
		default:
			t.Fatalf("出现非预期的并发画像更新错误：%v", result.err)
		}
	}

	if successCount != 1 || conflictCount != 1 {
		t.Fatalf(
			"预期一个更新成功、一个版本冲突，实际成功 %d 个、冲突 %d 个",
			successCount,
			conflictCount,
		)
	}

	stored, err := repository.GetByUserID(
		context.Background(),
		fixture.userID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Version != created.Version+1 || stored.DetailLevel != winningDetailLevel {
		t.Fatal("并发画像更新后数据库状态与唯一成功请求不一致")
	}
}
