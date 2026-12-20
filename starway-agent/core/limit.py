"""
=============================================================================
全局高并发限流基建 (Global Rate Limiting Infrastructure)
职责: 基于 Redis 实现分布式 API 限流防刷机制，保护后端大模型及系统资源不被恶意耗尽。
核心算法: 固定窗口计数器 (Fixed Window Counter)
=============================================================================
"""
from fastapi import Depends,HTTPException
from core.security import get_current_user
from core.database import redis_client

async def rate_limit(username:str = Depends(get_current_user)):
    """
    API 频率防火墙 (API Rate Limiter)

    设计亮点 1：依赖链 (Chained Dependencies)
    注意看参数里的 `Depends(get_current_user)`。这意味着当某个路由（如 /ask）引入了
    本限流器时，FastAPI 底层会先去执行 `get_current_user` 校验 JWT Token。只有 Token 
    完全合法，解析出 username 后，才会进入本限流函数。这就形成了一条极其优雅且严密的
    “鉴权 -> 限流 -> 业务”防御链。

    设计亮点 2：防并发竞争 (Redis Atomic Operations)
    在高并发下，如果用 Python 本地的字典或变量做计数，极易产生并发覆盖（Race Condition）。
    Redis 的 INCR 命令是单线程原子操作 (Atomicity)，不管一秒钟涌进来多少个请求，
    它都能精准排队计数，绝对保证并发安全。

    Args:
        username (str): 由上游 get_current_user 拦截器解析并传递过来的当前合法用户。

    Returns:
        str: 成功放行后，把 username 继续向下游（具体的业务路由）传递。

    Raises:
        HTTPException(429): 当请求频率超过阈值时，抛出 Too Many Requests 异常。
    """
    redis_key=f'rate_limit:{username}'
    request_count=await redis_client.incr(redis_key)
    if request_count==1:
         await redis_client.expire(redis_key,60)
    if request_count>5:
         raise HTTPException(status_code=429,detail="提问的太快了哦,AI老师需要休息1分钟,把之前的问题统统吃透吧")
    return username