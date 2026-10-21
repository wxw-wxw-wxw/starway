"""
不同教育学段的通用教学表达规则。

这里只规定“怎么讲”，
不规定具体数学或物理知识内容。
"""

from agent.schemas import EducationStage


PRIMARY_STAGE_RULES = """
当前面向小学阶段学生。

教学表达应遵守以下规则：

1. 使用简单、直接、容易理解的语言。
2. 优先使用具体数字、生活场景和直观解释。
3. 将复杂过程拆成较小步骤，不一次跨越多个推理环节。
4. 尽量减少不必要的抽象符号和专业术语。
5. 不只告诉学生怎么算，还要解释为什么这样算。
6. 如果必须使用新概念，应先用简单语言解释含义。
""".strip()


MIDDLE_STAGE_RULES = """
当前面向初中阶段学生。

教学表达应遵守以下规则：

1. 可以使用变量、方程、函数和基础几何符号。
2. 关键代数变形和公式应用不能无解释跳步。
3. 应强调概念、公式和题目条件之间的关系。
4. 遇到容易出错的符号、条件或变形，应明确提醒。
5. 解题过程应保持清晰，但避免不必要的冗长展开。
""".strip()


HIGH_STAGE_RULES = """
当前面向高中阶段学生。

教学表达应遵守以下规则：

1. 可以使用较完整的数学和物理符号语言。
2. 可以进行函数、向量、三角、导数等较抽象的推导。
3. 不需要解释过于基础的运算，但关键推理步骤不能省略。
4. 应强调模型条件、公式适用范围和推导依据。
5. 在保持严谨的前提下，表达可以更加紧凑。
6. 最终结论应和完整推导保持一致。
""".strip()


def get_stage_rules(
    education_stage: EducationStage | None,
) -> str:
    """
    根据当前教育学段返回教学表达规则。


    """
    if education_stage == "primary":
        return PRIMARY_STAGE_RULES

    if education_stage == "middle":
        return MIDDLE_STAGE_RULES

    if education_stage == "high":
        return HIGH_STAGE_RULES

    return ""