package middleware

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"

	"github.com/wxw-wxw-wxw/starway/internal/token"
)

type fakeTokenParser struct {
	claims *token.Claims

	err error
}

func (f *fakeTokenParser) Parse(
	tokenString string,
) (*token.Claims, error) {

	if f.err != nil {
		return nil, f.err
	}

	return f.claims, nil
}

func TestAuthMiddleware_Success(
	t *testing.T,
) {

	gin.SetMode(
		gin.TestMode,
	)

	router := gin.New()

	router.Use(
		Auth(
			&fakeTokenParser{
				claims: &token.Claims{
					Role: "student",
					RegisteredClaims: jwt.RegisteredClaims{
						Subject: "user-123",
					},
				},
			},
		),
	)

	router.GET(
		"/test",
		func(c *gin.Context) {

			userID, exists := c.Get(
				ContextUserID,
			)

			if !exists {

				c.Status(
					http.StatusInternalServerError,
				)

				return
			}

			role, exists := c.Get(
				ContextRole,
			)

			if !exists {

				c.Status(
					http.StatusInternalServerError,
				)

				return
			}

			if userID != "user-123" {

				c.Status(
					http.StatusInternalServerError,
				)

				return
			}

			if role != "student" {

				c.Status(
					http.StatusInternalServerError,
				)

				return
			}

			c.Status(
				http.StatusOK,
			)
		},
	)

	req := httptest.NewRequest(
		"GET",
		"/test",
		nil,
	)

	req.Header.Set(
		"Authorization",
		"Bearer test-token",
	)

	w := httptest.NewRecorder()

	router.ServeHTTP(
		w,
		req,
	)

	if w.Code != 200 {
		t.Fatalf(
			"expected 200 got %d",
			w.Code,
		)
	}
}

func TestAuthMiddleware_MissingToken(
	t *testing.T,
) {

	gin.SetMode(
		gin.TestMode,
	)

	router := gin.New()

	router.Use(
		Auth(
			&fakeTokenParser{},
		),
	)

	router.GET(
		"/test",
		func(c *gin.Context) {

			c.Status(
				http.StatusOK,
			)
		},
	)

	req := httptest.NewRequest(
		http.MethodGet,
		"/test",
		nil,
	)

	recorder := httptest.NewRecorder()

	router.ServeHTTP(
		recorder,
		req,
	)

	if recorder.Code != http.StatusUnauthorized {

		t.Fatalf(
			"expected 401, got %d",
			recorder.Code,
		)
	}
}

func TestAuthMiddleware_InvalidToken(
	t *testing.T,
) {

	gin.SetMode(
		gin.TestMode,
	)

	router := gin.New()

	router.Use(
		Auth(
			&fakeTokenParser{
				err: errors.New(
					"invalid token",
				),
			},
		),
	)

	router.GET(
		"/test",
		func(c *gin.Context) {

			c.Status(
				http.StatusOK,
			)
		},
	)

	req := httptest.NewRequest(
		http.MethodGet,
		"/test",
		nil,
	)

	req.Header.Set(
		"Authorization",
		"Bearer invalid-token",
	)

	recorder := httptest.NewRecorder()

	router.ServeHTTP(
		recorder,
		req,
	)

	if recorder.Code != http.StatusUnauthorized {

		t.Fatalf(
			"expected 401, got %d",
			recorder.Code,
		)
	}
}

func TestAuthMiddleware_InvalidHeaderFormat(
	t *testing.T,
) {

	gin.SetMode(
		gin.TestMode,
	)

	router := gin.New()

	router.Use(
		Auth(
			&fakeTokenParser{},
		),
	)

	router.GET(
		"/test",
		func(c *gin.Context) {
			c.Status(200)
		},
	)

	req := httptest.NewRequest(
		http.MethodGet,
		"/test",
		nil,
	)

	req.Header.Set(
		"Authorization",
		"abc",
	)

	recorder := httptest.NewRecorder()

	router.ServeHTTP(
		recorder,
		req,
	)

	if recorder.Code != http.StatusUnauthorized {

		t.Fatalf(
			"expected 401 got %d",
			recorder.Code,
		)
	}
}
