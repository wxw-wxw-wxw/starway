"""
异常日志泄露防护：真实工作流节点失败路径上的合成标记。

背景是验收报告 §12.4 列出的 16 处异常日志：它们写出了异常原文（str(exc)），
其中 11 处走 loguru，5 处走标准库 logging；loguru 默认（diagnose=True）
还会把抛出点栈帧的局部变量一并展开。本模块用两个合成标记在**真实工作流
节点**的失败路径上验证修复结果：

  * 消息标记（LOG_LEAK_MESSAGE_MARKER）只出现在异常文本与异常参数里；
  * 局部标记（LOG_LEAK_LOCAL_MARKER）只存在于抛出点的栈帧局部变量里。

两个标记都只在本测试内构造，任何真实输入里都不存在，因此"标记出现"等于
日志被写脏，"标记缺席"才是修复生效。

两个输出渠道的读取口径：

  1. 控制台：core.logger 在导入时就 logger.remove() 并自建 stdout／文件
     sink，pytest 的 caplog 看不到这些记录；生产 stdout sink 绑定的又是
     pytest 自己的捕获对象，无法直读。因此这里以**与生产逐参数一致**的
     镜像 sink（format="{message}"、diagnose=False、backtrace=False）挂到
     同一个 logger 上读取同样的记录；生产两端真正生效的 diagnose／
     backtrace 由 test_production_log_sinks_disable_diagnose_and_backtrace
     直接断言，两者合起来才构成"控制台渠道已被覆盖"的证据。
  2. 文件：直接读生产受管 sink 写出的 logs/runtime_app_*.log 增量字节。

标准库 logging 的 5 处属于另一个渠道（记录不带 exc_info 时不渲染回溯），
由本模块末尾的生成节点用例以 caplog 单独覆盖。

全部使用 Fake 节点与 Fake 模型客户端，不连接数据库、Redis、Chroma，
也不发起任何真实（付费）模型调用。
"""
import logging
from pathlib import Path
from typing import Any

import pytest
from loguru import logger

from agent.schemas import AgentState
from agent.workflow import (
    AgentAnswerGenerationError,
    run_agent_core_stream,
)
from core.logger import LOG_DIR
from tests.test_agent_workflow import (
    FakeLLMClient,
    build_core_workflow_arguments,
)

# 合成敏感标记：只在本测试内构造，任何真实输入里都不存在。
# 两者都不含真实数据，命中即可判定日志被写脏。
LOG_LEAK_MESSAGE_MARKER = "SYNTHETIC_NODE_MESSAGE_MARKER_5a71cd"
LOG_LEAK_LOCAL_MARKER = "SYNTHETIC_NODE_LOCAL_MARKER_2e94b0"

# 真实工作流节点失败路径上使用的请求编号：
# 日志里必须仍能看到它，用于证明错误分类可见性没有被"顺手删干净"。
LEAK_GUARD_REQUEST_ID = "77777777-7777-4777-8777-777777777777"


class loguru_capture:
    """
    在真实 loguru logger 上临时挂 sink，收集真正会被写出的日志文本。

    必须挂在真实 logger 上：core.logger 在导入时 logger.remove() 并自建
    stdout／文件 sink，pytest 的 caplog 看不到这些记录。

    mirror_production=True（默认）按生产 sink 的当前口径挂载：
    diagnose=False、backtrace=False。format 只取 {message}，不为断言引入
    额外噪声——回溯有无由 loguru 依 record["exception"] 自动追加，与
    format 是否包含 {exception} 无关。

    mirror_production=False 用于正向对照：不传 diagnose／backtrace，
    即 loguru 默认的 diagnose=True、backtrace=True。
    """

    def __init__(self, *, mirror_production: bool = True) -> None:
        self._texts: list[str] = []
        self._exception_flags: list[bool] = []
        self._sink_id: int | None = None
        self._mirror_production = mirror_production

    def __enter__(self):
        def sink(message: Any) -> None:
            self._texts.append(str(message))
            self._exception_flags.append(
                message.record["exception"] is not None
            )

        options: dict[str, Any] = {
            "format": "{message}",
            "level": "DEBUG",
            "colorize": False,
        }

        if self._mirror_production:
            options["diagnose"] = False
            options["backtrace"] = False

        self._sink_id = logger.add(sink, **options)
        return self

    def __exit__(self, *exc_info: Any) -> bool:
        if self._sink_id is not None:
            logger.remove(self._sink_id)
            self._sink_id = None
        return False

    @property
    def text(self) -> str:
        return "\n".join(self._texts)

    @property
    def attached_exception_count(self) -> int:
        """附加了异常对象的记录条数；不为零就说明会渲染回溯。"""
        return sum(
            1 for flag in self._exception_flags if flag
        )


def _loguru_log_snapshot() -> dict[Path, int]:
    """记录当前日志文件及大小，用于只读取本次新增的字节。"""
    return {
        path: path.stat().st_size
        for path in Path(LOG_DIR).glob("runtime_app_*.log")
    }


def _loguru_log_delta(before: dict[Path, int]) -> str:
    """读取快照之后新写入的日志正文（含新出现的文件）。"""
    text = ""

    for path in Path(LOG_DIR).glob("runtime_app_*.log"):
        start = before.get(path, 0)
        size = path.stat().st_size

        if size <= start:
            continue

        with path.open("rb") as handle:
            handle.seek(start)
            text += handle.read().decode(
                "utf-8",
                errors="replace",
            )

    return text


def _build_state() -> AgentState:
    """构造带固定请求编号的物理题状态，只走 Fake 节点。"""
    return AgentState(
        request_id=LEAK_GUARD_REQUEST_ID,
        user_id="5332dc36-9de8-42f4-b23d-818b0c9fc790",
        question="解释机械能守恒。",
        subject="physics",
        education_stage="high",
    )


async def _load_empty_context(
    current_state: AgentState,
) -> AgentState:
    """注入空历史与空记忆，避免真实读取。"""
    current_state.history = []
    current_state.memories = []
    return current_state


class MarkerFailingLLMClient:
    """
    真实最终回答节点上的失败：先流式吐出一段，再抛出带标记的异常。

    抛出点同时携带两个标记：异常文本里有消息标记，
    栈帧局部变量里有局部标记。
    """

    async def stream_chat(
        self,
        *,
        messages,
        model,
        temperature,
    ):
        local_payload = LOG_LEAK_LOCAL_MARKER  # noqa: F841

        yield "未完成的回答"

        # 局部标记只挂在抛出行的局部变量上，不拼进异常文本：
        # 这样"消息标记"与"局部标记"分别对应两条独立的泄露通道。
        parts = (
            f"合成模型异常 {LOG_LEAK_MESSAGE_MARKER}",
            local_payload,
        )

        raise RuntimeError(parts[0])


class MarkerFailingQuestionPlanner:
    """真实问题规划节点上的失败：走工作流的兜底计划分支。"""

    async def plan(
        self,
        *,
        subject,
        question,
        conversation_state=None,
    ):
        local_payload = LOG_LEAK_LOCAL_MARKER  # noqa: F841

        parts = (
            f"合成规划异常 {LOG_LEAK_MESSAGE_MARKER}",
            local_payload,
        )

        raise RuntimeError(parts[0])


class MarkerFailingSolutionDraftGenerator:
    """
    真实解答草稿节点上的未预期失败（标准库 logging 分支）。

    抛普通 RuntimeError 而不是 SolutionDraftGenerationError，
    以便命中节点里"未预期错误"那一支。
    节点只按协议鸭子类型调用，这里不需要继承。
    """

    async def generate(
        self,
        *,
        question,
        subject,
        education_stage,
        memory_context,
        knowledge_context,
        physics_model_context,
        calculation_context,
        conversation_state=None,
    ):
        local_payload = LOG_LEAK_LOCAL_MARKER  # noqa: F841

        parts = (
            f"合成草稿异常 {LOG_LEAK_MESSAGE_MARKER}",
            local_payload,
        )

        raise RuntimeError(parts[0])


async def test_final_answer_node_failure_logs_no_sensitive_marker():
    """
    真实最终回答节点的失败路径：两个渠道都不得出现合成标记。

    这条路径同时经过 agent/nodes/generate_answer.py 与 agent/workflow.py
    两处已修复的日志点——正是第二闸门指出的"当前回答链路"。

    断言：
      1. 业务行为不变（仍抛出 AgentAnswerGenerationError，仍先吐出一段）；
      2. 控制台镜像渠道无消息标记、无局部标记；
      3. 真实日志文件增量无这两个标记；
      4. 正向分类仍在：请求编号与 错误类型=RuntimeError 可见。
    """
    state = _build_state()
    arguments = build_core_workflow_arguments(
        state=state,
        context_loader=_load_empty_context,
        llm_client=MarkerFailingLLMClient(),
    )

    before = _loguru_log_snapshot()
    received_chunks: list[str] = []

    with loguru_capture() as capture:
        with pytest.raises(
            AgentAnswerGenerationError,
            match="最终回答生成失败",
        ) as exc_info:
            async for chunk in run_agent_core_stream(**arguments):
                received_chunks.append(chunk)

    # 1. 行为不变：部分输出照旧，异常照旧向上抛。
    assert received_chunks == ["未完成的回答"]
    assert isinstance(exc_info.value.__cause__, RuntimeError)

    # 2. 控制台渠道（生产口径镜像 sink）。
    assert LOG_LEAK_MESSAGE_MARKER not in capture.text
    assert LOG_LEAK_LOCAL_MARKER not in capture.text

    # 3. 文件渠道：本次新增字节里同样不得出现。
    written = _loguru_log_delta(before)
    assert written, "本次失败路径没有写出任何日志，文件渠道的断言会变成空证明"
    assert LOG_LEAK_MESSAGE_MARKER not in written
    assert LOG_LEAK_LOCAL_MARKER not in written

    # 4. 安全分类仍可见：能定位到请求，也能看到异常类型名。
    assert LEAK_GUARD_REQUEST_ID in capture.text
    assert "错误类型=RuntimeError" in capture.text
    assert LEAK_GUARD_REQUEST_ID in written
    assert "错误类型=RuntimeError" in written


async def test_planner_node_failure_logs_no_sensitive_marker():
    """
    真实问题规划节点的失败路径：兜底分支的日志同样不含标记。

    规划失败不中断主流程，所以这里既检查日志，也检查兜底计划确实生效，
    避免"日志干净"是因为根本没走到那条分支。
    """
    state = _build_state()
    arguments = build_core_workflow_arguments(
        state=state,
        context_loader=_load_empty_context,
        llm_client=FakeLLMClient(),
    )
    arguments["question_planner"] = MarkerFailingQuestionPlanner()
    # 兜底计划要求检索；这里不给向量库，走"RAG 未启用则跳过"的既有降级分支，
    # 既避免真实检索，也不改变本用例要验证的日志路径。
    arguments["vector_store"] = None

    before = _loguru_log_snapshot()
    chunks: list[str] = []

    with loguru_capture() as capture:
        async for chunk in run_agent_core_stream(**arguments):
            chunks.append(chunk)

    # 兜底计划确实生效：流程继续跑完并输出了回答。
    assert state.plan is not None
    assert chunks

    assert LOG_LEAK_MESSAGE_MARKER not in capture.text
    assert LOG_LEAK_LOCAL_MARKER not in capture.text

    written = _loguru_log_delta(before)
    assert written, "本次失败路径没有写出任何日志，文件渠道的断言会变成空证明"
    assert LOG_LEAK_MESSAGE_MARKER not in written
    assert LOG_LEAK_LOCAL_MARKER not in written

    # 分类可见：请求编号 + 错误类型名 + 兜底说明。
    assert LEAK_GUARD_REQUEST_ID in capture.text
    assert "错误类型=RuntimeError" in capture.text
    assert "使用兜底计划" in capture.text


async def test_solution_draft_node_failure_logs_no_sensitive_marker(caplog):
    """
    真实解答草稿节点的未预期失败：标准库 logging 渠道单独覆盖。

    这一支走 logging.getLogger(__name__)，记录不带 exc_info，
    因此既不会渲染回溯，也不会有任何栈帧局部变量；
    要挡住的是异常原文（str(exc)）——它可能夹带模型输出。

    正向对照放在用例末尾：标准库 logger.exception 会把异常原文写进
    caplog 文本，证明本用例的采集不是空转。
    """
    state = _build_state()
    arguments = build_core_workflow_arguments(
        state=state,
        context_loader=_load_empty_context,
        llm_client=FakeLLMClient(),
    )
    arguments["solution_draft_generator"] = (
        MarkerFailingSolutionDraftGenerator()
    )

    with caplog.at_level(
        logging.INFO,
        logger="agent.nodes.generate_solution_draft",
    ):
        async for _ in run_agent_core_stream(**arguments):
            pass

    records = [
        record
        for record in caplog.records
        if record.name == "agent.nodes.generate_solution_draft"
    ]

    assert records, "草稿节点没有写出任何记录，断言会变成空证明"

    # 取整条记录会被格式化出来的文本（正文 + 回溯文本 + pytest 采集文本）：
    # 只看 record.getMessage() 会漏掉"退回 logger.exception"这种回归——
    # 那种写法把异常原文放在回溯里，正文仍可能是干净描述。
    text = "\n".join(
        record.getMessage() + (record.exc_text or "")
        for record in records
    )
    text += caplog.text

    assert LOG_LEAK_MESSAGE_MARKER not in text
    assert LOG_LEAK_LOCAL_MARKER not in text

    # 分类可见：请求编号与异常类型名仍在。
    assert LEAK_GUARD_REQUEST_ID in text
    assert "错误类型=RuntimeError" in text

    # 节点行为不变：草稿为空、错误被安全描述，后续仍可降级。
    assert state.solution_draft is None
    assert state.solution_generation_error == (
        "结构化解答草稿生成发生未预期错误"
    )

    # 正向对照：标准库 logger.exception 会把异常原文写进采集文本，
    # 说明上面的"缺席"是修复的结果，而不是 caplog 采不到。
    caplog.clear()

    with caplog.at_level(logging.ERROR, logger="leak.guard.control"):
        try:
            _raise_with_locals_only_marker()
        except RuntimeError:
            logging.getLogger("leak.guard.control").exception(
                "模拟修复前的标准库异常日志"
            )

    control_records = [
        record
        for record in caplog.records
        if record.name == "leak.guard.control"
    ]

    assert control_records, "标准库对照没有采到记录"

    control_text = "\n".join(
        record.getMessage() + (record.exc_text or "")
        for record in control_records
    )
    control_text += caplog.text

    assert LOG_LEAK_MESSAGE_MARKER in control_text


def test_positive_control_exception_still_leaks_message_marker():
    """
    正向对照：只关 diagnose／backtrace 不足以挡住异常原文。

    在**生产口径**（diagnose=False、backtrace=False）的镜像 sink 上，
    logger.exception 仍会把异常文本（含消息标记）写出来——这正是本轮
    必须同时改写 16 处调用点的原因；而局部标记此时不出现，说明
    diagnose=False 挡住的是栈帧局部变量这一层。
    """
    with loguru_capture() as control:
        try:
            _raise_with_locals_only_marker()
        except RuntimeError:
            logger.exception("模拟修复前的 loguru 异常日志")

    assert control.attached_exception_count == 1
    assert LOG_LEAK_MESSAGE_MARKER in control.text
    assert LOG_LEAK_LOCAL_MARKER not in control.text


def test_positive_control_default_diagnose_leaks_local_marker():
    """
    正向对照：loguru 默认口径下局部标记确实会被展开出来。

    这证明局部标记是"真实可被写出"的探针，而不是永远采不到的字符串；
    也证明生产 sink 显式关掉 diagnose／backtrace 是必要的一层。
    """
    with loguru_capture(mirror_production=False) as control:
        try:
            _raise_with_locals_only_marker()
        except RuntimeError:
            logger.exception("模拟未关闭 diagnose 的异常日志")

    assert control.attached_exception_count == 1
    assert LOG_LEAK_MESSAGE_MARKER in control.text
    assert LOG_LEAK_LOCAL_MARKER in control.text


def test_positive_control_file_channel_is_not_vacuous():
    """
    正向对照：文件渠道确实能采到本次新增的日志字节。

    先写一条带标记的 logger.exception，再读文件增量；标记必须出现。
    否则前面"文件增量里没有标记"的断言就可能只是读了个空字符串。
    """
    before = _loguru_log_snapshot()

    try:
        _raise_with_locals_only_marker()
    except RuntimeError:
        logger.exception("模拟修复前的文件渠道异常日志")

    written = _loguru_log_delta(before)

    assert written, "文件渠道没有采到新增字节"
    assert LOG_LEAK_MESSAGE_MARKER in written


def _raise_with_locals_only_marker() -> None:
    """
    抛出**只在栈帧局部变量里**带局部标记的异常。

    异常原文只含消息标记；局部标记保存在抛出点的局部变量中，且刻意不拼进
    异常文本。这样：
      * diagnose=False 时局部标记不可能出现（消息里没有）；
      * diagnose=True 时局部标记会被展开出来。
    局部标记因此成为"栈帧局部变量是否被展开"的干净探针，
    而不是一个顺便被异常文本带出来的字符串。
    """
    local_payload = LOG_LEAK_LOCAL_MARKER  # noqa: F841

    # 抛出行的 parts 里带着局部标记：loguru 的 diagnose 只展开"失败那一行
    # 引用到的"局部变量，所以必须让该变量出现在抛出行上，局部标记才成为
    # 真正可被展开出来的探针；同时 parts[0] 之外的成员不进异常文本。
    parts = (
        f"合成内部异常 {LOG_LEAK_MESSAGE_MARKER}",
        local_payload,
    )

    raise RuntimeError(parts[0])


def test_production_log_sinks_disable_diagnose_and_backtrace():
    """
    两个生产 sink（控制台／文件）都必须显式关闭 diagnose 与 backtrace。

    与上面的标记用例互补：标记用例证明"当前代码路径写不出标记"，
    本用例钉住 sink 配置本身——一旦有人把这两个开关去掉或改回默认，
    这里立即失败，不必等到某条日志路径重新踩中。
    """
    handlers = getattr(logger._core, "handlers", None)

    assert handlers, "读不到 loguru sink 列表，本测试拒绝静默跳过"

    kinds: dict[str, list[Any]] = {}

    for _, handler in handlers.items():
        kind = type(handler._sink).__name__
        kinds.setdefault(kind, []).append(handler)

    assert "StreamSink" in kinds, "缺少控制台 sink"
    assert "FileSink" in kinds, "缺少文件 sink"

    for kind in ("StreamSink", "FileSink"):
        for handler in kinds[kind]:
            formatter = handler._exception_formatter

            assert formatter._diagnose is False, (
                f"{kind} 的 diagnose 不是 False"
            )
            assert formatter._backtrace is False, (
                f"{kind} 的 backtrace 不是 False"
            )
