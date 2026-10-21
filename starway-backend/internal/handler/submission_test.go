package handler

import (
	"bytes"             // 构造多部分请求体并检查响应内容。
	"context"           // 实现提交业务测试替身接口。
	"encoding/base64"   // 检查二进制指纹的编码形式没有出现在响应里。
	"encoding/json"     // 解析错误响应状态码。
	"errors"            // 注入业务和仓储错误并组合它们。
	"fmt"               // 构造带敏感内容的底层错误并渲染日志字段。
	"io"                // 在业务测试替身中读取处理器传入的附件。
	"mime/multipart"    // 生成真实 multipart/form-data 测试请求。
	"net/http"          // 使用 HTTP 方法、请求头和状态码。
	"net/http/httptest" // 在内存中执行 Gin 请求。
	"net/textproto"     // 构造带文件名和内容类型的多部分文件头。
	"strings"           // 检查响应与日志没有泄露内部内容。
	"testing"           // 编写和运行处理器自动化测试。
	"time"              // 构造固定提交响应时间。

	"github.com/gin-gonic/gin"         // 创建测试路由和请求上下文。
	"go.uber.org/zap"                  // 创建带日志观察器的测试记录器。
	"go.uber.org/zap/zapcore"          // 构造只收集错误级别日志的观察器核心。
	"go.uber.org/zap/zaptest/observer" // 断言失败日志的稳定字段与脱敏边界。

	"github.com/wxw-wxw-wxw/starway/internal/middleware" // 写入认证用户上下文。
	"github.com/wxw-wxw-wxw/starway/internal/model"      // 构造提交和附件响应模型。
	"github.com/wxw-wxw-wxw/starway/internal/repository" // 构造仓储结果并测试错误映射。
	"github.com/wxw-wxw-wxw/starway/internal/service"    // 检查多部分请求转换后的业务输入。
)

func TestSubmissionHandler_Submit(
	t *testing.T,
) {
	serviceFake := &submissionHandlerServiceFake{
		result: submissionHandlerRequestResultFixture("学生答案", false),
	}

	request := newSubmissionMultipartRequest(
		t,
		map[string][]string{
			"request_id":                  {submissionTestHandlerFormRequestID},
			"expected_submission_version": {"0"},
			"content":                     {"学生答案"},
		},
		map[string][]submissionMultipartTestFile{
			"files": {
				{
					filename:    "答案.pdf",
					contentType: "application/pdf",
					data:        []byte("%PDF-answer"),
				},
			},
		},
	)
	recorder := performSubmissionHandlerRequest(t, serviceFake, request, true)

	if recorder.Code != http.StatusCreated {
		t.Fatalf("预期状态码 201，实际为 %d：%s", recorder.Code, recorder.Body.String())
	}
	if serviceFake.calls != 1 ||
		serviceFake.userID != submissionTestHandlerUserID ||
		serviceFake.assignmentID != submissionTestHandlerAssignmentID {
		t.Fatal("处理器没有正确传递认证用户和路径作业编号")
	}
	if serviceFake.input.RequestID != submissionTestHandlerFormRequestID ||
		serviceFake.input.ExpectedSubmissionVersion != 0 ||
		serviceFake.input.Content == nil ||
		*serviceFake.input.Content != "学生答案" ||
		len(serviceFake.input.Files) != 1 {
		t.Fatalf("多部分表单没有正确转换：%+v", serviceFake.input)
	}
	if serviceFake.input.Files[0].OriginalFilename != "答案.pdf" ||
		serviceFake.input.Files[0].DeclaredContentType != "application/pdf" ||
		serviceFake.input.Files[0].SizeBytes != int64(len("%PDF-answer")) {
		t.Fatalf("附件元数据没有正确传给业务层：%+v", serviceFake.input.Files[0])
	}

	requireSubmissionFileOpenedTwice(t, serviceFake, []string{"%PDF-answer"})

	payload := decodeSubmissionResponse(t, recorder)
	// 响应的 request_id 必须取自数据库结果，不能回显表单原值。
	requireSubmissionResponseShape(
		t,
		payload,
		submissionTestHandlerRequestID,
		false,
	)
	requireSubmissionResponseHasNoSensitiveText(t, recorder.Body.String())
}

func TestSubmissionHandler_Submit_Replay(
	t *testing.T,
) {
	serviceFake := &submissionHandlerServiceFake{
		result: submissionHandlerRequestResultFixture("学生答案", true),
	}

	request := newSubmissionMultipartRequest(
		t,
		map[string][]string{
			"expected_submission_version": {"0"},
			"content":                     {"学生答案"},
		},
		nil,
	)
	recorder := performSubmissionHandlerRequest(t, serviceFake, request, true)

	if recorder.Code != http.StatusOK {
		t.Fatalf("重放必须返回 200，实际为 %d：%s", recorder.Code, recorder.Body.String())
	}
	if serviceFake.calls != 1 {
		t.Fatalf("重放同样要走幂等业务入口一次，实际 %d 次", serviceFake.calls)
	}

	payload := decodeSubmissionResponse(t, recorder)
	requireSubmissionResponseShape(
		t,
		payload,
		submissionTestHandlerRequestID,
		true,
	)
	if payload["id"] != submissionHandlerSubmissionID ||
		payload["request_id"] != submissionTestHandlerRequestID {
		t.Fatalf("重放必须返回原提交与原请求编号：%v", payload)
	}

	attempt, ok := payload["attempt"].(map[string]any)
	if !ok || attempt["id"] != submissionHandlerAttemptID {
		t.Fatalf("重放必须返回原提交次数：%v", payload["attempt"])
	}
	requireSubmissionResponseHasNoSensitiveText(t, recorder.Body.String())
}

func TestSubmissionHandler_Submit_RequestIDBoundary(
	t *testing.T,
) {
	tests := []struct {
		name string

		requestID string

		wantAccepted bool
	}{
		{
			name:         "小写十六进制",
			requestID:    "abcdefab-1234-4abc-8def-abcdefabcdef",
			wantAccepted: true,
		},
		{
			name:         "大写十六进制",
			requestID:    "ABCDEFAB-1234-4ABC-8DEF-ABCDEFABCDEF",
			wantAccepted: true,
		},
		{
			name:         "全零编号",
			requestID:    "00000000-0000-0000-0000-000000000000",
			wantAccepted: true,
		},
		{
			name:      "长度 35",
			requestID: "22222222-2222-4222-8222-22222222222",
		},
		{
			name:      "长度 37",
			requestID: "22222222-2222-4222-8222-2222222222222",
		},
		{
			name:      "分隔符位置错误",
			requestID: "222222222-222-4222-8222-222222222222",
		},
		{
			name:      "末位非十六进制",
			requestID: "22222222-2222-4222-8222-22222222222z",
		},
		{
			name:      "前后带空格",
			requestID: " 22222222-2222-4222-8222-22222222222",
		},
	}

	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			serviceFake := &submissionHandlerServiceFake{
				result: submissionHandlerRequestResultFixture("学生答案", false),
			}
			request := newSubmissionMultipartRequest(
				t,
				map[string][]string{
					"request_id":                  {test.requestID},
					"expected_submission_version": {"0"},
					"content":                     {"学生答案"},
				},
				nil,
			)
			recorder := performSubmissionHandlerRequest(t, serviceFake, request, true)

			if !test.wantAccepted {
				if recorder.Code != http.StatusBadRequest {
					t.Fatalf(
						"非法请求编号必须返回 400，实际为 %d：%s",
						recorder.Code,
						recorder.Body.String(),
					)
				}

				var response errorResponse
				if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
					t.Fatal(err)
				}
				if response.Code != "invalid_submission_request_id" {
					t.Fatalf("非法请求编号的错误码不正确：%s", response.Code)
				}
				if serviceFake.calls != 0 || serviceFake.openCalls != 0 {
					t.Fatal("非法请求编号既不能调用业务层，也不能打开附件")
				}
				return
			}

			if recorder.Code != http.StatusCreated {
				t.Fatalf(
					"合法请求编号必须被接受，实际为 %d：%s",
					recorder.Code,
					recorder.Body.String(),
				)
			}
			if serviceFake.calls != 1 ||
				serviceFake.input.RequestID != test.requestID {
				t.Fatal("合法请求编号必须原样传给业务层")
			}
		})
	}
}

func TestSubmissionHandler_Submit_TwoOpensPerFile(
	t *testing.T,
) {
	serviceFake := &submissionHandlerServiceFake{
		result: submissionHandlerRequestResultFixture("学生答案", false),
	}
	request := newSubmissionMultipartRequest(
		t,
		map[string][]string{"expected_submission_version": {"0"}},
		map[string][]submissionMultipartTestFile{
			"files": {
				{
					filename:    "first.pdf",
					contentType: "application/pdf",
					data:        []byte("%PDF-first"),
				},
				{
					filename:    "second.txt",
					contentType: "text/plain",
					data:        []byte("第二次答案"),
				},
			},
		},
	)
	recorder := performSubmissionHandlerRequest(t, serviceFake, request, true)

	if recorder.Code != http.StatusCreated {
		t.Fatalf("预期状态码 201，实际为 %d：%s", recorder.Code, recorder.Body.String())
	}

	requireSubmissionFileOpenedTwice(
		t,
		serviceFake,
		[]string{"%PDF-first", "第二次答案"},
	)
}

func TestSubmissionHandler_Submit_OversizedBody(
	t *testing.T,
) {
	serviceFake := &submissionHandlerServiceFake{}
	request := newSubmissionOversizedRequest(t)
	recorder := performSubmissionHandlerRequest(t, serviceFake, request, true)

	if recorder.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf(
			"超过上限的请求必须返回 413，实际为 %d：%s",
			recorder.Code,
			recorder.Body.String(),
		)
	}

	var response errorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Code != "submission_request_too_large" {
		t.Fatalf("超限请求的错误码不正确：%s", response.Code)
	}
	if serviceFake.calls != 0 || serviceFake.openCalls != 0 {
		t.Fatal("超限请求既不能调用业务层，也不能打开附件")
	}
}

func TestSubmissionHandler_Submit_TemporaryFilesRemoved(
	t *testing.T,
) {
	serviceFake := &submissionHandlerServiceFake{
		result: submissionHandlerRequestResultFixture("学生答案", false),
	}

	// 附件超过单请求内存上限后会写到临时文件，请求结束后必须已经被清理。
	spilledSize := int(maxSubmissionMultipartMemory) + (10 << 20) + 1
	request := newSubmissionMultipartRequest(
		t,
		map[string][]string{"expected_submission_version": {"0"}},
		map[string][]submissionMultipartTestFile{
			"files": {
				{
					filename:    "large.bin",
					contentType: "application/octet-stream",
					data:        bytes.Repeat([]byte{0x41}, spilledSize),
				},
			},
		},
	)
	recorder := performSubmissionHandlerRequest(t, serviceFake, request, true)

	if recorder.Code != http.StatusCreated {
		t.Fatalf("预期状态码 201，实际为 %d：%s", recorder.Code, recorder.Body.String())
	}

	form := request.MultipartForm
	if form == nil || len(form.File["files"]) != 1 {
		t.Fatal("测试请求必须保留解析后的多部分表单")
	}

	opened, err := form.File["files"][0].Open()
	if err == nil {
		_ = opened.Close()
		t.Fatal("处理结束后临时文件必须已经被 RemoveAll 清理")
	}
}

func TestSubmissionHandler_Submit_InvalidRequests(
	t *testing.T,
) {
	tests := []struct {
		name string

		values map[string][]string

		// omitRequestID 为真时不补默认请求编号，用来测“完全没给 request_id”。
		omitRequestID bool

		files map[string][]submissionMultipartTestFile

		contentType string

		wantStatus int

		wantCode string
	}{
		{
			name:        "wrong_content_type",
			contentType: "application/json",
			wantStatus:  http.StatusBadRequest,
			wantCode:    "invalid_request",
		},
		{
			name:          "missing_request_id",
			omitRequestID: true,
			values:        map[string][]string{"expected_submission_version": {"0"}},
			wantStatus:    http.StatusBadRequest,
			wantCode:      "invalid_submission_request_id",
		},
		{
			name: "empty_request_id",
			values: map[string][]string{
				"request_id":                  {""},
				"expected_submission_version": {"0"},
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_submission_request_id",
		},
		{
			name: "blank_request_id",
			values: map[string][]string{
				"request_id":                  {"   "},
				"expected_submission_version": {"0"},
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_submission_request_id",
		},
		{
			name: "not_uuid_request_id",
			values: map[string][]string{
				"request_id":                  {"not-a-uuid"},
				"expected_submission_version": {"0"},
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_submission_request_id",
		},
		{
			name: "wrong_separator_positions",
			values: map[string][]string{
				"request_id":                  {"222222222-222-4222-8222-222222222222"},
				"expected_submission_version": {"0"},
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_submission_request_id",
		},
		{
			name: "non_hex_request_id",
			values: map[string][]string{
				"request_id":                  {"22222222-2222-4222-8222-22222222222z"},
				"expected_submission_version": {"0"},
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_submission_request_id",
		},
		{
			name: "duplicate_request_id",
			values: map[string][]string{
				"request_id": {
					submissionTestHandlerRequestID,
					submissionTestHandlerFormRequestID,
				},
				"expected_submission_version": {"0"},
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_request",
		},
		{
			name:       "missing_version",
			values:     map[string][]string{"content": {"answer"}},
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_request",
		},
		{
			name: "duplicate_version",
			values: map[string][]string{
				"expected_submission_version": {"0", "1"},
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_request",
		},
		{
			name: "unknown_value_field",
			values: map[string][]string{
				"expected_submission_version": {"0"},
				"object_key":                  {"forbidden"},
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_request",
		},
		{
			name:   "unknown_file_field",
			values: map[string][]string{"expected_submission_version": {"0"}},
			files: map[string][]submissionMultipartTestFile{
				"attachment": {{filename: "x.txt", contentType: "text/plain", data: []byte("x")}},
			},
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_request",
		},
		{
			name:       "non_integer_version",
			values:     map[string][]string{"expected_submission_version": {"first"}},
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_submission_version",
		},
	}

	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			serviceFake := &submissionHandlerServiceFake{}
			var request *http.Request
			switch {
			case test.contentType != "":
				request = httptest.NewRequest(
					http.MethodPost,
					"/api/v1/assignments/"+submissionTestHandlerAssignmentID+"/submissions",
					strings.NewReader("{}"),
				)
				request.Header.Set("Content-Type", test.contentType)
			case test.omitRequestID:
				request = newSubmissionMultipartRequestBody(
					t,
					test.values,
					test.files,
				)
			default:
				request = newSubmissionMultipartRequest(
					t,
					test.values,
					test.files,
				)
			}

			recorder := performSubmissionHandlerRequest(t, serviceFake, request, true)
			if recorder.Code != test.wantStatus {
				t.Fatalf("预期状态码 %d，实际为 %d：%s", test.wantStatus, recorder.Code, recorder.Body.String())
			}

			var response errorResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response.Code != test.wantCode {
				t.Fatalf("预期错误码 %s，实际为 %s", test.wantCode, response.Code)
			}
			if serviceFake.calls != 0 || serviceFake.openCalls != 0 {
				t.Fatal("请求格式无效时既不能调用业务服务，也不能打开附件")
			}
		})
	}
}

func TestSubmissionHandler_Submit_MissingContext(
	t *testing.T,
) {
	request := newSubmissionMultipartRequest(
		t,
		map[string][]string{"expected_submission_version": {"0"}},
		nil,
	)
	serviceFake := &submissionHandlerServiceFake{}
	recorder := performSubmissionHandlerRequest(t, serviceFake, request, false)

	if recorder.Code != http.StatusInternalServerError || serviceFake.calls != 0 {
		t.Fatalf("缺少用户上下文的结果不正确：%d", recorder.Code)
	}
}

func TestSubmissionHandler_Submit_ErrorMapping(
	t *testing.T,
) {
	// cleanupFailure 构造带敏感文本的补偿清理失败，用来验证日志脱敏。
	cleanupFailure := func() error {
		return errors.Join(
			service.ErrSubmissionCleanupFailed,
			errors.New(
				"delete "+submissionTestSensitiveObjectKey+
					" failed: "+submissionTestSensitiveConnection,
			),
		)
	}
	// storageFailure 构造带敏感文本的存储不可用错误。
	storageFailure := func() error {
		return errors.Join(
			service.ErrSubmissionStorageUnavailable,
			errors.New(
				"put "+submissionTestSensitiveObjectKey+
					" rejected: "+submissionTestSensitiveConnection,
			),
		)
	}

	tests := []struct {
		name string

		err error

		status int

		code string

		log submissionFailureLogExpectation
	}{
		{
			name:   "invalid_version",
			err:    service.ErrInvalidSubmissionVersion,
			status: 400,
			code:   "invalid_submission_version",
		},
		{
			name:   "forbidden",
			err:    service.ErrSubmissionForbidden,
			status: 403,
			code:   "submission_forbidden",
		},
		{
			name:   "assignment_missing",
			err:    repository.ErrAssignmentNotFound,
			status: 404,
			code:   "assignment_not_found",
		},
		{
			name:   "invalid_request_id",
			err:    service.ErrInvalidSubmissionRequestID,
			status: 400,
			code:   "invalid_submission_request_id",
		},
		{
			name:   "version_conflict",
			err:    repository.ErrSubmissionVersionConflict,
			status: 409,
			code:   "submission_version_conflict",
		},
		{
			name:   "request_conflict",
			err:    repository.ErrSubmissionRequestConflict,
			status: 409,
			code:   "submission_request_conflict",
		},
		{
			name:   "file_changed",
			err:    service.ErrSubmissionFileChanged,
			status: 409,
			code:   "submission_file_changed",
		},
		{
			name:   "deadline",
			err:    repository.ErrSubmissionDeadlinePassed,
			status: 409,
			code:   "submission_deadline_passed",
		},
		{
			name:   "too_large",
			err:    service.ErrSubmissionFileTooLarge,
			status: 413,
			code:   "submission_files_too_large",
		},
		{
			name:   "unsupported",
			err:    service.ErrUnsupportedSubmissionFileType,
			status: 415,
			code:   "unsupported_submission_file_type",
		},
		{
			// 存储不可用是已识别的 503，按卡片 8.3 不属于要写日志的四类错误，
			// 保持历史行为：不记日志。组合上清理失败后才会补一条脱敏日志。
			name:   "storage",
			err:    storageFailure(),
			status: 503,
			code:   "submission_storage_unavailable",
		},
		{
			name:   "safety_unavailable",
			err:    service.ErrSubmissionSafetyUnavailable,
			status: 503,
			code:   "submission_safety_unavailable",
			log:    submissionFailureLogExpectation{wantLog: true},
		},
		{
			name:   "commit_uncertain",
			err:    repository.ErrSubmissionCommitUncertain,
			status: 503,
			code:   "submission_result_uncertain",
			log:    submissionFailureLogExpectation{wantLog: true},
		},
		{
			name:   "internal",
			err:    errors.New("database failed"),
			status: 500,
			code:   "internal_error",
			log: submissionFailureLogExpectation{
				wantLog:          true,
				wantRawErrorText: "database failed",
			},
		},
		{
			name:   "internal_with_cleanup_failure",
			err:    errors.Join(errors.New("database failed"), cleanupFailure()),
			status: 500,
			code:   "internal_error",
			log:    submissionFailureLogExpectation{wantLog: true, wantCleanupFailed: true},
		},
		{
			// 冲突是主错误，组合了清理失败也必须保持 409，只额外记一条脱敏日志。
			name:   "request_conflict_with_cleanup_failure",
			err:    errors.Join(repository.ErrSubmissionRequestConflict, cleanupFailure()),
			status: 409,
			code:   "submission_request_conflict",
			log:    submissionFailureLogExpectation{wantLog: true, wantCleanupFailed: true},
		},
		{
			name:   "version_conflict_with_cleanup_failure",
			err:    errors.Join(repository.ErrSubmissionVersionConflict, cleanupFailure()),
			status: 409,
			code:   "submission_version_conflict",
			log:    submissionFailureLogExpectation{wantLog: true, wantCleanupFailed: true},
		},
		{
			name:   "file_changed_with_cleanup_failure",
			err:    errors.Join(service.ErrSubmissionFileChanged, cleanupFailure()),
			status: 409,
			code:   "submission_file_changed",
			log:    submissionFailureLogExpectation{wantLog: true, wantCleanupFailed: true},
		},
		{
			// 存储不可用本身不记录日志，本用例是因为组合了补偿清理失败才记录
			// 脱敏日志，并要求 cleanup_failed=true。
			name:   "storage_with_cleanup_failure",
			err:    errors.Join(storageFailure(), cleanupFailure()),
			status: 503,
			code:   "submission_storage_unavailable",
			log:    submissionFailureLogExpectation{wantLog: true, wantCleanupFailed: true},
		},
		{
			name:   "cleanup_failure_only",
			err:    cleanupFailure(),
			status: 500,
			code:   "internal_error",
			log:    submissionFailureLogExpectation{wantLog: true, wantCleanupFailed: true},
		},
	}

	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			request := newSubmissionMultipartRequest(
				t,
				map[string][]string{"expected_submission_version": {"0"}},
				nil,
			)
			serviceFake := &submissionHandlerServiceFake{err: test.err}
			core, logs := observer.New(zapcore.ErrorLevel)
			recorder := performSubmissionHandlerRequestWithLogger(
				t,
				serviceFake,
				request,
				true,
				zap.New(core),
			)

			if recorder.Code != test.status {
				t.Fatalf("预期状态码 %d，实际为 %d：%s", test.status, recorder.Code, recorder.Body.String())
			}

			var response errorResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response.Code != test.code {
				t.Fatalf("预期错误码 %s，实际为 %s", test.code, response.Code)
			}

			requireSubmissionFailureLog(t, logs, test.code, test.log)
			requireSubmissionResponseHasNoSensitiveText(t, recorder.Body.String())
		})
	}
}

func TestSubmissionHandler_GetMine(
	t *testing.T,
) {
	now := time.Date(2026, time.September, 5, 14, 0, 0, 0, time.UTC)
	score := "88.50"
	feedback := "公开评语"
	serviceFake := &submissionHandlerServiceFake{
		historyResult: &service.StudentSubmissionHistory{
			Submission: model.AssignmentSubmission{
				ID:                  "submission-id",
				AssignmentID:        submissionTestHandlerAssignmentID,
				StudentID:           submissionTestHandlerUserID,
				LatestAttemptNumber: 2,
				Version:             2,
				CreatedAt:           now,
				UpdatedAt:           now,
			},
			Attempts: []service.StudentSubmissionAttemptView{
				{
					ID:            "attempt-2",
					SubmissionID:  "submission-id",
					AttemptNumber: 2,
					Status:        model.SubmissionAttemptStatusSubmitted,
					SubmittedAt:   now,
					Version:       2,
					Attachments: []service.SubmissionAttachmentView{
						{
							ID:               "attachment-id",
							AttemptID:        "attempt-2",
							OriginalFilename: "答案.pdf",
							ContentType:      "application/pdf",
							SizeBytes:        12,
							SHA256:           strings.Repeat("b", 64),
							CreatedAt:        now,
						},
					},
				},
				{
					ID:               "attempt-1",
					SubmissionID:     "submission-id",
					AttemptNumber:    1,
					Status:           model.SubmissionAttemptStatusGraded,
					SubmittedAt:      now.Add(-time.Hour),
					Score:            &score,
					Feedback:         &feedback,
					GradedAt:         &now,
					GradePublishedAt: &now,
					Version:          3,
				},
			},
			Limit:   10,
			Offset:  2,
			Total:   5,
			HasMore: true,
		},
	}

	request := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/assignments/"+submissionTestHandlerAssignmentID+
			"/submissions/mine?limit=10&offset=2",
		nil,
	)
	recorder := performSubmissionHistoryHandlerRequest(
		t,
		serviceFake,
		request,
		true,
	)

	if recorder.Code != http.StatusOK {
		t.Fatalf("预期状态码 200，实际为 %d：%s", recorder.Code, recorder.Body.String())
	}
	if serviceFake.historyCalls != 1 ||
		serviceFake.historyLimit != 10 ||
		serviceFake.historyOffset != 2 ||
		serviceFake.userID != submissionTestHandlerUserID ||
		serviceFake.assignmentID != submissionTestHandlerAssignmentID {
		t.Fatal("学生历史处理器没有正确传递请求参数")
	}
	responseBody := recorder.Body.String()
	if strings.Contains(responseBody, "object_key") ||
		strings.Contains(responseBody, "graded_by") {
		t.Fatal("学生历史响应暴露了内部对象键或评分人")
	}

	var response struct {
		Attempts []map[string]any `json:"attempts"`

		Limit int `json:"limit"`

		Offset int `json:"offset"`

		Total int64 `json:"total"`

		HasMore bool `json:"has_more"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Attempts) != 2 {
		t.Fatalf("预期两个提交次数，实际为 %d", len(response.Attempts))
	}
	if response.Limit != 10 || response.Offset != 2 ||
		response.Total != 5 || !response.HasMore {
		t.Fatal("学生历史响应缺少正确的分页元数据")
	}
	if _, exists := response.Attempts[0]["score"]; exists {
		t.Fatal("未发布成绩字段不应出现在学生响应中")
	}
	if response.Attempts[1]["score"] != score {
		t.Fatal("已发布成绩没有正确返回")
	}
}

func TestSubmissionHandler_GetMine_InvalidPaginationAndMissingContext(
	t *testing.T,
) {
	invalidRequest := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/assignments/"+submissionTestHandlerAssignmentID+
			"/submissions/mine?limit=ten",
		nil,
	)
	serviceFake := &submissionHandlerServiceFake{}
	recorder := performSubmissionHistoryHandlerRequest(
		t,
		serviceFake,
		invalidRequest,
		true,
	)
	if recorder.Code != http.StatusBadRequest || serviceFake.historyCalls != 0 {
		t.Fatal("无效分页参数应在调用业务层前返回 400")
	}

	missingContextRequest := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/assignments/"+submissionTestHandlerAssignmentID+
			"/submissions/mine",
		nil,
	)
	recorder = performSubmissionHistoryHandlerRequest(
		t,
		serviceFake,
		missingContextRequest,
		false,
	)
	if recorder.Code != http.StatusInternalServerError ||
		serviceFake.historyCalls != 0 {
		t.Fatal("缺少用户上下文时不应调用学生历史业务服务")
	}
}

func TestSubmissionHandler_GetMine_ErrorMapping(
	t *testing.T,
) {
	tests := []struct {
		name string

		err error

		status int

		code string
	}{
		{name: "invalid_assignment", err: service.ErrInvalidAssignmentID, status: 400, code: "invalid_assignment_id"},
		{name: "invalid_pagination", err: service.ErrInvalidAssignmentPagination, status: 400, code: "invalid_pagination"},
		{name: "forbidden", err: service.ErrSubmissionForbidden, status: 403, code: "submission_history_forbidden"},
		{name: "missing", err: repository.ErrSubmissionNotFound, status: 404, code: "submission_not_found"},
		{name: "internal", err: errors.New("query failed"), status: 500, code: "internal_error"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(
				http.MethodGet,
				"/api/v1/assignments/"+submissionTestHandlerAssignmentID+
					"/submissions/mine",
				nil,
			)
			serviceFake := &submissionHandlerServiceFake{historyErr: test.err}
			recorder := performSubmissionHistoryHandlerRequest(
				t,
				serviceFake,
				request,
				true,
			)
			if recorder.Code != test.status {
				t.Fatalf("预期状态码 %d，实际为 %d", test.status, recorder.Code)
			}

			var response errorResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response.Code != test.code {
				t.Fatalf("预期错误码 %s，实际为 %s", test.code, response.Code)
			}
		})
	}
}

func TestSubmissionHandler_ManagedQueries(
	t *testing.T,
) {
	now := time.Date(2026, time.September, 6, 1, 0, 0, 0, time.UTC)
	score := "92.00"
	feedback := "完整评语"
	graderID := submissionTestHandlerUserID
	submissionID := "44444444-4444-4444-8444-444444444444"
	attemptID := "55555555-5555-4555-8555-555555555555"
	attempt := service.ManagedSubmissionAttemptView{
		ID:            attemptID,
		SubmissionID:  submissionID,
		AttemptNumber: 1,
		Content:       submissionStringPointerForHandler("完整答案"),
		Status:        model.SubmissionAttemptStatusGraded,
		SubmittedAt:   now,
		Score:         &score,
		Feedback:      &feedback,
		GradedBy:      &graderID,
		GradedAt:      &now,
		Version:       2,
		Attachments: []service.SubmissionAttachmentView{
			{
				ID:               "attachment-id",
				AttemptID:        attemptID,
				OriginalFilename: "答案.pdf",
				ContentType:      "application/pdf",
				SizeBytes:        12,
				SHA256:           strings.Repeat("d", 64),
				CreatedAt:        now,
			},
		},
	}
	serviceFake := &submissionHandlerServiceFake{
		managedList: &service.ManagedSubmissionListPage{
			Items: []service.ManagedSubmissionListItem{
				{
					SubmissionID:        submissionID,
					StudentID:           "student-id",
					StudentUsername:     "student_name",
					SubmissionVersion:   1,
					LatestAttemptNumber: 1,
					LatestAttemptID:     attemptID,
					LatestSubmittedAt:   now,
					LatestAttemptStatus: model.SubmissionAttemptStatusGraded,
					Score:               &score,
					AttachmentCount:     1,
				},
			},
			Limit:   10,
			Offset:  1,
			Total:   3,
			HasMore: true,
		},
		managedHistoryResult: &service.ManagedSubmissionHistoryView{
			Submission: model.AssignmentSubmission{
				ID:                  submissionID,
				AssignmentID:        submissionTestHandlerAssignmentID,
				StudentID:           "student-id",
				LatestAttemptNumber: 1,
				Version:             1,
			},
			Attempts: []service.ManagedSubmissionAttemptView{attempt},
			Limit:    service.DefaultAssignmentListLimit,
			Offset:   0,
			Total:    2,
			HasMore:  true,
		},
		managedDetailResult: &service.ManagedSubmissionAttemptDetailView{
			Submission: model.AssignmentSubmission{
				ID:           submissionID,
				AssignmentID: submissionTestHandlerAssignmentID,
				StudentID:    "student-id",
				Version:      1,
			},
			Attempt: attempt,
		},
	}

	tests := []struct {
		name string

		path string

		wantCall func(*submissionHandlerServiceFake) bool
	}{
		{
			name: "作业提交列表",
			path: "/api/v1/assignments/" + submissionTestHandlerAssignmentID +
				"/submissions?limit=10&offset=1",
			wantCall: func(fake *submissionHandlerServiceFake) bool {
				return fake.managedListCalls == 1 &&
					fake.assignmentID == submissionTestHandlerAssignmentID &&
					fake.historyLimit == 10 && fake.historyOffset == 1
			},
		},
		{
			name: "逻辑提交历史",
			path: "/api/v1/submissions/" + submissionID + "/attempts",
			wantCall: func(fake *submissionHandlerServiceFake) bool {
				return fake.managedHistoryCalls == 1 && fake.resourceID == submissionID
			},
		},
		{
			name: "单次提交详情",
			path: "/api/v1/submission-attempts/" + attemptID,
			wantCall: func(fake *submissionHandlerServiceFake) bool {
				return fake.managedDetailCalls == 1 && fake.resourceID == attemptID
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, test.path, nil)
			recorder := performManagedSubmissionHandlerRequest(
				t,
				serviceFake,
				request,
				true,
			)
			if recorder.Code != http.StatusOK {
				t.Fatalf("预期状态码 200，实际为 %d：%s", recorder.Code, recorder.Body.String())
			}
			if !test.wantCall(serviceFake) {
				t.Fatal("管理端处理器没有正确传递请求参数")
			}
			if strings.Contains(recorder.Body.String(), "object_key") ||
				strings.Contains(recorder.Body.String(), "private/object/key") {
				t.Fatal("管理端响应不应暴露对象键")
			}
			if test.name != "单次提交详情" {
				var pagination struct {
					Total int64 `json:"total"`

					HasMore bool `json:"has_more"`
				}
				if err := json.Unmarshal(recorder.Body.Bytes(), &pagination); err != nil {
					t.Fatal(err)
				}
				if pagination.Total == 0 || !pagination.HasMore {
					t.Fatal("管理端分页响应缺少 total 或 has_more")
				}
			}
		})
	}
}

func TestSubmissionHandler_ManagedQueries_ErrorMapping(
	t *testing.T,
) {
	submissionID := "44444444-4444-4444-8444-444444444444"
	tests := []struct {
		name string

		err error

		status int

		code string
	}{
		{name: "无权限", err: service.ErrSubmissionManagementForbidden, status: 403, code: "submission_management_forbidden"},
		{name: "提交不存在", err: repository.ErrSubmissionNotFound, status: 404, code: "submission_not_found"},
		{name: "内部错误", err: errors.New("query failed"), status: 500, code: "internal_error"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			serviceFake := &submissionHandlerServiceFake{managedHistoryErr: test.err}
			request := httptest.NewRequest(
				http.MethodGet,
				"/api/v1/submissions/"+submissionID+"/attempts",
				nil,
			)
			recorder := performManagedSubmissionHandlerRequest(
				t,
				serviceFake,
				request,
				true,
			)
			if recorder.Code != test.status {
				t.Fatalf("预期状态码 %d，实际为 %d", test.status, recorder.Code)
			}

			var response errorResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response.Code != test.code {
				t.Fatalf("预期错误码 %s，实际为 %s", test.code, response.Code)
			}
		})
	}
}

func TestSubmissionHandler_GradeAttempt_DistinguishesOptionalFields(
	t *testing.T,
) {
	attemptID := "55555555-5555-4555-8555-555555555555"
	result := &service.ManagedSubmissionAttemptDetailView{
		Submission: model.AssignmentSubmission{ID: "submission-id"},
		Attempt: service.ManagedSubmissionAttemptView{
			ID:      attemptID,
			Status:  model.SubmissionAttemptStatusGraded,
			Version: 2,
		},
	}
	tests := []struct {
		name string

		body string

		verify func(service.GradeSubmissionAttemptInput) bool
	}{
		{
			name: "显式空分数和未提供评语",
			body: `{"expected_version":1,"score":null}`,
			verify: func(input service.GradeSubmissionAttemptInput) bool {
				return input.ScoreProvided && input.Score == nil &&
					!input.FeedbackProvided && input.Feedback == nil
			},
		},
		{
			name: "具体分数和显式空评语",
			body: `{"expected_version":1,"score":"0","feedback":null}`,
			verify: func(input service.GradeSubmissionAttemptInput) bool {
				return input.ScoreProvided && input.Score != nil &&
					*input.Score == "0" && input.FeedbackProvided &&
					input.Feedback == nil
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			serviceFake := &submissionHandlerServiceFake{gradeResult: result}
			request := httptest.NewRequest(
				http.MethodPut,
				"/api/v1/submission-attempts/"+attemptID+"/grade",
				strings.NewReader(test.body),
			)
			request.Header.Set("Content-Type", "application/json")
			recorder := performManagedSubmissionHandlerRequest(
				t,
				serviceFake,
				request,
				true,
			)

			if recorder.Code != http.StatusOK || serviceFake.gradeCalls != 1 ||
				serviceFake.resourceID != attemptID ||
				!test.verify(serviceFake.gradeInput) {
				t.Fatalf("评分三态字段传递不正确：%d %+v", recorder.Code, serviceFake.gradeInput)
			}
		})
	}
}

func TestSubmissionHandler_GradeAttempt_InvalidRequestAndConflict(
	t *testing.T,
) {
	attemptID := "55555555-5555-4555-8555-555555555555"
	invalidBodies := []string{
		`{"score":"80"}`,
		`{"expected_version":1,"score":80}`,
		`null`,
	}
	for _, body := range invalidBodies {
		serviceFake := &submissionHandlerServiceFake{}
		request := httptest.NewRequest(
			http.MethodPut,
			"/api/v1/submission-attempts/"+attemptID+"/grade",
			strings.NewReader(body),
		)
		request.Header.Set("Content-Type", "application/json")
		recorder := performManagedSubmissionHandlerRequest(
			t,
			serviceFake,
			request,
			true,
		)
		if recorder.Code != http.StatusBadRequest || serviceFake.gradeCalls != 0 {
			t.Fatal("无效评分请求应在调用业务层前返回 400")
		}
	}

	serviceFake := &submissionHandlerServiceFake{
		gradeErr: repository.ErrSubmissionGradeConflict,
	}
	request := httptest.NewRequest(
		http.MethodPut,
		"/api/v1/submission-attempts/"+attemptID+"/grade",
		strings.NewReader(`{"expected_version":1,"score":"80"}`),
	)
	request.Header.Set("Content-Type", "application/json")
	recorder := performManagedSubmissionHandlerRequest(
		t,
		serviceFake,
		request,
		true,
	)
	if recorder.Code != http.StatusConflict {
		t.Fatalf("评分版本冲突应返回 409，实际为 %d", recorder.Code)
	}
}

func TestSubmissionHandler_PublishGrades(
	t *testing.T,
) {
	serviceFake := &submissionHandlerServiceFake{publishCount: 3}
	request := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/assignments/"+submissionTestHandlerAssignmentID+
			"/grades/publish",
		nil,
	)
	recorder := performManagedSubmissionHandlerRequest(
		t,
		serviceFake,
		request,
		true,
	)
	if recorder.Code != http.StatusOK || serviceFake.publishCalls != 1 ||
		serviceFake.assignmentID != submissionTestHandlerAssignmentID {
		t.Fatalf("批量发布处理器调用不正确：%d", recorder.Code)
	}

	var response publishAssignmentGradesResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.PublishedCount != 3 {
		t.Fatalf("预期发布数量 3，实际为 %d", response.PublishedCount)
	}
}

func TestSubmissionHandler_PublishGrades_ErrorMapping(
	t *testing.T,
) {
	serviceFake := &submissionHandlerServiceFake{
		publishErr: repository.ErrGradePublicationConflict,
	}
	request := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/assignments/"+submissionTestHandlerAssignmentID+
			"/grades/publish",
		nil,
	)
	recorder := performManagedSubmissionHandlerRequest(
		t,
		serviceFake,
		request,
		true,
	)
	if recorder.Code != http.StatusConflict {
		t.Fatalf("发布状态冲突应返回 409，实际为 %d", recorder.Code)
	}
}

func TestSubmissionHandler_DownloadAttachment(
	t *testing.T,
) {
	attachmentID := "88888888-8888-4888-8888-888888888888"
	downloadURL := "https://storage.test/private-signed-url"
	serviceFake := &submissionHandlerServiceFake{
		downloadResult: &service.AuthorizedAttachmentDownload{URL: downloadURL},
	}
	request := httptest.NewRequest(
		http.MethodGet,
		"/api/v1/submission-attachments/"+attachmentID+"/download",
		nil,
	)
	recorder := performManagedSubmissionHandlerRequest(
		t,
		serviceFake,
		request,
		true,
	)
	if recorder.Code != http.StatusFound ||
		recorder.Header().Get("Location") != downloadURL ||
		serviceFake.downloadCalls != 1 ||
		serviceFake.resourceID != attachmentID {
		t.Fatalf("附件下载跳转不正确：%d %s", recorder.Code, recorder.Header().Get("Location"))
	}
}

func TestSubmissionHandler_DownloadAttachment_ErrorMapping(
	t *testing.T,
) {
	attachmentID := "88888888-8888-4888-8888-888888888888"
	tests := []struct {
		name string

		err error

		status int
	}{
		{name: "无权限", err: service.ErrSubmissionAttachmentDownloadForbidden, status: 403},
		{name: "元数据不存在", err: repository.ErrSubmissionAttachmentNotFound, status: 404},
		{name: "对象不存在", err: service.ErrSubmissionAttachmentObjectMissing, status: 500},
		{name: "存储不可用", err: service.ErrSubmissionStorageUnavailable, status: 503},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			serviceFake := &submissionHandlerServiceFake{downloadErr: test.err}
			request := httptest.NewRequest(
				http.MethodGet,
				"/api/v1/submission-attachments/"+attachmentID+"/download",
				nil,
			)
			recorder := performManagedSubmissionHandlerRequest(
				t,
				serviceFake,
				request,
				true,
			)
			if recorder.Code != test.status ||
				recorder.Header().Get("Location") != "" {
				t.Fatalf("附件下载错误映射不正确：%d", recorder.Code)
			}
		})
	}
}

const (
	submissionTestHandlerUserID = "11111111-1111-4111-8111-111111111111"

	submissionTestHandlerAssignmentID = "33333333-3333-4333-8333-333333333333"

	// submissionTestHandlerRequestID 是业务层返回的权威请求编号。
	submissionTestHandlerRequestID = "22222222-2222-4222-8222-222222222222"

	// submissionTestHandlerFormRequestID 是表单里给的请求编号，故意与权威值不同：
	// 响应里的 request_id 必须来自数据库结果，不能回显表单原值。
	submissionTestHandlerFormRequestID = "44444444-4444-4444-8444-444444444444"

	submissionHandlerSubmissionID = "submission-id"

	submissionHandlerAttemptID = "attempt-id"
)

// 提交响应与失败日志都不允许出现下面的内容。
const (
	submissionTestSensitiveObjectKey = "submissions/private-object-key"

	submissionTestSensitiveConnection = "postgres://user:password@localhost/database"

	submissionTestSensitiveFingerprint = "request-fingerprint-secret"
)

// submissionHandlerRequestFingerprint 返回夹具里故意放进结果的 32 字节指纹。
func submissionHandlerRequestFingerprint() []byte {
	return bytes.Repeat([]byte{0x5a}, 32)
}

// submissionTestResponseForbiddenMarkers 列出响应体里必须缺席的内容。
func submissionTestResponseForbiddenMarkers() []string {
	return []string{
		submissionTestSensitiveObjectKey,
		submissionTestSensitiveConnection,
		submissionTestSensitiveFingerprint,
		"request_fingerprint",
		"object_key",
		base64.StdEncoding.EncodeToString(submissionHandlerRequestFingerprint()),
	}
}

// submissionTestLogForbiddenMarkers 列出失败日志里必须缺席的内容。
func submissionTestLogForbiddenMarkers() []string {
	return []string{
		submissionTestSensitiveObjectKey,
		submissionTestSensitiveConnection,
		submissionTestSensitiveFingerprint,
		"答案.pdf",
		submissionTestHandlerRequestID,
		submissionTestHandlerFormRequestID,
	}
}

// submissionHandlerRequestResultFixture 构造一次稳定的幂等提交结果。
//
// 结果里故意带上对象键和请求指纹，响应与日志都必须把它们挡在外面。
func submissionHandlerRequestResultFixture(
	content string,
	replayed bool,
) *repository.SubmissionRequestResult {
	now := time.Date(2026, time.September, 5, 13, 0, 0, 0, time.UTC)

	return &repository.SubmissionRequestResult{
		Request: model.AssignmentSubmissionRequest{
			RequestID:          submissionTestHandlerRequestID,
			RequestFingerprint: submissionHandlerRequestFingerprint(),
			AttemptID:          submissionHandlerAttemptID,
			CreatedAt:          now,
		},
		Submission: model.AssignmentSubmission{
			ID:                  submissionHandlerSubmissionID,
			AssignmentID:        submissionTestHandlerAssignmentID,
			StudentID:           submissionTestHandlerUserID,
			LatestAttemptNumber: 1,
			Version:             1,
			CreatedAt:           now,
			UpdatedAt:           now,
		},
		Attempt: model.AssignmentSubmissionAttempt{
			ID:            submissionHandlerAttemptID,
			SubmissionID:  submissionHandlerSubmissionID,
			AttemptNumber: 1,
			Content:       &content,
			Status:        model.SubmissionAttemptStatusSubmitted,
			SubmittedAt:   now,
			Version:       1,
			CreatedAt:     now,
			UpdatedAt:     now,
		},
		Attachments: []model.SubmissionAttachment{
			{
				ID:               "attachment-id",
				AttemptID:        submissionHandlerAttemptID,
				OriginalFilename: "答案.pdf",
				ObjectKey:        submissionTestSensitiveObjectKey,
				ContentType:      "application/pdf",
				SizeBytes:        12,
				SHA256:           strings.Repeat("a", 64),
				CreatedAt:        now,
			},
		},
		Replayed: replayed,
	}
}

// decodeSubmissionResponse 解析成功响应体。
func decodeSubmissionResponse(
	t *testing.T,
	recorder *httptest.ResponseRecorder,
) map[string]any {
	t.Helper()

	var payload map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("提交响应不是合法 JSON：%v", err)
	}

	return payload
}

// requireSubmissionResponseShape 固定成功响应的顶层字段集合与两个新字段取值。
func requireSubmissionResponseShape(
	t *testing.T,
	payload map[string]any,
	wantRequestID string,
	wantReplayed bool,
) {
	t.Helper()

	wantKeys := []string{
		"id",
		"assignment_id",
		"student_id",
		"request_id",
		"replayed",
		"latest_attempt_number",
		"version",
		"attempt",
		"created_at",
		"updated_at",
	}
	if len(payload) != len(wantKeys) {
		t.Fatalf("提交响应顶层字段集合不正确：%v", payload)
	}
	for _, key := range wantKeys {
		if _, ok := payload[key]; !ok {
			t.Fatalf("提交响应缺少字段 %s：%v", key, payload)
		}
	}
	if payload["request_id"] != wantRequestID {
		t.Fatalf("提交响应的请求编号必须来自数据库结果：%v", payload["request_id"])
	}
	if payload["replayed"] != wantReplayed {
		t.Fatalf(
			"提交响应必须显式给出 replayed=%v，实际为 %v",
			wantReplayed,
			payload["replayed"],
		)
	}
}

// requireSubmissionFileOpenedTwice 断言每个附件都被打开两次并读到相同字节。
func requireSubmissionFileOpenedTwice(
	t *testing.T,
	serviceFake *submissionHandlerServiceFake,
	wantContents []string,
) {
	t.Helper()

	wantOpens := 2 * len(wantContents)
	if serviceFake.openCalls != wantOpens || serviceFake.closeCalls != wantOpens {
		t.Fatalf(
			"每个附件必须打开并关闭两次：打开 %d 次，关闭 %d 次",
			serviceFake.openCalls,
			serviceFake.closeCalls,
		)
	}
	if len(serviceFake.openedFiles) != wantOpens {
		t.Fatalf("读取到的附件份数不正确：%d", len(serviceFake.openedFiles))
	}
	for _, err := range serviceFake.openErrs {
		if err != nil {
			t.Fatalf("重复打开附件不得报错：%v", err)
		}
	}

	for index, want := range wantContents {
		first := serviceFake.openedFiles[2*index]
		second := serviceFake.openedFiles[2*index+1]
		if string(first) != want || string(second) != want {
			t.Fatalf("附件内容不正确：%q / %q", first, second)
		}
		if !bytes.Equal(first, second) {
			t.Fatal("同一个附件两次打开读到的字节必须一致")
		}
	}
}

// requireSubmissionResponseHasNoSensitiveText 断言响应体没有带出内部内容。
func requireSubmissionResponseHasNoSensitiveText(
	t *testing.T,
	body string,
) {
	t.Helper()

	for _, marker := range submissionTestResponseForbiddenMarkers() {
		if strings.Contains(body, marker) {
			t.Fatalf("提交响应泄露了 %q：%s", marker, body)
		}
	}
}

// submissionFailureLogExpectation 描述一次提交失败应当写出的日志。
type submissionFailureLogExpectation struct {
	wantLog bool

	wantCleanupFailed bool

	// wantRawErrorText 非空表示日志必须保留原始错误文本，只用于未识别的内部错误。
	wantRawErrorText string
}

// requireSubmissionFailureLog 断言失败日志的稳定字段与脱敏边界。
func requireSubmissionFailureLog(
	t *testing.T,
	logs *observer.ObservedLogs,
	wantCode string,
	expectation submissionFailureLogExpectation,
) {
	t.Helper()

	entries := logs.All()
	if !expectation.wantLog {
		if len(entries) != 0 {
			t.Fatalf("不需要记录的失败写入了日志：%v", entries)
		}
		return
	}
	if len(entries) != 1 {
		t.Fatalf("预期恰好一条失败日志，实际 %d 条", len(entries))
	}

	entry := entries[0]
	if entry.Level != zapcore.ErrorLevel {
		t.Fatalf("失败日志必须是错误级别：%v", entry.Level)
	}

	fields := entry.ContextMap()
	if fields["error_code"] != wantCode {
		t.Fatalf("失败日志必须带稳定错误码 %s：%v", wantCode, fields)
	}
	if fields["cleanup_failed"] != expectation.wantCleanupFailed {
		t.Fatalf("失败日志的 cleanup_failed 不正确：%v", fields)
	}

	rawError, hasRawError := fields["error"]
	if expectation.wantRawErrorText == "" {
		if hasRawError {
			t.Fatalf("已识别错误的日志不得带原始错误文本：%v", fields)
		}
	} else if !hasRawError ||
		!strings.Contains(fmt.Sprint(rawError), expectation.wantRawErrorText) {
		t.Fatalf("未识别错误应保留原始错误文本：%v", fields)
	}

	rendered := entry.Message + fmt.Sprint(fields)
	for _, marker := range submissionTestLogForbiddenMarkers() {
		if strings.Contains(rendered, marker) {
			t.Fatalf("失败日志泄露了 %q：%s", marker, rendered)
		}
	}
}

type submissionHandlerServiceFake struct {
	userID string

	assignmentID string

	input service.SubmitAssignmentIdempotentInput

	result *repository.SubmissionRequestResult

	err error

	calls int

	openCalls int

	openedFiles [][]byte

	openErrs []error

	closeCalls int

	historyResult *service.StudentSubmissionHistory

	historyErr error

	historyCalls int

	historyLimit int

	historyOffset int

	managedList *service.ManagedSubmissionListPage

	managedListErr error

	managedListCalls int

	managedHistoryResult *service.ManagedSubmissionHistoryView

	managedHistoryErr error

	managedHistoryCalls int

	managedDetailResult *service.ManagedSubmissionAttemptDetailView

	managedDetailErr error

	managedDetailCalls int

	resourceID string

	gradeResult *service.ManagedSubmissionAttemptDetailView

	gradeErr error

	gradeCalls int

	gradeInput service.GradeSubmissionAttemptInput

	publishCount int64

	publishErr error

	publishCalls int

	downloadResult *service.AuthorizedAttachmentDownload

	downloadErr error

	downloadCalls int
}

func (f *submissionHandlerServiceFake) SubmitAssignmentIdempotent(
	_ context.Context,
	userID string,
	assignmentID string,
	input service.SubmitAssignmentIdempotentInput,
) (*repository.SubmissionRequestResult, error) {
	f.calls++
	f.userID = userID
	f.assignmentID = assignmentID
	f.input = input

	// 幂等业务入口会在一次调用里打开同一个附件两次：第一次算请求指纹，
	// 第二次上传并核对。替身按同样方式各打开两次，只固定多部分适配边界，
	// 不在替身里复刻任务 10 的指纹、上传或清理算法。
	for index := range input.Files {
		f.openSubmissionFileTwice(input.Files[index].Open)
	}

	return f.result, f.err
}

// openSubmissionFileTwice 连续两次打开并完整读取同一个附件，记录两次内容、
// 错误与关闭次数，用来证明处理器传出的打开函数可以重复调用。
func (f *submissionHandlerServiceFake) openSubmissionFileTwice(
	open func() (io.ReadCloser, error),
) {
	for attempt := 0; attempt < 2; attempt++ {
		f.openCalls++

		opened, err := open()
		if err != nil {
			f.openErrs = append(f.openErrs, err)
			continue
		}

		data, readErr := io.ReadAll(opened)
		f.openedFiles = append(f.openedFiles, data)
		f.openErrs = append(f.openErrs, readErr)

		f.closeCalls++
		if closeErr := opened.Close(); closeErr != nil {
			f.openErrs = append(f.openErrs, closeErr)
		}
	}
}

func (f *submissionHandlerServiceFake) GetMySubmissionHistory(
	_ context.Context,
	userID string,
	assignmentID string,
	limit int,
	offset int,
) (*service.StudentSubmissionHistory, error) {
	f.historyCalls++
	f.userID = userID
	f.assignmentID = assignmentID
	f.historyLimit = limit
	f.historyOffset = offset
	return f.historyResult, f.historyErr
}

func (f *submissionHandlerServiceFake) ListAssignmentSubmissions(
	_ context.Context,
	userID string,
	assignmentID string,
	limit int,
	offset int,
) (*service.ManagedSubmissionListPage, error) {
	f.managedListCalls++
	f.userID = userID
	f.assignmentID = assignmentID
	f.historyLimit = limit
	f.historyOffset = offset
	return f.managedList, f.managedListErr
}

func (f *submissionHandlerServiceFake) GetSubmissionAttempts(
	_ context.Context,
	userID string,
	submissionID string,
	limit int,
	offset int,
) (*service.ManagedSubmissionHistoryView, error) {
	f.managedHistoryCalls++
	f.userID = userID
	f.resourceID = submissionID
	f.historyLimit = limit
	f.historyOffset = offset
	return f.managedHistoryResult, f.managedHistoryErr
}

func (f *submissionHandlerServiceFake) GetSubmissionAttempt(
	_ context.Context,
	userID string,
	attemptID string,
) (*service.ManagedSubmissionAttemptDetailView, error) {
	f.managedDetailCalls++
	f.userID = userID
	f.resourceID = attemptID
	return f.managedDetailResult, f.managedDetailErr
}

func (f *submissionHandlerServiceFake) GradeSubmissionAttempt(
	_ context.Context,
	userID string,
	attemptID string,
	input service.GradeSubmissionAttemptInput,
) (*service.ManagedSubmissionAttemptDetailView, error) {
	f.gradeCalls++
	f.userID = userID
	f.resourceID = attemptID
	f.gradeInput = input
	return f.gradeResult, f.gradeErr
}

func (f *submissionHandlerServiceFake) PublishAssignmentGrades(
	_ context.Context,
	userID string,
	assignmentID string,
) (int64, error) {
	f.publishCalls++
	f.userID = userID
	f.assignmentID = assignmentID
	return f.publishCount, f.publishErr
}

func (f *submissionHandlerServiceFake) AuthorizeAttachmentDownload(
	_ context.Context,
	userID string,
	attachmentID string,
) (*service.AuthorizedAttachmentDownload, error) {
	f.downloadCalls++
	f.userID = userID
	f.resourceID = attachmentID
	return f.downloadResult, f.downloadErr
}

type submissionMultipartTestFile struct {
	filename string

	contentType string

	data []byte
}

func newSubmissionMultipartRequest(
	t *testing.T,
	values map[string][]string,
	files map[string][]submissionMultipartTestFile,
) *http.Request {
	t.Helper()

	// 只在调用方完全没有给出 request_id 键时补一个合法编号；调用方显式给出的
	// 空值、重复值或非法值一律原样保留，否则缺失与非法编号用例会测到错误路径。
	withDefaults := make(map[string][]string, len(values)+1)
	for key, entries := range values {
		withDefaults[key] = entries
	}
	if _, provided := withDefaults["request_id"]; !provided {
		withDefaults["request_id"] = []string{submissionTestHandlerRequestID}
	}

	return newSubmissionMultipartRequestBody(t, withDefaults, files)
}

// newSubmissionMultipartRequestBody 严格按调用方给出的字段构造请求，不补任何默认值。
func newSubmissionMultipartRequestBody(
	t *testing.T,
	values map[string][]string,
	files map[string][]submissionMultipartTestFile,
) *http.Request {
	t.Helper()

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)

	for key, entries := range values {
		for _, value := range entries {
			if err := writer.WriteField(key, value); err != nil {
				t.Fatal(err)
			}
		}
	}

	for fieldName, entries := range files {
		for _, file := range entries {
			header := make(textproto.MIMEHeader)
			header.Set(
				"Content-Disposition",
				`form-data; name="`+fieldName+`"; filename="`+file.filename+`"`,
			)
			header.Set("Content-Type", file.contentType)
			part, err := writer.CreatePart(header)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := part.Write(file.data); err != nil {
				t.Fatal(err)
			}
		}
	}

	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/assignments/"+submissionTestHandlerAssignmentID+"/submissions",
		&body,
	)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	return request
}

// submissionFillerReader 持续产出固定字节，用来流式构造超限请求体。
//
// 这样构造请求不需要预分配 105 MiB 切片：MaxBytesReader 读满上限就会停止，
// 整个测试的内存占用与常量同阶。
type submissionFillerReader struct{}

func (submissionFillerReader) Read(buffer []byte) (int, error) {
	for index := range buffer {
		buffer[index] = 'a'
	}

	return len(buffer), nil
}

// newSubmissionOversizedRequest 流式构造一个刚好超过请求体上限的多部分请求。
func newSubmissionOversizedRequest(t *testing.T) *http.Request {
	t.Helper()

	var preamble bytes.Buffer
	writer := multipart.NewWriter(&preamble)
	header := make(textproto.MIMEHeader)
	header.Set(
		"Content-Disposition",
		`form-data; name="files"; filename="oversized.bin"`,
	)
	header.Set("Content-Type", "application/octet-stream")
	if _, err := writer.CreatePart(header); err != nil {
		t.Fatal(err)
	}

	// 故意不写结束边界：解析器会一直读到请求体上限。
	body := io.MultiReader(
		bytes.NewReader(preamble.Bytes()),
		io.LimitReader(submissionFillerReader{}, maxSubmissionRequestSize),
	)

	request := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/assignments/"+submissionTestHandlerAssignmentID+"/submissions",
		body,
	)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	return request
}

func performSubmissionHandlerRequest(
	t *testing.T,
	serviceFake SubmissionService,
	request *http.Request,
	withUserContext bool,
) *httptest.ResponseRecorder {
	t.Helper()

	return performSubmissionHandlerRequestWithLogger(
		t,
		serviceFake,
		request,
		withUserContext,
		zap.NewNop(),
	)
}

// performSubmissionHandlerRequestWithLogger 与 performSubmissionHandlerRequest
// 相同，但使用调用方给出的记录器，便于用日志观察器断言失败日志。
func performSubmissionHandlerRequestWithLogger(
	t *testing.T,
	serviceFake SubmissionService,
	request *http.Request,
	withUserContext bool,
	logger *zap.Logger,
) *httptest.ResponseRecorder {
	t.Helper()

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	handler := NewSubmissionHandler(serviceFake, logger)
	engine.POST(
		"/api/v1/assignments/:assignment_id/submissions",
		func(c *gin.Context) {
			if withUserContext {
				c.Set(middleware.ContextUserID, submissionTestHandlerUserID)
			}
			handler.Submit(c)
		},
	)
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	return recorder
}

func performSubmissionHistoryHandlerRequest(
	t *testing.T,
	serviceFake SubmissionService,
	request *http.Request,
	withUserContext bool,
) *httptest.ResponseRecorder {
	t.Helper()

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	handler := NewSubmissionHandler(serviceFake, zap.NewNop())
	engine.GET(
		"/api/v1/assignments/:assignment_id/submissions/mine",
		func(c *gin.Context) {
			if withUserContext {
				c.Set(middleware.ContextUserID, submissionTestHandlerUserID)
			}
			handler.GetMine(c)
		},
	)

	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	return recorder
}

func performManagedSubmissionHandlerRequest(
	t *testing.T,
	serviceFake SubmissionService,
	request *http.Request,
	withUserContext bool,
) *httptest.ResponseRecorder {
	t.Helper()

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	handler := NewSubmissionHandler(serviceFake, zap.NewNop())
	withContext := func(next gin.HandlerFunc) gin.HandlerFunc {
		return func(c *gin.Context) {
			if withUserContext {
				c.Set(middleware.ContextUserID, submissionTestHandlerUserID)
			}
			next(c)
		}
	}
	engine.GET(
		"/api/v1/assignments/:assignment_id/submissions",
		withContext(handler.ListByAssignment),
	)
	engine.GET(
		"/api/v1/submissions/:submission_id/attempts",
		withContext(handler.ListAttempts),
	)
	engine.GET(
		"/api/v1/submission-attempts/:attempt_id",
		withContext(handler.GetAttempt),
	)
	engine.PUT(
		"/api/v1/submission-attempts/:attempt_id/grade",
		withContext(handler.GradeAttempt),
	)
	engine.POST(
		"/api/v1/assignments/:assignment_id/grades/publish",
		withContext(handler.PublishGrades),
	)
	engine.GET(
		"/api/v1/submission-attachments/:attachment_id/download",
		withContext(handler.DownloadAttachment),
	)

	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	return recorder
}

func submissionStringPointerForHandler(value string) *string {
	return &value
}
