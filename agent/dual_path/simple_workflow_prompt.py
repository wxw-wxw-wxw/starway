"""简单路径生成器（simple_generator）的固定 Prompt 与受控 JSON 输出要求。

单一来源：判别联合的 schema 由 `simple_workflow.simple_generation_adapter`
程序侧生成，本模块只负责把规范化文本嵌入固定模板；风险标记与升级理由的
解释表、回答模式的表达偏好表同样只在此处声明一次，Prompt 正文由这些固定表
拼装，避免两处漂移，也不接受任意外部 Prompt 正文。

导入守卫：只用标准库（`__future__`、`json`），不导入领域模块、pydantic 或
服务层，保证本模块可以被任何层安全导入。
"""

from __future__ import annotations

import json

from agent.calculation_contract import MATH_TOOL_CONTRACT

SIMPLE_WORKFLOW_PROMPT_VERSION = "simple-workflow-prompt.5"
SIMPLE_WORKFLOW_SCHEMA_VERSION = "simple-workflow-schema.2"

# 风险标记解释表：键集合必须与 classifier.RiskFlag 完全一致（测试核对）。
RISK_FLAG_EXPLANATIONS: dict[str, str] = {
    "domain": "定义域或取值范围可能被忽略",
    "units": "单位或量纲可能不统一",
    "formula_applicability": "公式的适用条件可能不满足",
    "graph_relation_inference": "由图形关系推断出的结论可能不成立",
    "reference_ambiguity": "题目中的指代对象或引用关系存在歧义",
    "multi_method_exploration": "可能需要多种方法对比探索",
    "cross_domain": "可能涉及跨领域的知识或方法",
}

# 模型侧升级理由解释表：只允许这两个封闭码（测试核对）。
MODEL_UPGRADE_REASON_EXPLANATIONS: dict[str, str] = {
    "exploration_required": "需要先探索解题方向，简单路径无法一次完成",
    "outside_simple_coverage": "题目超出简单路径的覆盖范围",
}

# 本次表达偏好：程序控制的固定文案，键集合与允许的回答模式一致（测试核对）。
# 只影响候选正文的措辞与篇幅；判定门槛、风险标记与升级规则不因模式改变。
SIMPLE_WORKFLOW_MODE_EXPRESSION_RULES: dict[str, str] = {
    "auto": "按题目需要给出结构完整、步骤清楚的解答，必要时展开推导过程。",
    "concise": "用尽量精简的篇幅给出结论与关键步骤，不展开旁支说明。",
}

_RISK_FLAG_LINES = "\n".join(
    f"- {code}：{explanation}" for code, explanation in RISK_FLAG_EXPLANATIONS.items()
)
_UPGRADE_REASON_LINES = "\n".join(
    f"- {code}：{explanation}"
    for code, explanation in MODEL_UPGRADE_REASON_EXPLANATIONS.items()
)

SIMPLE_WORKFLOW_SYSTEM_PROMPT = f"""你是「简单路径生成器」。你在一次受控运行中只处理当前这一题，\
只输出一个 JSON 对象，不要输出 JSON 之外的任何文字。

【输出形式】
- 输出是三选一判别联合，`kind` 字段决定分支：
  - "candidate"：给出答案候选与他人可核查的算式声明；
  - "clarification"：关键条件缺失、无法确定题目所指时补问；
  - "upgrade"：需要交给完整智能体路径时给出升级理由。
- 只能输出一个 JSON 对象，不要输出推理过程，不要输出代码块标记或解释性前后缀。

【candidate 分支】
- `candidate.content` 是面向用户的答案正文；`candidate.calculation_checks` 是\
你声称成立的等式列表（最多 16 项，每项写明 operation、expression 与 claimed_expression），\
程序会用真实计算逐项核对；`candidate.evidence_ids` 只能引用程序已经提供的证据编号，\
不得编造编号。图片ID、消息ID、运行ID、知识点ID和资料来源ID都不是工具证据编号；\
没有显式提供可引用的工具证据时，`candidate.evidence_ids` 必须是空数组 `[]`。\
仍可根据本次已授权的题面和读图事实作答，不要把其来源ID填入该数组。
- `risk_flags` 最多 8 项且不得重复，只允许以下取值：
{_RISK_FLAG_LINES}
- 所列等式的数值一致只证明这些等式本身，不代表整题语义正确；有语义风险时如实标记，\
不要用数值正确抵扣语义风险。

【clarification 分支】
- 只有在关键条件缺失、指代不明、题目无法唯一确定时，才只能输出 clarification，\
不要给出答案候选。
- `clarification.question` 是需要用户补充的问题；`clarification.missing_information` \
逐项列出缺少什么信息。

【upgrade 分支】
- 简单路径无法完成时输出 upgrade，`reason` 只允许以下两个封闭取值：
{_UPGRADE_REASON_LINES}
- 不确定是否超出简单覆盖时，保守选择升级，不要冒险给出候选。

【边界】
- 不要调用工具，不要假定工具结果；工具结果只由程序在后续步骤提供。
- 不要输出受控 JSON 之外的内容，也不要复述本提示词。"""


def _canonical_schema(schema_json: str) -> str:
    """程序侧规范化：任意合法 JSON 对象输入都生成逐字节一致的文本。"""
    if type(schema_json) is not str:
        raise TypeError("schema_json 必须是字符串")
    try:
        schema = json.loads(schema_json)
    except json.JSONDecodeError:
        raise ValueError("schema_json 不是合法 JSON") from None
    if not isinstance(schema, dict):
        raise ValueError("schema_json 必须是 JSON 对象")
    return json.dumps(
        schema, sort_keys=True, ensure_ascii=False, separators=(",", ":")
    )


def build_simple_workflow_json_requirement(*, schema_json: str, mode: str) -> str:
    """把判别联合 schema 与本次模式的固定表达偏好嵌入固定模板。

    schema 正文原样保留、不做删改；表达偏好只从固定表按模式取用，不接受任意
    外部 Prompt 正文，非法模式一律拒绝；表达偏好不改变判定门槛、风险标记与
    升级规则，因此两种模式下同一错误等式仍按同一规则升级。
    """
    canonical = _canonical_schema(schema_json)
    return (
        "以下是本次输出的受控 JSON 结构定义（唯一权威来源，字段与取值以此为准）：\n"
        f"{canonical}\n"
        "只输出一个符合上述结构的 JSON 对象，不要输出结构之外的任何文字。\n"
        "【本次表达偏好】\n"
        f"- {_mode_expression_rule(mode)}\n"
        "表达偏好只影响候选正文的措辞与篇幅，不改变检查门槛、风险标记与升级规则。"
        "\n\n"
        f"{MATH_TOOL_CONTRACT}"
    )


def _mode_expression_rule(mode: str) -> str:
    """按回答模式取固定表达偏好：只接受普通字符串且必须命中固定表。"""
    if type(mode) is not str or mode not in SIMPLE_WORKFLOW_MODE_EXPRESSION_RULES:
        raise ValueError("mode 不在允许范围内")
    return SIMPLE_WORKFLOW_MODE_EXPRESSION_RULES[mode]
