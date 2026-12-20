"""
=============================================================================
用户认证路由模块 (Authentication Router)
职责: 负责接收并响应与账户相关的 HTTP 请求 (注册、登录、Token 刷新)。
设计原则: 极简路由。仅充当“传话筒”，所有的密码比对和数据库写库逻辑全部下沉到 Service 层。
=============================================================================
"""
from fastapi import APIRouter,Depends
from fastapi.security import OAuth2PasswordRequestForm
from sqlalchemy.ext.asyncio import AsyncSession
from schemas.schemas import UserCreate,Refresh_Token_Check
from core.database import get_db
from services.auth_service import renew_access_token,register_new_account,login_or_silent_register

router=APIRouter(prefix='/auth',tags=['用户认证模块'])

@router.post('/register')
async def register(user:UserCreate,db:AsyncSession=Depends(get_db)):
    """
    显式注册接口 (Explicit Registration)
    
    请求流转:
    1. 前端发送 JSON 数据。
    2. Pydantic (UserCreate) 自动在内存中拦截并校验账号密码格式。
    3. Depends(get_db) 自动分配一个隔离的 MySQL 会话通道。
    4. 将合法数据与 db 通道一并移交给 Service 层去执行落盘操作。
    """
    new_user=await register_new_account(db=db,username=user.username,password=user.password)
    return {"status":'success','message':f'{new_user.username}注册成功'}

@router.post('/login')
async def login(user:OAuth2PasswordRequestForm=Depends(),db:AsyncSession=Depends(get_db)):
    """
    登录与静默注册聚合接口 (Login or Silent Registration)
    
    设计亮点:
    使用 OAuth2PasswordRequestForm 拦截表单格式 (application/x-www-form-urlencoded) 的数据，
    这是为了完美兼容 OpenAPI (Swagger UI) 的内置锁头测试功能。
    
    业务逻辑 (委派给 Service):
    如果查无此人，直接帮他注册（静默注册）；如果有此人，比对密码并发放双 Token。
    """
    auth_result=await login_or_silent_register(db=db,username=user.username,password=user.password)
    return auth_result

@router.post('/refresh')
async def refresh_access(refresh_token:Refresh_Token_Check,db:AsyncSession=Depends(get_db)):
    """
    无感刷新令牌接口 (Refresh Access Token)
    
    当前端的 Access Token 过期收到 401 报错时，前端会在后台静默调用此接口，
    用寿命长达 7 天的 Refresh Token 换取一张崭新的 Access Token，实现用户免二次登录。
    """
    new_token=await renew_access_token(refresh_token.refresh_token,db)
    return new_token
    