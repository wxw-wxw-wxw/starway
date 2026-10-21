"""双路径任务 5：四类固定策略与运行内加载状态的严格边界。

只用内置策略与内存对象；不访问数据库、环境、模型或网络。
"""

from dataclasses import FrozenInstanceError
from uuid import uuid4

import pytest

from agent.dual_path import skills as skills_module
from agent.dual_path.skills import (
    MAX_SKILL_ESTIMATED_TOKENS,
    MAX_SKILL_TEXT_CHARACTERS,
    SKILL_IDS,
    LoadedSkill,
    RunSkillState,
    SkillDefinition,
    SkillLoadRejected,
    SkillStateSnapshot,
    _measure_rendered_text,
    _render_skill_text,
    skill_catalog,
    skill_definition,
)
from agent.dual_path.tool_types import MAX_TOOL_EXCERPT_CHARACTERS

_EXPECTED_IDS = ("algebra", "geometry", "physics_modeling", "concept_explanation")

# 每份必须覆盖的第一闸门冻结风险提醒：按整句／短语核对，不以单个关键词冒充覆盖。
_REQUIRED_PHRASES: dict[str, tuple[str, ...]] = {
    "algebra": (
        "区分等价变形与单向推导",
        "工具输出仍须核对原题条件",
        "增根",
        "漏根",
        "分母为零",
        "特殊值",
        "定义域",
    ),
    "geometry": (
        "读图",
        "不能直接当作已知条件",
        "待确认",
        "看起来",
    ),
    "physics_modeling": (
        "近似、守恒前提",
        "数值正确不等于建模成立",
        "系统边界",
        "正方向",
        "单位",
    ),
    "concept_explanation": (
        "示例不能证明一般命题",
        "反例或边界情形",
        "过度推广",
    ),
}

# 第一闸门已否决的强制表达：正文里不得残留。
_FORBIDDEN_PHRASES: dict[str, tuple[str, ...]] = {
    "algebra": ("每一步只做一种等价变形",),
    "geometry": (),
    "physics_modeling": (),
    "concept_explanation": ("正反例各一", "至少一个反例", "至少给出一个反例"),
}


def _loaded(skill_id: str = "algebra", **overrides: object) -> LoadedSkill:
    definition = skill_definition(skill_id)  # type: ignore[arg-type]
    values: dict[str, object] = {
        "skill_id": definition.skill_id,
        "version": definition.version,
        "rendered_text": definition.rendered_text,
        "estimated_tokens": definition.estimated_tokens,
        "evidence_id": "ev-test-000001",
    }
    values.update(overrides)
    return LoadedSkill(**values)  # type: ignore[arg-type]


def _state(*, path: str = "simple_workflow") -> RunSkillState:
    return RunSkillState(run_id=uuid4(), path=path)  # type: ignore[arg-type]


# ---------------------------------------------------------------------------
# 目录与内容
# ---------------------------------------------------------------------------


def test_catalog_has_exactly_four_metadata_entries_without_bodies() -> None:
    catalog = skill_catalog()
    assert SKILL_IDS == _EXPECTED_IDS
    assert tuple(entry.skill_id for entry in catalog) == _EXPECTED_IDS
    # 字符上限复用工具摘录常量：同源，不另写独立常量。
    assert MAX_SKILL_TEXT_CHARACTERS == MAX_TOOL_EXCERPT_CHARACTERS == 4000
    assert MAX_SKILL_ESTIMATED_TOKENS == 800
    for entry in catalog:
        definition = skill_definition(entry.skill_id)  # type: ignore[arg-type]
        assert entry.version == definition.version == "1"
        assert entry.title == definition.title
        assert entry.applicable_when == definition.applicable_when
        # 目录项只有四个元数据字段，不含正文。
        assert set(vars(entry)) == {"skill_id", "title", "applicable_when", "version"}


def test_catalog_entries_and_definitions_are_immutable() -> None:
    catalog = skill_catalog()
    assert isinstance(catalog, tuple)
    assert catalog == skill_catalog()
    with pytest.raises(FrozenInstanceError):
        catalog[0].title = "改写"  # type: ignore[misc]
    definition = skill_definition("geometry")
    with pytest.raises(FrozenInstanceError):
        definition.version = "2"  # type: ignore[misc]
    with pytest.raises(AttributeError):
        definition.strategy_hints.append("追加")  # 元组容器不可变
    # 正文不进入 repr：调试与日志不携带正文。
    assert definition.rendered_text not in repr(definition)


@pytest.mark.parametrize("skill_id", _EXPECTED_IDS)
def test_each_definition_has_fixed_sections_version_and_risk_points(
    skill_id: str,
) -> None:
    definition = skill_definition(skill_id)  # type: ignore[arg-type]
    text = definition.rendered_text
    assert definition.skill_id == skill_id
    assert definition.version == "1"
    for label in (
        "方法策略：",
        "适用场景：",
        "策略提示：",
        "常见错误：",
        "核查清单：",
        "声明：",
    ):
        assert label in text
    # 分节之间恰空一行；条目是并列“- ”而非编号步骤。
    assert "\n\n策略提示：" in text
    assert "\n\n常见错误：" in text
    assert "\n\n核查清单：" in text
    assert "\n\n声明：" in text
    assert f"（编号 {skill_id}，版本 {definition.version}）" in text
    assert 3 <= len(definition.strategy_hints) <= 4
    assert len(definition.common_mistakes) >= 3
    assert len(definition.checklist) >= 3
    assert text.count("- ") == (
        len(definition.strategy_hints)
        + len(definition.common_mistakes)
        + len(definition.checklist)
    )
    for phrase in _REQUIRED_PHRASES[skill_id]:
        assert phrase in text, f"{skill_id} 缺少第一闸门冻结风险提醒：{phrase}"
    for phrase in _FORBIDDEN_PHRASES[skill_id]:
        assert phrase not in text, f"{skill_id} 不应出现被否决的强制表达：{phrase}"
    # 方法资料不是固定解题步骤，也不含具体题答案或扩权指令。
    assert "答案" not in text
    assert "步骤" not in text
    assert "权限" not in text
    assert "声明：本策略及核查清单是方法资料，不是事实证据，也不能证明候选已经通过核查。" in text


def test_rendered_texts_stay_within_estimate_and_character_limits() -> None:
    for skill_id in SKILL_IDS:
        definition = skill_definition(skill_id)  # type: ignore[arg-type]
        assert definition.rendered_text.strip() != ""
        assert len(definition.rendered_text) <= MAX_SKILL_TEXT_CHARACTERS
        assert definition.estimated_tokens == _measure_rendered_text(
            definition.rendered_text
        )
        assert 0 < definition.estimated_tokens <= MAX_SKILL_ESTIMATED_TOKENS
        # 重渲染一致性：正文完全由固定模板与定义字段生成。
        assert definition.rendered_text == _render_skill_text(
            skill_id=definition.skill_id,
            title=definition.title,
            version=definition.version,
            applicable_when=definition.applicable_when,
            strategy_hints=definition.strategy_hints,
            common_mistakes=definition.common_mistakes,
            checklist=definition.checklist,
        )


def test_skill_lookup_is_exactly_strict() -> None:
    with pytest.raises(ValueError):
        skill_definition("algebra ")  # type: ignore[arg-type]
    with pytest.raises(ValueError):
        skill_definition(" algebra")  # type: ignore[arg-type]
    with pytest.raises(ValueError):
        skill_definition("Algebra")  # type: ignore[arg-type]
    with pytest.raises(ValueError):
        skill_definition("algebra.md")  # type: ignore[arg-type]
    with pytest.raises(ValueError):
        skill_definition("../algebra")  # type: ignore[arg-type]
    with pytest.raises(ValueError):
        skill_definition("https://example.invalid/algebra")  # type: ignore[arg-type]
    with pytest.raises(ValueError):
        skill_definition("unknown")  # type: ignore[arg-type]
    with pytest.raises(ValueError):
        skill_definition(1)  # type: ignore[arg-type]
    with pytest.raises(ValueError):
        skill_definition(None)  # type: ignore[arg-type]


# ---------------------------------------------------------------------------
# 逐份独立版本：版本随各自定义记录，单份变化不牵动其他三份
# ---------------------------------------------------------------------------


def _definition_with_version(skill_id: str, version: object) -> SkillDefinition:
    """私有夹具：按指定版本重渲染一份定义，不触碰模块目录。"""
    base = skill_definition(skill_id)
    text = _render_skill_text(
        skill_id=base.skill_id,
        title=base.title,
        version=version,  # type: ignore[arg-type]
        applicable_when=base.applicable_when,
        strategy_hints=base.strategy_hints,
        common_mistakes=base.common_mistakes,
        checklist=base.checklist,
    )
    return SkillDefinition(
        skill_id=base.skill_id,
        title=base.title,
        version=version,  # type: ignore[arg-type]
        applicable_when=base.applicable_when,
        strategy_hints=base.strategy_hints,
        common_mistakes=base.common_mistakes,
        checklist=base.checklist,
        estimated_tokens=_measure_rendered_text(text),
        rendered_text=text,
    )


def test_versions_are_recorded_per_skill_and_change_in_isolation() -> None:
    # 不再存在全局版本常量：版本逐份记录，改一份不必牵动其他三份。
    assert not hasattr(skills_module, "SKILL_VERSION")
    others = ("geometry", "physics_modeling", "concept_explanation")
    before = {skill_id: skill_definition(skill_id) for skill_id in others}
    upgraded = _definition_with_version("algebra", "2")
    assert upgraded.version == "2"
    assert "（编号 algebra，版本 2）" in upgraded.rendered_text
    assert upgraded.rendered_text != skill_definition("algebra").rendered_text
    assert upgraded.estimated_tokens == _measure_rendered_text(upgraded.rendered_text)
    # 其余三份完全未被牵动：对象同一、版本仍为 1、正文不变。
    for skill_id in others:
        current = skill_definition(skill_id)  # type: ignore[arg-type]
        assert current is before[skill_id]
        assert current.version == "1"
        assert current.rendered_text == before[skill_id].rendered_text
    # 私有夹具不改变模块目录：四份目录版本仍全为 1，逐份读取各自定义。
    assert tuple(entry.version for entry in skill_catalog()) == ("1", "1", "1", "1")


def test_loaded_version_must_match_that_skills_catalog_version() -> None:
    # 伪造“升级后”的版本与该编号目录版本不一致：构造期即拒绝。
    with pytest.raises(ValueError):
        _loaded("algebra", version="2")
    with pytest.raises(ValueError):
        _loaded("geometry", version="1.0")
    # 目录版本本身可通过，且版本逐份取自对应目录项。
    for skill_id in SKILL_IDS:
        definition = skill_definition(skill_id)  # type: ignore[arg-type]
        loaded = _loaded(skill_id, version=definition.version)
        assert loaded.version == definition.version == "1"


def test_definition_version_field_is_strict() -> None:
    for bad in (2, None, "", " ", " 2", "2 "):
        with pytest.raises(ValueError):
            _definition_with_version("algebra", bad)
    for good in ("1", "2", "10"):
        assert _definition_with_version("algebra", good).version == good


# ---------------------------------------------------------------------------
# 容量边界（测试私有输入直接验证容量函数）
# ---------------------------------------------------------------------------


def test_measure_accepts_boundary_texts() -> None:
    assert _measure_rendered_text("策" * 800) == 800  # 中文恰 800 估算
    assert _measure_rendered_text("a" * 3200) == 800  # ASCII 恰 800 估算
    assert _measure_rendered_text("a" + " " * 3999) == 1  # 恰 4000 字符


def test_measure_rejects_token_and_character_boundaries() -> None:
    with pytest.raises(ValueError):
        _measure_rendered_text("策" * 801)  # 估算 801 超限（字符数远不足 4000）
    with pytest.raises(ValueError):
        _measure_rendered_text("a" * 3204)  # ASCII 估算 801 超限
    with pytest.raises(ValueError):
        _measure_rendered_text("a" + " " * 4000)  # 4001 字符超限（估算仅 1）


def test_measure_rejects_blank_and_unencodable_text() -> None:
    for bad in ("", " ", "\n\t "):
        with pytest.raises(ValueError):
            _measure_rendered_text(bad)
    with pytest.raises(ValueError):
        _measure_rendered_text("\ud800")  # 孤立代理对不可编码为 UTF-8
    with pytest.raises(ValueError):
        _measure_rendered_text(123)  # type: ignore[arg-type]


# ---------------------------------------------------------------------------
# LoadedSkill 运行期严格校验
# ---------------------------------------------------------------------------


def test_loaded_skill_accepts_catalog_consistent_result() -> None:
    definition = skill_definition("algebra")
    loaded = _loaded("algebra", evidence_id="ev-a-000001")
    assert loaded.skill_id == definition.skill_id
    assert loaded.version == definition.version
    assert loaded.rendered_text == definition.rendered_text
    assert loaded.estimated_tokens == definition.estimated_tokens
    assert loaded.evidence_id == "ev-a-000001"
    assert loaded.rendered_text not in repr(loaded)


def test_loaded_skill_rejects_forged_fields() -> None:
    definition = skill_definition("algebra")
    cases: list[dict[str, object]] = [
        {"skill_id": "Algebra"},
        {"skill_id": "math/algebra"},
        {"skill_id": "algebra.md"},
        {"skill_id": "../algebra"},
        {"skill_id": "https://example.invalid/algebra"},
        {"skill_id": "unknown"},
        {"skill_id": 7},
        {"skill_id": None},
        {"version": "2"},
        {"version": 2},
        {"version": " "},
        {"rendered_text": definition.rendered_text + "\n伪造一行"},
        {"rendered_text": ""},
        {"rendered_text": 7},
        {"estimated_tokens": definition.estimated_tokens + 1},
        {"estimated_tokens": definition.estimated_tokens - 1},
        {"estimated_tokens": True},  # bool 是 int 子类：必须拒绝
        {"estimated_tokens": float(definition.estimated_tokens)},
        {"evidence_id": ""},
        {"evidence_id": "   "},
        {"evidence_id": 7},
        {"evidence_id": None},
    ]
    for overrides in cases:
        with pytest.raises(ValueError):
            _loaded(**overrides)  # 未指定编号的用例自动使用默认编号


# ---------------------------------------------------------------------------
# 运行内状态：容量、两阶段校验／提交、升级与接管
# ---------------------------------------------------------------------------


def test_state_construction_is_strict_and_limits_follow_path() -> None:
    simple = _state()
    assert simple.max_skills == 1
    assert simple.loaded_count == 0
    assert simple.snapshot().path == "simple_workflow"
    agent = _state(path="agent")
    assert agent.max_skills == 2
    bad_cases: list[dict[str, object]] = [
        {"run_id": "not-a-uuid", "path": "simple_workflow"},
        {"run_id": 7, "path": "simple_workflow"},
        {"run_id": uuid4(), "path": "thinking"},
        {"run_id": uuid4(), "path": 1},
        {"run_id": uuid4(), "path": None},
    ]
    for case in bad_cases:
        with pytest.raises(ValueError):
            RunSkillState(**case)  # type: ignore[arg-type]


def test_validate_and_commit_load_flow() -> None:
    state = _state()
    loaded = _loaded()
    assert state.has_capacity_for("algebra") is True
    state.validate_load(loaded)
    assert state.loaded_count == 0  # 纯校验：零写入
    state.commit_load(loaded)
    assert state.loaded_count == 1
    assert state.is_loaded("algebra") is True
    assert state.loaded_skill("algebra") is loaded
    assert state.loaded_skill("geometry") is None
    assert state.has_capacity_for("algebra") is True  # 已加载→可用
    assert state.has_capacity_for("geometry") is False  # 容量已满
    state.validate_load(loaded)  # 同编号同版本：幂等允许
    state.commit_load(loaded)  # 重复提交：无变化
    assert state.loaded_count == 1
    assert issubclass(SkillLoadRejected, ValueError)
    with pytest.raises(SkillLoadRejected):
        state.validate_load("algebra")  # type: ignore[arg-type]
    with pytest.raises(ValueError):
        state.is_loaded(7)  # type: ignore[arg-type]
    with pytest.raises(ValueError):
        state.loaded_skill(None)  # type: ignore[arg-type]


def test_validate_load_rejects_over_capacity_without_state_change() -> None:
    state = _state()
    state.validate_load(_loaded("algebra"))
    state.commit_load(_loaded("algebra"))
    before = state.snapshot()
    with pytest.raises(SkillLoadRejected):
        state.validate_load(_loaded("geometry"))
    assert state.snapshot() == before
    assert state.loaded_count == 1
    assert state.is_loaded("geometry") is False


def test_upgrade_matrix_changes_only_allowed_direction() -> None:
    simple = _state()
    before = simple.snapshot()
    assert simple.upgrade_path("agent") == "agent"
    after = simple.snapshot()
    assert after.path == "agent"
    assert after.max_skills == 2
    assert after.loaded == before.loaded
    assert simple.upgrade_path("agent") == "agent"  # 重复升级幂等
    assert simple.snapshot() == after
    for target in ("simple_workflow", "unknown", 1, None, True):
        frozen = simple.snapshot()
        with pytest.raises(ValueError):
            simple.upgrade_path(target)  # type: ignore[arg-type]
        assert simple.snapshot() == frozen
    agent = _state(path="agent")
    for target in ("simple_workflow", "simple", "", 7):
        frozen = agent.snapshot()
        with pytest.raises(ValueError):
            agent.upgrade_path(target)  # type: ignore[arg-type]
        assert agent.snapshot() == frozen


def test_upgrade_preserves_loaded_entries_and_old_capacity_returns() -> None:
    state = _state()
    original = _loaded("algebra", evidence_id="ev-a-000001")
    state.validate_load(original)
    state.commit_load(original)
    with pytest.raises(SkillLoadRejected):
        state.validate_load(_loaded("geometry"))  # 简化路径已满
    assert state.upgrade_path("agent") == "agent"
    assert state.loaded_count == 1
    assert state.loaded_skill("algebra") is original  # 原对象与证据不变
    second = _loaded("geometry", evidence_id="ev-a-000002")
    state.validate_load(second)
    state.commit_load(second)
    assert state.loaded_count == 2
    assert state.has_capacity_for("physics_modeling") is False


def test_claim_owner_is_identity_based() -> None:
    state = _state()
    first = object()
    state.claim_owner(first)
    state.claim_owner(first)  # 同一对象：幂等
    with pytest.raises(ValueError):
        state.claim_owner(object())  # 不同对象：拒绝接管
    with pytest.raises(ValueError):
        state.claim_owner(None)
    state.upgrade_path("agent")
    with pytest.raises(ValueError):
        state.claim_owner(object())  # 升级不释放接管令牌
    other = _state()
    other.claim_owner(object())  # 不同状态互不影响


def test_snapshot_is_frozen_copy_and_totals_add_up() -> None:
    state = _state(path="agent")
    first = _loaded("algebra")
    second = _loaded("geometry", evidence_id="ev-test-000002")
    state.validate_load(first)
    state.commit_load(first)
    state.validate_load(second)
    state.commit_load(second)
    snapshot = state.snapshot()
    assert isinstance(snapshot.loaded, tuple)
    assert snapshot.loaded == (first, second)
    assert snapshot.run_id == state.run_id
    assert snapshot.max_skills == 2
    expected_total = (
        skill_definition("algebra").estimated_tokens
        + skill_definition("geometry").estimated_tokens
    )
    assert snapshot.total_estimated_tokens == expected_total
    assert snapshot == state.snapshot()
    with pytest.raises(FrozenInstanceError):
        snapshot.loaded = ()  # type: ignore[misc]
    with pytest.raises(ValueError):
        SkillStateSnapshot(
            run_id=state.run_id,
            path="agent",
            max_skills=True,  # type: ignore[arg-type]
            loaded=(first,),
            total_estimated_tokens=first.estimated_tokens,
        )
    with pytest.raises(ValueError):
        SkillStateSnapshot(
            run_id=state.run_id,
            path="agent",
            max_skills=2,
            loaded=(first,),
            total_estimated_tokens=first.estimated_tokens + 1,
        )


def test_states_are_isolated_per_run() -> None:
    first = _state()
    second = _state()
    first.validate_load(_loaded())
    first.commit_load(_loaded())
    assert first.loaded_count == 1
    assert second.loaded_count == 0
    assert second.has_capacity_for("algebra") is True
    assert second.loaded_skill("algebra") is None
    assert first.run_id != second.run_id