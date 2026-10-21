"""
=============================================================================
用户领域数据访问层 (User Data Access Object)
职责: 唯一被授权直接操作 MySQL 'users' 表的模块。
设计原则: 隔离底层 ORM 细节，向上层业务 (Service) 提供干净的异步增删改查接口。
=============================================================================
"""
from sqlalchemy.future import select
from sqlalchemy.ext.asyncio import AsyncSession
from models.user import UserModel
from sqlalchemy.exc import IntegrityError

async def get_user_by_username(db:AsyncSession,username:str):
    """
    根据用户名精准查询用户实体 (Query User by Username)
    
    Args:
        db (AsyncSession): 由上层路由经 Depends(get_db) 注入的异步数据库会话通道。
        username (str): 待查询的唯一业务主键。
        
    Returns:
        UserModel | None: 如果查到，返回对应的 ORM 对象；如果没查到，返回 None。
    """
    result = await db.execute(select(UserModel).where(UserModel.username==username))
    return result.scalars().first()

async def create_user(db:AsyncSession,username:str,hashed_password:str):
    """
    创建新用户实体并落盘 (Persist New User)
    
    设计亮点: 完美且坚固的事务管理 (Transaction Management)。
    在高并发场景下，如果两个用户在同一毫秒注册了相同的用户名，
    数据库底层的 unique=True 约束会被触发，抛出 IntegrityError 异常。
    
    Args:
        db (AsyncSession): 异步数据库会话通道。
        username (str): 拟注册的用户名。
        hashed_password (str): 已经被 HashUtils 加盐搅碎的哈希密码 (绝不是明文)。
        
    Returns:
        UserModel | None: 成功落盘返回带有自增 id 的新用户对象，发生唯一性冲突返回 None。
    """
    new_user = UserModel(username=username,hashed_password=hashed_password)
    try:
        db.add(new_user)
        await db.commit()
        await db.refresh(new_user)
        return new_user
    except IntegrityError:
        await db.rollback()
        return None