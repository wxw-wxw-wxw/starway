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
)

type fakeUserService struct {
	getProfileCalled bool
	receivedUserID   string

	user *model.User
	err  error
}

func (f *fakeUserService) GetProfile(
	ctx context.Context,
	userID string,
) (*model.User, error) {

	f.getProfileCalled = true
	f.receivedUserID = userID

	if f.err != nil {
		return nil, f.err
	}

	return f.user, nil
}

func TestUserHandler_Me(
	t *testing.T,
) {

	gin.SetMode(
		gin.TestMode,
	)

	createdAt := time.Date(
		2026,
		time.August,
		24,
		12,
		0,
		0,
		0,
		time.UTC,
	)

	userService := &fakeUserService{
		user: &model.User{
			ID:           "user-123",
			Username:     "alice",
			PasswordHash: "secret_hash",
			Role:         "student",
			Status:       "active",
			CreatedAt:    createdAt,
		},
	}

	userHandler := NewUserHandler(
		userService,
		zap.NewNop(),
	)

	engine := gin.New()

	engine.GET(
		"/me",
		func(c *gin.Context) {

			c.Set(
				middleware.ContextUserID,
				"user-123",
			)

			userHandler.Me(c)
		},
	)

	request := httptest.NewRequest(
		http.MethodGet,
		"/me",
		nil,
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf(
			"expected 200, got %d",
			recorder.Code,
		)
	}

	if !userService.getProfileCalled {
		t.Fatal(
			"expected GetProfile to be called",
		)
	}

	if userService.receivedUserID != "user-123" {
		t.Fatalf(
			"expected user ID user-123, got %s",
			userService.receivedUserID,
		)
	}

	var response userProfileResponse

	if err := json.Unmarshal(
		recorder.Body.Bytes(),
		&response,
	); err != nil {
		t.Fatal(err)
	}

	if response.ID != "user-123" {
		t.Fatalf(
			"expected user ID user-123, got %s",
			response.ID,
		)
	}

	if response.Username != "alice" {
		t.Fatalf(
			"expected username alice, got %s",
			response.Username,
		)
	}

	if response.Role != "student" {
		t.Fatalf(
			"expected role student, got %s",
			response.Role,
		)
	}

	if strings.Contains(
		recorder.Body.String(),
		"password",
	) {
		t.Fatal(
			"response must not contain password data",
		)
	}
}

func TestUserHandler_Me_MissingContext(
	t *testing.T,
) {

	gin.SetMode(
		gin.TestMode,
	)

	userService := &fakeUserService{}

	userHandler := NewUserHandler(
		userService,
		zap.NewNop(),
	)

	engine := gin.New()

	engine.GET(
		"/me",
		userHandler.Me,
	)

	request := httptest.NewRequest(
		http.MethodGet,
		"/me",
		nil,
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf(
			"expected 500, got %d",
			recorder.Code,
		)
	}

	if userService.getProfileCalled {
		t.Fatal(
			"GetProfile must not be called without user context",
		)
	}
}

func TestUserHandler_Me_UserNotFound(
	t *testing.T,
) {

	gin.SetMode(
		gin.TestMode,
	)

	userService := &fakeUserService{
		err: repository.ErrUserNotFound,
	}

	userHandler := NewUserHandler(
		userService,
		zap.NewNop(),
	)

	engine := gin.New()

	engine.GET(
		"/me",
		func(c *gin.Context) {

			c.Set(
				middleware.ContextUserID,
				"missing-user",
			)

			userHandler.Me(c)
		},
	)

	request := httptest.NewRequest(
		http.MethodGet,
		"/me",
		nil,
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	if recorder.Code != http.StatusNotFound {
		t.Fatalf(
			"expected 404, got %d",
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

	if response.Code != "user_not_found" {
		t.Fatalf(
			"expected user_not_found, got %s",
			response.Code,
		)
	}
}

func TestUserHandler_Me_InternalError(
	t *testing.T,
) {

	gin.SetMode(
		gin.TestMode,
	)

	userService := &fakeUserService{
		err: errors.New(
			"database failed",
		),
	}

	userHandler := NewUserHandler(
		userService,
		zap.NewNop(),
	)

	engine := gin.New()

	engine.GET(
		"/me",
		func(c *gin.Context) {

			c.Set(
				middleware.ContextUserID,
				"user-123",
			)

			userHandler.Me(c)
		},
	)

	request := httptest.NewRequest(
		http.MethodGet,
		"/me",
		nil,
	)

	recorder := httptest.NewRecorder()

	engine.ServeHTTP(
		recorder,
		request,
	)

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf(
			"expected 500, got %d",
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

	if response.Code != "internal_error" {
		t.Fatalf(
			"expected internal_error, got %s",
			response.Code,
		)
	}
}
