"""
真实问题规划器离线评测脚本。

运行前需要设置环境变量：

QUESTION_PLANNER_API_KEY
QUESTION_PLANNER_BASE_URL
QUESTION_PLANNER_MODEL

该脚本会：
1. 加载固定问题评测集；
2. 调用真实 OpenAI-compatible 规划模型；
3. 打印字段级评测报告；
4. 将完整 JSON 报告写入 evaluation/results。
"""

import asyncio
import os
from datetime import datetime
from pathlib import Path

from dotenv import load_dotenv
from openai import AsyncOpenAI

from agent.evaluation.planner_evaluator import (
    evaluate_question_planner,
    format_planner_evaluation_report,
    load_planner_evaluation_cases,
)
from agent.planners.openai_planner import (
    OpenAIQuestionPlanner,
)


# 获取项目根目录：
# project_python/scripts/evaluate_question_planner.py
# 的上一级目录就是 project_python。
PROJECT_ROOT = Path(__file__).resolve().parents[1]

# 明确加载项目根目录下的 .env。
# override=False 表示：如果操作系统已经设置了同名环境变量，
# 优先保留操作系统中的值，不使用 .env 覆盖。
ENV_PATH = PROJECT_ROOT / ".env"

load_dotenv(
    dotenv_path=ENV_PATH,
    override=False,
)


CASES_PATH = (
    PROJECT_ROOT
    /"agent"
    / "evaluation"
    / "question_planner_cases.json"
)

RESULTS_DIRECTORY = (
    PROJECT_ROOT
    /"agent"
    / "evaluation"
    / "results"
)


def get_required_environment_variable(
    name: str,
) -> str:
    """
    获取必需环境变量。

    Args:
        name:
            环境变量名称。

    Returns:
        str:
            非空环境变量值。

    Raises:
        RuntimeError:
            环境变量不存在或内容为空。
    """
    value = os.getenv(name)

    if not value:
        raise RuntimeError(
            f"缺少必需环境变量：{name}"
        )

    return value


async def main() -> None:
    """
    执行真实问题规划器评测并保存报告。
    """
    api_key = get_required_environment_variable(
        "QUESTION_PLANNER_API_KEY"
    )

    base_url = get_required_environment_variable(
        "QUESTION_PLANNER_BASE_URL"
    )

    model = get_required_environment_variable(
        "QUESTION_PLANNER_MODEL"
    )

    client = AsyncOpenAI(
        api_key=api_key,
        base_url=base_url,
    )

    planner = OpenAIQuestionPlanner(
        client=client,
        model=model,
        temperature=0.0,
    )

    cases = load_planner_evaluation_cases(
        CASES_PATH
    )

    report = await evaluate_question_planner(
        planner=planner,
        cases=cases,
    )

    print(
        format_planner_evaluation_report(report)
    )

    RESULTS_DIRECTORY.mkdir(
        parents=True,
        exist_ok=True,
    )

    timestamp = datetime.now().strftime(
        "%Y%m%d_%H%M%S"
    )

    output_path = (
        RESULTS_DIRECTORY
        / f"planner_evaluation_{timestamp}.json"
    )

    output_path.write_text(
        report.model_dump_json(
            indent=2,
        ),
        encoding="utf-8",
    )

    print()
    print(
        f"完整评测报告已保存：{output_path}"
    )


if __name__ == "__main__":
    asyncio.run(main())