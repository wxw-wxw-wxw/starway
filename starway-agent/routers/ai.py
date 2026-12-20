"""
=============================================================================
AI 核心交互路由模块 (AI Interaction Router)
职责: 承接高频的大模型对话请求，执行严格的限流防刷，并以数据流 (Stream) 的形式向前端喷射结果。
=============================================================================
"""
from core.database import get_db
from sqlalchemy.ext.asyncio import AsyncSession
from fastapi import  Depends # 数据库通道
from fastapi.responses import StreamingResponse
from fastapi import APIRouter
from core.security import get_current_user
from dotenv import load_dotenv
from core.limit import rate_limit
from schemas.schemas import AIQuestionRequest
from services.ai_service import generate_ai_reply
load_dotenv()

router=APIRouter(prefix='/ai',tags=['AI提问模块'])

@router.post(
    "/ask",
    dependencies=[Depends(rate_limit)],
)
async def ask_ai_question(
    request_data: AIQuestionRequest,
    current_user: str = Depends(get_current_user),
    db: AsyncSession = Depends(get_db),
):
    """
    流式问答核心接口 (Streaming AI Chatbot)
    
    架构亮点: SSE (Server-Sent Events) 与生成器 (Yield)
    传统 HTTP 是一问一答，大模型思考几十秒会直接导致网关 504 超时。
    这里将 Service 层返回的异步生成器 (service_result) 包装进 StreamingResponse，
    将 HTTP 头部的 Content-Type 改为 text/event-stream。
    大模型每吐出一个字，服务器就顺着这个单向通道发给前端，实现打字机效果。
    """
    service_result = generate_ai_reply(
        username=current_user,
        question=request_data.question,
        subject=request_data.subject.value,
        education_stage=(
            request_data.education_stage.value
        ),
        db=db,
    )
    return StreamingResponse(service_result,media_type="text/event-stream")
