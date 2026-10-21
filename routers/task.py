"""
=============================================================================
异步任务分发路由模块 (Async Task Dispatcher Router)
职责: 处理耗时极长（远超 HTTP 生命周期）的重型任务。
核心机制: 发令查岗分离模式 (Command & Query Separation via Celery)
=============================================================================
"""
from fastapi import APIRouter,Depends,HTTPException
from core.security import get_current_user
from tasks.celery_app import generate_math_paper
from tasks.celery_app import celery_app
from celery.result import AsyncResult
from DAO.task_dao import create_task_record, get_owned_task
from core.database import get_db
from sqlalchemy.ext.asyncio import AsyncSession

router=APIRouter(prefix='/tasks',tags=['后台大型任务模块'])

@router.post('/generate_paper')
async def create_paper_task(current_user:str=Depends(get_current_user),db:AsyncSession=Depends(get_db)):
    """
    发令接口: 将耗时任务推入消息队列 (Message Queue)
    
    当前端点击“生成试卷”时，如果用 await 同步等，前端页面会直接卡死。
    这里调用 Celery 的 `.delay()` 方法，瞬间把任务清单扔进 Redis 队列并立刻返回。
    后台独立的 Celery Worker 进程在后台运行。
    """
    task=generate_math_paper.delay(current_user)
    await create_task_record(
        db=db,
        celery_task_id=task.id,
        owner_username=current_user,
        task_type="generate_math_paper",
    )
    return{
        'status':'success',
        'message':f'{current_user},你的试卷正在生成中...',
        'task_id':task.id
    }

@router.get('/status/{task_id}')
async def get_task_status(task_id:str,current_user:str=Depends(get_current_user),db:AsyncSession=Depends(get_db)):
    """
    查岗接口: 轮询查询任务进度 (Task Polling)
    
    前端拿着上面返回的 task_id (取餐小票)，写一个 setInterval 定时器，
    每隔 2 秒来调一次这个接口。
    后端用 AsyncResult 去 Redis 里查当前这个任务处于 PENDING 还是 SUCCESS。
    一旦 SUCCESS，把下载链接扔给前端。
    """
    task_record = await get_owned_task(
        db=db,
        celery_task_id=task_id,
        owner_username=current_user,
    )

    if task_record is None:
        raise HTTPException(
            status_code=404,
            detail="任务不存在",
        )
    result=AsyncResult(task_id,app=celery_app)
    response = {
        'task_id':task_id,
        'status':result.status
    }
    if result.status == 'SUCCESS':
        response['data']=result.result
    return response
