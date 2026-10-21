"""学习事件候选抽取与证据边界测试。"""

import json  # 构造模型返回并检查送入模型的证据内容。
from typing import Any  # 为可替换的假模型声明精确输入类型。

import pytest  # 执行异步测试和参数化行为检查。
from pydantic import ValidationError  # 验证无效来源和候选被拒绝。

from contracts.learning_event import (  # 使用正式的 Runtime 提取契约。
    LearningEventCandidate,
    LearningEventExtractionRequest,
    LearningEventSource,
)
from services.learning_event_extractor import (  # 测试候选提取和模型错误映射。
    LearningEventExtractionError,
    LearningEventExtractor,
)


def extraction_request() -> LearningEventExtractionRequest:
    """返回来源字段固定的物理主线请求。"""
    return LearningEventExtractionRequest(
        source=LearningEventSource(
            user_id="11111111-1111-4111-8111-111111111111",
            conversation_id="22222222-2222-4222-8222-222222222222",
            agent_run_id="33333333-3333-4333-8333-333333333333",
            source_type="main",
            source_id="44444444-4444-4444-8444-444444444444",
        ),
        subject="物理",
        education_stage="高中",
        question="请解释匀变速直线运动。",
        answer="速度随时间均匀变化的直线运动。",
    )


class FakeLearningEventModel:
    """记录输入并返回可控模型候选。"""

    def __init__(self, result: str) -> None:
        self.result = result
        self.messages: list[dict[str, str]] | None = None
        self.model: str | None = None

    async def complete(
        self,
        *,
        messages: list[dict[str, str]],
        model: str,
        max_output_tokens: int,
    ) -> str:
        self.messages = messages
        self.model = model
        assert max_output_tokens == 2500
        return self.result


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("direction", "strength"),
    [
        ("neutral", "low"),
        ("positive", "medium"),
        ("negative", "low"),
    ],
)
async def test_extractor_returns_valid_evidence_candidates(
    direction: str,
    strength: str,
) -> None:
    """中性、正向和负向候选均保留合法证据强度。"""
    model = FakeLearningEventModel(
        json.dumps(
            {
                "candidates": [
                    {
                        "knowledge_point_key": "physics.kinematics.uniform_acceleration",
                        "knowledge_point_label": "匀变速直线运动",
                        "evidence_direction": direction,
                        "evidence_strength": strength,
                        "confidence": 0.72,
                        "summary": "学生围绕匀变速直线运动提出了具体问题。",
                    }
                ]
            },
            ensure_ascii=False,
        )
    )
    extractor = LearningEventExtractor(model=model, model_name="test-model")

    response = await extractor.extract(extraction_request())

    assert len(response.candidates) == 1
    assert response.candidates[0].evidence_direction == direction
    assert response.candidates[0].evidence_strength == strength
    assert response.source == extraction_request().source
    assert model.model == "test-model"
    assert model.messages is not None
    assert "一次普通提问只能是 neutral、low" in model.messages[0]["content"]
    assert "user_id" not in model.messages[1]["content"]


@pytest.mark.asyncio
async def test_extractor_accepts_no_candidate_as_a_completed_decision() -> None:
    """无可靠学习信号时返回空列表，而不是编造掌握判断。"""
    extractor = LearningEventExtractor(
        model=FakeLearningEventModel('{"candidates": []}'),
        model_name="test-model",
    )

    response = await extractor.extract(extraction_request())

    assert response.candidates == ()
    assert response.source == extraction_request().source


@pytest.mark.asyncio
async def test_extractor_rejects_invalid_or_unbounded_model_output() -> None:
    """无效枚举、空文本和超量候选会变为可重试提取错误。"""
    invalid_outputs = [
        '{"candidates": "none"}',
        json.dumps(
            {
                "candidates": [
                    {
                        "knowledge_point_key": "physics.kinematics",
                        "knowledge_point_label": "匀变速直线运动",
                        "evidence_direction": "not_mastered",
                        "evidence_strength": "high",
                        "confidence": 0.9,
                        "summary": "无效枚举",
                    }
                ]
            },
            ensure_ascii=False,
        ),
        json.dumps({"candidates": [{} for _ in range(6)]}),
    ]
    for output in invalid_outputs:
        extractor = LearningEventExtractor(
            model=FakeLearningEventModel(output),
            model_name="test-model",
        )
        with pytest.raises(LearningEventExtractionError):
            await extractor.extract(extraction_request())


@pytest.mark.asyncio
async def test_extractor_maps_provider_failure_to_safe_error() -> None:
    """模型故障变成统一异常，不暴露供应商错误正文。"""

    class FailingModel:
        async def complete(
            self,
            *,
            messages: list[dict[str, str]],
            model: str,
            max_output_tokens: int,
        ) -> str:
            raise RuntimeError("provider-secret-and-source-text")

    extractor = LearningEventExtractor(
        model=FailingModel(),
        model_name="test-model",
    )

    with pytest.raises(LearningEventExtractionError) as error:
        await extractor.extract(extraction_request())

    assert "provider-secret-and-source-text" not in str(error.value)


def test_learning_event_contract_rejects_blank_or_invalid_source() -> None:
    """输入来源不可缺少，候选不允许空白字段或越界置信度。"""
    request_data: dict[str, Any] = extraction_request().model_dump(mode="json")
    request_data["question"] = "   "
    with pytest.raises(ValidationError):
        LearningEventExtractionRequest.model_validate(request_data)

    with pytest.raises(ValidationError):
        LearningEventCandidate(
            knowledge_point_key="physics.kinematics",
            knowledge_point_label="匀变速直线运动",
            evidence_direction="neutral",
            evidence_strength="low",
            confidence=1.1,
            summary="候选摘要",
        )
