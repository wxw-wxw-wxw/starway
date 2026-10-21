"""
=============================================================================
核心安全鉴权基建 (Core Security & Authentication Infrastructure)
职责: 负责 JSON Web Token (JWT) 的签发与逆向解析，实现双 Token 认证机制，
      并通过 FastAPI 依赖注入系统提供全局的“受保护路由”身份令牌提取拦截器。
设计原则: 基于无状态鉴权标准，通过密码学数字签名保障身份凭证的防篡改与防伪造。
=============================================================================
"""
import os
from fastapi.security import OAuth2PasswordBearer
from datetime import datetime,timezone,timedelta
import jwt
from jwt.exceptions import ExpiredSignatureError,InvalidTokenError
from fastapi import Depends,HTTPException


oauth2_scheme=OAuth2PasswordBearer(tokenUrl='/auth/login')#依赖注入对象
SECRET_KEY=os.getenv("JWT_SECRET_KEY")
ALGORITHM='HS256'#指定算法

ACCESS_TOKEN_EXPIRE_MINUTES=120
REFRESH_TOKEN_EXPIRE_DAYS=7

def create_access_token(data:dict):
    """
    签发高频访问令牌 (Create Access Token)
    
    作用: 基于用户核心标识（如用户名）派发一张临时的电子通行证。
    
    Args:
        data (dict): 拟载入 Token 的核心非敏感载荷，例如: {'sub': 'Justin'}
        
    Returns:
        str: 经过加密签名后的标准三段式 JWT 字符串 (Header.Payload.Signature) 
    """
    copy_data=data.copy()
    expire_time=datetime.now(timezone.utc)+timedelta(minutes=ACCESS_TOKEN_EXPIRE_MINUTES)
    copy_data['exp']=expire_time 
    copy_data['type']='access'
    
    return jwt.encode(copy_data,SECRET_KEY,algorithm=ALGORITHM)

def create_refresh_token(data:dict):
    """
    签发长效刷新令牌 (Create Refresh Token)
    
    作用: 当短暂的 Access Token 过期时，前端可用此令牌无感换取新 Access Token，避免用户频繁输密码。
    安全性: 此令牌绝对不参与任何日常业务路由（如 /ask）的请求，极大降低了在网络传输中被截获的风险。
    """
    copy_data=data.copy()
    expire_time=datetime.now(timezone.utc)+timedelta(days=REFRESH_TOKEN_EXPIRE_DAYS)
    copy_data.update({'exp':expire_time,'type':'refresh'})

    return jwt.encode(copy_data,SECRET_KEY,algorithm=ALGORITHM)

    
def get_current_user(token:str = Depends(oauth2_scheme)):
    """
    全局路由鉴权拦截器 (FastAPI Dependency Injection)
    
    核心亮点 (控制反转 IoC):
    任何接口只要在参数列表里加上 `current_user: str = Depends(get_current_user)`，
    FastAPI 就会在进入接口函数**之前**，自动拦截请求、剥离请求头、解密并校验 JWT [cite: 16]。
    
    Args:
        token (str): 经由 oauth2_scheme 自动在 HTTP Header 中提取出来的 Token 字符串。
        
    Returns:
        str: 校验成功后提取出的唯一用户名 (sub 字段)。
        
    Raises:
        HTTPException(401): Token 登录过期或伪造无效。
    """
    try:
        payload=jwt.decode(token,SECRET_KEY,algorithms=[ALGORITHM])
        if payload.get('type')!='access':
             raise HTTPException(status_code=401,detail='非法凭证类型')
        sub=payload['sub']
        if not sub:
            raise HTTPException(status_code=401,detail='无效的凭证')
        return sub
    except ExpiredSignatureError :
            raise HTTPException(status_code=401,detail='登录已过期,请重新登录')
    except InvalidTokenError:
            raise HTTPException(status_code=401,detail='无效的凭证')
    
def verify_refresh_token(token:str):
    """
    专用刷新令牌校验函数 (Verify Refresh Token)
    
    作用: 专门在 /auth/refresh 路由中使用，用于确认前端拿来的 refresh_token 是否真实合法。
    """
    try:
        payload=jwt.decode(token,SECRET_KEY,algorithms=[ALGORITHM])
        if payload.get('type')=='refresh':
            sub=payload['sub']
            if not sub:
                 raise HTTPException(status_code=401,detail='无效的凭证')
            return payload['sub']
        else:
            raise HTTPException(status_code=401,detail='非法凭证类型,需要刷新凭证')
    except ExpiredSignatureError :
            raise HTTPException(status_code=401,detail='登录已过期,请重新登录')
    except InvalidTokenError:
            raise HTTPException(status_code=401,detail='无效的凭证')    