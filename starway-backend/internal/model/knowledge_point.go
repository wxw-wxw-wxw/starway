package model

import "time"

// KnowledgePoint 是知识点目录项，subject 与 education_stage 共同构成知识点的作用域。
//
// origin 区分目录项与运行时临时知识点：catalog 来自受版本控制的数学物理目录，
// provisional 由复习流程在遇到目录外知识点时创建，两者不得互相伪装。
type KnowledgePoint struct {
	ID             string
	Subject        string
	EducationStage string
	CanonicalKey   string
	DisplayName    string
	Origin         string
	Status         string
	Version        int
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// KnowledgePointAlias 是知识点的别名，normalized_alias 为归一化后的匹配键，
// display_alias 保留录入时的原始写法。(subject, education_stage, normalized_alias)
// 全局唯一，保证同一作用域内一个别名只指向一个知识点。
type KnowledgePointAlias struct {
	ID               string
	KnowledgePointID string
	Subject          string
	EducationStage   string
	NormalizedAlias  string
	DisplayAlias     string
	CreatedAt        time.Time
}

const (
	// KnowledgePointSubjectMath 与 KnowledgePointSubjectPhysics 与 Runtime 协议
	// 的 AgentSubject 取值保持一致。
	KnowledgePointSubjectMath    = "math"
	KnowledgePointSubjectPhysics = "physics"
)

const (
	// KnowledgePointEducationStagePrimary 等取值与 Runtime 协议的
	// AgentEducationStage 保持一致。
	KnowledgePointEducationStagePrimary = "primary"
	KnowledgePointEducationStageMiddle  = "middle"
	KnowledgePointEducationStageHigh    = "high"
)

const (
	// KnowledgePointOriginCatalog 表示受版本控制的目录项。
	KnowledgePointOriginCatalog = "catalog"

	// KnowledgePointOriginProvisional 表示复习流程在目录外临时创建的知识点。
	KnowledgePointOriginProvisional = "provisional"
)

const (
	// KnowledgePointStatusCanonical 表示目录项当前有效。
	KnowledgePointStatusCanonical = "canonical"

	// KnowledgePointStatusProvisional 表示临时知识点尚未收敛进目录。
	KnowledgePointStatusProvisional = "provisional"

	// KnowledgePointStatusRetired 表示目录项已被目录新版本删除，历史引用仍然保留。
	KnowledgePointStatusRetired = "retired"
)

// KnowledgePointSubjects 返回知识点的合法学科取值。
func KnowledgePointSubjects() []string {
	return []string{
		KnowledgePointSubjectMath,
		KnowledgePointSubjectPhysics,
	}
}

// KnowledgePointEducationStages 返回知识点的合法学段取值。
func KnowledgePointEducationStages() []string {
	return []string{
		KnowledgePointEducationStagePrimary,
		KnowledgePointEducationStageMiddle,
		KnowledgePointEducationStageHigh,
	}
}
