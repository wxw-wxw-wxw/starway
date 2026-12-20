from sqlalchemy import select 
from sqlalchemy.ext.asyncio import AsyncSession

from models.task import AgentTask

async def create_task_record(
        db:AsyncSession,
        celery_task_id:str,
        owner_username:str,
        task_type:str,
)->AgentTask:
    """
    保存 Celery 任务与创建用户之间的归属关系。

    创建异步任务后，将 task_id、用户名和任务类型写入数据库，
    供后续任务状态查询进行所有权校验。

    Returns:
        AgentTask: 创建并刷新后的任务记录。

    Raises:
        Exception: 数据库写入失败时回滚事务并继续抛出异常。
    """
    task_record=AgentTask(
        celery_task_id=celery_task_id,
        owner_username=owner_username,
        task_type=task_type,
    )

    try:
        db.add(task_record)
        await db.commit()
        await db.refresh(task_record)
        return task_record
    except Exception:
        # commit 失败后必须回滚，否则当前 Session
        # 会停留在事务失败状态，影响后续数据库操作。
        await db.rollback()
        raise

async def get_owned_task(
    db:AsyncSession,
    celery_task_id:str,
    owner_username:str,
)->AgentTask |None:
    """
    查询属于指定用户的任务记录。

    查询条件同时包含 celery_task_id 和 owner_username，
    因此即使用户获得了其他人的 task_id，也无法查询其结果。

    Returns:
        AgentTask | None:
        任务存在且属于当前用户时返回任务记录，否则返回 None。
    """
    stmt=select(AgentTask).where(
        AgentTask.celery_task_id==celery_task_id,
        AgentTask.owner_username==owner_username,
    )
    result = await db.execute(stmt)
    return result.scalar_one_or_none()

