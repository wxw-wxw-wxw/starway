"""
Agent Eval 测试用例加载器。
"""

import json
from pathlib import Path

from evals.schemas import EvalCase


CASES_DIR = Path(__file__).parent / "cases"


def load_eval_cases(
    filename: str,
) -> list[EvalCase]:
    """
    从 evals/cases 目录加载并校验测试用例。

    JSON 文件必须包含一个测试用例数组，
    每一项都会通过 EvalCase 进行 Pydantic 校验。
    """
    file_path = CASES_DIR / filename

    with file_path.open(
        "r",
        encoding="utf-8",
    ) as file:
        raw_cases = json.load(file)

    return [
        EvalCase.model_validate(raw_case)
        for raw_case in raw_cases
    ]


def load_math_cases() -> list[EvalCase]:
    """
    加载数学 Eval 测试集。
    """
    return load_eval_cases(
        "math_cases.json"
    )


def load_physics_cases() -> list[EvalCase]:
    """
    加载物理 Eval 测试集。
    """
    return load_eval_cases(
        "physics_cases.json"
    )


def load_all_cases() -> list[EvalCase]:
    """
    加载当前全部数学和物理测试用例。
    """
    return (
        load_math_cases()
        + load_physics_cases()
    )