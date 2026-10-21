package handler

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/wxw-wxw-wxw/starway/internal/model"
)

func TestAuthHandler_RegisterPublicRoles(t *testing.T) {
	for _, role := range []string{"student", "teacher"} {
		t.Run(role, func(t *testing.T) {
			business := &fakeAuthService{user: &model.User{ID: "registered", Role: role, Status: "active"}}
			h := newTestAuthHandler(t, business, &fakeSessionLoginService{}, &fakeRefreshService{}, &fakeAccountSecurityService{})
			r := performRegisterRequest(t, h, `{"username":"new_user","password":"synthetic-password-123","role":"`+role+`"}`)
			if !business.registerCalled || len(business.receivedRoles) != 1 || business.receivedRoles[0] != role {
				t.Fatal("selected role did not reach service")
			}
			var result registerResponse
			if r.Code != http.StatusCreated || json.Unmarshal(r.Body.Bytes(), &result) != nil || result.Role != role {
				t.Fatalf("wrong registration response: %d", r.Code)
			}
		})
	}
}

func TestAuthHandler_RejectsUnsafeRegistrationRolesBeforeBusiness(t *testing.T) {
	for _, raw := range []string{`"admin"`, `null`, `""`, `"Teacher"`, `3`, `true`, `{}`, `[]`} {
		t.Run(raw, func(t *testing.T) {
			business := &fakeAuthService{}
			h := newTestAuthHandler(t, business, &fakeSessionLoginService{}, &fakeRefreshService{}, &fakeAccountSecurityService{})
			r := performRegisterRequest(t, h, `{"username":"new_user","password":"synthetic-password-123","role":`+raw+`}`)
			if business.registerCalled {
				t.Fatal("invalid role reached business")
			}
			var result errorResponse
			if r.Code != 400 || json.Unmarshal(r.Body.Bytes(), &result) != nil || result.Code != "invalid_registration_role" {
				t.Fatal("wrong rejection")
			}
		})
	}
}
