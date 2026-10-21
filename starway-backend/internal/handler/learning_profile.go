package handler

import (
	"bytes"         // 区分画像 PATCH 中显式 null 与未提供字段。
	"context"       // 传递画像 HTTP 请求的取消信号和超时。
	"encoding/json" // 解码可空画像字段和 JSON 请求体。
	"errors"        // 将业务与仓储错误映射为稳定响应。
	"net/http"      // 返回画像接口使用的 HTTP 状态码。
	"time"          // 序列化已持久化画像的创建和更新时间。

	"github.com/gin-gonic/gin" // 读取请求并生成 JSON 响应。
	"go.uber.org/zap"          // 记录未分类的画像服务错误。

	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造画像响应 DTO。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 映射画像仓储错误。
	"github.com/wxw-wxw-wxw/starway/internal/service"    // 调用画像业务服务。
)

// LearningProfileService 定义画像 HTTP 处理器需要的业务能力。
type LearningProfileService interface {
	GetProfile(
		ctx context.Context,
		userID string,
	) (*model.LearningProfile, error)

	PatchProfile(
		ctx context.Context,
		userID string,
		expectedVersion int,
		patch service.LearningProfilePatch,
	) (*model.LearningProfile, error)
}

// LearningProfileHandler 负责用户学习画像的 HTTP 请求与响应。
type LearningProfileHandler struct {
	service LearningProfileService

	logger *zap.Logger
}

// NewLearningProfileHandler 创建学习画像 HTTP 处理器。
func NewLearningProfileHandler(
	profileService LearningProfileService,
	logger *zap.Logger,
) *LearningProfileHandler {
	return &LearningProfileHandler{
		service: profileService,
		logger:  logger,
	}
}

type patchLearningProfileRequest struct {
	ExpectedVersion *int `json:"expected_version"`

	EducationStage json.RawMessage `json:"education_stage"`

	GradeLevel json.RawMessage `json:"grade_level"`

	PrimarySubject json.RawMessage `json:"primary_subject"`

	LearningGoal json.RawMessage `json:"learning_goal"`

	DetailLevel json.RawMessage `json:"detail_level"`

	GuidanceMode json.RawMessage `json:"guidance_mode"`

	PreferExamples json.RawMessage `json:"prefer_examples"`

	PreferFormulas json.RawMessage `json:"prefer_formulas"`

	PreferVisuals json.RawMessage `json:"prefer_visuals"`

	ProactiveCorrection json.RawMessage `json:"proactive_correction"`

	ReviewReminders json.RawMessage `json:"review_reminders"`

	PersonalizationEnabled json.RawMessage `json:"personalization_enabled"`
}

type learningProfileResponse struct {
	UserID string `json:"user_id"`

	EducationStage *string `json:"education_stage"`

	GradeLevel *string `json:"grade_level"`

	PrimarySubject *string `json:"primary_subject"`

	LearningGoal *string `json:"learning_goal"`

	DetailLevel string `json:"detail_level"`

	GuidanceMode string `json:"guidance_mode"`

	PreferExamples bool `json:"prefer_examples"`

	PreferFormulas bool `json:"prefer_formulas"`

	PreferVisuals bool `json:"prefer_visuals"`

	ProactiveCorrection bool `json:"proactive_correction"`

	ReviewReminders bool `json:"review_reminders"`

	PersonalizationEnabled bool `json:"personalization_enabled"`

	Version int `json:"version"`

	CreatedAt *time.Time `json:"created_at,omitempty"`

	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// Get 返回当前认证用户的学习画像或不持久化的安全默认值。
func (h *LearningProfileHandler) Get(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}

	profile, err := h.service.GetProfile(
		c.Request.Context(),
		userID,
	)
	if err != nil {
		h.writeProfileError(c, userID, err)
		return
	}

	c.JSON(
		http.StatusOK,
		newLearningProfileResponse(profile),
	)
}

// Patch 修改当前认证用户明确提供的画像字段。
func (h *LearningProfileHandler) Patch(c *gin.Context) {
	userID, valid := authenticatedUserID(c)
	if !valid {
		h.writeMissingContext(c)
		return
	}

	var request patchLearningProfileRequest
	if err := c.ShouldBindJSON(&request); err != nil ||
		request.ExpectedVersion == nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "学习画像请求格式无效或缺少 expected_version",
			},
		)
		return
	}

	patch, err := learningProfilePatchFromRequest(request)
	if err != nil {
		c.JSON(
			http.StatusBadRequest,
			errorResponse{
				Code:    "invalid_request",
				Message: "学习画像字段格式无效",
			},
		)
		return
	}

	profile, err := h.service.PatchProfile(
		c.Request.Context(),
		userID,
		*request.ExpectedVersion,
		patch,
	)
	if err != nil {
		h.writeProfileError(c, userID, err)
		return
	}

	c.JSON(
		http.StatusOK,
		newLearningProfileResponse(profile),
	)
}

func learningProfilePatchFromRequest(
	request patchLearningProfileRequest,
) (service.LearningProfilePatch, error) {
	educationStage, err := learningProfileTextPatch(request.EducationStage)
	if err != nil {
		return service.LearningProfilePatch{}, err
	}
	gradeLevel, err := learningProfileTextPatch(request.GradeLevel)
	if err != nil {
		return service.LearningProfilePatch{}, err
	}
	primarySubject, err := learningProfileTextPatch(request.PrimarySubject)
	if err != nil {
		return service.LearningProfilePatch{}, err
	}
	learningGoal, err := learningProfileTextPatch(request.LearningGoal)
	if err != nil {
		return service.LearningProfilePatch{}, err
	}
	detailLevel, err := learningProfileStringField(request.DetailLevel)
	if err != nil {
		return service.LearningProfilePatch{}, err
	}
	guidanceMode, err := learningProfileStringField(request.GuidanceMode)
	if err != nil {
		return service.LearningProfilePatch{}, err
	}
	preferExamples, err := learningProfileBoolField(request.PreferExamples)
	if err != nil {
		return service.LearningProfilePatch{}, err
	}
	preferFormulas, err := learningProfileBoolField(request.PreferFormulas)
	if err != nil {
		return service.LearningProfilePatch{}, err
	}
	preferVisuals, err := learningProfileBoolField(request.PreferVisuals)
	if err != nil {
		return service.LearningProfilePatch{}, err
	}
	proactiveCorrection, err := learningProfileBoolField(request.ProactiveCorrection)
	if err != nil {
		return service.LearningProfilePatch{}, err
	}
	reviewReminders, err := learningProfileBoolField(request.ReviewReminders)
	if err != nil {
		return service.LearningProfilePatch{}, err
	}
	personalizationEnabled, err := learningProfileBoolField(request.PersonalizationEnabled)
	if err != nil {
		return service.LearningProfilePatch{}, err
	}

	return service.LearningProfilePatch{
		EducationStage:         educationStage,
		GradeLevel:             gradeLevel,
		PrimarySubject:         primarySubject,
		LearningGoal:           learningGoal,
		DetailLevel:            detailLevel,
		GuidanceMode:           guidanceMode,
		PreferExamples:         preferExamples,
		PreferFormulas:         preferFormulas,
		PreferVisuals:          preferVisuals,
		ProactiveCorrection:    proactiveCorrection,
		ReviewReminders:        reviewReminders,
		PersonalizationEnabled: personalizationEnabled,
	}, nil
}

func learningProfileStringField(
	value json.RawMessage,
) (*string, error) {
	if len(value) == 0 {
		return nil, nil
	}
	if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
		return nil, errors.New("画像枚举字段不能为 null")
	}

	var text string
	if err := json.Unmarshal(value, &text); err != nil {
		return nil, err
	}
	return &text, nil
}

func learningProfileBoolField(
	value json.RawMessage,
) (*bool, error) {
	if len(value) == 0 {
		return nil, nil
	}
	if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
		return nil, errors.New("画像布尔字段不能为 null")
	}

	var enabled bool
	if err := json.Unmarshal(value, &enabled); err != nil {
		return nil, err
	}
	return &enabled, nil
}

func learningProfileTextPatch(
	value json.RawMessage,
) (*service.OptionalLearningProfileText, error) {
	if len(value) == 0 {
		return nil, nil
	}
	if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
		return &service.OptionalLearningProfileText{}, nil
	}

	var text string
	if err := json.Unmarshal(value, &text); err != nil {
		return nil, err
	}
	return &service.OptionalLearningProfileText{
		Value: &text,
	}, nil
}

func (h *LearningProfileHandler) writeMissingContext(c *gin.Context) {
	if h.logger != nil {
		h.logger.Error("user ID missing from request context")
	}
	c.JSON(
		http.StatusInternalServerError,
		errorResponse{
			Code:    "missing_context",
			Message: "用户上下文不存在",
		},
	)
}

func (h *LearningProfileHandler) writeProfileError(
	c *gin.Context,
	userID string,
	err error,
) {
	status := http.StatusInternalServerError
	code := "internal_error"
	message := "服务器内部错误"
	switch {
	case errors.Is(err, service.ErrInvalidLearningProfileVersion):
		status, code, message = http.StatusBadRequest, "invalid_learning_profile_version", "画像版本无效"
	case errors.Is(err, service.ErrInvalidLearningProfileField):
		status, code, message = http.StatusBadRequest, "invalid_learning_profile", "学习画像字段格式无效"
	case errors.Is(err, repository.ErrLearningProfileEmptyPatch):
		status, code, message = http.StatusBadRequest, "empty_learning_profile_patch", "请至少提供一个要更新的画像字段"
	case errors.Is(err, service.ErrAIConversationForbidden):
		status, code, message = http.StatusForbidden, "ai_conversation_forbidden", "当前用户角色不能使用 AI 学习功能"
	case errors.Is(err, service.ErrUserDisabled):
		status, code, message = http.StatusForbidden, "user_disabled", "用户已被禁用"
	case errors.Is(err, repository.ErrUserNotFound):
		status, code, message = http.StatusNotFound, "user_not_found", "用户不存在"
	case errors.Is(err, repository.ErrLearningProfileNotFound):
		status, code, message = http.StatusNotFound, "learning_profile_not_found", "学习画像不存在"
	case errors.Is(err, repository.ErrLearningProfileVersionConflict):
		status, code, message = http.StatusConflict, "learning_profile_version_conflict", "学习画像已被修改，请刷新后重试"
	}

	if status == http.StatusInternalServerError && h.logger != nil {
		h.logger.Error(
			"learning profile request failed",
			zap.String("user_id", userID),
			zap.Error(err),
		)
	}
	c.JSON(
		status,
		errorResponse{
			Code:    code,
			Message: message,
		},
	)
}

func newLearningProfileResponse(
	profile *model.LearningProfile,
) learningProfileResponse {
	response := learningProfileResponse{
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
	if !profile.CreatedAt.IsZero() {
		createdAt := profile.CreatedAt
		response.CreatedAt = &createdAt
	}
	if !profile.UpdatedAt.IsZero() {
		updatedAt := profile.UpdatedAt
		response.UpdatedAt = &updatedAt
	}
	return response
}
