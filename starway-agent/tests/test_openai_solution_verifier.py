"""
OpenAI Solution Verification Agent 测试。

所有测试使用 Fake OpenAI-compatible Client，
不访问真实外部模型。
"""

from types import SimpleNamespace

import pytest

from agent.schemas import (
    DeterministicVerificationReport,
    SolutionDraft,
    SolutionStep,
    StepVerificationResult,
)
from agent.verifiers.openai_solution_verifier import (
    OpenAISolutionVerificationAgent,
)
from agent.verifiers.solution_agent_base import (
    SolutionVerificationError,
)


def build_solution_draft() -> SolutionDraft:
    """
    创建 Verification Agent 测试使用的解答草稿。
    """
    return SolutionDraft(
        steps=[
            SolutionStep(
                step_id=1,
                description="计算导数",
                expression_before="x**2",
                expression_after="2*x",
                justification="幂函数求导公式",
                verification_type="calculation",
                operation="differentiate",
                variable="x",
            )
        ],
        final_answer="导数为 2*x。",
    )


def build_deterministic_report(
) -> DeterministicVerificationReport:
    """
    创建已经通过确定性数学验证的测试报告。
    """
    return DeterministicVerificationReport(
        results=[
            StepVerificationResult(
                step_id=1,
                verification_type="calculation",
                status="passed",
                message="计算步骤验证通过",
                claimed_expression="2*x",
                computed_expression="2*x",
            )
        ]
    )


class FakeCompletions:
    """
    模拟 client.chat.completions。
    """

    def __init__(
        self,
        response_content: str,
    ) -> None:
        self._response_content = response_content
        self.received_arguments = None

    async def create(self, **kwargs):
        """
        记录调用参数并返回固定模型响应。
        """
        self.received_arguments = kwargs

        return SimpleNamespace(
            choices=[
                SimpleNamespace(
                    message=SimpleNamespace(
                        content=self._response_content
                    )
                )
            ]
        )


class FakeChat:
    """
    模拟 client.chat。
    """

    def __init__(
        self,
        response_content: str,
    ) -> None:
        self.completions = FakeCompletions(
            response_content
        )


class FakeOpenAIClient:
    """
    模拟 OpenAI-compatible 异步客户端。
    """

    def __init__(
        self,
        response_content: str,
    ) -> None:
        self.chat = FakeChat(response_content)


class FailingCompletions:
    """
    模拟模型 API 调用失败。
    """

    async def create(self, **kwargs):
        raise RuntimeError(
            "内部 API 调用错误"
        )


class FailingOpenAIClient:
    """
    模拟不可用的模型客户端。
    """

    def __init__(self) -> None:
        self.chat = SimpleNamespace(
            completions=FailingCompletions()
        )

@pytest.mark.asyncio
async def test_generates_approved_verification_report():
    """
    合法 approved JSON 应解析为验证报告。
    """
    client = FakeOpenAIClient(
        """
{
  "decision": "approved",
  "issues": [],
  "summary": "当前解答可以直接使用。"
}
""".strip()
    )

    verifier = OpenAISolutionVerificationAgent(
        client=client,
        model="test-model",
        temperature=0.1,
    )

    report = await verifier.verify(
        question="求 x² 的导数",
        subject="math",
        education_stage="high",
        solution_draft=build_solution_draft(),
        deterministic_report=(
            build_deterministic_report()
        ),
        knowledge_context="幂函数求导公式。",
    )

    assert report.decision == "approved"
    assert report.issues == []
    assert report.summary == (
        "当前解答可以直接使用。"
    )

    arguments = (
        client
        .chat
        .completions
        .received_arguments
    )

    assert arguments["model"] == "test-model"
    assert arguments["temperature"] == 0.1
    assert arguments["stream"] is False
    
    assert arguments["extra_body"] == {
        "thinking": {
            "type": "disabled",
        }
    }

@pytest.mark.asyncio
async def test_generates_revision_required_report():
    """
    合法 revision_required JSON
    应保留结构化问题和修正建议。
    """
    client = FakeOpenAIClient(
        """
{
  "decision": "revision_required",
  "issues": [
    {
      "step_id": 1,
      "issue_type": "formula",
      "message": "公式依据描述错误",
      "suggestion": "改为幂函数求导公式"
    }
  ],
  "summary": "计算正确，但公式依据需要修正。"
}
""".strip()
    )

    verifier = OpenAISolutionVerificationAgent(
        client=client,
        model="test-model",
    )

    report = await verifier.verify(
        question="求 x² 的导数",
        subject="math",
        education_stage="high",
        solution_draft=build_solution_draft(),
        deterministic_report=(
            build_deterministic_report()
        ),
        knowledge_context="",
    )

    assert report.decision == (
        "revision_required"
    )

    assert len(report.issues) == 1

    assert report.issues[0].step_id == 1
    assert report.issues[0].issue_type == "formula"

@pytest.mark.asyncio
async def test_passes_verification_context_to_model():
    """
    用户问题、草稿、确定性报告和教材上下文
    都必须传给 Verification Agent。
    """
    client = FakeOpenAIClient(
        """
{
  "decision": "approved",
  "issues": [],
  "summary": "通过审查。"
}
""".strip()
    )

    verifier = OpenAISolutionVerificationAgent(
        client=client,
        model="test-model",
    )

    await verifier.verify(
        question="求 x² 的导数",
        subject="math",
        education_stage="high",
        solution_draft=build_solution_draft(),
        deterministic_report=(
            build_deterministic_report()
        ),
        knowledge_context=(
            "教材说明：幂函数求导公式为 "
            "d(x^n)/dx=n*x^(n-1)。"
        ),
    )

    arguments = (
        client
        .chat
        .completions
        .received_arguments
    )

    messages = arguments["messages"]

    assert len(messages) == 2

    assert messages[0]["role"] == "system"
    assert messages[1]["role"] == "user"

    user_prompt = messages[1]["content"]

    assert "求 x² 的导数" in user_prompt
    assert '"expression_before": "x**2"' in user_prompt
    assert '"computed_expression": "2*x"' in user_prompt
    assert "幂函数求导公式" in user_prompt

@pytest.mark.asyncio
async def test_supports_missing_deterministic_report():
    """
    没有 calculation 验证报告时，
    Verification Agent 仍应可以审查其他内容。
    """
    client = FakeOpenAIClient(
        """
{
  "decision": "approved",
  "issues": [],
  "summary": "当前概念解释没有发现问题。"
}
""".strip()
    )

    verifier = OpenAISolutionVerificationAgent(
        client=client,
        model="test-model",
    )

    await verifier.verify(
        question="什么是导数？",
        subject="math",
        education_stage="high",
        solution_draft=build_solution_draft(),
        deterministic_report=None,
        knowledge_context="",
    )

    arguments = (
        client
        .chat
        .completions
        .received_arguments
    )

    user_prompt = (
        arguments["messages"][1]["content"]
    )

    assert (
        "【DeterministicVerificationReport】"
        in user_prompt
    )

    assert "\nnull\n" in user_prompt

@pytest.mark.asyncio
async def test_accepts_json_code_block():
    """
    部分兼容模型即使被要求只返回 JSON，
    仍可能添加 Markdown 代码块。
    """
    client = FakeOpenAIClient(
        """
            ```json
            {
              "decision": "approved",
              "issues": [],
              "summary": "通过审查。"
            }

            """.strip()
            )

    verifier = OpenAISolutionVerificationAgent(
        client=client,
        model="test-model",
    )

    report = await verifier.verify(
        question="测试问题",
        subject="math",
        education_stage="high",
        solution_draft=build_solution_draft(),
        deterministic_report=None,
        knowledge_context="",
    )

    assert report.decision == "approved"

@pytest.mark.asyncio
async def test_extracts_json_from_surrounding_text():
    """
    模型错误添加少量说明时，
    应尝试提取其中唯一的 JSON 对象。
    """
    client = FakeOpenAIClient(
        """
            审查结果如下：
            {
              "decision": "approved",
              "issues": [],
              "summary": "通过审查。"
            }
            以上为审查结果。
            """.strip()
        )

    verifier = OpenAISolutionVerificationAgent(
        client=client,
        model="test-model",
    )

    report = await verifier.verify(
        question="测试问题",
        subject="math",
        education_stage="high",
        solution_draft=build_solution_draft(),
        deterministic_report=None,
        knowledge_context="",
    )

    assert report.decision == "approved"

@pytest.mark.asyncio
async def test_rejects_invalid_json():
    """
    非法 JSON 必须转换为安全 Verification Error。
    """
    client = FakeOpenAIClient(
        """
            {
              "decision": "approved",
              "issues": [],
              "summary": "通过",
            }
            """.strip()
        )

    verifier = OpenAISolutionVerificationAgent(
        client=client,
        model="test-model",
    )

    with pytest.raises(
        SolutionVerificationError,
        match="JSON 无法解析",
    ):
        await verifier.verify(
            question="测试问题",
            subject="math",
            education_stage="high",
            solution_draft=build_solution_draft(),
            deterministic_report=None,
            knowledge_context="",
        )

@pytest.mark.asyncio
async def test_rejects_invalid_report_schema():
    """
    JSON 合法但业务 Schema 矛盾时必须拒绝。
    """
    client = FakeOpenAIClient(
        """
            {
              "decision": "approved",
              "issues": [
                {
                  "step_id": 1,
                  "issue_type": "logic",
                  "message": "存在逻辑问题",
                  "suggestion": "补充中间步骤"
                }
              ],
              "summary": "测试报告"
            }
        """.strip()
        )

    verifier = OpenAISolutionVerificationAgent(
        client=client,
        model="test-model",
    )

    with pytest.raises(
        SolutionVerificationError,
        match="不符合验证报告 Schema",
    ):
        await verifier.verify(
            question="测试问题",
            subject="math",
            education_stage="high",
            solution_draft=build_solution_draft(),
            deterministic_report=None,
            knowledge_context="",
        )

@pytest.mark.asyncio
async def test_rejects_response_without_json():
    """
    完全没有 JSON 对象时应安全失败。
    """
    client = FakeOpenAIClient(
        "我认为这份答案是正确的。"
    )

    verifier = OpenAISolutionVerificationAgent(
        client=client,
        model="test-model",
    )

    with pytest.raises(
        SolutionVerificationError,
        match="不包含合法 JSON 对象",
    ):
        await verifier.verify(
            question="测试问题",
            subject="math",
            education_stage="high",
            solution_draft=build_solution_draft(),
            deterministic_report=None,
            knowledge_context="",
        )

@pytest.mark.asyncio
async def test_rejects_empty_response_content():
    """
    模型返回空字符串时应安全失败。
    """
    client = FakeOpenAIClient("")

    verifier = OpenAISolutionVerificationAgent(
        client=client,
        model="test-model",
    )

    with pytest.raises(
        SolutionVerificationError,
        match="返回结果为空",
    ):
        await verifier.verify(
            question="测试问题",
            subject="math",
            education_stage="high",
            solution_draft=build_solution_draft(),
            deterministic_report=None,
            knowledge_context="",
        )

@pytest.mark.asyncio
async def test_wraps_client_error():
    """
    模型客户端异常应转换为统一安全错误。
    """
    verifier = OpenAISolutionVerificationAgent(
        client=FailingOpenAIClient(),
        model="test-model",
    )

    with pytest.raises(
        SolutionVerificationError,
        match="模型调用失败",
    ) as exc_info:
        await verifier.verify(
            question="测试问题",
            subject="math",
            education_stage="high",
            solution_draft=build_solution_draft(),
            deterministic_report=None,
            knowledge_context="",
        )

    assert (
        "内部 API 调用错误"
        not in str(exc_info.value)
    )

@pytest.mark.asyncio
async def test_rejects_blank_question():
    """
    空白问题不应调用 Verification Agent。
    """
    client = FakeOpenAIClient(
        """
            {
              "decision": "approved",
              "issues": [],
              "summary": "通过。"
            }
        """.strip()
        )

    verifier = OpenAISolutionVerificationAgent(
        client=client,
        model="test-model",
    )

    with pytest.raises(
        SolutionVerificationError,
        match="用户问题不能为空",
    ):
        await verifier.verify(
            question="   ",
            subject="math",
            education_stage="high",
            solution_draft=build_solution_draft(),
            deterministic_report=None,
            knowledge_context="",
        )

    assert (
        client.chat.completions.received_arguments
        is None
    )

@pytest.mark.asyncio
async def test_system_prompt_contains_verification_contract():
    """
    实际发送给模型的 System Prompt
    应包含关键审查规则。
    """
    client = FakeOpenAIClient(
        """
            {
              "decision": "approved",
              "issues": [],
              "summary": "通过审查。"
            }
        """.strip()
        )

    verifier = OpenAISolutionVerificationAgent(
        client=client,
        model="test-model",
    )

    await verifier.verify(
        question="测试问题",
        subject="math",
        education_stage="high",
        solution_draft=build_solution_draft(),
        deterministic_report=(
            build_deterministic_report()
        ),
        knowledge_context="",
    )

    arguments = (
        client
        .chat
        .completions
        .received_arguments
    )

    system_prompt = (
        arguments["messages"][0]["content"]
    )

    assert "approved" in system_prompt
    assert "revision_required" in system_prompt

    assert "calculation" in system_prompt
    assert "formula" in system_prompt
    assert "logic" in system_prompt
    assert "citation" in system_prompt
    assert "final_answer" in system_prompt

    assert "DeterministicVerificationReport" in (
        system_prompt
    )

    assert 'status="failed"' in system_prompt
    assert 'status="error"' in system_prompt
    assert 'status="passed"' in system_prompt

    assert "只输出一个 JSON 对象" in system_prompt