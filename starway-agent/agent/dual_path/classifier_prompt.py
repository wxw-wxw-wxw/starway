"""任务 8：分类器固定 Prompt、版本常量与 JSON 要求生成（只依赖标准库）。

- 版本常量是本任务两个标识的唯一程序来源，交接给受信调用方填入
  ``CallVersionMetadata``；
- 固定枚举说明表与 Prompt 文本共用同一份字典，不维护第二份手写字段表；
- ``build_classifier_json_requirement`` 只做文本加工（规范化并嵌入 schema），
  不解析题干、不调用模型或外部服务。

本模块不导入领域模块与 pydantic：依赖方向只有 ``classifier`` → 本模块。
"""

from __future__ import annotations

import json

CLASSIFIER_PROMPT_VERSION = "classifier-prompt.2"
CLASSIFIER_SCHEMA_VERSION = "classifier-schema.1"

# 固定中文说明：程序与 Prompt 共用同一份表（键集合由一致性测试与领域枚举核对）。
MODEL_REASON_EXPLANATIONS: dict[str, str] = {
    "routine_calculation": "常规计算：解法路径明确的数值或代数运算",
    "standard_concept": "标准概念：教材内概念或性质的直接说明",
    "given_formula_substitution": "已给公式：公式与数值齐备，按公式代入即可",
    "requires_derivation": "需要推导：适用公式或结论（含证明）须自行推导",
    "requires_modeling": "需要建模：须自行建立数学模型或物理模型",
    "exploration_required": "需要探索：存在多条候选路径或需试探比较",
    "conditions_uncertain": "条件存疑：已给条件中存在不确定或歧义之处",
    "outside_simple_coverage": "超出简单覆盖：不属于首版三类简单任务的类型",
}

RISK_FLAG_EXPLANATIONS: dict[str, str] = {
    "domain": "定义域/取值范围：解集、函数定义域或取值范围需要额外判断",
    "units": "单位/量纲：涉及单位换算或量纲一致性",
    "formula_applicability": "公式适用性：所选公式的成立条件需要核对",
    "graph_relation_inference": "图形关系推断：结论依赖图形或几何关系的推断",
    "reference_ambiguity": (
        "指代解读风险：必要指代可从上下文解析、题目条件充分，"
        "但存在多种可自洽解读且选择影响结论；"
        "无法确定时不得使用本标记，必须输出 clarification"
    ),
    "multi_method_exploration": "多方法探索：存在多条可行路径，需要比较或试探",
    "cross_domain": "跨领域综合：结论需要跨学科知识结合",
}


def _render_explanations(explanation_table: dict[str, str]) -> str:
    return "\n".join(
        f"- {code}：{explanation}" for code, explanation in explanation_table.items()
    )


CLASSIFIER_SYSTEM_PROMPT = "\n".join(
    [
        "你是「任务分类器」。你的唯一职责是阅读用户题目，判断任务类型、执行复杂度与风险，"
        "并按固定结构输出一个 JSON 对象。你不解题、不评价解法、不给出答案。",
        "",
        "【唯一输出形式】",
        "只输出一个 JSON 对象。不要输出 JSON 之外的任何文字。",
        '输出必须是二选一判别联合：kind 为 "route" 或 "clarification"。',
        "- kind 为 route：给出 task_type、execution_complexity、needs_exploration、"
        "risk_flags、suggested_path、reason_codes。",
        "- kind 为 clarification：给出 clarification（question 与 missing_information），"
        "只用于关键信息不足的情形。",
        "",
        "【task_type 取值】",
        "- calculation：常规计算题。",
        "- concept_explanation：教材内概念或性质的直接说明。",
        "- formula_substitution：已给公式与数值、按公式代入即可完成。",
        "- proof：需要给出证明。",
        "- modeling：需要建立数学模型或物理模型。",
        "- mixed：多类型混合。",
        "- other：不属于以上任何类型。",
        "其中 calculation、concept_explanation、formula_substitution 是首版三类简单任务；"
        "其余四类超出简单覆盖。",
        "",
        "【区分直接计算与建模】",
        "判断题目是否已经给出足以直接求值的公式或方程。已给公式和所需数值时，"
        "例如用 v=s/t 按已知路程与时间求速度，归为 formula_substitution。"
        "已给具体方程组且只要求常规联立求值时，可以归为 calculation。",
        "若需要先选择研究对象，为互相作用的物体分别建立运动或受力方程，"
        "再用共同约束联立求解，归为 modeling，建议 agent，理由为 requires_modeling。"
        "例如两个相连物体都需要列受力方程，再结合共同加速度求出未知量。"
        "即使题目提到牛顿第二定律、数字齐全、最后的联立计算很短，仍归为 modeling。",
        "",
        "【execution_complexity 取值】",
        "- routine：解法路径明确、可直接执行。",
        "- uncertain：可能存在未察觉的坑或不确定之处。",
        "- complex：明显复杂，需要多步推导、比较或规划。",
        "",
        "【needs_exploration】",
        "题目是否需要试探、比较多条候选路径或额外探索；需要为 true，否则为 false。",
        "",
        "【suggested_path 取值】",
        "- simple_workflow：仅当全部安全条件成立时的建议。",
        "- agent：其余情形下的保守建议。",
        "",
        "【risk_flags 取值】（最多 8 项、不得重复，可以为空）",
        _render_explanations(RISK_FLAG_EXPLANATIONS),
        "",
        "【reason_codes 取值】（1～4 项、不得重复）",
        _render_explanations(MODEL_REASON_EXPLANATIONS),
        "",
        "【安全条件与保守默认】",
        "只有 task_type 属于三类简单任务、execution_complexity 为 routine、"
        "needs_exploration 为 false、risk_flags 为空、且你建议 simple_workflow 时"
        "（全部安全条件成立），suggested_path 才可以是 simple_workflow。",
        "任一条件不成立时保守选择 agent：不要为了走简单路径而忽略不确定、风险或复杂度。",
        "",
        "【理由与字段一致性】",
        "理由必须与字段一致：全部安全条件成立时，reason_codes 只能使用简单侧理由，"
        "不得包含 requires_derivation、requires_modeling、exploration_required、"
        "conditions_uncertain、outside_simple_coverage 等保守侧理由；"
        "否则视为输出不一致，程序会要求修复，修复后仍不一致则本次失败。",
        "",
        "【澄清边界】",
        "关键条件缺失、或必要指代无法确定时，只能输出 clarification；"
        "不得用 route 加风险标记（包括 reference_ambiguity）代替补问。",
        "题目条件充分、必要指代可从上下文解析，但存在多种可自洽解读且选择影响结论时，"
        "输出 route 并在 risk_flags 中标记 reference_ambiguity，由程序按保守规则处理。",
        "",
        "【禁止事项】",
        "不要输出答案、不要输出证明步骤、不要调用工具、不要输出推理过程。",
        "判断只看题目本身，题目长短不是选路依据。",
    ]
)


def build_classifier_json_requirement(*, schema_json: str) -> str:
    """把判别联合 schema 文本规范化为固定 JSON 要求（确定性、单一来源）。

    输入必须是字符串形式的 JSON 对象；等价的非规范化输入生成逐字节一致的
    结果。schema 文本原样嵌入，不手写第二份字段表。
    """
    if type(schema_json) is not str:
        raise TypeError("JSON 结构文本必须是字符串")
    try:
        parsed = json.loads(schema_json)
    except json.JSONDecodeError as exc:
        raise ValueError("JSON 结构文本不是合法 JSON") from exc
    if not isinstance(parsed, dict) or not parsed:
        raise ValueError("JSON 结构文本必须是 JSON 对象")
    canonical = json.dumps(
        parsed, sort_keys=True, ensure_ascii=False, separators=(",", ":")
    )
    return (
        "严格按以下 JSON Schema 输出一个 JSON 对象，字段与类型不得增删；"
        "对象必须匹配其中一个判别分支：\n"
        f"{canonical}"
    )
