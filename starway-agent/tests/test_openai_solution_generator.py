"""
OpenAI-compatible 结构化解答生成器测试。

测试使用 Fake Client，不调用真实模型 API。
"""

from types import SimpleNamespace

import pytest
import agent.solvers.openai_solution_generator as solution_generator_module

from agent.solvers.base import (
    SolutionDraftGenerationError,
)
from agent.solvers.openai_solution_generator import (
    OpenAISolutionDraftGenerator,
)
from agent.schemas import SolutionDraft


class FakeCompletions:
    """
    模拟 OpenAI-compatible completions 接口。

    支持 content、reasoning_content 和
    finish_reason，用于覆盖真实 Provider
    的响应诊断场景。
    """

    def __init__(
        self,
        content: str | None,
        *,
        reasoning_content: str | None = None,
        finish_reason: str = "stop",
    ):
        self.content = content
        self.reasoning_content = (
            reasoning_content
        )
        self.finish_reason = finish_reason
        self.received_arguments = None

    async def create(self, **kwargs):
        self.received_arguments = kwargs

        return SimpleNamespace(
            choices=[
                SimpleNamespace(
                    finish_reason=(
                        self.finish_reason
                    ),
                    message=SimpleNamespace(
                        content=self.content,
                        reasoning_content=(
                            self.reasoning_content
                        ),
                    ),
                )
            ]
        )


class FakeOpenAIClient:
    """
    模拟异步 OpenAI-compatible 客户端。
    """

    def __init__(
        self,
        content: str | None,
        *,
        reasoning_content: str | None = None,
        finish_reason: str = "stop",
    ):
        self.completions = FakeCompletions(
            content,
            reasoning_content=reasoning_content,
            finish_reason=finish_reason,
        )

        self.chat = SimpleNamespace(
            completions=self.completions,
        )

async def test_generates_valid_solution_draft():
    """
    生成器应将合法 JSON 转换为 SolutionDraft。
    """
    response_content = """
{
  "steps": [
    {
      "step_id": 1,
      "description": "计算函数的导数",
      "expression_before": "x**3 + 2*x",
      "expression_after": "3*x**2 + 2",
      "justification": "幂函数求导公式和和函数求导法则",
      "verification_type": "calculation",
      "operation": "differentiate",
      "variable": "x"
    }
  ],
  "final_answer": "f'(x)=3*x**2 + 2"
}
""".strip()

    fake_client = FakeOpenAIClient(
        response_content
    )

    generator = OpenAISolutionDraftGenerator(
        client=fake_client,
        model="test-model",
        temperature=0.2,
    )

    draft = await generator.generate(
        question="求 x³+2x 的导数",
        subject="math",
        education_stage=None,
        memory_context="",
        knowledge_context="幂函数求导公式。",
        physics_model_context="",
        calculation_context=(
            "精确结果：3*x**2 + 2"
        ),
    )

    assert isinstance(
        draft,
        SolutionDraft,
    )

    assert len(draft.steps) == 1
    assert (
        draft.steps[0].operation
        == "differentiate"
    )
    assert draft.final_answer == (
        "f'(x)=3*x**2 + 2"
    )

    arguments = (
        fake_client
        .completions
        .received_arguments
    )

    assert arguments["model"] == "test-model"
    assert arguments["stream"] is False
    assert len(arguments["messages"]) == 2
    
    system_message = arguments["messages"][0]
    
    assert system_message["role"] == "system"
    
    system_prompt = system_message["content"]
    
    assert "lower_bound" in system_prompt
    assert "upper_bound" in system_prompt
    assert "limit_point" in system_prompt
    assert "right_expression" in system_prompt
    assert "variable" in system_prompt
    
    assert "definite_integral" in system_prompt
    assert "differentiate" in system_prompt
    assert "integrate" in system_prompt
    assert "limit" in system_prompt
    assert "solve" in system_prompt
    
    assert "积分常数" in system_prompt
    assert "一个且仅一个 JSON 对象" in system_prompt

async def test_accepts_json_code_block():
    """
    模型使用 Markdown JSON 代码块时仍应成功解析。
    """
    response_content = """
```json
{
  "steps": [
    {
      "step_id": 1,
      "description": "解释导数概念",
      "expression_before": null,
      "expression_after": null,
      "justification": "教材定义",
      "verification_type": "citation",
      "operation": null,
      "variable": null,
      "right_expression": null,
      "lower_bound": null,
      "upper_bound": null,
      "limit_point": null
    }
  ],
  "final_answer": "导数表示函数的瞬时变化率。"
}""".strip()
    generator = OpenAISolutionDraftGenerator(
    client=FakeOpenAIClient(
        response_content
    ),
    model="test-model",
    )

    draft = await generator.generate(
    question="什么是导数？",
    subject="math",
    education_stage=None,
    memory_context="",
    knowledge_context="导数定义。",
    physics_model_context="",
    calculation_context="",
    )

    assert draft.steps[0].verification_type == (
    "citation"
    )

async def test_rejects_invalid_step_order():
    """
    非连续步骤编号应触发生成异常。
    """
    response_content = """
    {
    "steps": [
    {
    "step_id": 2,
    "description": "错误编号",
    "expression_before": null,
    "expression_after": null,
    "justification": "测试",
    "verification_type": "logic",
    "operation": null
    }
    ],
    "final_answer": "测试"
    }
    """.strip()
    generator = OpenAISolutionDraftGenerator(
        client=FakeOpenAIClient(
            response_content
        ),
        model="test-model",
    )

    with pytest.raises(
        SolutionDraftGenerationError,
        match="不是合法的 SolutionDraft",
    ):
        await generator.generate(
            question="测试问题",
            subject="math",
            education_stage=None,
            memory_context="",
            knowledge_context="",
            physics_model_context="",
            calculation_context="",
        )   

async def test_rejects_non_json_response():
    """
    普通文本响应不能绕过结构化校验。
    """
    generator = OpenAISolutionDraftGenerator(
    client=FakeOpenAIClient(
    "直接回答：答案是 3*x**2 + 2"
    ),
    model="test-model",
    )

    with pytest.raises(
        SolutionDraftGenerationError,
    ):
        await generator.generate(
            question="测试问题",
            subject="math",
            education_stage=None,
            memory_context="",
            knowledge_context="",
            physics_model_context="",
            calculation_context="",
        )

async def test_generator_sends_subject_aware_system_prompt():
    """
    Generator 应把 subject-aware System Prompt
    正确发送给 OpenAI-compatible Client。
    """
    response_content = """
{
  "steps": [
    {
      "step_id": 1,
      "description": "根据匀速直线运动关系计算位移",
      "expression_before": "s = v*t",
      "expression_after": "s = 50",
      "justification": "匀速直线运动关系",
      "verification_type": "logic",
      "operation": null
    }
  ],
  "final_answer": "物体的位移为 50 m。"
}
""".strip()

    fake_client = FakeOpenAIClient(
        response_content
    )

    generator = OpenAISolutionDraftGenerator(
        client=fake_client,
        model="test-model",
    )

    await generator.generate(
        question=(
            "物体以 10 m/s 的速度匀速运动 5 s，"
            "求物体的位移。"
        ),
        subject="physics",
        education_stage="high",
        memory_context="",
        knowledge_context="",
        physics_model_context="",
        calculation_context="",
    )

    arguments = (
        fake_client
        .completions
        .received_arguments
    )

    system_message = (
        arguments["messages"][0]
    )

    assert system_message["role"] == "system"

    system_prompt = system_message["content"]

    assert (
        "你当前负责解答物理问题"
        in system_prompt
    )
    assert "当前面向高中阶段学生" in system_prompt
    assert arguments["reasoning_effort"] == "high"
    assert arguments["extra_body"] == {
        "thinking": {
            "type": "enabled",
        }
    }

async def test_generator_sends_physics_model_context_to_user_prompt():
    """
    Physics Modeling Context 必须作为独立区域
    进入 Solution Agent 的用户消息。
    """
    response_content = """
{
  "steps": [
    {
      "step_id": 1,
      "description": "根据平均速度定义建立关系",
      "expression_before": "v = s / t",
      "expression_after": "v = 120 / 2",
      "justification": "平均速度等于总路程除以总时间",
      "verification_type": "formula",
      "operation": null,
      "variable": null,
      "right_expression": null,
      "lower_bound": null,
      "upper_bound": null,
      "limit_point": null
    }
  ],
  "final_answer": "继续根据确定性计算结果得到平均速度。"
}
""".strip()

    fake_client = FakeOpenAIClient(
        response_content
    )

    generator = OpenAISolutionDraftGenerator(
        client=fake_client,
        model="test-model",
    )

    physics_context = (
        "使用规律：average speed definition\n"
        "符号关系：v = s / t\n"
        "代入关系：v = 120 / 2"
    )

    await generator.generate(
        question=(
            "汽车 2 小时行驶 120 千米，"
            "平均速度是多少？"
        ),
        subject="physics",
        education_stage="middle",
        memory_context="",
        knowledge_context="",
        physics_model_context=(
            physics_context
        ),
        calculation_context=(
            "精确结果：60"
        ),
    )

    arguments = (
        fake_client
        .completions
        .received_arguments
    )

    user_payload = "\n".join(
        message["content"] for message in arguments["messages"]
    )

    assert "【前置物理建模结果】" in user_payload
    assert "average speed definition" in user_payload
    assert "v = s / t" in user_payload
    assert "v = 120 / 2" in user_payload

    assert "【确定性数学工具结果】" in user_payload
    assert "精确结果：60" in user_payload

async def test_rejects_empty_content_and_logs_provider_diagnostics(
    monkeypatch,
):
    """
    content 为空时必须继续明确失败，
    同时记录 Provider 诊断信息。

    reasoning_content 只能用于诊断，
    不得被当成最终 SolutionDraft。
    """
    warning_calls = []

    def fake_warning(
        message: str,
        *args,
    ):
        warning_calls.append(
            (message, args)
        )

    monkeypatch.setattr(
        solution_generator_module.logger,
        "warning",
        fake_warning,
    )

    reasoning_content = (
        '{"steps": [], '
        '"final_answer": "thinking output"}'
    )

    generator = OpenAISolutionDraftGenerator(
        client=FakeOpenAIClient(
            "",
            reasoning_content=(
                reasoning_content
            ),
            finish_reason="stop",
        ),
        model="test-model",
    )

    with pytest.raises(
        SolutionDraftGenerationError,
        match="返回了空内容",
    ):
        await generator.generate(
            question="测试空响应",
            subject="physics",
            education_stage="middle",
            memory_context="",
            knowledge_context="",
            physics_model_context="",
            calculation_context="",
        )

    assert len(warning_calls) == 1

    message, args = warning_calls[0]

    assert (
        "Solution Agent 返回空内容"
        in message
    )

    assert args[0] == "stop"
    assert args[1] == ""
    assert (
        reasoning_content
        in args[2]
    )
