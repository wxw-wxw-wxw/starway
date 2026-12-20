"""
Agent Prompt 上下文构建节点测试。

测试只验证结构化状态到文本的转换，
不访问数据库、Redis、Chroma 或大模型。
"""

import logging  # 捕获日志以验证不泄露问题和历史正文。
from datetime import UTC, datetime  # 构造与 Runtime 仓储一致的只读历史轮次。
from uuid import UUID

from agent.nodes.build_prompt_context import (
    build_calculation_context,
    build_physics_model_context,
    build_prompt_context,
)
from agent.runtime_adapter import (  # 历史进入 AgentState 的唯一转换边界。
    VISION_PROJECTION_HEADER,
    build_history_messages,
)
from agent.schemas import (
    AgentState,
    CalculationResult,
    CalculationTask,
    PhysicsModel,
    PhysicsQuantity,
    QuestionPlan,
    RetrievedDocument,
)
from core.runtime_config import AgentRuntimeMemorySettings
from services.runtime_context_repository import (
    RuntimeMessage,
    RuntimeOverviewSummary,
    RuntimePinnedMemory,
    RuntimeRetrievalCandidate,
    RuntimeTurn,
    RuntimeVisionContext,
)

HISTORY_NOW = datetime(2026, 9, 10, 4, 0, tzinfo=UTC)

def build_calculation_state() -> AgentState:
    """
    创建一个需要求导且工具执行成功的测试状态。
    """
    return AgentState(
        username="student_a",
        question="求 x³+2x 的导数",
        plan=QuestionPlan(
            question_type="calculation",
            needs_retrieval=False,
            retrieval_target="none",
            needs_calculation=True,
            needs_verification=True,
            confidence=0.95,
        ),
        calculation_task=CalculationTask(
            operation="differentiate",
            expression="x**3 + 2*x",
            variable="x",
        ),
        calculation_result=CalculationResult(
            operation="differentiate",
            success=True,
            input_text="x**3 + 2*x",
            exact_result="3*x**2 + 2",
            latex_result="3 x^{2} + 2",
        ),
    )

def build_average_speed_physics_model() -> PhysicsModel:
    """
    构造物理建模上下文测试使用的平均速度模型。
    """
    return PhysicsModel(
        known_quantities=[
            PhysicsQuantity(
                name="distance",
                symbol="s",
                value="120",
                unit="km",
            ),
            PhysicsQuantity(
                name="time",
                symbol="t",
                value="2",
                unit="h",
            ),
        ],
        target_quantity=PhysicsQuantity(
            name="average_speed",
            symbol="v",
            value=None,
            unit="km/h",
        ),
        law_name="average speed definition",
        law_expression="v = s / t",
        applicability_reason=(
            "已知总路程和总时间，"
            "可以使用平均速度定义。"
        ),
        substitution_expression=(
            "v = 120 / 2"
        ),
        calculation_expression="120 / 2",
    )

def test_build_calculation_context_contains_verified_result():
    """
    成功的工具结果应进入计算上下文。
    """
    state = build_calculation_state()

    context = build_calculation_context(state)

    assert "确定性数学工具" in context
    assert "differentiate" in context
    assert "x**3 + 2*x" in context
    assert "3*x**2 + 2" in context
    assert "3 x^{2} + 2" in context


def test_build_calculation_context_is_empty_when_not_needed():
    """
    本轮不需要数学计算时，不应增加计算 Prompt。
    """
    state = AgentState(
        username="student_a",
        question="什么是导数？",
        plan=QuestionPlan(
            question_type="concept",
            needs_retrieval=True,
            retrieval_target="concept",
            needs_calculation=False,
            needs_verification=True,
            confidence=0.95,
        ),
    )

    assert build_calculation_context(state) == ""


def test_build_calculation_context_degrades_when_result_missing():
    """
    计划需要计算但工具没有结果时，
    应提示模型不要声称已经完成工具验证。
    """
    state = AgentState(
        username="student_a",
        question="求一个复杂表达式的导数",
        plan=QuestionPlan(
            question_type="calculation",
            needs_retrieval=False,
            retrieval_target="none",
            needs_calculation=True,
            needs_verification=True,
            confidence=0.9,
        ),
        calculation_error="内部测试错误",
    )

    context = build_calculation_context(state)

    assert "未能提供可用结果" in context
    assert "不要声称" in context
    assert "内部测试错误" not in context


def test_build_calculation_context_marks_failed_result():
    """
    工具返回 success=False 时不能伪造精确结果。
    """
    state = AgentState(
        username="student_a",
        question="测试失败计算",
        plan=QuestionPlan(
            question_type="calculation",
            needs_retrieval=False,
            retrieval_target="none",
            needs_calculation=True,
            needs_verification=True,
            confidence=0.9,
        ),
        calculation_result=CalculationResult(
            operation="simplify",
            success=False,
            input_text="invalid expression",
            error="表达式非法",
        ),
    )

    context = build_calculation_context(state)

    assert "执行未成功" in context
    assert "不要引用不存在的工具结果" in context
    assert "表达式非法" not in context


def test_integral_context_reminds_model_to_add_constant():
    """
    不定积分的 SymPy 结果通常不包含积分常数，
    Prompt 应明确提醒补充 +C。
    """
    state = AgentState(
        username="student_a",
        question="计算 ∫2x cos(x²) dx",
        plan=QuestionPlan(
            question_type="calculation",
            needs_retrieval=False,
            retrieval_target="none",
            needs_calculation=True,
            needs_verification=True,
            confidence=0.95,
        ),
        calculation_task=CalculationTask(
            operation="integrate",
            expression="2*x*cos(x**2)",
            variable="x",
        ),
        calculation_result=CalculationResult(
            operation="integrate",
            success=True,
            input_text="2*x*cos(x**2)",
            exact_result="sin(x**2)",
            latex_result=r"\sin{\left(x^{2} \right)}",
        ),
    )

    context = build_calculation_context(state)

    assert "积分常数" in context
    assert "+ C" in context


def test_build_prompt_context_writes_calculation_context():
    """
    主上下文构建节点应将计算内容写回 AgentState。
    """
    state = build_calculation_state()

    result = build_prompt_context(state)

    assert result is state
    assert "3*x**2 + 2" in result.calculation_context

def test_build_prompt_context_formats_memories_and_documents():
    """
    长期记忆应按编号格式排列，
    检索文档应使用两个换行符分隔。
    """
    state = AgentState(
        username="student_a",
        question="什么是导数？",
        memories=[
            "回答时多举例子",
            "用户正在学习微积分",
        ],
        retrieved_documents=[
            RetrievedDocument(
                content="导数表示函数的瞬时变化率。",
                score=0.31,
                metadata={
                    "document_id": "book-001",
                },
            ),
            RetrievedDocument(
                content="导数在几何上表示切线斜率。",
                score=0.42,
                metadata={
                    "document_id": "book-002",
                },
            ),
        ],
    )

    result = build_prompt_context(state)

    assert result is state

    assert result.memory_context == (
        "1.回答时多举例子\n"
        "2.用户正在学习微积分"
    )

    assert result.knowledge_context == (
        "导数表示函数的瞬时变化率。\n\n"
        "导数在几何上表示切线斜率。"
    )


def test_build_prompt_context_includes_complete_runtime_memory_layers():
    """Runtime 主 Prompt 包含 Pin、画像、总览和按需检索候选。"""
    pin = RuntimePinnedMemory(
        id=UUID("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"),
        conversation_id=UUID("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"),
        message_id=UUID("cccccccc-cccc-4ccc-8ccc-cccccccccccc"),
        message_version=1,
        message_content="完整的 Pin 推导过程",
        version=1,
        message_sequence_number=4,
    )
    overview = RuntimeOverviewSummary(
        summary_type="overview",
        start_position=1,
        end_position=2,
        content="前几轮讨论了牛顿定律",
        coverage_version=1,
        version=1,
    )
    profile = type(
        "Profile",
        (),
        {
            "education_stage": "高中",
            "grade_level": "高二",
            "primary_subject": "物理",
            "learning_goal": "理解推导过程",
            "detail_level": "detailed",
            "guidance_mode": "step_by_step",
            "prefer_examples": True,
            "prefer_formulas": True,
            "prefer_visuals": False,
            "proactive_correction": True,
            "review_reminders": False,
            "personalization_enabled": True,
        },
    )()
    candidate = RuntimeRetrievalCandidate(
        kind="learning_event",
        id=UUID("dddddddd-dddd-4ddd-8ddd-dddddddddddd"),
        content="曾混淆作用力与反作用力",
        score=0.9,
    )
    state = AgentState(
        username="student_a",
        question="根据我的错误继续解释。",
        runtime_context=type(
            "MainContext",
            (),
            {"pin": pin, "profile": profile, "overview": overview},
        )(),
        runtime_retrieval_candidates=[candidate],
    )

    result = build_prompt_context(state)

    assert "【当前会话固定记忆】\n完整的 Pin 推导过程" in result.memory_context
    assert "【精简用户画像】" in result.memory_context
    assert "【当前会话历史总览】\n前几轮讨论了牛顿定律" in result.memory_context
    assert "曾混淆作用力与反作用力" in result.memory_context


def test_build_prompt_context_deduplicates_pin_in_recent_history():
    """Pin 已在近期完整历史时只通过历史传递，不重复写入记忆区。"""
    pin_message_id = UUID("cccccccc-cccc-4ccc-8ccc-cccccccccccc")
    pin = RuntimePinnedMemory(
        id=UUID("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"),
        conversation_id=UUID("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"),
        message_id=pin_message_id,
        message_version=1,
        message_content="同一份 Pin 内容",
        version=1,
        message_sequence_number=4,
    )
    state = AgentState(
        user_id="22222222-2222-4222-8222-222222222222",
        question="继续讲解。",
        runtime_context=type("MainContext", (), {"pin": pin})(),
        history=[
            {"role": "user", "content": "Pin 对应问题"},
            {
                "role": "assistant",
                "content": "同一份 Pin 内容",
                "id": str(pin_message_id),
                "version": 1,
                "sequence_number": 4,
            },
        ],
    )

    result = build_prompt_context(state)

    assert "同一份 Pin 内容" in result.history[1]["content"]
    assert "同一份 Pin 内容" not in result.memory_context


def test_build_prompt_context_handles_empty_state():
    """
    没有长期记忆和检索文档时，
    两个 Prompt 上下文字段都应为空字符串。
    """
    state = AgentState(
        username="student_without_context",
        question="你好",
    )

    result = build_prompt_context(state)

    assert result.memory_context == ""
    assert result.knowledge_context == ""
    assert result.physics_model_context == ""
    assert result.calculation_context == ""


def test_build_prompt_context_ignores_empty_values():
    """
    空记忆和空文档不应进入 Prompt，
    避免产生无意义的编号与空白段落。
    """
    state = AgentState(
        username="student_a",
        question="测试空内容",
        memories=[
            "",
            "有效长期记忆",
        ],
        retrieved_documents=[
            RetrievedDocument(
                content="",
                score=0.10,
            ),
            RetrievedDocument(
                content="有效教材内容",
                score=0.20,
            ),
        ],
    )

    result = build_prompt_context(state)

    assert result.memory_context == "1.有效长期记忆"
    assert result.knowledge_context == "有效教材内容"


def test_build_prompt_context_keeps_original_structured_data():
    """
    构建 Prompt 文本后，不应修改原始记忆和检索文档。

    原始结构化数据后续还要用于引用、评测和运行轨迹。
    """
    original_memories = [
        "第一条记忆",
    ]

    original_document = RetrievedDocument(
        content="教材内容",
        score=0.35,
        metadata={
            "page": 72,
        },
    )

    state = AgentState(
        username="student_a",
        question="测试原始数据",
        memories=original_memories.copy(),
        retrieved_documents=[
            original_document,
        ],
    )

    result = build_prompt_context(state)

    assert result.memories == original_memories
    assert len(result.retrieved_documents) == 1
    assert result.retrieved_documents[0].score == 0.35
    assert result.retrieved_documents[0].metadata["page"] == 72

def test_build_physics_model_context_is_empty_without_model():
    """
    没有 PhysicsModel 时，
    不应向 Solution Agent 注入伪造的建模上下文。
    """
    state = AgentState(
        username="student_a",
        question="什么是惯性？",
        subject="physics",
    )

    context = build_physics_model_context(
        state
    )

    assert context == ""


def test_build_physics_model_context_formats_structured_model():
    """
    PhysicsModel 应被转换为可读的物理建模上下文。
    """
    state = AgentState(
        username="student_a",
        question="求平均速度",
        subject="physics",
        physics_model=(
            build_average_speed_physics_model()
        ),
    )

    context = build_physics_model_context(
        state
    )

    assert "已知量" in context
    assert "distance (s) = 120 km" in context
    assert "time (t) = 2 h" in context

    assert (
        "average_speed (v)"
        in context
    )

    assert "km/h" in context

    assert (
        "average speed definition"
        in context
    )

    assert "v = s / t" in context
    assert "v = 120 / 2" in context

    assert (
        "已知总路程和总时间"
        in context
    )

    # Prompt projection 不应暴露内部 Schema 字段名。
    assert (
        "calculation_expression"
        not in context
    )


def test_build_prompt_context_writes_physics_model_context():
    """
    主 Prompt Context 节点应把 PhysicsModel
    投影到 AgentState.physics_model_context。
    """
    state = AgentState(
        username="student_a",
        question="求平均速度",
        subject="physics",
        physics_model=(
            build_average_speed_physics_model()
        ),
    )

    result = build_prompt_context(
        state
    )

    assert result is state

    assert (
        "v = s / t"
        in result.physics_model_context
    )

    assert (
        "v = 120 / 2"
        in result.physics_model_context
    )


def test_build_prompt_context_applies_recent_window_without_logging_content(
    caplog,
):
    """主线节点实际收窄历史，并且日志只记录数量而不含正文。"""
    caplog.set_level(logging.INFO)
    history = []
    for number in range(6):
        history.extend(
            [
                {
                    "role": "user",
                    "content": f"历史问题敏感标记{number}",
                },
                {
                    "role": "assistant",
                    "content": f"历史回答敏感标记{number}",
                },
            ]
        )
    state = AgentState(
        username="student_a",
        question="当前问题敏感标记",
        history=history,
    )

    result = build_prompt_context(
        state,
        memory_settings=AgentRuntimeMemorySettings(),
    )

    assert result is state
    assert len(result.history) == 10
    assert result.history[0]["content"] == "历史问题敏感标记1"
    assert result.history[-1]["content"] == "历史回答敏感标记5"
    assert "main prompt context token estimate" in caplog.text
    context_log = next(
        record
        for record in caplog.records
        if record.message == "main prompt context token estimate"
    )
    assert context_log.mode == "main"
    assert context_log.total_input_tokens > 0
    assert "当前问题敏感标记" not in caplog.text
    assert "历史问题敏感标记" not in caplog.text


# --- 任务 13：历史视觉投影必须进入既有 Token 预算 --------------------------

HISTORY_PROJECTION = "视觉状态：sufficient\n" + "题目：求角 A 的度数。" * 100


def build_vision_turn(
    sequence: int,
    *,
    projection: str | None = None,
) -> RuntimeTurn:
    """构造一条与 Runtime 仓储同形状的历史轮次。"""
    return RuntimeTurn(
        user_message=RuntimeMessage(
            id=UUID(f"88888888-8888-4888-8888-88888888888{sequence}"),
            sequence_number=sequence,
            role="user",
            content=f"历史问题 {sequence}",
            status="completed",
            created_at=HISTORY_NOW,
        ),
        assistant_message=RuntimeMessage(
            id=UUID(f"99999999-9999-4999-8999-99999999999{sequence}"),
            sequence_number=sequence + 1,
            role="assistant",
            content=f"历史回答 {sequence}",
            status="completed",
            created_at=HISTORY_NOW,
        ),
        vision_context=(
            None
            if projection is None
            else RuntimeVisionContext(
                status="sufficient",
                compact_projection=projection,
            )
        ),
    )


def build_history_state(turns: list[RuntimeTurn]) -> AgentState:
    """按适配器的唯一边界把 Runtime 轮次写入 AgentState。"""
    return AgentState(
        username="student_a",
        question="当前问题",
        history=build_history_messages(turns),
    )


def read_token_estimate(
    caplog,
    turns: list[RuntimeTurn],
    settings: AgentRuntimeMemorySettings,
) -> tuple[int, int]:
    """返回节点记录的输入 Token 估算与入选历史轮数。"""
    caplog.clear()
    caplog.set_level(logging.INFO)
    build_prompt_context(build_history_state(turns), memory_settings=settings)
    record = next(
        item
        for item in caplog.records
        if item.message == "main prompt context token estimate"
    )
    return record.total_input_tokens, record.history_turn_count


def test_build_prompt_context_counts_history_vision_projection(caplog):
    """投影必须在估算之前进入历史正文，否则软硬预算都看不见它。"""
    settings = AgentRuntimeMemorySettings()
    plain_turns = [
        build_vision_turn(1),
        build_vision_turn(2),
        build_vision_turn(3),
    ]
    projected_turns = [
        build_vision_turn(1, projection=HISTORY_PROJECTION),
        build_vision_turn(2),
        build_vision_turn(3),
    ]

    plain_tokens, plain_count = read_token_estimate(
        caplog,
        plain_turns,
        settings,
    )
    projected_tokens, projected_count = read_token_estimate(
        caplog,
        projected_turns,
        settings,
    )

    assert plain_count == 3
    assert projected_count == 3
    assert projected_tokens > plain_tokens
    assert projected_tokens - plain_tokens >= len(HISTORY_PROJECTION) // 2
    state = build_history_state(projected_turns)
    assert HISTORY_PROJECTION in state.history[0]["content"]


def test_build_prompt_context_drops_whole_oldest_turn_with_projection(caplog):
    """投影撑满软预算时丢弃最老完整轮次，不留下孤立的用户或助手消息。"""
    settings = AgentRuntimeMemorySettings(
        main_context_soft_limit_tokens=1000,
        main_recent_turn_limit=3,
    )
    plain_turns = [
        build_vision_turn(1),
        build_vision_turn(2),
        build_vision_turn(3),
    ]
    projected_turns = [
        build_vision_turn(1, projection=HISTORY_PROJECTION),
        build_vision_turn(2),
        build_vision_turn(3),
    ]

    _, plain_count = read_token_estimate(caplog, plain_turns, settings)
    _, projected_count = read_token_estimate(caplog, projected_turns, settings)

    assert plain_count == 3
    assert projected_count == 2

    state = build_history_state(projected_turns)
    caplog.clear()
    caplog.set_level(logging.INFO)
    build_prompt_context(state, memory_settings=settings)

    assert [message["role"] for message in state.history] == [
        "user",
        "assistant",
        "user",
        "assistant",
    ]
    assert [message["content"] for message in state.history] == [
        "历史问题 2",
        "历史回答 2",
        "历史问题 3",
        "历史回答 3",
    ]
    assert HISTORY_PROJECTION not in repr(state.history)


def test_build_prompt_context_keeps_projection_out_of_memory_layers():
    """投影只属于普通历史，不进入长期记忆、检索槽位或学习事件。"""
    settings = AgentRuntimeMemorySettings(
        main_context_soft_limit_tokens=1000,
        main_recent_turn_limit=3,
    )
    state = build_history_state(
        [build_vision_turn(1, projection=HISTORY_PROJECTION)]
    )
    state.runtime_retrieval_candidates = []
    state.memories = []

    build_prompt_context(state, memory_settings=settings)

    assert state.runtime_retrieval_candidates == []
    assert state.memories == []
    assert HISTORY_PROJECTION not in state.memory_context
    assert VISION_PROJECTION_HEADER not in state.memory_context
    assert "learning_event" not in state.memory_context
