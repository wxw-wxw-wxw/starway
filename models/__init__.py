"""
统一导入所有 SQLAlchemy ORM 模型。

main.py 执行 Base.metadata.create_all() 前，
必须确保所有模型类都已经被 Python 导入，
否则对应的数据表不会注册到 Base.metadata 中。
"""
from models.memory import UserMemory
from models.task import AgentTask
from models.user import UserModel

__all__ = [
    "UserModel",
    "UserMemory",
    "AgentTask",
]