"""
=============================================================================
长期记忆路由模块 (Pinned Memory Router)
职责: 暴露给前端对用户置顶记忆的 CRUD（增查删）接口。
设计亮点: 极致扁平化。作为纯粹的数据管道，直接将鉴权后的 user 与 db 会话打通至 DAO 层。
=============================================================================
"""
from fastapi import APIRouter,Depends,HTTPException
from sqlalchemy.ext.asyncio import AsyncSession
from core.database import get_db
from core.security import get_current_user
from schemas.schemas import MemoryPinRequest,MemoryListResponse
from DAO.memory_dao import save_pinned_memory,list_pinned_memories,delete_pinned_memory

router=APIRouter(prefix='/ai/memory',tags=['AI自定义记忆模块'])

@router.post('/pin')
async def pin_user_memory(
    request_data:MemoryPinRequest,
    current_user:str=Depends(get_current_user),
    db:AsyncSession=Depends(get_db)
):
    """
    新增置顶记忆
    
    业务逻辑:
    前端发送需要大模型永久记住的核心逻辑，后端通过 token 提取用户名，将记忆存入 MySQL。
    """
    success=await save_pinned_memory(db=db,username=current_user,content=request_data.content)
    if not success:
        raise HTTPException(status_code=500,detail='保存记忆失败')
    return {'status':'success','message':'成功存入记忆'}

@router.get('',response_model=MemoryListResponse)
async def get_all_memories(
    current_user:str=Depends(get_current_user),
    db:AsyncSession=Depends(get_db)
):
    """
    获取当前登录用户的全部长期记忆。

    用户身份从 Access Token 中解析，
    不允许前端直接传入 username，避免跨用户查询。
    """
    memories=await list_pinned_memories(db=db,username=current_user)
    return{'status':'success','data':memories}

@router.delete('/{memory_id}')
async def remove_memory(
    memory_id:int,
    current_user:str=Depends(get_current_user),
    db:AsyncSession=Depends(get_db)
):
    """
    删除某条指定的置顶记忆 (Delete Pinned Memory)
    
    安全设计:
    DAO 层必须同时校验 memory_id 和 username。
    """
    success=await delete_pinned_memory(db=db,memory_id=memory_id,username=current_user)
    if not success:
        # 对“记忆不存在”和“记忆不属于当前用户”统一返回 404，
        # 避免向请求者泄露某个 memory_id 是否真实存在。
        raise HTTPException(status_code=404,detail='删除失败,可能是记忆不存在或越权操作')
    return {'status':'success','message':'记忆已删除成功'}
