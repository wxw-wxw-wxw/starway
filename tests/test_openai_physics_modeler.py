"""
OpenAIPhysicsModeler 单元测试。

所有测试使用 Fake OpenAI-compatible Client，
不调用真实模型 API。
"""

from types import SimpleNamespace

import pytest

from agent.modelers.base import (
    PhysicsModelingError,
)
from agent.modelers.openai_physics_modeler import (
    OpenAIPhysicsModeler,
)
from agent.schemas import PhysicsModel


VALID_PHYSICS_MODEL_JSON = """
{
  "known_quantities": [
    {
      "name": "distance",
      "symbol": "s",
      "value": "120",
      "unit": "km"
    },
    {
      "name": "time",
      "symbol": "t",
      "value": "2",
      "unit": "h"
    }
  ],
  "target_quantity": {
    "name": "average_speed",
    "symbol": "v",
    "value": null,
    "unit": "km/h"
  },
  "law_name": "average speed definition",
  "law_expression": "v = s / t",
  "applicability_reason": "已知总路程和总时间，可以使用平均速度定义。",
  "substitution_expression": "v = 120 / 2",
  "calculation_expression": "120 / 2"
}
""".strip()


class FakeCompletions:
    """
    模拟 OpenAI-compatible chat.completions。

    同时记录 create() 参数，
    便于测试 Prompt 和模型配置是否正确传播。
    """

    def __init__(
        self,
        content: str,
        *,
        reasoning_content: str | None = None,
        finish_reason: str = "stop",
        error: Exception | None = None,
    ):
        self.content = content
        self.reasoning_content = (
            reasoning_content
        )
        self.finish_reason = finish_reason
        self.error = error
        self.received_arguments = None

    async def create(
        self,
        **kwargs,
    ):
        """
        返回模拟的 OpenAI-compatible Response。
        """
        self.received_arguments = kwargs

        if self.error is not None:
            raise self.error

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


class FakeChat:
    """
    模拟 client.chat。
    """

    def __init__(
        self,
        completions: FakeCompletions,
    ):
        self.completions = completions


class FakeOpenAIClient:
    """
    模拟最小 OpenAI-compatible Client。
    """

    def __init__(
        self,
        completions: FakeCompletions,
    ):
        self.chat = FakeChat(
            completions
        )


def build_modeler(
    content: str,
    *,
    reasoning_content: str | None = None,
    finish_reason: str = "stop",
    error: Exception | None = None,
) -> tuple[
    OpenAIPhysicsModeler,
    FakeCompletions,
]:
    """
    构造测试使用的 Modeler 和可观察 Fake。
    """
    completions = FakeCompletions(
        content,
        reasoning_content=reasoning_content,
        finish_reason=finish_reason,
        error=error,
    )

    modeler = OpenAIPhysicsModeler(
        client=FakeOpenAIClient(
            completions
        ),
        model="test-physics-model",
        temperature=0.0,
    )

    return modeler, completions


@pytest.mark.asyncio
async def test_openai_physics_modeler_parses_valid_model():
    """
    合法 PhysicsModel JSON 应被解析为
    PhysicsModel 对象。
    """
    modeler, completions = build_modeler(
        VALID_PHYSICS_MODEL_JSON
    )

    physics_model = await modeler.model(
        question=(
            "一辆汽车 2 小时行驶 120 千米，"
            "平均速度是多少？"
        ),
        education_stage="middle",
        knowledge_context="平均速度等于总路程除以总时间。",
    )

    assert isinstance(
        physics_model,
        PhysicsModel,
    )

    assert (
        physics_model.target_quantity.symbol
        == "v"
    )

    assert (
        physics_model.calculation_expression
        == "120 / 2"
    )

    arguments = (
        completions.received_arguments
    )

    assert (
        arguments["model"]
        == "test-physics-model"
    )

    assert arguments["temperature"] == 0.0
    assert arguments["stream"] is False
    assert arguments["reasoning_effort"] == "high"
    assert arguments["extra_body"] == {
        "thinking": {
            "type": "enabled",
        }
    }

@pytest.mark.asyncio
async def test_openai_physics_modeler_accepts_numeric_quantity_values():
    """
    Provider 将已知物理量输出为 JSON number 时，
    Modeler 应成功建立 PhysicsModel。

    这是功率 Real Eval 暴露问题的回归测试。
    """
    numeric_payload = """
    {
      "known_quantities": [
        {
          "name": "work",
          "symbol": "W",
          "value": 1200,
          "unit": "J"
        },
        {
          "name": "time",
          "symbol": "t",
          "value": 60,
          "unit": "s"
        }
      ],
      "target_quantity": {
        "name": "power",
        "symbol": "P",
        "value": null,
        "unit": "W"
      },
      "law_name": "power definition",
      "law_expression": "P = W / t",
      "applicability_reason": "已知做功和完成这些功所用时间。",
      "substitution_expression": "P = 1200 / 60",
      "calculation_expression": "1200 / 60"
    }
    """.strip()

    modeler, _ = build_modeler(
        numeric_payload
    )

    physics_model = await modeler.model(
        question=(
            "某机器在 60 秒内做功 1200 焦耳，"
            "它的功率是多少？"
        ),
        education_stage="middle",
        knowledge_context="",
    )

    assert isinstance(
        physics_model,
        PhysicsModel,
    )

    assert (
        physics_model.known_quantities[0].value
        == "1200"
    )

    assert (
        physics_model.known_quantities[1].value
        == "60"
    )

    assert (
        physics_model.calculation_expression
        == "1200 / 60"
    )


@pytest.mark.asyncio
async def test_openai_physics_modeler_sends_context_to_model():
    """
    当前问题、学段和知识上下文
    必须进入 Modeler 的用户消息。
    """
    modeler, completions = build_modeler(
        VALID_PHYSICS_MODEL_JSON
    )

    await modeler.model(
        question="汽车平均速度是多少？",
        education_stage="middle",
        knowledge_context="可信教材公式。",
    )

    arguments = (
        completions.received_arguments
    )

    messages = arguments["messages"]

    assert (
        "Physics Modeling Tool"
        in messages[0]["content"]
    )

    user_content = messages[1]["content"]

    assert (
        "汽车平均速度是多少？"
        in user_content
    )

    assert "middle" in user_content

    assert (
        "可信教材公式"
        in user_content
    )


@pytest.mark.asyncio
async def test_openai_physics_modeler_returns_none_for_json_null():
    """
    JSON null 是合法的 No PhysicsModel 状态。
    """
    modeler, _ = build_modeler(
        "null"
    )

    physics_model = await modeler.model(
        question="什么是惯性？",
        education_stage="middle",
        knowledge_context="",
    )

    assert physics_model is None


@pytest.mark.asyncio
async def test_openai_physics_modeler_accepts_markdown_json_fence():
    """
    即使模型错误地包裹 Markdown JSON 代码块，
    Adapter 仍应能够提取对象。
    """
    content = (
        "```json\n"
        f"{VALID_PHYSICS_MODEL_JSON}\n"
        "```"
    )

    modeler, _ = build_modeler(
        content
    )

    physics_model = await modeler.model(
        question="测试题",
        education_stage="middle",
        knowledge_context="",
    )

    assert isinstance(
        physics_model,
        PhysicsModel,
    )


@pytest.mark.asyncio
async def test_openai_physics_modeler_rejects_empty_content():
    """
    content 为空时必须明确失败，
    reasoning_content 不能被偷当最终结果。
    """
    modeler, _ = build_modeler(
        "",
        reasoning_content=(
            VALID_PHYSICS_MODEL_JSON
        ),
    )

    with pytest.raises(
        PhysicsModelingError,
        match="返回了空内容",
    ):
        await modeler.model(
            question="测试题",
            education_stage="middle",
            knowledge_context="",
        )


@pytest.mark.asyncio
async def test_openai_physics_modeler_rejects_invalid_json():
    """
    没有完整 JSON 对象的响应必须失败。
    """
    modeler, _ = build_modeler(
        "这不是 JSON"
    )

    with pytest.raises(
        PhysicsModelingError,
        match="没有可解析的 JSON",
    ):
        await modeler.model(
            question="测试题",
            education_stage="middle",
            knowledge_context="",
        )


@pytest.mark.asyncio
async def test_openai_physics_modeler_rejects_invalid_schema():
    """
    JSON 可以解析但违反 PhysicsModel Contract 时，
    必须抛出 PhysicsModelingError。
    """
    invalid_json = (
        VALID_PHYSICS_MODEL_JSON.replace(
            '"value": null',
            '"value": "60"',
            1,
        )
    )

    modeler, _ = build_modeler(
        invalid_json
    )

    with pytest.raises(
        PhysicsModelingError,
        match="不是合法的 PhysicsModel",
    ):
        await modeler.model(
            question="测试题",
            education_stage="middle",
            knowledge_context="",
        )


@pytest.mark.asyncio
async def test_openai_physics_modeler_rejects_all_null_object():
    """
    所有字段均为 null 的对象不是
    合法的 No Model 状态。

    No Model 必须严格使用 JSON null。
    """
    modeler, _ = build_modeler(
        """
        {
          "known_quantities": null,
          "target_quantity": null,
          "law_name": null,
          "law_expression": null,
          "applicability_reason": null,
          "substitution_expression": null,
          "calculation_expression": null
        }
        """
    )

    with pytest.raises(
        PhysicsModelingError,
        match="不是合法的 PhysicsModel",
    ):
        await modeler.model(
            question="测试题",
            education_stage="middle",
            knowledge_context="",
        )


@pytest.mark.asyncio
async def test_openai_physics_modeler_wraps_api_error():
    """
    Provider 调用异常必须被包装成
    PhysicsModelingError。
    """
    modeler, _ = build_modeler(
        "",
        error=RuntimeError(
            "provider unavailable"
        ),
    )

    with pytest.raises(
        PhysicsModelingError,
        match="模型调用失败",
    ):
        await modeler.model(
            question="测试题",
            education_stage="middle",
            knowledge_context="",
        )