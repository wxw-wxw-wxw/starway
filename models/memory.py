from sqlalchemy import Column,Integer,String,Text,DateTime
from sqlalchemy.sql import func
from core.database import Base

class UserMemory(Base):
    """
    用户长期置顶记忆表 (User Pinned Memory Model)
    用于存放用户手动加入的、不随时间过期的核心记忆（如解题大纲、个人情况等）。
    """
    __tablename__='user_memories'

    id=Column(Integer,primary_key=True,autoincrement=True)
    username=Column(String(50),nullable=False,index=True)
    content=Column(Text,nullable=False)
    created_at=Column(DateTime(timezone=True),server_default=func.now())
    