"""
OpenAI Solution Revision Agent 测试。

全部使用 Fake OpenAI-compatible Client，
不访问真实模型。
"""

from types import SimpleNamespace

import pytest

from agent.revisers.base import (
    SolutionRevisionError,
)
from agent.revisers.openai_solution_reviser import (
    OpenAISolutionRevisionAgent,
)
from agent.schemas import (
    DeterministicVerificationReport,
    SolutionDraft,
    SolutionStep,
    SolutionVerificationReport,
    StepVerificationResult,
    VerificationIssue,
)


def build_original_draft() -> SolutionDraft:
    """
    创建需要修正公式依据的原始草稿。
    """
    return SolutionDraft(
        steps=[
            SolutionStep(
                step_id=1,
                description="计算导数",
                expression_before="x**2",
                expression_after="2*x",
                justification="积分公式",
                verification_type="calculation",
                operation="differentiate",
                variable="x",
            )
        ],
        final_answer="导数为 2*x。",
    )


def build_revision_report(
) -> SolutionVerificationReport:
    """
    创建要求 Revision 的语义验证报告。
    """
    return SolutionVerificationReport(
        decision="revision_required",
        issues=[
            VerificationIssue(
                step_id=1,
                issue_type="formula",
                message="公式依据错误",
                suggestion="改为幂函数求导公式",
            )
        ],
        summary="计算正确，但公式依据需要修正。",
    )


def build_deterministic_report(
) -> DeterministicVerificationReport:
    """
    创建已经通过确定性数学验证的报告。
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


def build_revised_json() -> str:
    """
    返回合法的修正后 SolutionDraft JSON。
    """
    return """
{
  "steps": [
    {
      "step_id": 1,
      "description": "计算导数",
      "expression_before": "x**2",
      "expression_after": "2*x",
      "justification": "幂函数求导公式",
      "verification_type": "calculation",
      "operation": "differentiate",
      "variable": "x",
      "right_expression": "0",
      "lower_bound": null,
      "upper_bound": null,
      "limit_point": null
    }
  ],
  "final_answer": "导数为 2*x。"
}
""".strip()


class FakeCompletions:
    """
    模拟 chat.completions。
    """

    def __init__(
        self,
        response_content: str,
    ) -> None:
        self._response_content = response_content
        self.received_arguments = None

    async def create(self, **kwargs):
        """
        保存调用参数并返回固定响应。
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


class FakeOpenAIClient:
    """
    模拟 OpenAI-compatible Client。
    """

    def __init__(
        self,
        response_content: str,
    ) -> None:
        self.chat = SimpleNamespace(
            completions=FakeCompletions(
                response_content
            )
        )


class FailingCompletions:
    """
    模拟模型 API 异常。
    """

    async def create(self, **kwargs):
        raise RuntimeError(
            "内部模型供应商异常"
        )


class FailingOpenAIClient:
    """
    模拟不可用模型客户端。
    """

    def __init__(self) -> None:
        self.chat = SimpleNamespace(
            completions=FailingCompletions()
        )

@pytest.mark.asyncio
async def test_generates_revised_solution_draft():
    """
    合法模型 JSON 应解析为修正后的 SolutionDraft。
    """
    client = FakeOpenAIClient(
        build_revised_json()
    )

    reviser = OpenAISolutionRevisionAgent(
        client=client,
        model="test-model",
        temperature=0.1,
    )

    draft = await reviser.revise(
        question="求 x² 的导数",
        subject="math",
        education_stage="high",
        solution_draft=build_original_draft(),
        verification_report=build_revision_report(),
        deterministic_report=(
            build_deterministic_report()
        ),
        knowledge_context="幂函数求导公式。",
    )

    assert (
        draft.steps[0].justification
        == "幂函数求导公式"
    )

    assert draft.steps[0].expression_after == "2*x"
    assert draft.final_answer == "导数为 2*x。"

    arguments = (
        client.chat.completions.received_arguments
    )

    assert arguments["model"] == "test-model"
    assert arguments["temperature"] == 0.1
    assert arguments["stream"] is False
    assert arguments["reasoning_effort"] == "high"
    assert arguments["extra_body"] == {
        "thinking": {
            "type": "enabled",
        }
    }

@pytest.mark.asyncio
async def test_passes_revision_context_to_model():
    """
    Revision Agent 必须收到原草稿、
    Verification Report、确定性报告和知识上下文。
    """
    client = FakeOpenAIClient(
        build_revised_json()
    )

    reviser = OpenAISolutionRevisionAgent(
        client=client,
        model="test-model",
    )

    await reviser.revise(
        question="求 x² 的导数",
        subject="math",
        education_stage="high",
        solution_draft=build_original_draft(),
        verification_report=build_revision_report(),
        deterministic_report=(
            build_deterministic_report()
        ),
        knowledge_context="教材：幂函数求导公式。",
    )

    arguments = (
        client.chat.completions.received_arguments
    )

    user_prompt = (
        arguments["messages"][1]["content"]
    )

    assert "求 x² 的导数" in user_prompt

    assert '"justification": "积分公式"' in (
        user_prompt
    )

    assert "公式依据错误" in user_prompt
    assert "改为幂函数求导公式" in user_prompt

    assert '"computed_expression": "2*x"' in (
        user_prompt
    )

    assert "教材：幂函数求导公式。" in user_prompt

@pytest.mark.asyncio
async def test_supports_missing_deterministic_report():
    """
    非数学 Revision 场景允许没有确定性报告。
    """
    client = FakeOpenAIClient(
        build_revised_json()
    )

    reviser = OpenAISolutionRevisionAgent(
        client=client,
        model="test-model",
    )

    await reviser.revise(
        question="测试问题",
        subject="math",
        education_stage="high",
        solution_draft=build_original_draft(),
        verification_report=build_revision_report(),
        deterministic_report=None,
        knowledge_context="",
    )

    arguments = (
        client.chat.completions.received_arguments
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
async def test_rejects_approved_report():
    """
    approved 报告不能进入 Revision Agent。
    """
    client = FakeOpenAIClient(
        build_revised_json()
    )

    reviser = OpenAISolutionRevisionAgent(
        client=client,
        model="test-model",
    )

    approved_report = SolutionVerificationReport(
        decision="approved",
        issues=[],
        summary="当前答案通过审查。",
    )

    with pytest.raises(
        SolutionRevisionError,
        match="只有 revision_required",
    ):
        await reviser.revise(
            question="测试问题",
            subject="math",
            education_stage="high", 
            solution_draft=build_original_draft(),
            verification_report=approved_report,
            deterministic_report=None,
            knowledge_context="",
        )

    assert (
        client.chat.completions.received_arguments
        is None
    )

@pytest.mark.asyncio
async def test_accepts_json_code_block():
    """
    有限兼容模型错误添加的 JSON Markdown Fence。
    """
    client = FakeOpenAIClient(
        "```json\n"
        + build_revised_json()
        + "\n```"
    )

    reviser = OpenAISolutionRevisionAgent(
        client=client,
        model="test-model",
    )

    draft = await reviser.revise(
        question="测试问题",
        subject="math",
        education_stage="high",
        solution_draft=build_original_draft(),
        verification_report=build_revision_report(),
        deterministic_report=None,
        knowledge_context="",
    )

    assert draft.steps[0].justification == (
        "幂函数求导公式"
    )


@pytest.mark.asyncio
async def test_extracts_json_from_surrounding_text():
    """
    JSON 前后存在少量错误说明时仍可提取对象。
    """
    client = FakeOpenAIClient(
        "修正结果如下：\n"
        + build_revised_json()
        + "\n修正完成。"
    )

    reviser = OpenAISolutionRevisionAgent(
        client=client,
        model="test-model",
    )

    draft = await reviser.revise(
        question="测试问题",
        subject="math",
        education_stage="high",
        solution_draft=build_original_draft(),
        verification_report=build_revision_report(),
        deterministic_report=None,
        knowledge_context="",
    )

    assert draft.final_answer == "导数为 2*x。"

@pytest.mark.asyncio
async def test_rejects_invalid_json():
    """
    非法 JSON 应安全失败。
    """
    client = FakeOpenAIClient(
        """
{
  "steps": [],
  "final_answer": "测试",
}
""".strip()
    )

    reviser = OpenAISolutionRevisionAgent(
        client=client,
        model="test-model",
    )

    with pytest.raises(
        SolutionRevisionError,
        match="JSON 无法解析",
    ):
        await reviser.revise(
            question="测试问题",
            subject="math",
            education_stage="high",
            solution_draft=build_original_draft(),
            verification_report=build_revision_report(),
            deterministic_report=None,
            knowledge_context="",
        )


@pytest.mark.asyncio
async def test_rejects_invalid_solution_schema():
    """
    JSON 合法但不符合 SolutionDraft Schema 时应拒绝。
    """
    client = FakeOpenAIClient(
        """
{
  "steps": [],
  "final_answer": "测试答案"
}
""".strip()
    )

    reviser = OpenAISolutionRevisionAgent(
        client=client,
        model="test-model",
    )

    with pytest.raises(
        SolutionRevisionError,
        match="不符合 SolutionDraft Schema",
    ):
        await reviser.revise(
            question="测试问题",
            subject="math",
            education_stage="high",
            solution_draft=build_original_draft(),
            verification_report=build_revision_report(),
            deterministic_report=None,
            knowledge_context="",
        )


@pytest.mark.asyncio
async def test_rejects_response_without_json():
    """
    模型返回自然语言而非 JSON 时应拒绝。
    """
    client = FakeOpenAIClient(
        "已经按照要求修正答案。"
    )

    reviser = OpenAISolutionRevisionAgent(
        client=client,
        model="test-model",
    )

    with pytest.raises(
        SolutionRevisionError,
        match="不包含合法 JSON 对象",
    ):
        await reviser.revise(
            question="测试问题",
            subject="math",
            education_stage="high",
            solution_draft=build_original_draft(),
            verification_report=build_revision_report(),
            deterministic_report=None,
            knowledge_context="",
        )


@pytest.mark.asyncio
async def test_rejects_empty_response():
    """
    空模型响应应安全失败。
    """
    client = FakeOpenAIClient("")

    reviser = OpenAISolutionRevisionAgent(
        client=client,
        model="test-model",
    )

    with pytest.raises(
        SolutionRevisionError,
        match="返回结果为空",
    ):
        await reviser.revise(
            question="测试问题",
            subject="math",
            education_stage="high",
            solution_draft=build_original_draft(),
            verification_report=build_revision_report(),
            deterministic_report=None,
            knowledge_context="",
        )

@pytest.mark.asyncio
async def test_wraps_client_error():
    """
    外部模型异常不得直接泄漏内部错误。
    """
    reviser = OpenAISolutionRevisionAgent(
        client=FailingOpenAIClient(),
        model="test-model",
    )

    with pytest.raises(
        SolutionRevisionError,
        match="模型调用失败",
    ) as exc_info:
        await reviser.revise(
            question="测试问题",
            subject="math",
            education_stage="high",
            solution_draft=build_original_draft(),
            verification_report=build_revision_report(),
            deterministic_report=None,
            knowledge_context="",
        )

    assert (
        "内部模型供应商异常"
        not in str(exc_info.value)
    )


@pytest.mark.asyncio
async def test_rejects_blank_question():
    """
    空白问题应在模型调用前直接拒绝。
    """
    client = FakeOpenAIClient(
        build_revised_json()
    )

    reviser = OpenAISolutionRevisionAgent(
        client=client,
        model="test-model",
    )

    with pytest.raises(
        SolutionRevisionError,
        match="用户问题不能为空",
    ):
        await reviser.revise(
            question="   ",
            subject="math",
            education_stage="high",
            solution_draft=build_original_draft(),
            verification_report=build_revision_report(),
            deterministic_report=None,
            knowledge_context="",
        )

    assert (
        client.chat.completions.received_arguments
        is None
    )

@pytest.mark.asyncio
async def test_system_prompt_contains_revision_contract():
    """
    实际发送的 Revision System Prompt
    必须包含关键约束。
    """
    client = FakeOpenAIClient(
        build_revised_json()
    )

    reviser = OpenAISolutionRevisionAgent(
        client=client,
        model="test-model",
    )

    await reviser.revise(
        question="测试问题",
        subject="math",
        education_stage="high",
        solution_draft=build_original_draft(),
        verification_report=build_revision_report(),
        deterministic_report=(
            build_deterministic_report()
        ),
        knowledge_context="",
    )

    arguments = (
        client.chat.completions.received_arguments
    )

    system_prompt = (
        arguments["messages"][0]["content"]
    )

    assert "VerificationIssue" in system_prompt
    assert "DeterministicVerificationReport" in system_prompt

    assert 'status="failed"' in system_prompt
    assert 'status="passed"' in system_prompt
    assert 'status="error"' in system_prompt

    assert "不得无理由重写整份答案" in system_prompt
    assert "所有 VerificationIssue" in system_prompt
    assert "不能自行决定是否通过验证" in system_prompt
    assert "只输出修正后的完整 SolutionDraft JSON" in (
        system_prompt
    )

async def test_reviser_sends_subject_and_stage_aware_prompt():
    """
    Reviser 应使用当前 subject 和 education_stage
    构建最终 System Prompt。
    """
    client = FakeOpenAIClient(
        build_revised_json()
    )

    reviser = OpenAISolutionRevisionAgent(
        client=client,
        model="test-model",
    )

    await reviser.revise(
    question="测试物理问题",
    subject="physics",
    education_stage="high",
    solution_draft=build_original_draft(),
    verification_report=(
        build_revision_report()
    ),
    deterministic_report=None,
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
    assert "修正物理解答" in system_prompt
    assert "当前面向高中阶段学生" in system_prompt