"""
AI 问答 API 请求模型测试。
"""

import pytest
from pydantic import ValidationError

from schemas.schemas import AIQuestionRequest


def test_ai_question_request_accepts_math_high():
    """
    应接受高中数学请求。
    """
    request = AIQuestionRequest(
        subject="math",
        education_stage="high",
        question="求 x^2 的导数",
    )

    assert request.subject.value == "math"
    assert (
        request.education_stage.value
        == "high"
    )


def test_ai_question_request_accepts_physics_middle():
    """
    应接受初中物理请求。
    """
    request = AIQuestionRequest(
        subject="physics",
        education_stage="middle",
        question="什么是惯性？",
    )

    assert request.subject.value == "physics"
    assert (
        request.education_stage.value
        == "middle"
    )


def test_ai_question_request_rejects_university_stage():
    """
    当前产品范围不再支持大学阶段。
    """
    with pytest.raises(ValidationError):
        AIQuestionRequest(
            subject="math",
            education_stage="university",
            question="解释勒贝格积分",
        )


def test_ai_question_request_rejects_unknown_subject():
    """
    应拒绝当前不支持的学科。
    """
    with pytest.raises(ValidationError):
        AIQuestionRequest(
            subject="chemistry",
            education_stage="high",
            question="什么是氧化还原反应？",
        )