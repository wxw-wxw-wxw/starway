"""
复习出题与评价结构化模型的严格校验测试。
"""

import copy  # 从合法载荷派生非法载荷，避免逐条手写整份结构。
from typing import Any  # 为表驱动载荷声明精确类型。

import pytest  # 表驱动覆盖合法与非法结构。
from pydantic import ValidationError  # 确认非法结构一律失败。

from agent.review.schemas import (  # 测试复习专用结构化模型。
    MAX_REVIEW_GRADING_RULE_CRITERION_LENGTH,
    MAX_REVIEW_GRADING_RULE_ITEM_COUNT,
    MAX_REVIEW_KNOWLEDGE_POINT_COUNT,
    MAX_REVIEW_KNOWLEDGE_POINT_LENGTH,
    ReviewEvaluationOutput,
    ReviewGenerationOutput,
)
from contracts.agent_runtime import (  # 核对协议 1.1 的长度上限和隐藏输出结构。
    MAX_REVIEW_OUTPUT_FEEDBACK_LENGTH,
    MAX_REVIEW_OUTPUT_QUESTION_LENGTH,
    MAX_REVIEW_OUTPUT_REASON_LENGTH,
    MAX_REVIEW_OUTPUT_STANDARD_ANSWER_LENGTH,
    AgentRuntimeCompletedEvent,
    AgentRuntimeReviewGenerationOutput,
    validate_agent_runtime_event_for_mode,
)


# 与 tests/test_agent_runtime_contract.py 和 Go 侧 contract_test.go
# 使用同一份冻结字面量：这里断言内部结构能原样编出协议 1.1 的字节。
REVIEW_EVALUATE_COMPLETED_EVENT_JSON = (
    '{"request_id":"review-evaluate-1",'
    '"type":"completed",'
    '"output":{"result":"passed","confidence":0.92,'
    '"feedback":"解答完整，检验步骤正确。",'
    '"reason":"两步都正确，可以判定通过。"}}'
)


def valid_generation_payload() -> dict[str, Any]:
    """返回一份合法的出题结构。"""
    return {
        "question_content": (
            "解方程 2x + 3 = 7，并写出检验步骤。"
        ),
        "question_type": "calculation",
        "difficulty": "medium",
        "standard_answer": "x = 2",
        "grading_rules": {
            "version": 1,
            "items": [
                {
                    "criterion": "移项后解出 x = 2",
                    "points": 2,
                },
                {
                    "criterion": "写出检验步骤",
                    "points": 1,
                },
            ],
        },
        "knowledge_points": [
            "math.middle.equation."
            "linear_equation_one_variable"
        ],
    }


def valid_evaluation_payload() -> dict[str, Any]:
    """返回一份合法的评价结构。"""
    return {
        "result": "passed",
        "confidence": 0.92,
        "feedback": "解答完整，检验步骤正确。",
        "reason": "两步都正确，可以判定通过。",
    }


def mutated_generation(
    **overrides: Any,
) -> dict[str, Any]:
    """在合法出题结构上覆盖字段。"""
    payload = copy.deepcopy(
        valid_generation_payload()
    )
    payload.update(overrides)

    return payload


def mutated_evaluation(
    **overrides: Any,
) -> dict[str, Any]:
    """在合法评价结构上覆盖字段。"""
    payload = copy.deepcopy(
        valid_evaluation_payload()
    )
    payload.update(overrides)

    return payload


def without(
    payload: dict[str, Any],
    field_name: str,
) -> dict[str, Any]:
    """删除一个必需字段，用于验证缺字段失败。"""
    result = copy.deepcopy(payload)
    result.pop(field_name)

    return result


def grading_rules_with(
    items: list[dict[str, Any]],
) -> dict[str, Any]:
    """构造只替换评分项的评分规则。"""
    return {
        "version": 1,
        "items": items,
    }


def test_review_generation_accepts_valid_structure():
    """合法出题结构保留全部字段原文。"""
    output = ReviewGenerationOutput.model_validate(
        valid_generation_payload()
    )

    assert (
        output.question_content
        == "解方程 2x + 3 = 7，并写出检验步骤。"
    )
    assert output.question_type == "calculation"
    assert output.difficulty == "medium"
    assert output.standard_answer == "x = 2"
    assert output.grading_rules.version == 1
    assert len(output.grading_rules.items) == 2
    assert output.grading_rules.items[0].points == 2
    assert output.knowledge_points == (
        "math.middle.equation."
        "linear_equation_one_variable",
    )


def test_review_grading_rules_version_defaults_to_one():
    """模型可以省略评分规则版本，缺省值固定为 1。"""
    payload = valid_generation_payload()
    payload["grading_rules"] = grading_rules_with(
        [{"criterion": "解出 x = 2", "points": 2}]
    )

    output = ReviewGenerationOutput.model_validate(
        payload
    )

    assert output.grading_rules.version == 1


def test_review_generation_rejects_missing_fields():
    """缺少任一必需字段都失败。"""
    for field_name in valid_generation_payload():
        with pytest.raises(ValidationError):
            ReviewGenerationOutput.model_validate(
                without(
                    valid_generation_payload(),
                    field_name,
                )
            )


@pytest.mark.parametrize(
    ("name", "payload"),
    [
        (
            "题面为空",
            mutated_generation(question_content="   "),
        ),
        (
            "题面超长",
            mutated_generation(
                question_content=(
                    "题" * (
                        MAX_REVIEW_OUTPUT_QUESTION_LENGTH
                        + 1
                    )
                )
            ),
        ),
        (
            "参考答案为空",
            mutated_generation(standard_answer=""),
        ),
        (
            "参考答案超长",
            mutated_generation(
                standard_answer=(
                    "答" * (
                        MAX_REVIEW_OUTPUT_STANDARD_ANSWER_LENGTH
                        + 1
                    )
                )
            ),
        ),
        (
            "题型不在白名单",
            mutated_generation(question_type="essay"),
        ),
        (
            "难度不在白名单",
            mutated_generation(difficulty="hard"),
        ),
        (
            "额外字段",
            mutated_generation(hint_count=1),
        ),
        (
            "知识点为空",
            mutated_generation(knowledge_points=[]),
        ),
        (
            "知识点过多",
            mutated_generation(
                knowledge_points=[
                    f"知识点{index}"
                    for index in range(
                        MAX_REVIEW_KNOWLEDGE_POINT_COUNT
                        + 1
                    )
                ]
            ),
        ),
        (
            "知识点重复",
            mutated_generation(
                knowledge_points=["一元一次方程", "一元一次方程"]
            ),
        ),
        (
            "知识点只包含空白",
            mutated_generation(
                knowledge_points=["   "]
            ),
        ),
        (
            "知识点超长",
            mutated_generation(
                knowledge_points=[
                    "点"
                    * (
                        MAX_REVIEW_KNOWLEDGE_POINT_LENGTH
                        + 1
                    )
                ]
            ),
        ),
        (
            "评分规则不是对象",
            mutated_generation(grading_rules=[]),
        ),
        (
            "评分规则没有评分项",
            mutated_generation(
                grading_rules=grading_rules_with([])
            ),
        ),
        (
            "评分项过多",
            mutated_generation(
                grading_rules=grading_rules_with(
                    [
                        {
                            "criterion": f"评分项{index}",
                            "points": 1,
                        }
                        for index in range(
                            MAX_REVIEW_GRADING_RULE_ITEM_COUNT
                            + 1
                        )
                    ]
                )
            ),
        ),
        (
            "评分项描述超长",
            mutated_generation(
                grading_rules=grading_rules_with(
                    [
                        {
                            "criterion": (
                                "评"
                                * (
                                    MAX_REVIEW_GRADING_RULE_CRITERION_LENGTH
                                    + 1
                                )
                            ),
                            "points": 1,
                        }
                    ]
                )
            ),
        ),
        (
            "评分项描述为空",
            mutated_generation(
                grading_rules=grading_rules_with(
                    [{"criterion": " ", "points": 1}]
                )
            ),
        ),
        (
            "评分项分值为负",
            mutated_generation(
                grading_rules=grading_rules_with(
                    [{"criterion": "解出 x", "points": -1}]
                )
            ),
        ),
        (
            "评分规则版本非法",
            mutated_generation(
                grading_rules={
                    "version": 2,
                    "items": [
                        {
                            "criterion": "解出 x",
                            "points": 1,
                        }
                    ],
                }
            ),
        ),
    ],
)
def test_review_generation_rejects_invalid_structure(
    name: str,
    payload: dict[str, Any],
) -> None:
    """空白、越界、非法枚举和额外字段都必须失败。"""
    with pytest.raises(ValidationError):
        ReviewGenerationOutput.model_validate(
            payload
        )


def test_review_evaluation_accepts_valid_structure():
    """合法评价结构保留原文。"""
    output = ReviewEvaluationOutput.model_validate(
        valid_evaluation_payload()
    )

    assert output.result == "passed"
    assert output.confidence == 0.92
    assert output.feedback == "解答完整，检验步骤正确。"
    assert output.reason == "两步都正确，可以判定通过。"


def test_review_evaluation_allows_empty_reason():
    """内部理由允许为空字符串，但公开反馈不允许。"""
    output = ReviewEvaluationOutput.model_validate(
        mutated_evaluation(reason="")
    )

    assert output.reason == ""


@pytest.mark.parametrize(
    ("name", "payload"),
    [
        (
            "缺少结果",
            without(valid_evaluation_payload(), "result"),
        ),
        (
            "缺少置信度",
            without(
                valid_evaluation_payload(),
                "confidence",
            ),
        ),
        (
            "缺少公开反馈",
            without(
                valid_evaluation_payload(),
                "feedback",
            ),
        ),
        (
            "缺少内部理由",
            without(
                valid_evaluation_payload(),
                "reason",
            ),
        ),
        (
            "结果不在白名单",
            mutated_evaluation(result="unknown"),
        ),
        (
            "置信度小于零",
            mutated_evaluation(confidence=-0.01),
        ),
        (
            "置信度大于一",
            mutated_evaluation(confidence=1.01),
        ),
        (
            "置信度不是数值",
            mutated_evaluation(confidence="高"),
        ),
        (
            "公开反馈为空",
            mutated_evaluation(feedback="  "),
        ),
        (
            "公开反馈超长",
            mutated_evaluation(
                feedback=(
                    "反"
                    * (
                        MAX_REVIEW_OUTPUT_FEEDBACK_LENGTH
                        + 1
                    )
                )
            ),
        ),
        (
            "内部理由超长",
            mutated_evaluation(
                reason=(
                    "由"
                    * (
                        MAX_REVIEW_OUTPUT_REASON_LENGTH
                        + 1
                    )
                )
            ),
        ),
        (
            "额外字段",
            mutated_evaluation(points=3),
        ),
    ],
)
def test_review_evaluation_rejects_invalid_structure(
    name: str,
    payload: dict[str, Any],
) -> None:
    """非法评价枚举、越界置信度和额外字段都必须失败。"""
    with pytest.raises(ValidationError):
        ReviewEvaluationOutput.model_validate(
            payload
        )


def test_review_generation_maps_to_runtime_output():
    """内部出题结构转换成协议 1.1 的隐藏输出。"""
    output = ReviewGenerationOutput.model_validate(
        valid_generation_payload()
    )

    runtime_output = output.to_runtime_output()

    assert isinstance(
        runtime_output,
        AgentRuntimeReviewGenerationOutput,
    )
    assert (
        runtime_output.question
        == output.question_content
    )
    assert (
        runtime_output.standard_answer
        == output.standard_answer
    )
    assert runtime_output.difficulty == "medium"
    assert runtime_output.grading_rules == {
        "version": 1,
        "items": [
            {
                "criterion": "移项后解出 x = 2",
                "points": 2,
            },
            {
                "criterion": "写出检验步骤",
                "points": 1,
            },
        ],
    }


def test_review_generation_output_passes_mode_validation():
    """转换后的出题结构能被 review_generate 的协议校验接受。"""
    output = ReviewGenerationOutput.model_validate(
        valid_generation_payload()
    )

    event = validate_agent_runtime_event_for_mode(
        {
            "request_id": "review-generate-1",
            "type": "completed",
            "output": (
                output.to_runtime_output()
                .model_dump(mode="json")
            ),
        },
        "review_generate",
    )

    assert event.output is not None


def test_review_evaluation_matches_frozen_wire_golden():
    """内部评价结构编出的字节必须与冻结的协议黄金样例一致。"""
    output = ReviewEvaluationOutput.model_validate(
        valid_evaluation_payload()
    )

    event = AgentRuntimeCompletedEvent(
        request_id="review-evaluate-1",
        type="completed",
        output=output.to_runtime_output(),
    )

    assert (
        event.model_dump_json()
        == REVIEW_EVALUATE_COMPLETED_EVENT_JSON
    )


def test_review_generation_limits_match_runtime_contract():
    """出题长度上限与协议常量逐项一致，边界内外都验证。"""
    accepted = ReviewGenerationOutput.model_validate(
        mutated_generation(
            question_content=(
                "题" * MAX_REVIEW_OUTPUT_QUESTION_LENGTH
            ),
            standard_answer=(
                "答"
                * MAX_REVIEW_OUTPUT_STANDARD_ANSWER_LENGTH
            ),
        )
    )

    assert len(accepted.question_content) == (
        MAX_REVIEW_OUTPUT_QUESTION_LENGTH
    )
    assert len(accepted.standard_answer) == (
        MAX_REVIEW_OUTPUT_STANDARD_ANSWER_LENGTH
    )


def test_review_evaluation_confidence_bounds_are_inclusive():
    """置信度边界值 0 和 1 都是合法评价。"""
    for confidence in (0, 1):
        output = ReviewEvaluationOutput.model_validate(
            mutated_evaluation(
                result="failed",
                confidence=confidence,
            )
        )

        assert output.confidence == confidence


def test_review_schemas_are_frozen():
    """校验通过的结构不能被后续环节改写。"""
    output = ReviewGenerationOutput.model_validate(
        valid_generation_payload()
    )

    with pytest.raises(ValidationError):
        output.question_content = "改写后的题目"
