package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/wxw-wxw-wxw/starway/internal/agentruntime"
	"github.com/wxw-wxw-wxw/starway/internal/config"
	"github.com/wxw-wxw-wxw/starway/internal/model"
	"github.com/wxw-wxw-wxw/starway/internal/repository"
)

func TestDualPathAdmissionService_RequiresAllowlistAndFreshMatchingAssembly(t *testing.T) {
	userID := uuid.New()
	otherID := uuid.New()
	checkedAt := time.Now().UTC().Format(time.RFC3339Nano)
	body := `{"service":"starway-agent-runtime","contract_version":"` + agentruntime.ContractVersion + `","status":"ok","dependencies":{"database":"available","model":"available","workflow":"available"},"dual_path":{"status":"available","assembly_version":"` + DualPathAssemblyVersion + `","checked_at":"` + checkedAt + `"}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	client, err := agentruntime.NewClient(config.AgentRuntimeConfig{
		Enabled: true, BaseURL: server.URL, SharedSecret: strings.Repeat("x", 32),
		ConnectTimeout: time.Second, ResponseHeaderTimeout: time.Second,
		NoEventTimeout: time.Second, MaxRequestBytes: 1024, MaxEventBytes: 1024,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	health := agentruntime.NewHealthTrackedClient(client)
	if err := health.CheckHealth(context.Background()); err != nil {
		t.Fatal(err)
	}
	admission := NewDualPathAdmission(config.DualPathConfig{Enabled: true, TestUserIDs: map[uuid.UUID]struct{}{userID: {}}}, health, 30*time.Second, 5*time.Second)
	if !admission.Enabled(userID.String()) {
		t.Fatal("allowlisted account with matching ready snapshot was denied")
	}
	if admission.maxAge != 65*time.Second {
		t.Fatalf("readiness age = %s, want 65s", admission.maxAge)
	}
	admission.now = func() time.Time { return time.Now().Add(66 * time.Second) }
	if admission.Enabled(userID.String()) {
		t.Fatal("expired readiness was admitted")
	}
	admission.now = time.Now
	if admission.Enabled(otherID.String()) {
		t.Fatal("non-allowlisted account was admitted")
	}
	if admission.Enabled(strings.ToUpper(userID.String())) {
		t.Fatal("noncanonical UUID was admitted")
	}
	all := NewDualPathAdmission(config.DualPathConfig{Enabled: true, AllUsers: true}, health, 30*time.Second, 5*time.Second)
	for _, id := range []uuid.UUID{userID, otherID, uuid.New()} {
		if !all.Enabled(id.String()) {
			t.Fatal("explicit all-user rollout denied a canonical account")
		}
	}
	if all.Enabled("not-a-user-id") || all.Enabled(strings.ToUpper(userID.String())) {
		t.Fatal("all-user rollout bypassed user identity validation")
	}
	all.now = func() time.Time { return time.Now().Add(66 * time.Second) }
	if all.Enabled(otherID.String()) {
		t.Fatal("all-user rollout bypassed stale readiness")
	}
	if NewDualPathAdmission(config.DualPathConfig{Enabled: false, AllUsers: true}, health, 30*time.Second, 5*time.Second).Enabled(otherID.String()) {
		t.Fatal("all-user rollout bypassed total switch")
	}

	wrongVersionServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Replace(body, DualPathAssemblyVersion, "other-assembly", 1)))
	}))
	defer wrongVersionServer.Close()
	wrongClient, err := agentruntime.NewClient(config.AgentRuntimeConfig{
		Enabled: true, BaseURL: wrongVersionServer.URL, SharedSecret: strings.Repeat("x", 32),
		ConnectTimeout: time.Second, ResponseHeaderTimeout: time.Second,
		NoEventTimeout: time.Second, MaxRequestBytes: 1024, MaxEventBytes: 1024,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer wrongClient.Close()
	wrongHealth := agentruntime.NewHealthTrackedClient(wrongClient)
	if err := wrongHealth.CheckHealth(context.Background()); err != nil {
		t.Fatal(err)
	}
	if NewDualPathAdmission(config.DualPathConfig{Enabled: true, TestUserIDs: map[uuid.UUID]struct{}{userID: {}}}, wrongHealth, 30*time.Second, 5*time.Second).Enabled(userID.String()) {
		t.Fatal("mismatched assembly was admitted")
	}
	if NewDualPathAdmission(config.DualPathConfig{Enabled: true, AllUsers: true}, wrongHealth, 30*time.Second, 5*time.Second).Enabled(otherID.String()) {
		t.Fatal("all-user rollout bypassed assembly-version guard")
	}
	if NewDualPathAdmission(config.DualPathConfig{}, health, 30*time.Second, 5*time.Second).Enabled(userID.String()) {
		t.Fatal("disabled configuration admitted account")
	}
}

func TestDualPathAdmissionControlsPersistedConversationSelection(t *testing.T) {
	allowlistedID := uuid.MustParse(conversationServiceUserID)
	otherID := uuid.MustParse(conversationServiceOtherUserID)
	checkedAt := time.Now().UTC().Format(time.RFC3339Nano)
	body := `{"service":"starway-agent-runtime","contract_version":"` + agentruntime.ContractVersion + `","status":"ok","dependencies":{"database":"available","model":"available","workflow":"available"},"dual_path":{"status":"available","assembly_version":"` + DualPathAssemblyVersion + `","checked_at":"` + checkedAt + `"}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	client, err := agentruntime.NewClient(config.AgentRuntimeConfig{
		Enabled: true, BaseURL: server.URL, SharedSecret: strings.Repeat("x", 32),
		ConnectTimeout: time.Second, ResponseHeaderTimeout: time.Second,
		NoEventTimeout: time.Second, MaxRequestBytes: 1024, MaxEventBytes: 1024,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	health := agentruntime.NewHealthTrackedClient(client)
	if err := health.CheckHealth(context.Background()); err != nil {
		t.Fatal(err)
	}
	gate := NewDualPathAdmission(
		config.DualPathConfig{
			Enabled:     true,
			TestUserIDs: map[uuid.UUID]struct{}{allowlistedID: {}},
		},
		health,
		30*time.Second,
		5*time.Second,
	)

	for _, testCase := range []struct {
		name     string
		userID   string
		wantDual bool
		allUsers bool
	}{
		{name: "allowlisted account persists new-path admission", userID: allowlistedID.String(), wantDual: true},
		{name: "non-member persists legacy selection", userID: otherID.String(), wantDual: false},
		{name: "explicit all-user rollout persists dual for non-member", userID: otherID.String(), wantDual: true, allUsers: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			caseGate := gate
			if testCase.allUsers {
				caseGate = NewDualPathAdmission(config.DualPathConfig{Enabled: true, AllUsers: true}, health, 30*time.Second, 5*time.Second)
			}
			run := &model.AgentRun{RequestID: "admission-request-" + testCase.userID}
			repo := &fakeConversationAgentRunRepository{
				created: &repository.AgentRunTurn{Run: *run},
			}
			reader := activeConversationUserReader(model.UserRoleStudent)
			reader.user.ID = testCase.userID
			service := newTestConversationService(
				reader,
				&fakeConversationRepository{conversation: conversationTypeFixture(
					testCase.userID,
					model.ConversationTypeMain,
				)},
				repo,
			).WithDualPathAdmission(caseGate)

			_, err := service.AskConversation(
				context.Background(),
				testCase.userID,
				conversationServiceID,
				AskConversationInput{
					RequestID: run.RequestID,
					Content:   "请解释这个概念。",
				},
			)
			if err != nil {
				t.Fatal(err)
			}
			if !repo.createCalled {
				t.Fatal("业务请求未到达运行创建仓储")
			}
			gotDual := repo.receivedCreateInput.AnswerMode != nil
			if gotDual != testCase.wantDual {
				t.Fatalf("persisted dual-path selection = %v, want %v", gotDual, testCase.wantDual)
			}
			if gotDual && *repo.receivedCreateInput.AnswerMode != model.AnswerModeAuto {
				t.Fatalf("allowlisted request mode = %q, want auto", *repo.receivedCreateInput.AnswerMode)
			}
		})
	}
}
