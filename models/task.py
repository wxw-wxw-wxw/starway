from sqlalchemy import Column,DateTime,Integer,String
from sqlalchemy.sql import func

from core.database import Base

class AgentTask(Base):
    """
    Celery 异步任务的业务归属记录。

    用于保存 Celery 任务 ID 与创建用户之间的对应关系，
    查询任务状态时必须同时匹配任务 ID 和当前用户，
    防止用户读取其他人的任务结果。
    """
    __tablename__="agent_tasks"

    id = Column(
        Integer,
        primary_key=True,
        autoincrement=True,
    )
    # Celery 返回的唯一任务 ID。
    celery_task_id=Column(
        String(64),
        unique=True,
        index=True,
        nullable=False,
    )
    # 创建该任务的用户，用于任务所有权校验。
    owner_username=Column(
        String(50),
        index=True,
        nullable=False,
    )

    # 任务类型，例如 generate_math_paper。
    task_type = Column(
        String(50),
        nullable=False,
    )

    created_at = Column(
        DateTime(timezone=True),
        server_default=func.now(),
        nullable=False,
    )

