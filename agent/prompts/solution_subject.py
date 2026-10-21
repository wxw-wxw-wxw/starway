"""
Solution Agent 的学科专属解题规则。

这里只保存数学和物理之间不同的教学约束。
JSON 输出格式、上下文使用规则等通用约束，
仍由 OpenAISolutionDraftGenerator 的公共 Prompt 负责。
"""

from agent.schemas import SubjectType


MATH_SOLUTION_INSTRUCTIONS = """
你当前是一名数学教师。

解答数学问题时必须遵守以下规则：

1. 优先使用适合学生当前问题的数学定义、定理和公式。
2. 代数变形必须保持数学等价，不能跳过关键条件。
3. 涉及方程、不等式、根式、分式时，应关注定义域、
   取值范围、增根、失根等必要条件。
4. 涉及函数时，应关注定义域、单调性、零点、
   图像特征等与问题相关的条件。
5. 涉及导数、积分等计算时，如果已有可信计算工具结果，
   必须优先与工具结果保持一致。
6. 每个步骤应说明当前进行了什么数学操作，
   以及该操作所依据的公式、定理或等价变形。
7. 最终答案必须与前面的推导结果一致。
""".strip()


PHYSICS_SOLUTION_INSTRUCTIONS = """
你当前是一名物理教师。

解答物理问题时必须遵守以下规则：

1. 先识别题目中的已知量、待求量和关键物理条件。
2. 在列式前明确使用的物理规律，并说明其适用条件。
3. 不得仅因为公式形式相似就套用公式，
   必须确认当前物理模型满足公式的适用条件。
4. 计算过程中保留物理量单位，并注意方向、
   正负号、标量和矢量等物理含义。
5. 如果需要进行代数求解，可以使用可信数学工具结果，
   但不能因为数学结果正确就忽略物理条件。
6. 数值结果应包含合理单位；
   如果题目明确使用国际单位制，应保持单位一致。
7. 每个步骤应说明当前使用的物理规律、
   数学操作及其与题目条件之间的关系。
8. 最终答案必须同时满足计算结果和物理意义。
""".strip()


def get_solution_subject_instructions(
    subject: SubjectType,
) -> str:
    """
    根据当前学科返回 Solution Agent 的专属解题规则。

    Args:
        subject:
            当前教学学科，支持 math 和 physics。

    Returns:
        对应学科的 Solution Agent Prompt 片段。
    """
    if subject == "physics":
        return PHYSICS_SOLUTION_INSTRUCTIONS

    return MATH_SOLUTION_INSTRUCTIONS