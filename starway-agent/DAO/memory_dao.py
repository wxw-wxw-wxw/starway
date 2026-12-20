"""
=============================================================================
长期记忆数据访问层 (Memory Data Access Object)
职责: 负责对 MySQL 中的 'user_memories' 表进行安全的异步读写。
设计规范: 严格遵循依赖注入 (Dependency Injection)，由上层 Router 传入 db 会话。
=============================================================================
"""
from sqlalchemy.future import select 
from models.memory import UserMemory
from sqlalchemy.ext.asyncio import AsyncSession
from core.logger import logger
from sqlalchemy import delete

async def save_pinned_memory(db:AsyncSession,username:str,content:str)->bool:
    """
    将重要内容置于置顶记忆库中
    """
    try:
        new_momery=UserMemory(username=username,content=content)
        db.add(new_momery)
        await db.commit()
        logger.success(f'成功在{username}的记忆库中添加一条记忆')
        return True
    except Exception as e:
        await db.rollback()
        logger.error(f'{username}记忆保存失败 原因:{str(e)}')

async def get_pinned_memory_contents(db:AsyncSession,username:str)->list[str]:
    """
    查询指定用户的长期记忆文本。

    该函数供 Agent 拼接提示词使用，只查询 content 字段，
    不加载记忆 ID、创建时间等管理接口才需要的数据。

    Returns:
        list[str]: 按创建时间排列的记忆文本列表。
    """
    try:
        stmt=select(UserMemory.content).where(
            UserMemory.username==username
        ).order_by(UserMemory.created_at)
        result=await db.execute(stmt)
        return list(result.scalars().all())
    except Exception as e:
        logger.error(f'获取{username}的记忆失败:{str(e)}')
        return []
    
async def list_pinned_memories(
    db: AsyncSession,
    username: str,
) -> list[UserMemory]:
    """
    查询指定用户的完整长期记忆对象。

    该函数供记忆管理接口使用，需要返回 id、content、
    created_at 等字段，让前端能够展示和删除指定记忆。

    Returns:
        list[UserMemory]: 当前用户的完整记忆对象列表。
    """
    try:
        stmt = (
            select(UserMemory)
            .where(UserMemory.username == username)
            .order_by(UserMemory.created_at)
        )
        result=await db.execute(stmt)
        return list(result.scalars().all())
    except Exception as e:
        logger.error(f'获取{username}的记忆失败:{str(e)}')
        return []

async def delete_pinned_memory(db:AsyncSession,memory_id:int,username:str):
    """
    删除当前用户指定 ID 的长期记忆。

    删除条件同时包含 memory_id 和 username：
    1. 确认该记忆属于当前用户；
    2. 防止用户通过猜测 ID 删除其他人的记忆；
    3. 根据 rowcount 判断数据库是否真的删除了数据。

    Returns:
        bool: 实际删除成功返回 True，否则返回 False。
    """
    try:
        stmt=delete(UserMemory).where(UserMemory.id==memory_id ,UserMemory.username==username)
        result=await db.execute(stmt)
        # SQL 正常执行不代表一定删除了数据。
        # rowcount 为 0 表示记忆不存在，或者不属于当前用户。
        if result.rowcount ==0:
            await db.rollback()
            return False
        await db.commit()
        return True
    except Exception as e:
        await db.rollback()
        # 只记类型名：异常原文可能夹带数据库或内容细节，落盘即泄露。
        logger.error(
            f"删除记忆失败：username={username}, "
            f"memory_id={memory_id}"
            f"（错误类型={type(e).__name__}）"
        )
        return False