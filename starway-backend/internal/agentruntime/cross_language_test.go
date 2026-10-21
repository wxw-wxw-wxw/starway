package agentruntime

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// 任务 14：双向同源跨语言黄金。
//
// 同源向量清单 testdata/cross_language_vectors.json 由两端共用：
//  1. Go 编码/取原始载荷 → Python 正式契约校验 → 回传事实给 Go 对账；
//  2. Python 正式契约编码请求/事件（含真实 RuntimeStreamService）→ Go 实际
//     解码与完整流校验 → 对账结果、正文、模式与元数据。
//
// 缺解释器是阻塞（不打 Skip，不伪造静态通过）。

const (
	crossLanguageVectorsPath = "testdata/cross_language_vectors.json"

	crossLanguageProbePath = "../../../starway-agent/tests/cross_language_probe.py"

	crossLanguagePythonRoot = "../../../starway-agent"
)

type crossLanguageVectorFile struct {
	ProtocolVersion string               `json:"protocol_version"`
	Requests        []crossLanguageReq   `json:"requests"`
	Streams         []crossLanguageStream `json:"streams"`
}

type crossLanguageReq struct {
	Name    string          `json:"name"`
	Valid   bool            `json:"valid"`
	Payload json.RawMessage `json:"payload"`
}

type crossLanguageStream struct {
	Name    string            `json:"name"`
	Request string            `json:"request"`
	Valid   bool              `json:"valid"`
	Expect  map[string]string `json:"expect"`
	Events  []json.RawMessage `json:"events"`
}

func crossLanguageProbePython(t *testing.T) string {
	t.Helper()

	if value := os.Getenv("TASK14_PYTHON"); value != "" {
		if _, err := os.Stat(value); err == nil {
			return value
		}
	}

	for _, candidate := range []string{
		"D:/computer/project/starway-agent/.venv/Scripts/python.exe",
		os.Getenv("TEST_PYTHON_EXECUTABLE"),
	} {
		if candidate != "" {
			if _, err := os.Stat(candidate); err == nil {
				return candidate
			}
		}
	}

	t.Fatal("缺少 Python 解释器：跨语言黄金是阻塞项，不用 Skip 伪造通过")
	return ""
}

func loadCrossLanguageVectors(t *testing.T) crossLanguageVectorFile {
	t.Helper()

	data, err := os.ReadFile(crossLanguageVectorsPath)
	if err != nil {
		t.Fatal(err)
	}

	var vectors crossLanguageVectorFile
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}

	if vectors.ProtocolVersion != ContractVersion {
		t.Fatalf("向量协议版本 %s 与当前 %s 不一致",
			vectors.ProtocolVersion, ContractVersion)
	}

	return vectors
}

func crossLanguageAbs(t *testing.T, path string) string {
	t.Helper()

	absolute, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}

	return absolute
}

type crossLanguageProbeResult struct {
	Index  int             `json:"index"`
	Valid  bool            `json:"valid"`
	Fact   json.RawMessage `json:"fact"`
	Reason string          `json:"reason"`
}

// runPythonValidate 把请求/事件交给 Python 正式契约校验。
func runPythonValidate(
	t *testing.T,
	records []map[string]any,
) []crossLanguageProbeResult {
	t.Helper()

	python := crossLanguageProbePython(t)

	var input bytes.Buffer
	for _, record := range records {
		encoded, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		input.Write(encoded)
		input.WriteByte('\n')
	}

	command := exec.Command(
		python,
		crossLanguageAbs(t, crossLanguageProbePath),
		"validate",
	)
	command.Dir = crossLanguageAbs(t, crossLanguagePythonRoot)
	command.Stdin = &input

	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr

	if err := command.Run(); err != nil {
		t.Fatalf("Python validate 失败：%v\n%s", err, stderr.String())
	}

	var results []crossLanguageProbeResult
	scanner := bufio.NewScanner(&stdout)
	scanner.Buffer(make([]byte, 0, 1<<20), 1<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var result crossLanguageProbeResult
		if err := json.Unmarshal([]byte(line), &result); err != nil {
			t.Fatalf("解析 Python 结果失败：%v（%s）", err, line)
		}
		results = append(results, result)
	}

	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}

	return results
}

type crossLanguageProduced struct {
	Name  string   `json:"name"`
	Kind  string   `json:"kind"`
	JSON  *string  `json:"json"`
	Lines []string `json:"lines"`
}

func runPythonProduce(t *testing.T) []crossLanguageProduced {
	t.Helper()

	python := crossLanguageProbePython(t)

	command := exec.Command(
		python,
		crossLanguageAbs(t, crossLanguageProbePath),
		"produce",
		crossLanguageAbs(t, crossLanguageVectorsPath),
	)
	command.Dir = crossLanguageAbs(t, crossLanguagePythonRoot)

	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr

	if err := command.Run(); err != nil {
		t.Fatalf("Python produce 失败：%v\n%s", err, stderr.String())
	}

	var produced []crossLanguageProduced
	scanner := bufio.NewScanner(&stdout)
	scanner.Buffer(make([]byte, 0, 1<<20), 1<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var record crossLanguageProduced
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("解析 Python 产出失败：%v（%s）", err, line)
		}
		produced = append(produced, record)
	}

	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}

	return produced
}

// crossLanguageLineServer 按行返回给定的 NDJSON 事件流。
func crossLanguageLineServer(
	t *testing.T,
	lines []string,
) *httptest.Server {
	t.Helper()

	return httptest.NewServer(http.HandlerFunc(func(
		writer http.ResponseWriter,
		_ *http.Request,
	) {
		writer.Header().Set("Content-Type", "application/x-ndjson")
		for _, line := range lines {
			_, _ = fmt.Fprintln(writer, line)
		}
	}))
}

func requestByName(
	vectors crossLanguageVectorFile,
	name string,
) (crossLanguageReq, bool) {
	for _, vector := range vectors.Requests {
		if vector.Name == name {
			return vector, true
		}
	}

	return crossLanguageReq{}, false
}

// TestCrossLanguageDirectionOne_GoEncodePythonValidate 方向一。
func TestCrossLanguageDirectionOne_GoEncodePythonValidate(t *testing.T) {
	vectors := loadCrossLanguageVectors(t)

	records := make([]map[string]any, 0, len(vectors.Requests))
	for index, vector := range vectors.Requests {
		// Go 先用自己的严格解码器判一次：两端判定必须一致。
		decoded, goErr := DecodeRequest(vector.Payload)
		if (goErr == nil) != vector.Valid {
			t.Fatalf("向量 %s：Go 判定 valid=%v，期望 %v（%v）",
				vector.Name, goErr == nil, vector.Valid, goErr)
		}

		// 合法请求用 Go 自己的编码器重新编码，交给 Python 正式校验。
		wire := vector.Payload
		if goErr == nil {
			encoded, err := json.Marshal(decoded)
			if err != nil {
				t.Fatal(err)
			}
			wire = encoded
		}

		records = append(records, map[string]any{
			"index":   index,
			"kind":    "request",
			"payload": string(wire),
		})
	}

	results := runPythonValidate(t, records)
	if len(results) != len(vectors.Requests) {
		t.Fatalf("Python 返回 %d 条，期望 %d 条", len(results), len(vectors.Requests))
	}

	for index, result := range results {
		vector := vectors.Requests[index]
		if result.Valid != vector.Valid {
			t.Fatalf("方向一请求向量 %s：Python 判定 %v，期望 %v",
				vector.Name, result.Valid, vector.Valid)
		}
	}

	// 事件级：合法流里的每条事件都必须被 Python 正式契约接受。
	eventRecords := make([]map[string]any, 0)
	eventNames := make([]string, 0)
	for _, stream := range vectors.Streams {
		if !stream.Valid {
			continue
		}
		request, ok := requestByName(vectors, stream.Request)
		if !ok {
			t.Fatalf("流 %s 引用未知请求 %s", stream.Name, stream.Request)
		}
		decodedRequest, err := DecodeRequest(request.Payload)
		if err != nil {
			t.Fatalf("流 %s 的请求不可解码：%v", stream.Name, err)
		}

		for _, event := range stream.Events {
			// Go 编码事件：补上请求身份后走 Go 的严格解码再编码，
			// 交出去的就是 Go 自己的线上字节。
			var eventObject map[string]any
			if err := json.Unmarshal(event, &eventObject); err != nil {
				t.Fatal(err)
			}
			eventObject["request_id"] = decodedRequest.RequestID
			reencoded, err := json.Marshal(eventObject)
			if err != nil {
				t.Fatal(err)
			}
			decodedEvent, err := DecodeEvent(reencoded)
			if err != nil {
				t.Fatalf("流 %s 的事件不可被 Go 解码：%v\n%s",
					stream.Name, err, reencoded)
			}
			wire, err := json.Marshal(decodedEvent)
			if err != nil {
				t.Fatal(err)
			}

			eventRecords = append(eventRecords, map[string]any{
				"index":   len(eventRecords),
				"kind":    "event",
				"payload": string(wire),
				"request": string(request.Payload),
			})
			eventNames = append(eventNames, stream.Name)
		}
	}

	eventResults := runPythonValidate(t, eventRecords)
	if len(eventResults) == 0 {
		t.Fatal("方向一事件级零命中：跨语言黄金必须非零")
	}

	for index, result := range eventResults {
		if !result.Valid {
			t.Fatalf("方向一事件向量 %s 第 %d 条被 Python 拒绝（%s）：%s",
				eventNames[index], index, result.Reason,
				eventRecords[index]["payload"])
		}
	}
}

// TestCrossLanguageDirectionTwo_PythonEncodeGoDecode 方向二。
func TestCrossLanguageDirectionTwo_PythonEncodeGoDecode(t *testing.T) {
	vectors := loadCrossLanguageVectors(t)
	produced := runPythonProduce(t)

	requestCount := 0
	streamCount := 0

	for _, record := range produced {
		switch record.Kind {
		case "request":
			vector, ok := requestByName(vectors, record.Name)
			if !ok {
				t.Fatalf("未知请求向量 %s", record.Name)
			}
			if record.JSON == nil {
				// Python 无法构建非法请求：与向量的 valid=false 一致。
				if vector.Valid {
					t.Fatalf("向量 %s 合法但 Python 未能编码", record.Name)
				}
				continue
			}
			request, err := DecodeRequest([]byte(*record.JSON))
			if err != nil {
				t.Fatalf("Go 解码 Python 编码请求 %s 失败：%v", record.Name, err)
			}
			if request.RequestID == "" {
				t.Fatalf("向量 %s 解码后请求编号为空", record.Name)
			}
			requestCount++

		case "stream":
			if record.Name == "real_stream_service" {
				// Python 真实 RuntimeStreamService 产出的事件流。
				if record.Lines == nil {
					t.Fatal("真实流服务未产出事件")
				}
				realRequest := testDualPathRequest()
				realRequest.RequestID = "xlang-real-service-1"
				realRequest.AnswerMode = AgentAnswerModeConcise
				for _, line := range record.Lines {
					if _, err := DecodeEvent([]byte(line)); err != nil {
						t.Fatalf("Go 解码真实流服务事件失败：%v\n%s", err, line)
					}
				}
				accepted, fact := feedStream(t, realRequest, record.Lines)
				if !accepted {
					t.Fatal("Go 拒绝了 Python 真实流服务产出的事件流")
				}
				if fact["result_kind"] != "answer" ||
					fact["body"] != "答案是 2。" ||
					fact["execution_path"] != "simple_workflow" {
					t.Fatalf("真实流服务事实不符：%v", fact)
				}
				streamCount++
				continue
			}

			vector, ok := findStream(vectors, record.Name)
			if !ok {
				t.Fatalf("未知流向量 %s", record.Name)
			}
			if record.Lines == nil {
				// 每条事件都被 Python 拒绝：与向量 valid=false 一致。
				if vector.Valid {
					t.Fatalf("流 %s 合法但 Python 未产出事件", record.Name)
				}
				continue
			}

			requestVector, ok := requestByName(vectors, vector.Request)
			if !ok {
				t.Fatalf("流 %s 引用未知请求 %s", record.Name, vector.Request)
			}
			request, err := DecodeRequest(requestVector.Payload)
			if err != nil {
				t.Fatalf("流 %s 的请求不可解码：%v", record.Name, err)
			}

			// 每条事件都必须能被 Go 严格解码。
			for _, line := range record.Lines {
				if _, err := DecodeEvent([]byte(line)); err != nil {
					t.Fatalf("Go 解码 Python 事件失败（%s）：%v\n%s",
						record.Name, err, line)
				}
			}

			accepted, fact := feedStream(t, request, record.Lines)
			if accepted != vector.Valid {
				t.Fatalf("流 %s：Go 完整流校验 accepted=%v，期望 %v",
					record.Name, accepted, vector.Valid)
			}
			if vector.Valid && len(vector.Expect) > 0 {
				for key, expected := range vector.Expect {
					if fact[key] != expected {
						t.Fatalf("流 %s 事实 %s=%q，期望 %q（全部事实 %v）",
							record.Name, key, fact[key], expected, fact)
					}
				}
			}
			streamCount++
		}
	}

	if requestCount == 0 {
		t.Fatal("方向二请求零命中：跨语言黄金必须非零")
	}
	if streamCount == 0 {
		t.Fatal("方向二事件流零命中：跨语言黄金必须非零")
	}
}

func findStream(
	vectors crossLanguageVectorFile,
	name string,
) (crossLanguageStream, bool) {
	for _, stream := range vectors.Streams {
		if stream.Name == name {
			return stream, true
		}
	}

	return crossLanguageStream{}, false
}

// feedStream 把 Python 产出的事件流交给真实 Go 客户端做完整流校验。
func feedStream(
	t *testing.T,
	request AgentRuntimeRequest,
	lines []string,
) (bool, map[string]string) {
	t.Helper()

	server := crossLanguageLineServer(t, lines)
	defer server.Close()

	client, err := NewClient(testRuntimeConfig(server.URL))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	fact := map[string]string{}
	var streamErr error

	streamErr = client.Stream(
		context.Background(),
		request,
		func(event AgentRuntimeEvent) error {
			if event.Type == AgentRuntimeEventDelta {
				fact["kind"] = "legacy_delta"
			}
			if event.Type != AgentRuntimeEventCompleted {
				return nil
			}
			if event.Output == nil {
				fact["early_finish"] = "true"
				return nil
			}
			switch event.Output.Kind {
			case AgentRuntimeEventOutputMainResult:
				result := event.Output.MainResult
				fact["result_kind"] = string(result.ResultKind)
				fact["body"] = result.Body
				fact["execution_path"] = result.ExecutionPath
			case AgentRuntimeEventOutputReviewGeneration:
				fact["review_kind"] = "review_generation"
			case AgentRuntimeEventOutputReviewEvaluation:
				fact["review_kind"] = "review_evaluation"
			}
			return nil
		},
	)

	accepted := streamErr == nil
	if !accepted &&
		!errors.Is(streamErr, ErrRuntimeEventOrder) &&
		!errors.Is(streamErr, ErrRuntimeInvalidResponse) &&
		!errors.Is(streamErr, ErrRuntimeMissingTerminal) {
		t.Fatalf("非受控的流校验错误：%v", streamErr)
	}

	return accepted, fact
}
