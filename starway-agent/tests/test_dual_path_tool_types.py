"""双路径任务 3：工具契约的严格参数、可信上下文冻结与证据类型。

只用合成数据与内存对象；不访问数据库、环境或模型。
"""

from dataclasses import FrozenInstanceError
from uuid import UUID, uuid4

import pytest
from pydantic import ValidationError

from agent.dual_path.tool_types import (
    MAX_CALCULATION_BATCH_ITEMS,
    MAX_OBSERVE_IMAGE_IDS,
    MAX_OBSERVE_IMAGE_TARGET_CHARACTERS,
    MAX_STORED_EVIDENCE_JSON_BYTES,
    MAX_TOOL_EXCERPT_CHARACTERS,
    MAX_TOOL_QUERY_CHARACTERS,
    MAX_TOOL_RESULT_JSON_BYTES,
    SKILL_SOURCE_TYPE,
    TOOL_ALLOWLIST,
    TOOL_ERROR_CODES,
    CalculateArguments,
    CourseSearchArguments,
    CourseSearchItem,
    CourseSearchRequest,
    CourseSearchResponse,
    LoadSkillArguments,
    MemoryDetailArguments,
    MemorySearchArguments,
    ObserveImageArguments,
    ToolEvidence,
    ToolObservation,
    ToolReadError,
    ToolSource,
    TrustedImageDirectory,
    TrustedImageReference,
    TrustedToolContext,
)
from agent.dual_path.types import ToolCallIntent
from contracts.memory import MemoryExcludedRange


def _context(**overrides: object) -> TrustedToolContext:
    values: dict[str, object] = {
        "user_id": uuid4(),
        "conversation_id": uuid4(),
        "run_id": uuid4(),
        "request_id": "req-0001",
        "personalization_enabled": True,
        "memory_search_mode": "auto",
        "subject": "math",
        "education_stage": "junior",
        "excluded_source_ids": (),
        "excluded_ranges": (),
        "authorized_course_ids": frozenset(),
    }
    values.update(overrides)
    return TrustedToolContext(**values)  # type: ignore[arg-type]


def _task(**overrides: object) -> dict[str, object]:
    values: dict[str, object] = {"operation": "simplify", "expression": "x**2+2*x+1"}
    values.update(overrides)
    return values


def test_constants_and_allowlist_are_frozen() -> None:
    assert TOOL_ALLOWLIST == (
        "calculate",
        "memory_search",
        "memory_detail",
        "course_search",
        "observe_image",
        "load_skill",
    )
    assert MAX_TOOL_EXCERPT_CHARACTERS == 4000
    assert MAX_TOOL_RESULT_JSON_BYTES == 8 * 1024 * 1024
    assert MAX_STORED_EVIDENCE_JSON_BYTES == 16 * 1024 * 1024
    assert MAX_TOOL_QUERY_CHARACTERS == 2000
    assert MAX_CALCULATION_BATCH_ITEMS == 16
    assert TOOL_ERROR_CODES == (
        "tool_not_allowed",
        "tool_arguments_invalid",
        "tool_calculation_scope_repeated",
        "tool_access_denied",
        "tool_dependency_unavailable",
        "tool_execution_failed",
        "tool_temporary_failure",
        "tool_result_invalid",
        "tool_result_too_large",
        "tool_evidence_not_found",
    )


# ---------------------------------------------------------------------------
# 数学参数
# ---------------------------------------------------------------------------


def test_calculate_arguments_accept_valid_batch() -> None:
    parsed = CalculateArguments.model_validate({"tasks": [_task()]})
    assert parsed.tasks[0].expression == "x**2+2*x+1"
    assert parsed.tasks[0].claimed_expression is None


def test_calculate_arguments_reject_unknown_and_missing() -> None:
    with pytest.raises(ValidationError):
        CalculateArguments.model_validate({"tasks": []})
    with pytest.raises(ValidationError):
        CalculateArguments.model_validate({"tasks": [_task(extra_field=1)]})
    with pytest.raises(ValidationError):
        CalculateArguments.model_validate(
            {"tasks": [_task() for _ in range(MAX_CALCULATION_BATCH_ITEMS + 1)]}
        )


def test_calculate_arguments_are_strict() -> None:
    with pytest.raises(ValidationError):
        CalculateArguments.model_validate({"tasks": [_task(expression=True)]})
    with pytest.raises(ValidationError):
        CalculateArguments.model_validate({"tasks": [_task(variable=7)]})


def test_calculate_task_conditions_are_preserved() -> None:
    with pytest.raises(ValidationError):
        CalculateArguments.model_validate(
            {"tasks": [_task(operation="differentiate")]}
        )
    with pytest.raises(ValidationError):
        CalculateArguments.model_validate(
            {"tasks": [_task(operation="definite_integral", variable="x")]}
        )
    parsed = CalculateArguments.model_validate(
        {
            "tasks": [
                _task(
                    operation="definite_integral",
                    variable="x",
                    lower_bound="0",
                    upper_bound="1",
                )
            ]
        }
    )
    assert parsed.tasks[0].lower_bound == "0"
    assert parsed.tasks[0].upper_bound == "1"


def test_calculate_claimed_expression_must_be_non_blank_text() -> None:
    parsed = CalculateArguments.model_validate(
        {"tasks": [_task(claimed_expression="x+1")]}
    )
    assert parsed.tasks[0].claimed_expression == "x+1"
    with pytest.raises(ValidationError):
        CalculateArguments.model_validate({"tasks": [_task(claimed_expression="   ")]})
    with pytest.raises(ValidationError):
        CalculateArguments.model_validate(
            {"tasks": [_task(claimed_expression="x" * 1001)]}
        )


# ---------------------------------------------------------------------------
# 检索参数
# ---------------------------------------------------------------------------


def test_memory_search_arguments_strict_bounds() -> None:
    parsed = MemorySearchArguments.model_validate({"query": "求导方法"})
    assert parsed.limit == 3
    for bad_limit in (True, "3", 0, 6, 1.0):
        with pytest.raises(ValidationError):
            MemorySearchArguments.model_validate({"query": "求导", "limit": bad_limit})
    with pytest.raises(ValidationError):
        MemorySearchArguments.model_validate({"query": ""})
    with pytest.raises(ValidationError):
        MemorySearchArguments.model_validate({"query": " " * 3})
    with pytest.raises(ValidationError):
        MemorySearchArguments.model_validate(
            {"query": "x" * (MAX_TOOL_QUERY_CHARACTERS + 1)}
        )
    parsed_max = MemorySearchArguments.model_validate(
        {"query": "x" * MAX_TOOL_QUERY_CHARACTERS}
    )
    assert len(parsed_max.query) == MAX_TOOL_QUERY_CHARACTERS
    with pytest.raises(ValidationError):
        MemorySearchArguments.model_validate({"query": "求导", "user_id": str(uuid4())})


def test_memory_detail_arguments_convert_canonical_uuid_string() -> None:
    memory_id = uuid4()
    parsed = MemoryDetailArguments.model_validate({"memory_id": str(memory_id)})
    assert parsed.memory_id == memory_id
    with pytest.raises(ValidationError):
        MemoryDetailArguments.model_validate({"memory_id": "not-a-uuid"})
    with pytest.raises(ValidationError):
        MemoryDetailArguments.model_validate({"memory_id": 123})
    with pytest.raises(ValidationError):
        MemoryDetailArguments.model_validate({"memory_id": str(memory_id), "extra": 1})


def test_course_search_arguments_optional_course_id() -> None:
    parsed = CourseSearchArguments.model_validate({"query": "函数"})
    assert parsed.limit == 3
    assert parsed.course_id is None
    course_id = uuid4()
    parsed_with_course = CourseSearchArguments.model_validate(
        {"query": "函数", "limit": 5, "course_id": str(course_id)}
    )
    assert parsed_with_course.course_id == course_id
    with pytest.raises(ValidationError):
        CourseSearchArguments.model_validate({"query": "函数", "course_id": "bad"})


def test_deep_forbidden_keys_are_rejected_by_intent() -> None:
    with pytest.raises(ValidationError):
        ToolCallIntent(
            tool_name="calculate",
            arguments={
                "tasks": [
                    {"operation": "simplify", "expression": "x", "user_id": "u-1"}
                ]
            },
        )
    with pytest.raises(ValidationError):
        ToolCallIntent(
            tool_name="memory_search",
            arguments={"query": "q", "download_url": "https://example.invalid"},
        )


def test_argument_errors_do_not_echo_input() -> None:
    marker = "SENSITIVE-MARKER-3F"
    with pytest.raises(ValidationError) as error:
        MemorySearchArguments.model_validate({"query": "q", "bad_field": marker})
    assert marker not in str(error.value)


# ---------------------------------------------------------------------------
# 可信上下文
# ---------------------------------------------------------------------------


def test_trusted_context_accepts_strict_snapshot() -> None:
    user_id = uuid4()
    context = _context(user_id=user_id, memory_search_mode="force")
    assert context.user_id is user_id
    assert context.memory_search_mode == "force"


@pytest.mark.parametrize(
    "overrides",
    [
        {"user_id": "not-a-uuid"},
        {"conversation_id": 7},
        {"run_id": uuid4(), "request_id": "  "},
        {"request_id": " lead-trailing "},
        {"personalization_enabled": 1},
        {"memory_search_mode": "sometimes"},
        {"subject": " "},
        {"excluded_source_ids": []},
        {"excluded_source_ids": ("not-a-uuid",)},
        {"excluded_source_ids": tuple(uuid4() for _ in range(101))},
        {"excluded_ranges": [{"scope_type": "main"}]},
    ],
)
def test_trusted_context_rejects_invalid_shapes(overrides: dict[str, object]) -> None:
    with pytest.raises(ValueError):
        _context(**overrides)


def test_trusted_context_ranges_must_be_excluded_range_models() -> None:
    range_model = MemoryExcludedRange(
        scope_type="main", scope_id=uuid4(), start_position=1, end_position=2
    )
    context = _context(excluded_ranges=(range_model,))
    assert context.excluded_ranges == (range_model,)
    with pytest.raises(ValueError):
        _context(excluded_ranges=({"scope_type": "main"},))


def test_trusted_context_duplicate_exclusions_rejected() -> None:
    duplicate = uuid4()
    with pytest.raises(ValueError):
        _context(excluded_source_ids=(duplicate, duplicate))


def test_trusted_context_is_frozen_and_scope_is_frozenset() -> None:
    course_id = uuid4()
    context = _context(authorized_course_ids=frozenset({course_id}))
    assert context.authorized_course_ids == frozenset({course_id})
    with pytest.raises(ValueError):
        _context(authorized_course_ids=[course_id])
    with pytest.raises(FrozenInstanceError):
        context.request_id = "other"  # type: ignore[misc]


# ---------------------------------------------------------------------------
# 来源、证据与观察
# ---------------------------------------------------------------------------


def test_tool_source_validation() -> None:
    source = ToolSource(kind="memory", identifier=str(uuid4()), source_type="main")
    assert source.version is None
    with pytest.raises(ValueError):
        ToolSource(kind="other", identifier="x", source_type="main")
    with pytest.raises(ValueError):
        ToolSource(kind="course", identifier="  ", source_type="lesson")
    with pytest.raises(ValueError):
        ToolSource(kind="course", identifier="x", source_type="lesson", version=" ")


def test_tool_evidence_byte_consistency() -> None:
    evidence = ToolEvidence(
        evidence_id="ev-abc-000001",
        tool_name="calculate",
        sequence=1,
        payload_json="{}",
        payload_bytes=2,
        sources=(),
        excerpt="ok",
        excerpt_complete=True,
        omitted_items=0,
    )
    assert evidence.payload_json == "{}"
    with pytest.raises(ValueError):
        ToolEvidence(
            evidence_id="ev-abc-000001",
            tool_name="calculate",
            sequence=1,
            payload_json="{}",
            payload_bytes=3,
            sources=(),
            excerpt="ok",
            excerpt_complete=True,
            omitted_items=0,
        )
    with pytest.raises(ValueError):
        ToolEvidence(
            evidence_id="ev-abc-000001",
            tool_name="calculate",
            sequence=0,
            payload_json="{}",
            payload_bytes=2,
            sources=(),
            excerpt="ok",
            excerpt_complete=True,
            omitted_items=0,
        )


def test_tool_observation_status_and_code_combination() -> None:
    source = ToolSource(kind="memory", identifier="m-1", source_type="main")
    ok = ToolObservation(
        status="ok",
        code=None,
        replayed=False,
        evidence_id="ev-abc-000001",
        excerpt="ok",
        excerpt_complete=True,
        omitted_items=0,
        sources=(source,),
    )
    assert ok.sources == (source,)
    with pytest.raises(ValueError):
        ToolObservation(
            status="ok",
            code="tool_execution_failed",
            replayed=False,
            evidence_id=None,
            excerpt=None,
            excerpt_complete=True,
            omitted_items=0,
            sources=(),
        )
    with pytest.raises(ValueError):
        ToolObservation(
            status="error",
            code=None,
            replayed=False,
            evidence_id=None,
            excerpt=None,
            excerpt_complete=True,
            omitted_items=0,
            sources=(),
        )
    with pytest.raises(ValueError):
        ToolObservation(
            status="ok",
            code=None,
            replayed=False,
            evidence_id=None,
            excerpt="x" * (MAX_TOOL_EXCERPT_CHARACTERS + 1),
            excerpt_complete=True,
            omitted_items=0,
            sources=(),
        )


def test_tool_read_error_carries_fixed_code() -> None:
    error = ToolReadError("编号不存在", code="tool_evidence_not_found")
    assert error.code == "tool_evidence_not_found"
    assert isinstance(error, RuntimeError)


# ---------------------------------------------------------------------------
# 课程请求与响应
# ---------------------------------------------------------------------------


def test_course_search_request_requires_non_empty_scope() -> None:
    with pytest.raises(ValueError):
        CourseSearchRequest(
            query="函数",
            limit=3,
            course_id=None,
            authorized_course_ids=frozenset(),
        )
    scope = frozenset({uuid4()})
    request = CourseSearchRequest(
        query="函数", limit=3, course_id=None, authorized_course_ids=scope
    )
    assert request.authorized_course_ids == scope


def test_course_search_request_query_keeps_blank_trimming_semantics() -> None:
    """与 QueryText 同口径：去空白仅用于判空，有效文本（含首尾空白与换行）原样保留。"""
    scope = frozenset({uuid4()})
    for text in (" 函数图像 ", "函数\n图像", " 函数\n图像 "):
        request = CourseSearchRequest(
            query=text, limit=3, course_id=None, authorized_course_ids=scope
        )
        assert request.query == text  # 不静默 strip，也不截断
    boundary = "函" * MAX_TOOL_QUERY_CHARACTERS
    request = CourseSearchRequest(
        query=boundary, limit=3, course_id=None, authorized_course_ids=scope
    )
    assert request.query == boundary


def test_course_search_request_rejects_blank_or_non_string_query() -> None:
    scope = frozenset({uuid4()})
    for bad in ("", " ", "\n\t ", "函" * (MAX_TOOL_QUERY_CHARACTERS + 1), 123, None):
        with pytest.raises(ValueError):
            CourseSearchRequest(
                query=bad,  # type: ignore[arg-type]
                limit=3,
                course_id=None,
                authorized_course_ids=scope,
            )


def test_course_search_response_shape() -> None:
    item = CourseSearchItem(
        course_id=uuid4(), chunk_id="c-1", content="内容", source_type="lesson"
    )
    response = CourseSearchResponse(items=(item,))
    assert response.items[0].version is None
    with pytest.raises(ValueError):
        CourseSearchResponse(items=tuple(item for _ in range(6)))
    with pytest.raises(ValueError):
        CourseSearchResponse(items=({"course_id": item.course_id},))  # type: ignore[arg-type]


def test_intent_uuid_converted_model_fields_are_uuids() -> None:
    memory_id = uuid4()
    parsed = MemorySearchArguments.model_validate({"query": "q"})
    assert isinstance(parsed, MemorySearchArguments)
    detail = MemoryDetailArguments.model_validate({"memory_id": str(memory_id)})
    assert isinstance(detail.memory_id, UUID)


# ---------------------------------------------------------------------------
# 图片细节观察：参数与可信目录（任务 4）
# ---------------------------------------------------------------------------


def _image_id_text() -> str:
    return str(uuid4())


def _reference(**overrides: object) -> TrustedImageReference:
    values: dict[str, object] = {
        "image_id": uuid4(),
        "ordinal": 1,
        "mime_type": "image/png",
        "size_bytes": 1024,
        "width": 640,
        "height": 480,
        "sha256": "a" * 64,
    }
    values.update(overrides)
    return TrustedImageReference(**values)  # type: ignore[arg-type]


def _directory(**overrides: object) -> TrustedImageDirectory:
    values: dict[str, object] = {
        "user_id": uuid4(),
        "conversation_id": uuid4(),
        "run_id": uuid4(),
        "request_id": "req-img-0001",
        "source_message": uuid4(),
        "images": (_reference(ordinal=1),),
    }
    values.update(overrides)
    return TrustedImageDirectory(**values)  # type: ignore[arg-type]


def test_observe_image_arguments_accept_canonical_subset_keeping_order() -> None:
    first, second = _image_id_text(), _image_id_text()
    parsed = ObserveImageArguments.model_validate(
        {"image_ids": [first, second], "target": "确认 AB 与 CD 是否平行"}
    )
    assert parsed.image_ids == [first, second]
    assert parsed.target == "确认 AB 与 CD 是否平行"
    # 目标文本按原样保留：仅空白判空，不静默 strip。
    padded = ObserveImageArguments.model_validate(
        {"image_ids": [first], "target": " 观察 标记 \n"}
    )
    assert padded.target == " 观察 标记 \n"
    boundary = "观" * MAX_OBSERVE_IMAGE_TARGET_CHARACTERS
    assert (
        ObserveImageArguments.model_validate(
            {"image_ids": [first], "target": boundary}
        ).target
        == boundary
    )


def test_observe_image_arguments_reject_invalid_shapes() -> None:
    image_id = _image_id_text()
    cases: list[dict[str, object]] = [
        {"target": "看标记"},  # 缺 image_ids
        {"image_ids": [image_id]},  # 缺 target
        {"image_ids": [], "target": "看标记"},  # 空子集
        {"image_ids": [image_id], "target": "  "},  # 全空白目标
        {"image_ids": [image_id], "target": "看", "extra": 1},  # 未知字段
        {
            "image_ids": [image_id, image_id],
            "target": "看",
        },  # 重复编号
        {
            "image_ids": [_image_id_text() for _ in range(MAX_OBSERVE_IMAGE_IDS + 1)],
            "target": "看",
        },
        {"image_ids": [image_id.upper()], "target": "看"},  # 非规范 UUID 文本
        {"image_ids": ["not-a-uuid"], "target": "看"},
        {"image_ids": [image_id[:-1] + "{"], "target": "看"},
        {"image_ids": [123], "target": "看"},
        {"image_ids": image_id, "target": "看"},  # 非列表
        {"image_ids": [image_id], "target": "看" * (MAX_OBSERVE_IMAGE_TARGET_CHARACTERS + 1)},
        {"image_ids": [image_id], "target": True},
    ]
    for case in cases:
        with pytest.raises(ValidationError):
            ObserveImageArguments.model_validate(case)


def test_trusted_image_reference_validation_and_sensitive_repr() -> None:
    reference = _reference()
    assert reference.ordinal == 1
    with pytest.raises(ValueError):
        _reference(ordinal=0)
    with pytest.raises(ValueError):
        _reference(ordinal=4)
    with pytest.raises(ValueError):
        _reference(mime_type=" ")
    with pytest.raises(ValueError):
        _reference(size_bytes=0)
    with pytest.raises(ValueError):
        _reference(width=0)
    with pytest.raises(ValueError):
        _reference(height=4097)
    for bad_sha in ("b" * 63, "B" * 64, "z" * 64, " " * 64):
        with pytest.raises(ValueError):
            _reference(sha256=bad_sha)
    # 摘要不得出现在自动 repr。
    assert reference.sha256 not in repr(reference)


def test_trusted_image_directory_validation() -> None:
    directory = _directory()
    assert directory.images[0].ordinal == 1
    assert isinstance(directory.source_message, UUID)

    ok = _directory(
        images=(_reference(ordinal=1), _reference(ordinal=2), _reference(ordinal=3))
    )
    assert [item.ordinal for item in ok.images] == [1, 2, 3]

    bad_cases: list[dict[str, object]] = [
        {"images": ()},  # 空目录
        # 「超过三张」在结构上不可构造：ordinal 已限制为 1..3 且要求严格升序，
        # 第四张引用在构造 _reference(ordinal=4) 时即抛错；这里用重复 ordinal
        # 触发长度上限之外的「非升序」路径作为替代覆盖。
        {
            "images": (
                _reference(ordinal=1),
                _reference(ordinal=2),
                _reference(ordinal=3),
                _reference(ordinal=3),
            )
        },  # 四张（长度超限，且非严格升序）
        {"images": (_reference(ordinal=2), _reference(ordinal=1))},  # 非升序
        {"images": (_reference(ordinal=1), _reference(ordinal=1))},  # 重复 ordinal
        {"images": ({"image_id": uuid4()},)},  # 非引用对象
        {"request_id": " "},
        {"request_id": 7},
        {"user_id": "not-a-uuid"},
        {"source_message": "not-a-uuid"},
    ]
    for overrides in bad_cases:
        with pytest.raises(ValueError):
            _directory(**overrides)


def test_trusted_context_carries_optional_image_directory() -> None:
    plain = _context()
    assert plain.images is None  # 纯文字上下文仍可构造
    directory = _directory()
    with_images = _context(images=directory)
    assert with_images.images is directory
    with pytest.raises(ValueError):
        _context(images={"images": ()})


def test_image_source_kind_is_accepted() -> None:
    source = ToolSource(
        kind="image",
        identifier=_image_id_text(),
        source_type="runtime_image",
    )
    assert source.kind == "image"
    assert source.version is None  # 本版未定义内容版本
    with pytest.raises(ValueError):
        ToolSource(kind="image", identifier=" ", source_type="runtime_image")


# ---------------------------------------------------------------------------
# 按需加载参数与来源（任务 5）
# ---------------------------------------------------------------------------


def test_load_skill_arguments_accept_exactly_four_fixed_ids() -> None:
    assert SKILL_SOURCE_TYPE == "skill_guidance"
    for skill_id in ("algebra", "geometry", "physics_modeling", "concept_explanation"):
        parsed = LoadSkillArguments.model_validate({"skill_id": skill_id})
        assert parsed.skill_id == skill_id


def test_load_skill_arguments_reject_every_other_shape() -> None:
    marker = "SECRET-MARKER-9f2c"
    cases: list[dict[str, object]] = [
        {"skill_id": "Algebra"},
        {"skill_id": " algebra"},
        {"skill_id": "algebra "},
        {"skill_id": "algebra.md"},
        {"skill_id": "math/algebra"},
        {"skill_id": "../algebra"},
        {"skill_id": "https://example.invalid/algebra"},
        {"skill_id": "unknown"},
        {"skill_id": f"algebra-{marker}"},
        {"skill_id": 1},
        {"skill_id": True},
        {"skill_id": None},
        {"skill_id": ["algebra"]},
        {"skill_id": ""},
        {},
        {"skill_id": "algebra", "path": "agent"},
        {"skill_id": "algebra", "version": "2"},
        {"skill_id": "algebra", "body": marker},
        {"skill_id": "algebra", "max_skills": 2},
        {"skill_id": "algebra", "force": True},
        {"skill_id": "algebra", "reset": True},
    ]
    for arguments in cases:
        with pytest.raises(ValidationError) as caught:
            LoadSkillArguments.model_validate(arguments)
        assert marker not in str(caught.value)


def test_skill_source_kind_is_accepted() -> None:
    source = ToolSource(
        kind="skill",
        identifier="algebra",
        source_type=SKILL_SOURCE_TYPE,
        version="1",
    )
    assert source.kind == "skill"
    assert source.version == "1"
    with pytest.raises(ValueError):
        ToolSource(kind="skill", identifier=" ", source_type=SKILL_SOURCE_TYPE)
    with pytest.raises(ValueError):
        ToolSource(kind="skill", identifier="algebra", source_type=" ")
    with pytest.raises(ValueError):
        ToolSource(
            kind="skill",
            identifier="algebra",
            source_type=SKILL_SOURCE_TYPE,
            version=" ",
        )
    with pytest.raises(ValueError):
        ToolSource(kind="tool", identifier="algebra", source_type=SKILL_SOURCE_TYPE)
