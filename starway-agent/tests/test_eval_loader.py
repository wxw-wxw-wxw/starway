"""
Eval 测试用例 Loader 测试。
"""

from evals.loader import (
    load_all_cases,
    load_math_cases,
    load_physics_cases,
)


def test_load_math_cases():
    """
    应能读取并校验数学测试集。
    """
    cases = load_math_cases()

    assert len(cases) >= 1

    assert all(
        case.subject == "math"
        for case in cases
    )


def test_load_physics_cases():
    """
    应能读取并校验物理测试集。
    """
    cases = load_physics_cases()

    assert len(cases) >= 1

    assert all(
        case.subject == "physics"
        for case in cases
    )


def test_load_all_cases():
    """
    全量 Loader 应同时返回数学和物理 Case。
    """
    cases = load_all_cases()

    subjects = {
        case.subject
        for case in cases
    }

    assert "math" in subjects
    assert "physics" in subjects