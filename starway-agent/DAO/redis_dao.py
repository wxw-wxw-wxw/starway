"""
=============================================================================
大模型记忆数据访问层 (AI Memory Cache DAO)
职责: 负责与 Redis 进行极速读写，为大模型提供连贯的上下文对话记忆。
核心机制: 滑动窗口算法 (Sliding Window Algorithm) 与 TTL 内存自动回收。
=============================================================================
"""
from core.database import redis_client
import json

async def get_chat_history(username):
    """
    提取大模型历史上下文记忆 (Retrieve Chat Context)
    
    Args:
        username (str): 当前提问用户的身份标识。
        
    Returns:
        list: 包含历史问答字典的列表，随时可以无缝塞入 OpenAI/DeepSeek 的 messages 参数中。
    """
    redis_key=f'user:{username}:history'
    history_str_list=await redis_client.lrange(redis_key,0,-1)
    history_messages=[]
    for item in history_str_list:
        history_messages.append(json.loads(item)) 
    return history_messages

async def save_chat_to_redis(username:str,role:str,content:str):
    """
    记忆压入与滑动窗口截断 (Push Memory & Sliding Window Truncation)
    
    设计亮点: 
    这是整个 AI Agent 的“防暴死防线”。如果不做限制，随着对话无限加长，
    不仅会瞬间撑爆 API 厂商的 Token 上限导致 400 报错，还会把你服务器的内存跑满。
    这里利用 Redis 原生指令实现了极其优雅的“滑动窗口”。
    
    Args:
        username (str): 当前对话用户。
        role (str): 角色 ('user' 或 'assistant')。
        content (str): 对话的具体明文内容。
    """
    redis_key=f"user:{username}:history"
    message={'role':role,'content':content}
    await redis_client.rpush(redis_key,json.dumps(message))
    await redis_client.ltrim(redis_key,-10,-1)
    await redis_client.expire(redis_key,7200)