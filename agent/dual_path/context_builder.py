"""双路径任务 6：分角色上下文装配（角色适配层 + 必要来源执行层）。

本层只做两件事：

1. **角色适配**：按获批的四角色字段矩阵，把"有效问题、必要条件、必要历史、
   Pin、画像、总览、检索候选、候选答案、工作状态、选中证据、方法提示、显式
   材料"翻译成既有助手的一次请求；矩阵只有单一判定点（`_role_inclusion`），
   静默隔离（画像/总览/检索候选/工作状态）与固定拒绝（非本角色字段）分开。
2. **必要来源执行层**：完整调用 `services.memory_context_builder.build_memory_context`
   （软/硬/物理窗口算法一律不复制）；随后逐项核对声明必要的历史来源是否真的
   进入最终消息。缺失时按获批设计走"必要完整轮次重建"（仅放宽两个软目标，
   硬上限/物理窗口/输出预留/轮数上限逐字段不变），仍缺失 → 整体拒绝、
   零部分输出。

证据只读真实登记项：默认用有界摘录并保留来源/版本/完整性标记，只有显式列入
`full_payload_evidence_ids` 才读完整载荷，放不下由既有助手整体拒绝，不自动退回
摘录、不截断、不重跑工具。方法类来源一律走方法通道（【方法提示，非事实证据】），
不在事实证据块里重复贴正文。错误只携带固定码与安全中文消息，不含任何正文。

求解角色的显式资料通道（任务 10 接通）：只装"显式选择的外部资料 + 程序整理的
本段反馈"。其中带 `retained_for_rebuild` 标记的程序反馈在"必要完整轮次重建"
时必须与必要来源一起进入最终消息，仍缺失即整体拒绝（`required_feedback_dropped`），
不静默丢弃、不截断；该标记只对求解角色有效，其余角色（含接受资料字段的
simple_generator）固定拒绝为 `role_field_not_allowed`，非严格布尔的标记值在
构造时即以 `material_retention_invalid` 拒绝。

3. **入口重校验与冻结**：候选答案按当前字段定义独立重校验并复制（`model_construct`
   绕过的校验、非法 `model_copy`、事后篡改造成的非法取值一律 `candidate_invalid`）；
   引用版本只接受省略或真正的整数，非法版本 `required_source_invalid`，不得静默
   放宽成"未声明版本"；必要引用还逐项校验二元素结构并重建为新的
   `(message_id, version)` 元组（只复制外层容器挡不住内层可变序列），全部来源
   列表在首次 await 之前物化——等待期间外部改动原候选或来源列表（含内层编号）
   不再改变本次装配结果。

必要历史只按声明装配：只带声明必要历史的角色未声明时即为空（不回退全量历史）；
逐项匹配后去重，最终轮次一律按原历史顺序成对输出。方法来源证据不静默丢弃——
按已加载快照转入方法通道（同编号去重、正文只留一份），无法合法装配时显式拒绝。
"""

from __future__ import annotations

import re
from collections.abc import Sequence
from dataclasses import dataclass, field, replace
from typing import Literal
from uuid import UUID

from agent.dual_path.budget import RunBudgetError
from agent.dual_path.context_state import WorkingStateError, WorkingStateSnapshot
from agent.dual_path.skills import LoadedSkill, SkillStateSnapshot, skill_definition
from agent.dual_path.tool_executor import ReadOnlyToolExecutor, RunBinding
from agent.dual_path.tool_types import SKILL_SOURCE_TYPE, ToolEvidence, ToolSource
from agent.dual_path.types import AnswerCandidate
from agent.runtime_adapter import build_history_messages
from services import memory_context_builder
from services.memory_context_builder import (
    ContextBuildRequest,
    ContextBuildResult,
    ContextTurn,
    turns_from_chat_history,
)
from services.runtime_context_repository import (
    MainRuntimeContext,
    RuntimeMessage,
    RuntimePinnedMemory,
    RuntimeTurn,
)
from services.token_budget import (
    ContextBudgetExceeded,
    TokenBudgetPolicy,
    TokenUsageMetrics,
    estimate_message_tokens,
)

RoleName = Literal["classifier", "simple_generator", "solver", "checker"]

MARKER_CONDITIONS = "【程序声明的必要条件】"
MARKER_EVIDENCE = "【本步选中工具证据】"
MARKER_WORKING = "【工作状态（模型自述，未经程序证明）】"
MARKER_CANDIDATE = "【待核查候选（未核查）】"
MARKER_SKILL = "【方法提示，非事实证据】"
MARKER_MATERIAL = "【显式选择的外部资料】"

_AFFIRMATIVE = "是"
_NEGATIVE = "否"
_COMPLETED = "completed"
_PREVIOUS_TURN_REFERENCE = re.compile(
    r"上(?:一)?轮(?!(?:的)?(?:迭代|循环|训练|比赛|投票|实验))"
    r"|上(?:一)?条(?:消息|回复|回答|约定|记录|数据|条件)|上一[题问]"
    r"|刚才(?:那道题|的(?:题目|回答|答复|条件|记录|约定))"
    r"|\b(?:the|your|my|our)\s+(?:previous|last)\s+(?:turn|message|answer|reply|question)\b",
    re.IGNORECASE,
)
_ANSWER_GUIDANCE = {
    "hint_first": "先给一个具体可操作的解题提示，再按需展开步骤并给出结论。",
    "direct": "先给出结论，再解释关键步骤。",
}


def with_answer_guidance(requirement: str, context: MainRuntimeContext) -> str:
    """用已启用的学习偏好为候选正文添加固定的引导指令。"""
    profile = context.profile
    if (
        not context.personalization_enabled
        or profile is None
        or not profile.personalization_enabled
    ):
        return requirement
    guidance = _ANSWER_GUIDANCE.get(profile.guidance_mode)
    if guidance is None:
        return requirement
    return (
        f"{requirement}\n\n【引导方式】\n- {guidance}\n"
        "学生本轮明确提出的讲解要求优先于此偏好。"
        "引导方式只影响候选正文的呈现，不改变判定门槛、工具规则与行动选择。"
    )


class RoleContextError(ValueError):
    """角色上下文固定错误：只携带固定码与安全中文消息，不含正文。"""

    def __init__(self, message: str, *, code: str) -> None:
        super().__init__(message)
        self.code = code


@dataclass(frozen=True)
class LabeledMaterial:
    """显式选择的外部资料：来源与版本必须随正文保留。

    ``retained_for_rebuild`` 是本层自持的保留标记（任务 10）：只有求解角色的
    程序反馈资料才带此标记，必要历史重建时该资料块必须与必要来源一起进入
    最终消息；非严格布尔值一律在构造时固定拒绝。
    """

    text: str = field(repr=False)
    source: str
    version: str | None = None
    retained_for_rebuild: bool = False

    def __post_init__(self) -> None:
        if type(self.retained_for_rebuild) is not bool:
            raise RoleContextError(
                "保留标记必须是布尔值", code="material_retention_invalid"
            )


@dataclass(frozen=True)
class FrozenMessage:
    """冻结消息对象：内容不进默认 repr，转换每次返回新的 SDK 字典。"""

    role: str
    content: str = field(repr=False)

    def to_sdk_message(self) -> dict[str, str]:
        """每次返回新的字典副本：外部修改不污染装配结果。"""
        return {"role": self.role, "content": self.content}


@dataclass(frozen=True)
class RoleContextRequest:
    """一次角色上下文装配的显式请求。"""

    role: RoleName
    policy: TokenBudgetPolicy
    system_prompt: str = field(repr=False)
    effective_question: str = field(repr=False)
    context: MainRuntimeContext = field(repr=False)
    vision_state: str | None = None
    required_conditions: tuple[str, ...] = field(default=(), repr=False)
    candidate: AnswerCandidate | None = field(default=None, repr=False)
    working_snapshot: WorkingStateSnapshot | None = None
    selected_evidence_ids: tuple[str, ...] = ()
    full_payload_evidence_ids: tuple[str, ...] = ()
    selected_skill_ids: tuple[str, ...] = ()
    materials: tuple[LabeledMaterial, ...] = ()
    required_message_ids: tuple[tuple[UUID, int | None], ...] = ()
    pin_required: bool = False
    include_overview: bool = False
    # Only the trusted force-search orchestration may expose its bounded,
    # authorized candidates to classification before a clarification decision.
    include_forced_memory: bool = False


@dataclass(frozen=True)
class RoleContextResult:
    """角色上下文装配结果：消息冻结、指标与来源编号如实记录。"""

    role: RoleName
    messages: tuple[FrozenMessage, ...]
    metrics: TokenUsageMetrics
    selected_evidence_ids: tuple[str, ...]
    used_skills: tuple[tuple[str, str], ...]
    working_state_included: bool
    dropped_optional_ids: tuple[str, ...]
    rebuilt_for_required: bool
    over_original_soft_limit: bool

    def sdk_messages(self) -> list[dict[str, str]]:
        """每次返回新的 SDK 列表与字典副本：外部修改不回写装配结果。"""
        return [message.to_sdk_message() for message in self.messages]


# ---------------------------------------------------------------------------
# 单一守卫点：角色 → 通道开关（矩阵的唯一判定处）
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class _RoleInclusion:
    """角色通道开关：静默隔离项与固定拒绝项共用同一张表。

    `profile`/`overview`/`working`/`retrieval_candidates` 为静默隔离项：角色不带
    该通道时整体不进最终消息，但请求本身仍然合法。
    `candidate`/`fact_evidence`/`skill_slots`/`materials` 为拒绝项：角色不带的
    通道一旦被显式提供，装配整体拒绝（`role_field_not_allowed`）。
    """

    profile: bool
    overview: bool
    candidate: bool
    working: bool
    fact_evidence: bool
    skill_slots: int
    materials: bool
    retrieval_candidates: bool
    required_history_only: bool
    pin_always: bool
    skill_checklist_only: bool


_ROLE_INCLUSION: dict[str, _RoleInclusion] = {
    "classifier": _RoleInclusion(
        profile=False,
        overview=False,
        candidate=False,
        working=False,
        fact_evidence=False,
        skill_slots=0,
        materials=False,
        retrieval_candidates=False,
        required_history_only=False,
        pin_always=False,
        skill_checklist_only=False,
    ),
    "simple_generator": _RoleInclusion(
        profile=True,
        overview=True,
        candidate=False,
        working=False,
        fact_evidence=True,
        skill_slots=1,
        materials=True,
        retrieval_candidates=True,
        required_history_only=True,
        pin_always=True,
        skill_checklist_only=False,
    ),
    "solver": _RoleInclusion(
        profile=False,
        overview=True,
        candidate=False,
        working=True,
        fact_evidence=True,
        skill_slots=2,
        materials=True,
        retrieval_candidates=False,
        required_history_only=False,
        pin_always=True,
        skill_checklist_only=False,
    ),
    "checker": _RoleInclusion(
        profile=False,
        overview=False,
        candidate=True,
        working=False,
        fact_evidence=True,
        skill_slots=2,
        # 任务 11：核查角色只放开"显式必要资料与本段反馈"通道本身；通道内容由核查段
        # 自持（它的冻结资料、工具反馈与本段摘要），求解者的工作快照仍不并入。
        materials=True,
        retrieval_candidates=False,
        required_history_only=True,
        pin_always=False,
        skill_checklist_only=True,
    ),
}


def _role_inclusion(role: RoleName) -> _RoleInclusion:
    """角色通道的唯一判定点：所有装配只能从这里取开关。"""
    inclusion = _ROLE_INCLUSION.get(role)
    if inclusion is None:
        raise RoleContextError(
            "角色名称不在四个受控角色内", code="role_field_not_allowed"
        )
    return inclusion


# ---------------------------------------------------------------------------
# 必要来源：解析、前置预算检查与最终消息核对
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class _RequiredSources:
    """逐项解析结果：必须整轮保留的轮次，以及由已装配 Pin 满足的引用。"""

    turns: tuple[RuntimeTurn, ...]
    pin_message_ids: tuple[str, ...]

    @property
    def has_pin_entries(self) -> bool:
        return bool(self.pin_message_ids)


def _is_legal_turn(turn: RuntimeTurn) -> bool:
    """合法历史轮次：双方 completed 且正文非空（与既有助手的配对条件一致）。"""
    for message in (turn.user_message, turn.assistant_message):
        if message.status != _COMPLETED:
            return False
        if not message.content.strip():
            return False
    return True


def previous_turn_reference(
    question: str, history: Sequence[RuntimeTurn], *, before_sequence: int
) -> UUID | None:
    """将明确的上一轮引用定位到本次请求之前最近一轮已授权的完整历史。"""
    if not _PREVIOUS_TURN_REFERENCE.search(question):
        return None
    previous = max(
        (
            turn for turn in history
            if _is_legal_turn(turn)
            and turn.user_message.role == "user"
            and turn.assistant_message.role == "assistant"
            and 0 < turn.user_message.sequence_number < turn.assistant_message.sequence_number < before_sequence
        ),
        key=lambda turn: (turn.user_message.sequence_number, turn.assistant_message.sequence_number),
        default=None,
    )
    return None if previous is None else previous.user_message.id


def _message_matches(
    message: RuntimeMessage, required_id: str, version: int | None
) -> bool:
    """身份匹配：编号必等；双方都有明确版本才须相等（主线消息无版本字段）。"""
    if str(message.id) != required_id:
        return False
    message_version = getattr(message, "version", None)
    return message_version is None or version is None or message_version == version


def _pin_satisfies(
    pin: RuntimePinnedMemory | None, required_id: str, version: int | None
) -> bool:
    """Pin 回合：只覆盖助手消息引用，且两处都明确时版本必须相等。"""
    if pin is None:
        return False
    if str(pin.message_id) != required_id:
        return False
    return version is None or version == pin.message_version


def _required_version(value: object) -> int | None:
    """引用版本严格校验：只接受省略或真正的整数；其余一律拒绝、不静默放宽。"""
    if value is None:
        return None
    if isinstance(value, bool) or not isinstance(value, int):
        raise ContextBudgetExceeded(
            "声明的必要来源版本非法：只接受整数版本或省略版本",
            code="required_source_invalid",
        )
    return value


def _resolve_required_sources(
    request: RoleContextRequest, *, pin: RuntimePinnedMemory | None
) -> _RequiredSources:
    """逐项解析必要来源：任一项两处都不存在即整体拒绝（不部分成功）。

    先逐项匹配、再去重，最终轮次一律按原历史顺序输出（轮次成对）：
    声明逆序、重复或只声明半轮都不改变进入最终消息的轮次顺序。
    """
    matched_turns: list[RuntimeTurn] = []
    pin_message_ids: list[str] = []
    for raw_id, raw_version in request.required_message_ids:
        required_id = str(raw_id)
        version = _required_version(raw_version)
        if not required_id:
            raise ContextBudgetExceeded(
                "声明的必要历史来源编号为空，无法核对",
                code="required_source_missing",
            )
        matched: RuntimeTurn | None = None
        for turn in request.context.history:
            if not _is_legal_turn(turn):
                continue
            if _message_matches(turn.user_message, required_id, version) or (
                _message_matches(turn.assistant_message, required_id, version)
            ):
                matched = turn
                break
        if matched is not None:
            if matched not in matched_turns:
                matched_turns.append(matched)
            continue
        if _pin_satisfies(pin, required_id, version):
            if required_id not in pin_message_ids:
                pin_message_ids.append(required_id)
            continue
        raise ContextBudgetExceeded(
            "声明的必要历史来源不在合法历史与已装配固定记忆中",
            code="required_source_missing",
        )
    ordered = tuple(
        turn for turn in request.context.history if turn in matched_turns
    )
    return _RequiredSources(
        turns=ordered, pin_message_ids=tuple(pin_message_ids)
    )


def _selected_history_retains(
    selected: Sequence[object], turn: RuntimeTurn
) -> bool:
    """核对完整轮次是否被选中：两条消息编号必须同时出现在同一选中轮次。"""
    expected = {str(turn.user_message.id), str(turn.assistant_message.id)}
    for candidate in selected:
        found = set()
        for name in ("user_message", "assistant_message"):
            message = getattr(candidate, name, None)
            message_id = getattr(message, "id", None)
            if message_id is not None:
                found.add(str(message_id))
        if expected <= found:
            return True
    return False


def _pin_message_present(
    result: ContextBuildResult, pin: RuntimePinnedMemory | None
) -> bool:
    """核对已装配 Pin 确实进入最终消息：固定段落与轮内出现都算（不裁剪 Pin）。"""
    if pin is None:
        return False
    content = pin.message_content
    if not content:
        return True
    return any(content in message.get("content", "") for message in result.messages)


def _required_present(
    sources: _RequiredSources,
    result: ContextBuildResult,
    *,
    pin: RuntimePinnedMemory | None,
) -> bool:
    for turn in sources.turns:
        if not _selected_history_retains(result.selected_main_history, turn):
            return False
    if sources.has_pin_entries and not _pin_message_present(result, pin):
        return False
    return True


def _retained_present(
    materials: Sequence[LabeledMaterial], result: ContextBuildResult
) -> bool:
    """带保留标记的资料必须逐条原样出现在最终消息正文里（不截断、不改写）。"""
    joined = "\n".join(
        str(message.get("content", "")) for message in result.messages
    )
    return all(material.text in joined for material in materials)


def _assistant_matches_pin(turn: RuntimeTurn, pin: RuntimePinnedMemory) -> bool:
    """轮内 Pin 判定：只看助手消息身份，与既有助手同一口径。"""
    message = turn.assistant_message
    if str(message.id) != str(pin.message_id):
        return False
    return message.status == _COMPLETED


def _turn_cost(
    turn: RuntimeTurn, *, pin: RuntimePinnedMemory | None, user_content: str
) -> int:
    """与既有助手相同的成本口径：逐条消息求封装开销，轮内 Pin 正文扣除。"""
    cost = estimate_message_tokens(user_content) + estimate_message_tokens(
        turn.assistant_message.content
    )
    if pin is not None and _assistant_matches_pin(turn, pin):
        cost = max(0, cost - estimate_message_tokens(pin.message_content))
    return cost


def _guard_required_rebuild(
    sources: _RequiredSources,
    *,
    policy: TokenBudgetPolicy,
    pin: RuntimePinnedMemory | None,
    user_contents: dict[UUID, str],
) -> None:
    """重建前置显式检查：先轮数上限，再单轮与累计硬预算，绝不先裁后报丢失。"""
    if len(sources.turns) > policy.recent_turn_limit:
        raise ContextBudgetExceeded(
            "声明的必要完整轮次超过近期历史轮数上限，无法安全装配",
            code="required_history_turn_limit_exceeded",
        )
    total = 0
    for turn in sources.turns:
        cost = _turn_cost(
            turn,
            pin=pin,
            user_content=user_contents.get(
                turn.user_message.id, turn.user_message.content
            ),
        )
        if cost > policy.recent_hard_limit_tokens:
            raise ContextBudgetExceeded(
                "单个必要完整轮次超过近期历史硬预算，无法安全装配",
                code="recent_history_too_large",
            )
        total += cost
        if total > policy.recent_hard_limit_tokens:
            raise ContextBudgetExceeded(
                "必要完整轮次累计超过近期历史硬预算，无法安全装配",
                code="recent_history_too_large",
            )


# ---------------------------------------------------------------------------
# 历史转换：唯一投影边界 + 身份原样保留
# ---------------------------------------------------------------------------


def _history_message_dicts(history: Sequence[RuntimeTurn]) -> list[dict[str, object]]:
    """按轮调用既有投影边界，并把 id/sequence_number/status 原样拼回字典。"""
    messages: list[dict[str, object]] = []
    for turn in history:
        pair = build_history_messages((turn,))
        if len(pair) != 2:
            continue
        for message, source in zip(pair, (turn.user_message, turn.assistant_message)):
            messages.append(
                {
                    "role": message["role"],
                    "content": message["content"],
                    "id": str(source.id),
                    "sequence_number": source.sequence_number,
                    "status": source.status,
                }
            )
    return messages


def _turn_to_context_turn(turn: RuntimeTurn) -> ContextTurn | None:
    """单轮转换：非法或不完整轮次转换失败，不伪造成完整轮。"""
    if not _is_legal_turn(turn):
        return None
    converted = turns_from_chat_history(_history_message_dicts((turn,)))
    if len(converted) != 1:
        return None
    return converted[0]


def _history_turns(
    history: Sequence[RuntimeTurn],
) -> tuple[tuple[RuntimeTurn, ContextTurn], ...]:
    """全部合法历史轮次：运行轮次与装配用轮次成对保留（原序）。"""
    pairs: list[tuple[RuntimeTurn, ContextTurn]] = []
    for turn in history:
        converted = _turn_to_context_turn(turn)
        if converted is None:
            continue
        pairs.append((turn, converted))
    return tuple(pairs)


# ---------------------------------------------------------------------------
# 通道块渲染：条件、候选、工作状态、证据、方法提示、显式材料
# ---------------------------------------------------------------------------


def _render_source(source: ToolSource) -> str:
    detail = (
        f"{source.source_type}，{source.version}"
        if source.version
        else f"{source.source_type}；无版本"
    )
    return f"来源：{source.kind}/{source.identifier}（{detail}）"


def _conditions_block(conditions: Sequence[str]) -> str | None:
    if not conditions:
        return None
    lines = [MARKER_CONDITIONS]
    lines.extend(
        f"{index}. {condition}"
        for index, condition in enumerate(conditions, start=1)
    )
    return "\n".join(lines)


def _candidate_block(candidate: AnswerCandidate | None) -> str | None:
    if candidate is None:
        return None
    return "\n".join([MARKER_CANDIDATE, candidate.content])


def _working_block(snapshot: WorkingStateSnapshot | None) -> str | None:
    if snapshot is None:
        return None
    return "\n".join([MARKER_WORKING, snapshot.rendered_text])


def _evidence_block(
    records: Sequence[ToolEvidence], *, full_payload_ids: frozenset[str]
) -> str | None:
    """证据块：编号、工具、完整性、省略条数、来源，正文按显式声明取摘录或全文。"""
    if not records:
        return None
    lines = [MARKER_EVIDENCE]
    for index, record in enumerate(records, start=1):
        lines.append(f"{index}. 编号：{record.evidence_id}")
        lines.append(f"工具：{record.tool_name}")
        lines.append(
            f"摘录完整：{_AFFIRMATIVE if record.excerpt_complete else _NEGATIVE}"
        )
        lines.append(f"省略条数：{record.omitted_items}")
        for source in record.sources:
            lines.append(_render_source(source))
        if record.evidence_id in full_payload_ids:
            lines.append("正文（全文）：")
            lines.append(record.payload_json)
        else:
            lines.append("正文（摘录）：")
            lines.append(record.excerpt)
    return "\n".join(lines)


def _skill_blocks(
    skills: Sequence[LoadedSkill], *, checklist_only: bool
) -> tuple[str, ...]:
    """方法提示块：一份策略一个块；核查角色只贴核查清单，不重复贴整份正文。"""
    blocks: list[str] = []
    for skill in skills:
        lines = [
            MARKER_SKILL,
            f"策略：{skill.skill_id}（版本 {skill.version}）",
        ]
        if checklist_only:
            lines.append("核查清单：")
            lines.extend(
                f"{index}. {item}"
                for index, item in enumerate(
                    skill_definition(skill.skill_id).checklist, start=1
                )
            )
        else:
            lines.append(skill.rendered_text)
        blocks.append("\n".join(lines))
    return tuple(blocks)


def _material_blocks(materials: Sequence[LabeledMaterial]) -> tuple[str, ...]:
    """显式材料块：来源与版本随正文保留；版本缺失如实标注。"""
    if not materials:
        return ()
    lines = [MARKER_MATERIAL]
    for index, material in enumerate(materials, start=1):
        detail = (
            f"来源：{material.source}（版本：{material.version}）"
            if material.version
            else f"来源：{material.source}（版本：未提供）"
        )
        lines.append(f"{index}. {detail}")
        lines.append(material.text)
    return tuple(["\n".join(lines)])


def _is_method_source(record: ToolEvidence) -> bool:
    """方法/策略来源判定：整条证据只要有方法来源就走方法通道，不进事实证据块。"""
    return any(
        source.kind == "skill" or source.source_type == SKILL_SOURCE_TYPE
        for source in record.sources
    )


# ---------------------------------------------------------------------------
# 运行终态与角色字段校验
# ---------------------------------------------------------------------------


def _check_run_state(binding: RunBinding) -> None:
    """终态优先级：超限锁定 > 已关闭 > 已到期（与既有执行器同一优先级）。"""
    snapshot = binding.budget.snapshot()
    if snapshot.closed_reason == "token_overdrawn":
        raise RunBudgetError(
            "运行预算已因 token 超限锁定，禁止装配角色上下文",
            code="token_overdrawn",
        )
    if snapshot.closed_reason is not None:
        raise RunBudgetError(
            "运行预算已关闭，禁止装配角色上下文", code="budget_closed"
        )
    if snapshot.seconds_remaining <= 0:
        raise RunBudgetError("已到达运行截止时间", code="deadline_reached")


def _check_runtime_state(executor: ReadOnlyToolExecutor) -> None:
    """所有角色的统一终态检查：预算终态原样报告，执行器关闭按本层固定码拒绝。"""
    binding = executor.trusted_run_binding()
    _check_run_state(binding)
    if binding.closed:
        raise RoleContextError(
            "运行执行器已关闭，不能装配角色上下文", code="role_context_closed"
        )


def _validate_vision_state(request: RoleContextRequest) -> None:
    if request.vision_state is not None and request.vision_state != "sufficient":
        raise RoleContextError(
            "图片分析状态不足以继续装配，请补全信息后重试",
            code="vision_analysis_insufficient",
        )


def _validate_role_fields(
    request: RoleContextRequest, inclusion: _RoleInclusion
) -> None:
    """角色字段矩阵的拒绝面：非本角色字段一律显式拒绝，不做静默丢弃。"""
    if type(request.include_forced_memory) is not bool or (
        request.include_forced_memory and request.role != "classifier"
    ):
        raise RoleContextError("强制检索候选仅允许显式交给分类角色", code="role_field_not_allowed")
    if request.candidate is not None and not inclusion.candidate:
        raise RoleContextError(
            "该角色不接受待核查候选字段", code="role_field_not_allowed"
        )
    if request.materials and not inclusion.materials:
        raise RoleContextError(
            "该角色不接受显式外部资料字段", code="role_field_not_allowed"
        )
    if request.role not in ("solver", "checker") and any(
        getattr(material, "retained_for_rebuild", False) is True
        for material in request.materials
    ):
        # 保留标记只对求解角色与核查角色的程序资料有效（任务 11 最小放开）：
        # 其它角色即使接受资料字段，也不得要求资料跨必要历史重建保留
        # （简单路径不带保留语义）。
        raise RoleContextError(
            "保留标记只对求解与核查角色的资料有效", code="role_field_not_allowed"
        )
    if request.selected_evidence_ids and not inclusion.fact_evidence:
        raise RoleContextError(
            "该角色不接受选中证据字段", code="role_field_not_allowed"
        )
    if request.selected_skill_ids and inclusion.skill_slots < 1:
        raise RoleContextError(
            "该角色不接受方法提示字段", code="role_field_not_allowed"
        )
    if len(set(request.selected_skill_ids)) > inclusion.skill_slots:
        raise RoleContextError(
            "方法提示数量超过该角色上限", code="skill_limit_exceeded"
        )


def _validate_candidate_required(
    request: RoleContextRequest, inclusion: _RoleInclusion
) -> None:
    """核查角色的候选答案必须存在；本项检查固定在技能加载状态检查之后。"""
    if request.candidate is None and inclusion.candidate:
        raise RoleContextError(
            "核查角色缺少待核查候选，不能开始核查", code="candidate_required"
        )


def _validate_full_payload(request: RoleContextRequest) -> None:
    """全文读取只能针对本步选中证据，避免越权读取未选中记录。"""
    if request.full_payload_evidence_ids:
        selected = set(request.selected_evidence_ids)
        if any(
            evidence_id not in selected
            for evidence_id in request.full_payload_evidence_ids
        ):
            raise RoleContextError(
                "全文读取编号必须全部来自本步选中证据",
                code="full_payload_not_selected",
            )


def _select_loaded_skills(
    request: RoleContextRequest, snapshot: SkillStateSnapshot | None
) -> tuple[LoadedSkill, ...]:
    """显式选择的方法提示必须来自本次运行已加载的快照，顺序按请求给定。"""
    if not request.selected_skill_ids:
        return ()
    if snapshot is None:
        raise RoleContextError(
            "所选方法提示尚未加载，不能装配", code="selected_not_loaded"
        )
    loaded_by_id = {skill.skill_id: skill for skill in snapshot.loaded}
    selected: list[LoadedSkill] = []
    for skill_id in request.selected_skill_ids:
        skill = loaded_by_id.get(skill_id)
        if skill is None:
            raise RoleContextError(
                "所选方法提示尚未加载，不能装配", code="selected_not_loaded"
            )
        if skill not in selected:
            selected.append(skill)
    return tuple(selected)


def _method_skill(
    record: ToolEvidence, *, snapshot: SkillStateSnapshot | None
) -> LoadedSkill:
    """方法来源证据按已加载快照转入方法通道：单一来源且同编号同版本才可装配。"""
    sources = record.sources
    if len(sources) != 1:
        raise RoleContextError(
            "方法来源证据混有多个来源，不能作为单一方法提示装配",
            code="method_source_mixed",
        )
    source = sources[0]
    for skill in () if snapshot is None else snapshot.loaded:
        if skill.skill_id == source.identifier and skill.version == source.version:
            return skill
    raise RoleContextError(
        "方法来源证据未出现在已加载快照中，不能装配方法提示",
        code="selected_not_loaded",
    )


def _merge_skills(
    selected: Sequence[LoadedSkill],
    transferred: Sequence[LoadedSkill],
    *,
    inclusion: _RoleInclusion,
) -> tuple[LoadedSkill, ...]:
    """显式选择与证据转入的方法提示合并：同编号去重，正文只保留一份。

    合并后仍受该角色的方法提示上限约束；超限即显式拒绝，不静默丢弃任一份。
    """
    merged = list(selected)
    for skill in transferred:
        if any(existing.skill_id == skill.skill_id for existing in merged):
            continue
        merged.append(skill)
    if len(merged) > inclusion.skill_slots:
        raise RoleContextError(
            "方法提示数量超过该角色上限（含证据转入的方法来源）",
            code="skill_limit_exceeded",
        )
    return tuple(merged)


def _working_snapshot_for(
    request: RoleContextRequest,
    executor: ReadOnlyToolExecutor,
    inclusion: _RoleInclusion,
) -> WorkingStateSnapshot | None:
    """工作状态只在带该通道的角色装配，并必须属于同一运行。"""
    snapshot = request.working_snapshot
    if snapshot is None or not inclusion.working:
        return None
    if snapshot.run_id != executor.trusted_run_binding().run_id:
        raise WorkingStateError(
            "工作状态不属于本次运行，不能装配",
            code="working_state_binding_mismatch",
        )
    return snapshot


async def _read_selected_evidence(
    request: RoleContextRequest,
    executor: ReadOnlyToolExecutor,
    *,
    snapshot: SkillStateSnapshot | None,
) -> tuple[tuple[ToolEvidence, ...], tuple[str, ...], tuple[LoadedSkill, ...]]:
    """按显式选择读取证据：未知/跨运行原样拒绝，读取失败不重跑工具。

    方法/策略来源不静默丢弃：按已加载快照转入方法通道并按策略编号去重；
    无法合法装配时显式拒绝。事实证据块只保留非方法来源的记录。
    """
    records: list[ToolEvidence] = []
    transferred: list[LoadedSkill] = []
    for evidence_id in request.selected_evidence_ids:
        record = await executor.read_evidence(evidence_id)
        if _is_method_source(record):
            skill = _method_skill(record, snapshot=snapshot)
            if all(existing.skill_id != skill.skill_id for existing in transferred):
                transferred.append(skill)
            continue
        if any(existing.evidence_id == record.evidence_id for existing in records):
            continue
        records.append(record)
    return (
        tuple(records),
        tuple(record.evidence_id for record in records),
        tuple(transferred),
    )


# ---------------------------------------------------------------------------
# 入口重校验与冻结：首次 await 之前固定本次装配使用的全部输入
# ---------------------------------------------------------------------------


def _revalidate_candidate(candidate: object) -> AnswerCandidate:
    """候选答案独立重校验并复制：不信任来源对象，也不回显其正文。

    只接受真正的 `AnswerCandidate` 实例，再按当前字段定义重校验一次并返回副本：
    `model_construct` 绕过的字段校验、非法 `model_copy` 以及事后篡改造成的非法
    取值都在这里被拒绝。异常链不保留上游输入（`from None`），正文不进异常。
    """
    if type(candidate) is not AnswerCandidate:
        raise RoleContextError(
            "待核查候选不是已校验的候选对象，不能装配", code="candidate_invalid"
        )
    try:
        return AnswerCandidate.model_validate(candidate.model_dump())
    except (TypeError, ValueError):
        raise RoleContextError(
            "待核查候选未通过入口独立重校验，不能装配", code="candidate_invalid"
        ) from None


def _freeze_required_refs(
    raw_items: Sequence[object],
) -> tuple[tuple[object, int | None], ...]:
    """逐项校验必要引用的二元素结构及版本，并复制成新的 (message_id, version) 元组。

    只物化外层容器不够：内层若是可变序列，等待期间的外部改动仍会被带进来。
    这里逐项要求恰为二元素结构、版本复用 `_required_version` 严格校验，并把每
    一项重建为全新元组；结构或版本非法一律显式拒绝，不静默丢弃、不静默放宽。
    message_id 原样保留（与解析侧 `str()` 比较口径一致），只重建容器与校验版本。
    """
    frozen: list[tuple[object, int | None]] = []
    for item in raw_items:
        if isinstance(item, (str, bytes)) or not isinstance(item, Sequence):
            raise ContextBudgetExceeded(
                "声明的必要历史来源引用不是二元素结构",
                code="required_source_invalid",
            )
        parts = tuple(item)
        if len(parts) != 2:
            raise ContextBudgetExceeded(
                "声明的必要历史来源引用不是二元素结构",
                code="required_source_invalid",
            )
        frozen.append((parts[0], _required_version(parts[1])))
    return tuple(frozen)


def _freeze_request(request: RoleContextRequest) -> RoleContextRequest:
    """冻结本次装配使用的输入：候选重校验复制、全部来源列表物化为元组。

    上下文本身是冻结 dataclass + 元组字段的不可变结构，不需要再复制；候选与
    四类来源列表在入口复制后，等待期间外部改动原对象不再改变本次装配结果；
    必要引用逐项校验二元素结构及版本并重建，内层可变的引用也一并冻结。
    """
    return RoleContextRequest(
        role=request.role,
        policy=request.policy,
        system_prompt=request.system_prompt,
        effective_question=request.effective_question,
        context=request.context,
        vision_state=request.vision_state,
        required_conditions=tuple(request.required_conditions),
        candidate=(
            None
            if request.candidate is None
            else _revalidate_candidate(request.candidate)
        ),
        working_snapshot=request.working_snapshot,
        selected_evidence_ids=tuple(request.selected_evidence_ids),
        full_payload_evidence_ids=tuple(request.full_payload_evidence_ids),
        selected_skill_ids=tuple(request.selected_skill_ids),
        materials=tuple(request.materials),
        required_message_ids=_freeze_required_refs(request.required_message_ids),
        pin_required=request.pin_required,
        include_overview=request.include_overview,
        include_forced_memory=request.include_forced_memory,
    )


# ---------------------------------------------------------------------------
# 装配入口
# ---------------------------------------------------------------------------


async def build_role_context(
    *,
    request: RoleContextRequest,
    executor: ReadOnlyToolExecutor,
) -> RoleContextResult:
    """装配一次角色上下文：角色适配 + 既有助手完整调用 + 必要来源核对。"""
    if type(request) is not RoleContextRequest:
        raise ValueError("角色上下文请求必须是 RoleContextRequest")
    if not isinstance(executor, ReadOnlyToolExecutor):
        raise ValueError("执行器必须是只读工具执行器")

    inclusion = _role_inclusion(request.role)
    _validate_vision_state(request)
    _check_runtime_state(executor)
    _validate_role_fields(request, inclusion)
    frozen = _freeze_request(request)  # 入口重校验 + 冻结：首次 await 之前

    pin = (
        frozen.context.pin
        if (inclusion.pin_always or frozen.pin_required)
        else None
    )
    loaded_snapshot = await executor.snapshot_loaded_skills()
    selected_skills = _select_loaded_skills(frozen, loaded_snapshot)
    _validate_candidate_required(frozen, inclusion)
    _validate_full_payload(frozen)
    working_snapshot = _working_snapshot_for(frozen, executor, inclusion)
    evidence_records, evidence_ids, transferred_skills = await _read_selected_evidence(
        frozen, executor, snapshot=loaded_snapshot
    )
    loaded_skills = _merge_skills(
        selected_skills, transferred_skills, inclusion=inclusion
    )

    history_pairs = _history_turns(frozen.context.history)
    converted_by_turn = {turn: converted for turn, converted in history_pairs}
    required = _resolve_required_sources(frozen, pin=pin)
    user_contents = {
        turn.user_message.id: (
            _history_message_dicts((turn,))[0]["content"]
            if turn in converted_by_turn
            else turn.user_message.content
        )
        for turn in required.turns
    }

    required_turns = tuple(
        converted_by_turn[turn] for turn in required.turns if turn in converted_by_turn
    )
    if inclusion.required_history_only:
        # 只带声明必要历史的角色：未声明必要历史时即为空，不回退全量历史。
        main_history: tuple[ContextTurn, ...] = required_turns
    else:
        main_history = tuple(converted for _, converted in history_pairs)

    condition_block = _conditions_block(frozen.required_conditions)
    candidate_block = (
        _candidate_block(frozen.candidate) if inclusion.candidate else None
    )
    working_block = _working_block(working_snapshot)
    evidence_block = _evidence_block(
        evidence_records,
        full_payload_ids=frozenset(frozen.full_payload_evidence_ids),
    )
    skill_blocks = _skill_blocks(
        loaded_skills, checklist_only=inclusion.skill_checklist_only
    )
    material_blocks = _material_blocks(frozen.materials) if inclusion.materials else ()
    # 保留标记的资料单独成块：必要历史重建时与必要来源一起进入最终消息。
    retained_materials = tuple(
        material for material in frozen.materials if material.retained_for_rebuild
    )
    retained_blocks = _material_blocks(retained_materials) if inclusion.materials else ()

    optional_blocks = tuple(
        block
        for block in (condition_block, candidate_block, working_block, evidence_block)
        if block is not None
    )
    required_blocks = optional_blocks + skill_blocks

    build_request = ContextBuildRequest(
        mode="main",
        system_prompt=frozen.system_prompt,
        question=frozen.effective_question,
        main_history=main_history,
        side_history=(),
        anchor_message=None,
        pin=pin,
        profile=frozen.context.profile if inclusion.profile else None,
        overview=(
            frozen.context.overview
            if inclusion.overview and frozen.include_overview
            else None
        ),
        overview_context="",
        retrieval_candidates=(
            tuple(frozen.context.retrieval_candidates.items)
            if inclusion.retrieval_candidates or (
                frozen.role == "classifier" and frozen.include_forced_memory
            )
            else ()
        ),
        tool_contexts=required_blocks + material_blocks,
        knowledge_context="",
        personalization_enabled=frozen.context.personalization_enabled,
        prebuilt_component_texts={},
    )

    result = memory_context_builder.build_memory_context(build_request, frozen.policy)
    rebuilt = False
    if not _required_present(required, result, pin=pin):
        _guard_required_rebuild(
            required,
            policy=request.policy,
            pin=pin,
            user_contents=user_contents,
        )
        rebuilt = True
        rebuild_request = replace(
            build_request,
            main_history=required_turns,
            retrieval_candidates=(),
            tool_contexts=required_blocks + retained_blocks,
        )
        rebuild_policy = replace(
            frozen.policy,
            soft_limit_tokens=frozen.policy.hard_limit_tokens,
            recent_soft_limit_tokens=frozen.policy.recent_hard_limit_tokens,
        )
        result = memory_context_builder.build_memory_context(
            rebuild_request, rebuild_policy
        )
        if not _required_present(required, result, pin=pin):
            raise ContextBudgetExceeded(
                "声明的必要历史来源重建后仍未进入最终消息，整体拒绝",
                code="required_source_dropped",
            )
        if retained_materials and not _retained_present(retained_materials, result):
            # 带保留标记的程序反馈资料不得在重建后静默丢弃：整体拒绝、零部分输出。
            # 发布前复查守卫：装配层从不裁剪工具上下文（实测超限时被裁的是较旧的必要
            # 轮次，报 required_source_dropped），故本分支是"万一装配口径变化"的兜底，
            # 由接线测试证明触发即整体拒绝。
            raise ContextBudgetExceeded(
                "带保留标记的资料重建后仍未进入最终消息，整体拒绝",
                code="required_feedback_dropped",
            )

    _check_runtime_state(executor)  # 发布前复查：中途关闭或终态不得发布结果

    non_pin_tokens = max(
        0, result.metrics.total_input_tokens - result.metrics.pinned_tokens
    )
    return RoleContextResult(
        role=request.role,
        messages=tuple(
            FrozenMessage(role=message["role"], content=message["content"])
            for message in result.messages
        ),
        metrics=result.metrics,
        selected_evidence_ids=evidence_ids,
        used_skills=tuple(
            (skill.skill_id, skill.version) for skill in loaded_skills
        ),
        working_state_included=working_snapshot is not None,
        dropped_optional_ids=result.dropped_retrieval_ids,
        rebuilt_for_required=rebuilt,
        over_original_soft_limit=non_pin_tokens > frozen.policy.soft_limit_tokens,
    )
