"""
Agent Eval 执行器。

Runner 负责：
1. 执行单个 EvalCase；
2. 收集 Agent 流式输出；
3. 将执行结果转换为 EvalResult；
4. 批量执行测试用例。

Runner 不负责判断答案正确性。
"""

from collections.abc import (
    AsyncIterator,
    Callable,
)

from evals.schemas import (
    EvalCase,
    EvalResult,
    EvalObservedBehavior,
    EvalExpectedBehavior,
)

from agent.schemas import AgentExecutionTrace

AgentStreamFactory = Callable[
    [
        EvalCase,
        AgentExecutionTrace,
    ],
    AsyncIterator[str],
]

def match_expected_behavior(
    *,
    expected: EvalExpectedBehavior | None,
    observed: EvalObservedBehavior,
) -> bool | None:
    """
    比较 EvalCase 声明的预期行为
    与 Agent 实际观察到的执行行为。

    匹配规则：
    - expected=None：
      当前 case 不检查执行路径，返回 None；
    - expected 中值为 None 的字段：
      表示当前 case 不关心该行为，不参与比较；
    - 所有显式声明字段均匹配：
      返回 True；
    - 任一显式声明字段不匹配：
      返回 False。

    如果 expected 存在但没有声明任何字段，
    同样视为“不检查行为”，返回 None。
    """
    if expected is None:
        return None

    expected_values = expected.model_dump(
        exclude_none=True,
    )

    if not expected_values:
        return None

    observed_values = observed.model_dump()

    return all(
        field_name in observed_values
        and observed_values[field_name]
        == expected_value
        for field_name, expected_value
        in expected_values.items()
    )


async def run_eval_case(
    case: EvalCase,
    *,
    agent_stream_factory: AgentStreamFactory,
) -> EvalResult:
    """
    执行单个 EvalCase 并收集最终 Agent 输出。

    Agent 当前通过异步流返回字符串片段，
    Runner 会将所有片段按顺序拼接为最终答案。
    """
    answer_chunks: list[str] = []
    execution_trace = AgentExecutionTrace()

    try:
        async for chunk in agent_stream_factory(
            case,
            execution_trace,
        ):
            answer_chunks.append(chunk)

        actual_answer = "".join(
            answer_chunks
        ).strip()

        observed_behavior = (
            EvalObservedBehavior.model_validate(
                execution_trace.model_dump()
            )
        )

        behavior_match = (
            match_expected_behavior(
                expected=(
                    case.expected_behavior
                ),
                observed=(
                    observed_behavior
                ),
            )
        )

        return EvalResult(
            case_id=case.case_id,
            subject=case.subject,
            education_stage=(
                case.education_stage
            ),
            question=case.question,
            expected_answer=(
                case.expected_answer
            ),
            actual_answer=actual_answer,
            observed_behavior=(
                observed_behavior
            ),
            status="completed",
            behavior_match=behavior_match,
        )

    except Exception as exc:

        observed_behavior = (
            EvalObservedBehavior.model_validate(
                execution_trace.model_dump()
            )
        )


        behavior_match = (
            match_expected_behavior(
                expected=(
                    case.expected_behavior
                ),
                observed=(
                    observed_behavior
                ),
            )
        )
        return EvalResult(
            case_id=case.case_id,
            subject=case.subject,
            education_stage=(
                case.education_stage
            ),
            question=case.question,
            expected_answer=(
                case.expected_answer
            ),
            observed_behavior=(
                observed_behavior
            ),
            status="error",
            error_message=str(exc),
            behavior_match=behavior_match,
        )


async def run_eval_cases(
    cases: list[EvalCase],
    *,
    agent_stream_factory: AgentStreamFactory,
) -> list[EvalResult]:
    """
    按顺序执行多个 EvalCase。

    v1 暂时串行执行，便于 Debug 和控制模型调用。
    后续确认稳定后再考虑并发。
    """
    results: list[EvalResult] = []

    for case in cases:
        result = await run_eval_case(
            case,
            agent_stream_factory=(
                agent_stream_factory
            ),
        )

        results.append(result)

    return results