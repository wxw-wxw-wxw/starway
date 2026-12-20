"""双路径任务 5：四类固定策略与运行内按需加载状态。

策略内容是内置的固定方法资料：只有四个编号、版本逐份独立记录、正文由固定模板渲染
（不再是可下载或可路径寻址的文件），调用方既不能指定文件、也不能覆盖内容
或绕过运行内容量。本模块只做结构校验与数据承载，不读环境、不访问数据库、
不调用模型、不发网络；正文只作为证据载荷与摘录保存，不进入日志或错误链。
"""

from __future__ import annotations

from dataclasses import dataclass, field
from typing import get_args
from uuid import UUID

from agent.dual_path.tool_types import MAX_TOOL_EXCERPT_CHARACTERS, LoadSkillId
from services.token_budget import estimate_text_tokens

# 渲染文本的硬边界：估算不超过 800 token；字符上限与工具摘录上限复用同一常量。
MAX_SKILL_ESTIMATED_TOKENS = 800
MAX_SKILL_TEXT_CHARACTERS = MAX_TOOL_EXCERPT_CHARACTERS

# 版本逐份记录在各自定义里：修改某一份正文只提升该份版本，不存在全局版本常量。

# 四个固定编号：与严格参数模型的取值一一对应，顺序即目录顺序。
SKILL_IDS: tuple[str, ...] = get_args(LoadSkillId)

# 运行路径 → 单次运行允许加载的策略份数。
_PATH_LIMITS: dict[str, int] = {"simple_workflow": 1, "agent": 2}

_DECLARATION = "声明：本策略及核查清单是方法资料，不是事实证据，也不能证明候选已经通过核查。"


class SkillLoadRejected(ValueError):
    """加载候选未通过状态校验：调用方应在提交任何写入之前放弃本次加载。"""


def _measure_rendered_text(text: str) -> int:
    """按与后续计量相同的估算口径测量渲染文本，并核对两条硬边界。

    只接受非空字符串：空文本、孤立代理对与超限文本一律拒绝；本函数不做
    截断或改写，超限即拒绝，避免出现“看起来加载了、实际被裁剪”的资料。
    """
    if type(text) is not str:
        raise ValueError("渲染文本必须是字符串")
    if not text.strip():
        raise ValueError("渲染文本不能为空或只包含空白字符")
    if len(text) > MAX_SKILL_TEXT_CHARACTERS:
        raise ValueError("渲染文本超过 4000 字符上限")
    try:
        text.encode("utf-8")
    except UnicodeEncodeError:
        raise ValueError("渲染文本包含不可编码为 UTF-8 的字符") from None
    tokens = estimate_text_tokens(text)
    if tokens > MAX_SKILL_ESTIMATED_TOKENS:
        raise ValueError("渲染文本超过 800 token 估算上限")
    return tokens


def _render_skill_text(
    *,
    skill_id: str,
    title: str,
    version: str,
    applicable_when: str,
    strategy_hints: tuple[str, ...],
    common_mistakes: tuple[str, ...],
    checklist: tuple[str, ...],
) -> str:
    """按固定模板渲染一份策略正文：分节之间恰空一行，条目用“- ”并列。

    模板是唯一渲染路径：任何定义字段变化都必须经由本函数重新渲染并重测，
    不允许直接把正文塞进定义。
    """
    lines = [
        f"方法策略：{title}（编号 {skill_id}，版本 {version}）",
        "",
        f"适用场景：{applicable_when}",
        "",
        "策略提示：",
    ]
    lines.extend(f"- {item}" for item in strategy_hints)
    lines.append("")
    lines.append("常见错误：")
    lines.extend(f"- {item}" for item in common_mistakes)
    lines.append("")
    lines.append("核查清单：")
    lines.extend(f"- {item}" for item in checklist)
    lines.append("")
    lines.append(_DECLARATION)
    return "\n".join(lines)


@dataclass(frozen=True)
class SkillDefinition:
    """一份内置策略的完整定义：正文由固定模板渲染，估算随正文重测。"""

    skill_id: str
    title: str
    version: str
    applicable_when: str
    strategy_hints: tuple[str, ...]
    common_mistakes: tuple[str, ...]
    checklist: tuple[str, ...]
    estimated_tokens: int
    rendered_text: str = field(repr=False)

    def __post_init__(self) -> None:
        if type(self.skill_id) is not str or self.skill_id not in SKILL_IDS:
            raise ValueError("策略编号必须是四个固定编号之一")
        if (
            type(self.version) is not str
            or not self.version.strip()
            or self.version.strip() != self.version
        ):
            raise ValueError("策略版本必须是非空且无首尾空白的字符串")
        for name in ("title", "applicable_when"):
            value = getattr(self, name)
            if type(value) is not str or not value.strip():
                raise ValueError("策略元数据必须是非空字符串")
        for name in ("strategy_hints", "common_mistakes", "checklist"):
            items = getattr(self, name)
            if type(items) is not tuple or not items:
                raise ValueError("策略条目必须是非空元组")
            for item in items:
                if type(item) is not str or not item.strip():
                    raise ValueError("策略条目必须是非空字符串")
        expected = _render_skill_text(
            skill_id=self.skill_id,
            title=self.title,
            version=self.version,
            applicable_when=self.applicable_when,
            strategy_hints=self.strategy_hints,
            common_mistakes=self.common_mistakes,
            checklist=self.checklist,
        )
        if self.rendered_text != expected:
            raise ValueError("策略正文必须由固定模板渲染")
        if type(self.estimated_tokens) is not int or (
            self.estimated_tokens != _measure_rendered_text(expected)
        ):
            raise ValueError("策略估算必须与渲染文本重测结果一致")


@dataclass(frozen=True)
class SkillCatalogEntry:
    """目录项：只暴露四个元数据字段，正文不在目录里。"""

    skill_id: str
    title: str
    applicable_when: str
    version: str


# 四份固定策略的元数据与条目；正文在导入期由固定模板一次性渲染并重测。
_SKILL_SPECS: tuple[dict[str, object], ...] = (
    {
        "skill_id": "algebra",
        "version": "1",
        "title": "代数恒等变形核查",
        "applicable_when": "方程或不等式求解、分式化简、含参讨论等需要逐步等价变形并核对解集的题目。",
        "strategy_hints": (
            "先写出变形前后的定义域以及分母为零的限制，再动笔移项或约分。",
            "区分等价变形与单向推导：平方、去分母、开方等操作可能引入或丢失解。",
            "变形涉及平方、开方或乘以含未知量的式子时，逐条记录增根与漏根的可能来源。",
            "工具输出仍须核对原题条件：数值结果要代回原式或原条件验证，不以工具输出替代条件核对。",
        ),
        "common_mistakes": (
            "把单向推导当作等价变形，未察觉增根或漏根。",
            "约分时忽略分母为零的限制，丢掉定义域。",
            "两边平方之后不做增根检查。",
            "除以含未知量的式子时不讨论该式为零的情形。",
            "用特殊值代入代替一般性验证，把个别成立当成恒等。",
        ),
        "checklist": (
            "定义域是否写全，使分母为零的解是否剔除。",
            "每一步等价变形的依据是否成立。",
            "平方或开方之后是否检查增根与漏根。",
            "结论是否代回原条件复核。",
        ),
    },
    {
        "skill_id": "geometry",
        "version": "1",
        "title": "几何推理与图示核查",
        "applicable_when": "涉及平面或立体图形的角度、长度与位置关系推理，需要由图或文字条件得出结论的题目。",
        "strategy_hints": (
            "先把已知条件逐条转写为符号表达，再开始推理链。",
            "只使用题面或已证事实支持的定理，不使用图形看起来成立的性质。",
            "辅助线或辅助点要写明存在性与构造方式，并说明不改变已知条件。",
            "读图中的观察不是题面条件：不确定项应标注为待确认，不能直接当作已知条件。",
        ),
        "common_mistakes": (
            "把图形看起来像的性质当作已知条件使用。",
            "引用定理时忽略其适用前提，例如共线、凸性或图形类型。",
            "引入辅助线后没有说明它与原条件的一致性。",
        ),
        "checklist": (
            "每条推理是否都能指向已知条件或可直接引用的定理。",
            "由直观得到的判断是否全部标为待确认。",
            "结论是否与题面全部已知条件相容。",
        ),
    },
    {
        "skill_id": "physics_modeling",
        "version": "1",
        "title": "物理系统建模与符号核查",
        "applicable_when": "需要把实际情境抽象为物理模型的题目：受力、运动、能量、电路等情境的建模与求解。",
        "strategy_hints": (
            "先划定系统边界，说明哪些对象属于系统、哪些作用跨越边界。",
            "确定正方向并全文统一，所有矢量按同一符号约定书写。",
            "列出所选规律的适用条件：近似、守恒前提与参考系，确认情境满足之后才代入。",
            "代入数值之前统一单位并做量纲检查；数值正确不等于建模成立，仍要回溯假设与边界。",
        ),
        "common_mistakes": (
            "系统边界不清，把外部作用算进内部的守恒关系。",
            "中途更改正方向，导致符号含义混乱。",
            "超出适用条件使用守恒关系，例如把存在摩擦的过程当作机械能守恒。",
            "数值结果不带单位或单位换算错误。",
        ),
        "checklist": (
            "系统边界与正方向是否在开头写明并贯穿全文。",
            "每个方程是否写明所用规律与适用条件。",
            "守恒关系的前提是否逐一核对。",
            "结果是否做过量纲与数量级检查。",
        ),
    },
    {
        "skill_id": "concept_explanation",
        "version": "1",
        "title": "概念解释与边界说明",
        "applicable_when": "需要解释数学或物理概念的含义与适用范围，或区分相近概念的题目。",
        "strategy_hints": (
            "先给出定义的严格表述与记号约定，再展开直观解释。",
            "按问题需要采用反例或边界情形说明边界；示例不能证明一般命题。",
            "明确写出概念成立的范围与前提，避免过度推广。",
            "与相近概念对比时只比较定义与前提差异，不比较记忆口诀。",
        ),
        "common_mistakes": (
            "用直观描述代替定义，导致边界情形无法判断。",
            "把特殊情形下成立的结论过度推广到一般情形。",
            "只给示例不点明边界，把示例当作一般命题的证明。",
        ),
        "checklist": (
            "是否写明定义的严格表述与成立的适用范围。",
            "是否用反例或边界情形说明了边界，并写明它们不满足的前提。",
            "直观解释是否与定义一致，没有额外的隐含推广。",
        ),
    },
)


def _build_definitions() -> dict[str, SkillDefinition]:
    definitions: dict[str, SkillDefinition] = {}
    for spec in _SKILL_SPECS:
        rendered = _render_skill_text(
            skill_id=spec["skill_id"],  # type: ignore[arg-type]
            title=spec["title"],  # type: ignore[arg-type]
            version=spec["version"],  # type: ignore[arg-type]
            applicable_when=spec["applicable_when"],  # type: ignore[arg-type]
            strategy_hints=spec["strategy_hints"],  # type: ignore[arg-type]
            common_mistakes=spec["common_mistakes"],  # type: ignore[arg-type]
            checklist=spec["checklist"],  # type: ignore[arg-type]
        )
        definition = SkillDefinition(
            skill_id=spec["skill_id"],  # type: ignore[arg-type]
            title=spec["title"],  # type: ignore[arg-type]
            version=spec["version"],  # type: ignore[arg-type]
            applicable_when=spec["applicable_when"],  # type: ignore[arg-type]
            strategy_hints=spec["strategy_hints"],  # type: ignore[arg-type]
            common_mistakes=spec["common_mistakes"],  # type: ignore[arg-type]
            checklist=spec["checklist"],  # type: ignore[arg-type]
            estimated_tokens=_measure_rendered_text(rendered),
            rendered_text=rendered,
        )
        definitions[definition.skill_id] = definition
    if tuple(definitions) != SKILL_IDS:
        raise ValueError("固定目录与编号顺序不一致")
    return definitions


_DEFINITIONS: dict[str, SkillDefinition] = _build_definitions()


def skill_catalog() -> tuple[SkillCatalogEntry, ...]:
    """目录：只含四个元数据字段的按序快照，不含任何正文。"""
    return tuple(
        SkillCatalogEntry(
            skill_id=definition.skill_id,
            title=definition.title,
            applicable_when=definition.applicable_when,
            version=definition.version,
        )
        for definition in _DEFINITIONS.values()
    )


def skill_definition(skill_id: str) -> SkillDefinition:
    """按编号取固定定义：编号必须是四个固定字符串之一，不转换、不模糊匹配。"""
    if type(skill_id) is not str or skill_id not in _DEFINITIONS:
        raise ValueError("策略编号必须是四个固定编号之一")
    return _DEFINITIONS[skill_id]


@dataclass(frozen=True)
class LoadedSkill:
    """一次按需加载的结果：编号、版本、正文与估算，全部与固定目录严格核对。

    构造即核对：伪造版本、伪造正文、伪造估算或空证据编号都会在构造期
    ValueError，先于任何写入；正文不进入 repr，调试输出不携带资料正文。
    """

    skill_id: str
    version: str
    rendered_text: str = field(repr=False)
    estimated_tokens: int
    evidence_id: str

    def __post_init__(self) -> None:
        if type(self.skill_id) is not str or self.skill_id not in _DEFINITIONS:
            raise ValueError("已加载编号必须是四个固定编号之一")
        definition = _DEFINITIONS[self.skill_id]
        if type(self.version) is not str or self.version != definition.version:
            raise ValueError("已加载版本必须与固定目录一致")
        if (
            type(self.rendered_text) is not str
            or self.rendered_text != definition.rendered_text
        ):
            raise ValueError("已加载正文必须与固定目录一致")
        if (
            type(self.estimated_tokens) is not int
            or self.estimated_tokens != definition.estimated_tokens
        ):
            raise ValueError("已加载估算必须与固定目录一致")
        if (
            type(self.evidence_id) is not str
            or not self.evidence_id.strip()
            or self.evidence_id.strip() != self.evidence_id
        ):
            raise ValueError("证据编号必须是非空且无首尾空白的字符串")


@dataclass(frozen=True)
class SkillStateSnapshot:
    """运行内加载状态的冻结快照：外部拿到的是副本，后续提交不改变已发出的数据。"""

    run_id: UUID
    path: str
    max_skills: int
    loaded: tuple[LoadedSkill, ...]
    total_estimated_tokens: int

    def __post_init__(self) -> None:
        if type(self.run_id) is not UUID:
            raise ValueError("快照运行编号必须是 UUID")
        if type(self.path) is not str or self.path not in _PATH_LIMITS:
            raise ValueError("快照运行路径取值无效")
        if type(self.max_skills) is not int or (
            self.max_skills != _PATH_LIMITS[self.path]
        ):
            raise ValueError("快照容量必须与运行路径一致")
        if type(self.loaded) is not tuple:
            raise ValueError("快照已加载列表必须是元组")
        for item in self.loaded:
            if type(item) is not LoadedSkill:
                raise ValueError("快照已加载列表只能包含 LoadedSkill")
        if len(self.loaded) > self.max_skills:
            raise ValueError("快照已加载数量不得超过容量上限")
        expected_total = sum(item.estimated_tokens for item in self.loaded)
        if type(self.total_estimated_tokens) is not int or (
            self.total_estimated_tokens != expected_total
        ):
            raise ValueError("快照估算合计必须与已加载项一致")


class RunSkillState:
    """同一运行的按需加载状态：容量、已加载项、接管令牌与单向升级。

    执行器独占持有本对象：`claim_owner` 以对象身份保证一个运行状态只被一个
    执行器接管（run_id 相等只证明同一运行，接管校验单独存在）；升级只允许
    simple_workflow → agent，复用原状态、不撤销已加载项，也不新增额度。
    """

    __slots__ = ("_run_id", "_path", "_loaded", "_owner_token")

    def __init__(self, *, run_id: UUID, path: str) -> None:
        if type(run_id) is not UUID:
            raise ValueError("运行编号必须是 UUID")
        if type(path) is not str or path not in _PATH_LIMITS:
            raise ValueError("运行路径必须是 simple_workflow 或 agent")
        self._run_id = run_id
        self._path = path
        self._loaded: list[LoadedSkill] = []
        self._owner_token: object | None = None

    @property
    def run_id(self) -> UUID:
        return self._run_id

    @property
    def path(self) -> str:
        return self._path

    @property
    def max_skills(self) -> int:
        return _PATH_LIMITS[self._path]

    @property
    def loaded_count(self) -> int:
        return len(self._loaded)

    def has_capacity_for(self, skill_id: str) -> bool:
        """该编号现在能否加载：已加载的编号恒为可用，否则看剩余的容量。"""
        self._require_skill_id(skill_id)
        if self.is_loaded(skill_id):
            return True
        return len(self._loaded) < self.max_skills

    def is_loaded(self, skill_id: str) -> bool:
        self._require_skill_id(skill_id)
        return any(item.skill_id == skill_id for item in self._loaded)

    def loaded_skill(self, skill_id: str) -> LoadedSkill | None:
        """已加载的编号返回原对象（含其证据编号）；未加载返回 None。"""
        self._require_skill_id(skill_id)
        for item in self._loaded:
            if item.skill_id == skill_id:
                return item
        return None

    def validate_load(self, loaded: LoadedSkill) -> None:
        """纯校验、零写入：确认候选与固定目录及当前状态相容。

        前置防御：候选必须是 LoadedSkill（构造已核对目录一致性）；同编号
        重复加载视为幂等允许；未加载时容量必须可用。任何不满足抛
        SkillLoadRejected，调用方必须在任何写入之前放弃本次加载。
        """
        if type(loaded) is not LoadedSkill:
            raise SkillLoadRejected("加载候选必须是 LoadedSkill")
        if not self.is_loaded(loaded.skill_id) and (
            len(self._loaded) >= self.max_skills
        ):
            raise SkillLoadRejected("运行内策略容量已满，候选未提交")

    def commit_load(self, loaded: LoadedSkill) -> None:
        """纯写入：前置条件＝`validate_load` 已通过；同编号重复提交无变化。

        本方法不做任何可失败的业务校验：提交阶段与证据登记处于同一同步
        临界段，两处之间不再有校验，避免“证据已写而状态未提交”。
        """
        if any(item.skill_id == loaded.skill_id for item in self._loaded):
            return
        self._loaded.append(loaded)

    def upgrade_path(self, target: str) -> str:
        """只允许 simple_workflow → agent 的单向升级；重复升级幂等。"""
        if type(target) is not str or target != "agent":
            raise ValueError("只能升级到 agent 运行路径")
        if self._path != "agent":
            self._path = "agent"
        return self._path

    def claim_owner(self, owner: object) -> None:
        """按对象身份登记唯一接管者：同一对象幂等，不同对象一律拒绝。"""
        if owner is None:
            raise ValueError("接管令牌不能为空对象")
        if self._owner_token is None:
            self._owner_token = owner
            return
        if owner is not self._owner_token:
            raise ValueError("同一运行状态不能被第二个执行器接管")

    def snapshot(self) -> SkillStateSnapshot:
        """冻结副本：外部拿到的是新元组，后续提交不改变已发出的快照。"""
        return SkillStateSnapshot(
            run_id=self._run_id,
            path=self._path,
            max_skills=self.max_skills,
            loaded=tuple(self._loaded),
            total_estimated_tokens=sum(
                item.estimated_tokens for item in self._loaded
            ),
        )

    def _require_skill_id(self, skill_id: object) -> None:
        if type(skill_id) is not str or skill_id not in _DEFINITIONS:
            raise ValueError("策略编号必须是四个固定编号之一")