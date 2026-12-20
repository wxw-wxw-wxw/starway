"""
Eval 数据模型测试。
"""

import pytest
from pydantic import ValidationError

from evals.schemas import EvalCase


def test_eval_case_accepts_valid_case():
    """
    合法数学测试用例应成功创建。
    """
    case = EvalCase(
        case_id="math_test_001",
        subject="math",
        education_stage="high",
        question="求 x^2 的导数",
        knowledge_point="导数",
        expected_answer="2x",
        needs_calculation=True,
    )

    assert case.subject == "math"
    assert case.education_stage == "high"
    assert case.needs_calculation is True


def test_eval_case_rejects_invalid_subject():
    """
    EvalCase 应拒绝系统尚不支持的学科。
    """
    with pytest.raises(ValidationError):
        EvalCase(
            case_id="invalid_001",
            subject="chemistry",
            education_stage="high",
            question="测试题目",
            knowledge_point="测试",
            expected_answer="测试答案",
        )


def test_eval_case_rejects_invalid_stage():
    """
    EvalCase 应拒绝非法教育学段。
    """
    with pytest.raises(ValidationError):
        EvalCase(
            case_id="invalid_002",
            subject="math",
            education_stage="university",
            question="测试题目",
            knowledge_point="测试",
            expected_answer="测试答案",
        )