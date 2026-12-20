"""
=============================================================================
核心数据基建 (Core Database Infrastructure)
职责: 负责与物理数据库 (MySQL & Redis) 建立异步连接，定义 ORM 基类，
      提供密码学工具，以及通过依赖注入提供隔离的数据库 Session。
=============================================================================
"""
from sqlalchemy.ext.asyncio import create_async_engine, AsyncSession
from sqlalchemy.orm import sessionmaker
import bcrypt
import os
from dotenv import load_dotenv
import redis.asyncio as aioredis
from sqlalchemy.orm import declarative_base

load_dotenv()

DATABASE_URL = os.getenv("DATABASE_URL")
REDIS_URL=os.getenv("REDIS_URL")
#echo:日志
engine = create_async_engine(DATABASE_URL, echo=False)
redis_client=aioredis.from_url(REDIS_URL,encoding='utf-8',decode_responses=True)
Base = declarative_base()

SessionLocal = sessionmaker(
    autocommit=False,#Session区不会自动commit
    autoflush=False,#关闭自动刷新
    bind=engine,
    class_=AsyncSession  # 明确告诉它这是个异步会话
)


class HashUtils:
    """
    工业级密码学工具类 (无状态静态类)
    职责: 使用 bcrypt 算法进行不可逆的加盐 (Salt) 哈希处理，防御彩虹表撞库攻击。
    """
    @staticmethod
    def hash_password(password: str) -> str:
        """注册时使用：将明文密码转化为 60 位的加盐哈希乱码"""
        pwd_bytes = password.encode('utf-8')
        salt = bcrypt.gensalt()
        hashed_bytes = bcrypt.hashpw(pwd_bytes, salt)
        return hashed_bytes.decode('utf-8') 
       
    @staticmethod
    def verify_password(plain_password: str, hashed_password: str) -> bool:
        """登录时使用：实时计算输入的明文是否与数据库中的哈希密文匹配"""
        pwd_bytes = plain_password.encode('utf-8')
        hashed_bytes = hashed_password.encode('utf-8')
        return bcrypt.checkpw(pwd_bytes, hashed_bytes)
    
async def get_db():
    """
    数据库连接通道的生命周期管理器 (用于 FastAPI Depends)
    
    设计亮点 (RAII 模式):
    利用 async with 上下文管理器，当请求进来时分配一个 db 会话；
    当请求结束（无论成功返回还是业务崩溃报错），都会自动执行底层的 finally 关闭逻辑，
    把连接安全地还给引擎池，彻底杜绝“数据库连接泄露”导致的系统死机问题。
    """
    async with SessionLocal() as db:
        yield db