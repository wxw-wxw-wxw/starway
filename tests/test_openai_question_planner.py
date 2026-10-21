"""
OpenAI-compatible 问题规划器测试。

测试使用 Fake SDK Client，不访问网络，
不会消耗真实模型 API。
"""

from types import SimpleNamespace

import pytest

from agent.planners.openai_planner import (
    OpenAIQuestionPlanner,
    QuestionPlanningError,
)


class FakeCompletions:
    """
    模拟 client.chat.completions。

    create() 返回与 OpenAI-compatible SDK
    基本结构一致的响应对象。
    """

    def __init__(
        self,
        content: str,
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

    def __init__(self, content: str):
        self.completions = FakeCompletions(content)

        self.chat = SimpleNamespace(
            completions=self.completions,
        )


async def test_openai_question_planner_parses_valid_json():
    """
    规划器应将合法 JSON 转换为 QuestionPlan，
    并向模型传递正确参数。
    """
    response_content = """
{
  "question_type": "calculation",
  "knowledge_points": ["二次函数", "配方法"],
  "needs_retrieval": true,
  "retrieval_target": "worked_example",
  "needs_calculation": true,
  "needs_verification": true,
  "answer_style": "step_by_step",
  "confidence": 0.94,
  "reason": "需要参考例题并验证计算结果"
}
""".strip()

    fake_client = FakeOpenAIClient(response_content)

    planner = OpenAIQuestionPlanner(
        client=fake_client,
        model="test-planner-model",
        temperature=0.0,
    )

    plan = await planner.plan(
        question="用配方法求二次函数的最小值",
        subject="math",
    )

    assert plan.question_type == "calculation"
    assert plan.needs_retrieval is True
    assert plan.retrieval_target == "worked_example"
    assert plan.needs_calculation is True
    assert plan.confidence == 0.94

    arguments = fake_client.completions.received_arguments

    assert arguments["model"] == "test-planner-model"
    assert arguments["temperature"] == 0.0
    assert arguments["stream"] is False
    assert arguments["reasoning_effort"] == "high"
    assert arguments["extra_body"] == {
        "thinking": {
            "type": "enabled",
        }
    }
    assert arguments["messages"][-1]["content"] == (
        "用配方法求二次函数的最小值"
    )


async def test_openai_question_planner_accepts_json_code_block():
    """
    即使模型使用 Markdown JSON 代码块包装结果，
    规划器也应正确提取和校验。
    """
    response_content = """
```json
{
  "question_type": "concept",
  "knowledge_points": ["导数"],
  "needs_retrieval": true,
  "retrieval_target": "concept",
  "needs_calculation": false,
  "needs_verification": true,
  "answer_style": "detailed",
  "confidence": 0.9,
  "reason": "需要参考教材定义进行概念讲解"
}""".strip()
    planner = OpenAIQuestionPlanner(
        client=FakeOpenAIClient(response_content),
        model="test-planner-model",
    )

    plan = await planner.plan(
        question="什么是导数？",
        subject="math",
    )

    assert plan.question_type == "concept"
    assert plan.knowledge_points == ["导数"]
    assert plan.needs_retrieval is True

async def test_openai_question_planner_rejects_invalid_json():
        """模型返回非 JSON 内容时，应抛出明确的规划异常。
        最终兜底由工作流负责，而不是在具体规划器里静默处理。
        """
        planner = OpenAIQuestionPlanner(
        client=FakeOpenAIClient(
        "这是一段普通文本，不是 JSON。"
            ),
        model="test-planner-model",
        )

        with pytest.raises(
            QuestionPlanningError,
            match="不是合法的 QuestionPlan",
        ):
            await planner.plan(
                question="测试非法响应",
                subject="math",
        )

async def test_openai_question_planner_rejects_invalid_schema():
        """
        即使 JSON 语法正确，枚举值或字段类型非法时，
        也必须由 Pydantic 拒绝。
        """
        response_content = """
        {
        "question_type": "unknown_type",
        "knowledge_points": [],
        "needs_retrieval": true,
        "retrieval_target": "general",
        "needs_calculation": false,
        "needs_verification": true,
        "answer_style": "step_by_step",
        "confidence": 1.5,
        "reason": "非法测试数据"
        }
        """.strip()
        planner = OpenAIQuestionPlanner(
            client=FakeOpenAIClient(response_content),
            model="test-planner-model",
        )

        with pytest.raises(QuestionPlanningError):
            await planner.plan(
                question="测试 Schema 校验",
                subject="math",
            )

@pytest.mark.asyncio
async def test_planner_sends_subject_aware_system_prompt():
    """
    OpenAI Planner 应把 subject-aware Prompt
    真正发送给模型客户端。
    """
    response_content = """
{
  "question_type": "calculation",
  "knowledge_points": ["牛顿第二定律"],
  "needs_retrieval": true,
  "retrieval_target": "concept",
  "needs_calculation": true,
  "needs_verification": true,
  "answer_style": "step_by_step",
  "confidence": 0.9,
  "reason": "需要物理规律并进行定量计算"
}
""".strip()

    fake_client = FakeOpenAIClient(
        response_content
    )

    planner = OpenAIQuestionPlanner(
        client=fake_client,
        model="test-planner-model",
        temperature=0.0,
    )

    await planner.plan(
        question="质量为 2kg 的物体受到 10N 合力，加速度是多少？",
        subject="physics",
    )

    arguments = (
        fake_client
        .completions
        .received_arguments
    )

    system_prompt = (
        arguments["messages"][0]["content"]
    )

    assert "物理建模" in system_prompt

async def test_openai_question_planner_rejects_empty_content():
    """
    模型没有返回最终文本内容时，
    Planner 应抛出明确的规划异常。
    """
    planner = OpenAIQuestionPlanner(
        client=FakeOpenAIClient(""),
        model="test-planner-model",
    )

    with pytest.raises(
        QuestionPlanningError,
        match="返回了空内容",
    ):
        await planner.plan(
            question="什么是一次函数？",
            subject="math",
        )