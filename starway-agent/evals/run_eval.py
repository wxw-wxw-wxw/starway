"""
智慧学堂真实 Agent Eval 命令行入口。

负责：
1. 创建独立数据库会话；
2. 加载固定 EvalCase；
3. 构建真实 Agent Adapter；
4. 批量执行当前 Agent Workflow；
5. 输出本次 Eval 的原始执行结果。
"""

import asyncio
import argparse
import uuid

from core.database import SessionLocal,engine
from evals.agent_adapter import (
    build_current_agent_stream_factory,
)
from evals.loader import load_all_cases
from evals.runner import run_eval_cases
from evals.metrics import EvalSummary,calculate_eval_summary

EVAL_USERNAME_PREFIX = "eval"

def format_rate(
    rate: float | None,
) -> str:
    """
    将 0～1 的比例格式化为百分比。

    None 表示当前指标没有有效样本。
    """
    if rate is None:
        return "N/A"

    return f"{rate:.1%}"


def print_eval_summary(
    summary: EvalSummary,
) -> None:
    """
    输出一次 Eval Run 的聚合指标。
    """
    print()
    print("=" * 60)
    print("Eval Metrics Summary")
    print("=" * 60)

    print(
        f"总 Case："
        f"{summary.total_cases}"
    )

    print(
        "执行完成："
        f"{summary.completed_count}"
        f"/{summary.total_cases} "
        f"({format_rate(summary.completed_rate)})"
    )

    print(
        "执行异常："
        f"{summary.error_count}"
        f"/{summary.total_cases} "
        f"({format_rate(summary.error_rate)})"
    )

    print(
        "行为检查："
        f"{summary.behavior_checked_count}"
    )

    print(
        "行为通过："
        f"{summary.behavior_pass_count}"
        f"/{summary.behavior_checked_count} "
        f"({format_rate(summary.behavior_pass_rate)})"
    )

    print()
    print("按测试分类：")

    for (
        category,
        category_summary,
    ) in summary.by_category.items():
        print(
            f"- {category}: "
            f"cases={category_summary.total_cases}, "
            f"completed="
            f"{category_summary.completed_count}"
            f"/{category_summary.total_cases} "
            f"({format_rate(category_summary.completed_rate)}), "
            f"behavior="
            f"{category_summary.behavior_pass_count}"
            f"/{category_summary.behavior_checked_count} "
            f"({format_rate(category_summary.behavior_pass_rate)})"
        )

def parse_args() -> argparse.Namespace:
    """
    解析 Real Eval 命令行参数。

    --case 可以重复传入，
    用于只运行指定 case_id。

    不提供 --case 时保持原有行为，
    运行全部 EvalCase。
    """
    parser = argparse.ArgumentParser(
        description=(
            "运行 Starway·星轨 Agent Real Eval"
        ),
    )

    parser.add_argument(
        "--case",
        action="append",
        dest="case_ids",
        help=(
            "只运行指定 case_id；"
            "需要多个 case 时重复传入 --case"
        ),
    )

    return parser.parse_args()


async def main(
    case_ids: list[str] | None = None,
) -> None:
    """
    使用当前真实 Agent Workflow
    执行全部 EvalCase。

    每次 Eval 启动都会创建独立 run_id，
    并与 case_id 一起形成 case-scoped identity，
    避免不同 case 和不同 Eval Run 之间共享历史对话。

    Eval 结束后显式释放数据库 Engine，
    确保 aiomysql 连接池在 Event Loop
    关闭前完成清理。
    """
    eval_run_id = uuid.uuid4().hex

    username_prefix = (
        f"{EVAL_USERNAME_PREFIX}_{eval_run_id}"
    )
    try:
        cases = load_all_cases()

        if case_ids:
            requested_case_ids = set(
                case_ids
            )

            selected_cases = [
                case
                for case in cases
                if case.case_id
                in requested_case_ids
            ]

            found_case_ids = {
                case.case_id
                for case in selected_cases
            }

            missing_case_ids = (
                requested_case_ids
                - found_case_ids
            )

            if missing_case_ids:
                missing_text = ", ".join(
                    sorted(missing_case_ids)
                )

                raise ValueError(
                    "未找到 Eval case_id："
                    f"{missing_text}"
                )

            cases = selected_cases

        async with SessionLocal() as db:
            agent_stream_factory = (
                build_current_agent_stream_factory(
                    db=db,
                    username_prefix=(
                        username_prefix
                    ),
                )
            )
            results = await run_eval_cases(
                cases,
                agent_stream_factory=(
                    agent_stream_factory
                ),
            )

        print()
        print("=" * 60)
        print("Starway·星轨 Agent Eval")
        print("=" * 60)
        print(
            f"run_id={eval_run_id}"
        )

        for result in results:
            print()
            print(
                f"[{result.status.upper()}] "
                f"{result.case_id}"
            )

            print(
                f"subject={result.subject}, "
                f"stage={result.education_stage}"
            )

            print(
                f"question: "
                f"{result.question}"
            )

            print(
                f"expected: "
                f"{result.expected_answer}"
            )

            print(
                f"actual: "
                f"{result.actual_answer}"
            )

            if result.behavior_match is not None:
                print(
                    "behavior_match: "
                    f"{result.behavior_match}"
                )

            if result.error_message:
                print(
                    f"error: "
                    f"{result.error_message}"
                )

        summary = calculate_eval_summary(
            cases=cases,
            results=results,
        )
        
        print_eval_summary(
            summary
        )

    finally:
        await engine.dispose()

if __name__ == "__main__":
    args = parse_args()

    asyncio.run(
        main(
            case_ids=args.case_ids,
        )
    )