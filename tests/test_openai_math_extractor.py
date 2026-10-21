"""
OpenAI-compatible 数学任务提取器测试。

测试使用 Fake Client，不访问真实模型 API。
"""

from types import SimpleNamespace

import pytest

from agent.extractors.openai_math_extractor import (
    MathTaskExtractionError,
    OpenAIMathTaskExtractor,
)


class FakeCompletions:
    """
    模拟 OpenAI-compatible completions 接口。
    """

    def __init__(self, content: str):
        self.content = content
        self.received_arguments = None

    async def create(self, **kwargs):
        self.received_arguments = kwargs

        return SimpleNamespace(
            choices=[
                SimpleNamespace(
                    message=SimpleNamespace(
                        content=self.content,
                    )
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


async def test_extracts_derivative_task():
    """
    提取器应将求导问题转换为 CalculationTask。
    """
    response_content = """
{
  "operation": "differentiate",
  "expression": "x**3 + 2*x",
  "variable": "x",
  "right_expression": "0",
  "lower_bound": null,
  "upper_bound": null,
  "limit_point": null
}
""".strip()

    fake_client = FakeOpenAIClient(
        response_content
    )

    extractor = OpenAIMathTaskExtractor(
        client=fake_client,
        model="test-model",
        temperature=0.0,
    )

    task = await extractor.extract(
        question="求 f(x)=x³+2x 的导数",
        subject="math",
    )

    assert task.operation == "differentiate"
    assert task.expression == "x**3 + 2*x"
    assert task.variable == "x"

    arguments = (
        fake_client
        .completions
        .received_arguments
    )

    assert arguments["model"] == "test-model"
    assert arguments["temperature"] == 0.0
    assert arguments["stream"] is False

    assert arguments["extra_body"] == {
        "thinking": {
            "type": "disabled",
        }
    }
    
    assert "reasoning_effort" not in arguments

async def test_extracts_equation_task():
    """
    解方程时，等号两边应分别写入对应字段。
    """
    response_content = """
{
  "operation": "solve",
  "expression": "x**2 - 5*x + 6",
  "variable": "x",
  "right_expression": "0",
  "lower_bound": null,
  "upper_bound": null,
  "limit_point": null
}
""".strip()

    extractor = OpenAIMathTaskExtractor(
        client=FakeOpenAIClient(
            response_content
        ),
        model="test-model",
    )

    task = await extractor.extract(
        question="解方程 x²-5x+6=0",
        subject="math",
    )

    assert task.operation == "solve"
    assert task.expression == "x**2 - 5*x + 6"
    assert task.right_expression == "0"


async def test_accepts_json_code_block():
    """
    模型使用 Markdown JSON 代码块时仍应正确提取。
    """
    response_content = """
```json
{
  "operation": "limit",
  "expression": "sin(x)/x",
  "variable": "x",
  "right_expression": "0",
  "lower_bound": null,
  "upper_bound": null,
  "limit_point": "0"
}""".strip()
    extractor = OpenAIMathTaskExtractor(
        client=FakeOpenAIClient(
        response_content
        ),
        model="test-model",
    )

    task = await extractor.extract(
        question="求 sin(x)/x 在 x 趋近于 0 时的极限",
        subject="math",
    )

    assert task.operation == "limit"
    assert task.limit_point == "0"
async def test_rejects_invalid_calculation_task():
    """
    JSON 合法但任务缺少必填字段时，应抛出提取异常。
    """
    response_content = """
    {
    "operation": "limit",
    "expression": "sin(x)/x",
    "variable": "x",
    "right_expression": "0",
    "lower_bound": null,
    "upper_bound": null,
    "limit_point": null
    }
    """.strip()   
    extractor = OpenAIMathTaskExtractor(
        client=FakeOpenAIClient(
            response_content
        ),
        model="test-model",
    )

    with pytest.raises(
        MathTaskExtractionError,
        match="不是合法的 CalculationTask",
    ):
        await extractor.extract(
            question="测试非法极限任务",
            subject="math",
        )
async def test_rejects_non_json_response():
    """
    模型返回普通文本时，应抛出明确异常。
    """
    extractor = OpenAIMathTaskExtractor(
    client=FakeOpenAIClient(
    "这不是 JSON"
    ),
    model="test-model",
    )

    with pytest.raises(
        MathTaskExtractionError,
    ):
        await extractor.extract(
            question="测试非法响应",
            subject="math",
        )

@pytest.mark.asyncio
async def test_extractor_sends_subject_aware_system_prompt():
    """
    OpenAI Extractor 应根据 subject 构建并发送
    对应学科的 System Prompt。
    """
    client = FakeOpenAIClient(
        """
{
  "operation": "solve",
  "expression": "10",
  "variable": "a",
  "right_expression": "2*a"
}
""".strip()
    )

    extractor = OpenAIMathTaskExtractor(
        client=client,
        model="test-model",
        temperature=0.0,
    )

    task = await extractor.extract(
        question="已知方程 10 = 2*a，求 a",
        subject="physics",
    )

    assert task is not None
    assert task.operation == "solve"
    assert task.variable == "a"

    arguments = (
        client
        .chat
        .completions
        .received_arguments
    )

    system_prompt = (
        arguments["messages"][0]["content"]
    )

    assert "物理模型" in system_prompt
    assert "不负责独立选择" in system_prompt

async def test_extracts_simplify_task_without_variable():
    """
    simplify 不依赖数学变量。

    模型将不适用的 variable 输出为空字符串时，
    Schema 应将其归一化为 None。
    """
    response_content = """
{
  "operation": "simplify",
  "expression": "120/2",
  "variable": "",
  "right_expression": "0",
  "lower_bound": null,
  "upper_bound": null,
  "limit_point": null
}
""".strip()

    extractor = OpenAIMathTaskExtractor(
        client=FakeOpenAIClient(
            response_content
        ),
        model="test-model",
    )

    task = await extractor.extract(
        question="120 千米除以 2 小时是多少",
        subject="physics",
    )

    assert task.operation == "simplify"
    assert task.expression == "120/2"
    assert task.variable is None

async def test_rejects_derivative_task_without_variable():
    """
    differentiate 必须显式提供数学变量。
    """
    response_content = """
{
  "operation": "differentiate",
  "expression": "x**2",
  "variable": "",
  "right_expression": "0",
  "lower_bound": null,
  "upper_bound": null,
  "limit_point": null
}
""".strip()

    extractor = OpenAIMathTaskExtractor(
        client=FakeOpenAIClient(
            response_content
        ),
        model="test-model",
    )

    with pytest.raises(
        MathTaskExtractionError,
        match="不是合法的 CalculationTask",
    ):
        await extractor.extract(
            question="求 x² 的导数",
            subject="math",
        )

async def test_returns_none_when_no_direct_calculation_task():
    """
    当前问题没有已经形成的可执行数学任务时，
    JSON null 应被解析为 None。
    """
    extractor = OpenAIMathTaskExtractor(
        client=FakeOpenAIClient(
            "null"
        ),
        model="test-model",
    )

    task = await extractor.extract(
        question=(
            "一辆汽车 2 小时行驶 120 千米，"
            "平均速度是多少？"
        ),
        subject="physics",
    )

    assert task is None

async def test_rejects_all_null_calculation_task_object():
    """
    全字段为 null 的对象不是合法的 no-task 表达，
    no-task 必须使用 JSON null。
    """
    response_content = """
{
  "operation": null,
  "expression": null,
  "variable": null,
  "right_expression": null,
  "lower_bound": null,
  "upper_bound": null,
  "limit_point": null
}
""".strip()

    extractor = OpenAIMathTaskExtractor(
        client=FakeOpenAIClient(
            response_content
        ),
        model="test-model",
    )

    with pytest.raises(
        MathTaskExtractionError,
        match="不是合法的 CalculationTask",
    ):
        await extractor.extract(
            question="测试全 null 对象",
            subject="physics",
        )