package repository

import (
	"context" // 传递用户画像数据库操作的取消信号和超时。
	"errors"  // 定义并识别画像仓储错误。

	"github.com/jackc/pgx/v5"         // 识别 PostgreSQL 无记录结果。
	"github.com/jackc/pgx/v5/pgconn"  // 按 SQLSTATE 和约束名映射稳定错误。
	"github.com/jackc/pgx/v5/pgxpool" // 复用项目的 PostgreSQL 连接池。

	"github.com/wxw-wxw-wxw/starway/internal/model" // 返回用户学习画像模型。
)

var (
	// ErrLearningProfileNotFound 表示用户尚未创建学习画像。
	ErrLearningProfileNotFound = errors.New(
		"learning profile not found",
	)

	// ErrLearningProfileAlreadyExists 表示用户学习画像已经创建。
	ErrLearningProfileAlreadyExists = errors.New(
		"learning profile already exists",
	)

	// ErrLearningProfileVersionConflict 表示画像版本已经变化。
	ErrLearningProfileVersionConflict = errors.New(
		"learning profile version conflict",
	)

	// ErrLearningProfileEmptyPatch 表示画像更新没有提供任何字段。
	ErrLearningProfileEmptyPatch = errors.New(
		"learning profile patch is empty",
	)
)

// OptionalLearningProfileString 区分保留字段与清空可选文本字段。
type OptionalLearningProfileString struct {
	Value *string
}

// LearningProfilePatch 表示只修改显式提供字段的用户画像变更。
type LearningProfilePatch struct {
	EducationStage *OptionalLearningProfileString

	GradeLevel *OptionalLearningProfileString

	PrimarySubject *OptionalLearningProfileString

	LearningGoal *OptionalLearningProfileString

	DetailLevel *string

	GuidanceMode *string

	PreferExamples *bool

	PreferFormulas *bool

	PreferVisuals *bool

	ProactiveCorrection *bool

	ReviewReminders *bool

	PersonalizationEnabled *bool
}

// LearningProfileRepository 负责 user_learning_profiles 表的数据访问。
type LearningProfileRepository struct {
	db *pgxpool.Pool
}

// NewLearningProfileRepository 创建用户学习画像数据访问对象。
func NewLearningProfileRepository(
	db *pgxpool.Pool,
) *LearningProfileRepository {
	return &LearningProfileRepository{
		db: db,
	}
}

// GetByUserID 查询指定用户的画像，不存在时不会自动创建记录。
func (r *LearningProfileRepository) GetByUserID(
	ctx context.Context,
	userID string,
) (*model.LearningProfile, error) {
	const query = `
		SELECT
			user_id::text,
			education_stage,
			grade_level,
			primary_subject,
			learning_goal,
			detail_level,
			guidance_mode,
			prefer_examples,
			prefer_formulas,
			prefer_visuals,
			proactive_correction,
			review_reminders,
			personalization_enabled,
			version,
			created_at,
			updated_at
		FROM user_learning_profiles
		WHERE user_id = $1::uuid
	`

	profile, err := scanLearningProfile(
		r.db.QueryRow(
			ctx,
			query,
			userID,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrLearningProfileNotFound
	}
	return profile, err
}

// Create 为用户创建默认画像；读取画像时不会隐式调用本方法。
func (r *LearningProfileRepository) Create(
	ctx context.Context,
	userID string,
) (*model.LearningProfile, error) {
	const query = `
		INSERT INTO user_learning_profiles (
			user_id
		)
		VALUES ($1::uuid)
		RETURNING
			user_id::text,
			education_stage,
			grade_level,
			primary_subject,
			learning_goal,
			detail_level,
			guidance_mode,
			prefer_examples,
			prefer_formulas,
			prefer_visuals,
			proactive_correction,
			review_reminders,
			personalization_enabled,
			version,
			created_at,
			updated_at
	`

	profile, err := scanLearningProfile(
		r.db.QueryRow(
			ctx,
			query,
			userID,
		),
	)
	if err != nil {
		return nil, mapLearningProfileCreateError(err)
	}
	return profile, nil
}

// Patch 按期望版本部分更新画像，并在一条 SQL 中递增版本。
func (r *LearningProfileRepository) Patch(
	ctx context.Context,
	userID string,
	expectedVersion int,
	patch LearningProfilePatch,
) (*model.LearningProfile, error) {
	if patch.isEmpty() {
		return nil, ErrLearningProfileEmptyPatch
	}
	if expectedVersion < 1 {
		return nil, ErrLearningProfileVersionConflict
	}

	educationStageSet, educationStage := learningProfileStringPatchValue(
		patch.EducationStage,
	)
	gradeLevelSet, gradeLevel := learningProfileStringPatchValue(
		patch.GradeLevel,
	)
	primarySubjectSet, primarySubject := learningProfileStringPatchValue(
		patch.PrimarySubject,
	)
	learningGoalSet, learningGoal := learningProfileStringPatchValue(
		patch.LearningGoal,
	)

	const query = `
		UPDATE user_learning_profiles
		SET
			education_stage = CASE
				WHEN $3::boolean THEN $4::varchar(50)
				ELSE education_stage
			END,
			grade_level = CASE
				WHEN $5::boolean THEN $6::varchar(50)
				ELSE grade_level
			END,
			primary_subject = CASE
				WHEN $7::boolean THEN $8::varchar(100)
				ELSE primary_subject
			END,
			learning_goal = CASE
				WHEN $9::boolean THEN $10::text
				ELSE learning_goal
			END,
			detail_level = CASE
				WHEN $11::boolean THEN $12::text
				ELSE detail_level
			END,
			guidance_mode = CASE
				WHEN $13::boolean THEN $14::text
				ELSE guidance_mode
			END,
			prefer_examples = CASE
				WHEN $15::boolean THEN $16::boolean
				ELSE prefer_examples
			END,
			prefer_formulas = CASE
				WHEN $17::boolean THEN $18::boolean
				ELSE prefer_formulas
			END,
			prefer_visuals = CASE
				WHEN $19::boolean THEN $20::boolean
				ELSE prefer_visuals
			END,
			proactive_correction = CASE
				WHEN $21::boolean THEN $22::boolean
				ELSE proactive_correction
			END,
			review_reminders = CASE
				WHEN $23::boolean THEN $24::boolean
				ELSE review_reminders
			END,
			personalization_enabled = CASE
				WHEN $25::boolean THEN $26::boolean
				ELSE personalization_enabled
			END,
			version = version + 1,
			updated_at = GREATEST(
				NOW(),
				updated_at + INTERVAL '1 microsecond'
			)
		WHERE user_id = $1::uuid
			AND version = $2
		RETURNING
			user_id::text,
			education_stage,
			grade_level,
			primary_subject,
			learning_goal,
			detail_level,
			guidance_mode,
			prefer_examples,
			prefer_formulas,
			prefer_visuals,
			proactive_correction,
			review_reminders,
			personalization_enabled,
			version,
			created_at,
			updated_at
	`

	profile, err := scanLearningProfile(
		r.db.QueryRow(
			ctx,
			query,
			userID,
			expectedVersion,
			educationStageSet,
			educationStage,
			gradeLevelSet,
			gradeLevel,
			primarySubjectSet,
			primarySubject,
			learningGoalSet,
			learningGoal,
			patch.DetailLevel != nil,
			patch.DetailLevel,
			patch.GuidanceMode != nil,
			patch.GuidanceMode,
			patch.PreferExamples != nil,
			patch.PreferExamples,
			patch.PreferFormulas != nil,
			patch.PreferFormulas,
			patch.PreferVisuals != nil,
			patch.PreferVisuals,
			patch.ProactiveCorrection != nil,
			patch.ProactiveCorrection,
			patch.ReviewReminders != nil,
			patch.ReviewReminders,
			patch.PersonalizationEnabled != nil,
			patch.PersonalizationEnabled,
		),
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, learningProfileUpdateError(
			ctx,
			r.db,
			userID,
		)
	}
	if err != nil {
		return nil, err
	}

	return profile, nil
}

func learningProfileStringPatchValue(
	patch *OptionalLearningProfileString,
) (bool, *string) {
	if patch == nil {
		return false, nil
	}
	return true, patch.Value
}

func learningProfileUpdateError(
	ctx context.Context,
	queryer learningProfileQueryer,
	userID string,
) error {
	var currentVersion int
	err := queryer.QueryRow(
		ctx,
		`
		SELECT version
		FROM user_learning_profiles
		WHERE user_id = $1::uuid
		`,
		userID,
	).Scan(&currentVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrLearningProfileNotFound
	}
	if err != nil {
		return err
	}
	return ErrLearningProfileVersionConflict
}

func mapLearningProfileCreateError(
	err error,
) error {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return err
	}

	switch {
	case pgErr.Code == "23503" &&
		pgErr.ConstraintName == "user_learning_profiles_user_id_fkey":
		return ErrUserNotFound
	case pgErr.Code == "23505" &&
		pgErr.ConstraintName == "user_learning_profiles_pkey":
		return ErrLearningProfileAlreadyExists
	default:
		return err
	}
}

func (patch LearningProfilePatch) isEmpty() bool {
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

type learningProfileQueryer interface {
	QueryRow(
		ctx context.Context,
		sql string,
		args ...any,
	) pgx.Row
}

func scanLearningProfile(
	row pgx.Row,
) (*model.LearningProfile, error) {
	var profile model.LearningProfile
	err := row.Scan(
		&profile.UserID,
		&profile.EducationStage,
		&profile.GradeLevel,
		&profile.PrimarySubject,
		&profile.LearningGoal,
		&profile.DetailLevel,
		&profile.GuidanceMode,
		&profile.PreferExamples,
		&profile.PreferFormulas,
		&profile.PreferVisuals,
		&profile.ProactiveCorrection,
		&profile.ReviewReminders,
		&profile.PersonalizationEnabled,
		&profile.Version,
		&profile.CreatedAt,
		&profile.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &profile, nil
}
