"""
Agent 结构化结果的确定性渲染模块。

Renderer 只负责将经过 Schema 校验的数据转换为用户可读文本，
不调用大模型，也不修改 AgentState。
"""