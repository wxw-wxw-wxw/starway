"""
=============================================================================
账户鉴权与注册服务 (Authentication & Account Life-Cycle Service)
职责: 承载系统最核心的准入逻辑。处理新账号显式注册、老账号安全登录、
      以及极高并发环境下的“新用户静默自动注册”与“无状态双令牌签发”。
=============================================================================
"""
from core.logger import logger
from DAO.user_dao import get_user_by_username,create_user
from core.database import HashUtils
from fastapi import HTTPException
from core.security import create_access_token,create_refresh_token,verify_refresh_token


async def register_new_account(db,username,password):
    """
    显式账号注册服务 (Explicit Account Registration)
    
    设计细节:
    1. 查重防撞: 先去 DAO 查用户名是否存在。
    2. 加密防泄: 使用 HashUtils (bcrypt) 对明文密码加盐搅拌。
    3. 并发抢注拦截: 利用 try...except 捕获唯一性索引冲突，防止并发漏洞。
    """
    db_user=await get_user_by_username(db,username)
    if db_user:
        logger.warning(f'注册失败:{username}用户名已存在')
        raise HTTPException(status_code=400,detail='用户名已被注册')
    
    hashed_pwd=HashUtils.hash_password(password)

    new_user = await create_user(db,username,hashed_pwd)
    if not new_user:
        logger.error(f'并发抢注冲突:用户名{username}')
        raise HTTPException(status_code=400,detail='用户名已被注册')
    logger.success(f'用户显式注册成功:{username}')
    return new_user

async def login_or_silent_register(db,username,password):
    """
    登录与静默注册聚合引擎 (Login or Silent Registration Engine)
    
    静默注册:
    用户不需要去翻找注册页面，输入任意账密直接点击登录。
    - 如果是新用户：系统直接顺手帮你静默创建新账户。
    - 如果是老用户：系统自动切换为常规的密码哈希验证。
    """
    db_user= await get_user_by_username(db,username)

    if not db_user:
        hashed_pwd=HashUtils.hash_password(password)
        new_user=await create_user(db,username,hashed_pwd)
        if not new_user:
            raise HTTPException(status_code=400,detail='用户名已被占用')

        db_user=new_user
        action_msg=f'检测到新用户,已帮您自动注册账号{db_user.username}'
        logger.success(f'新用户静默注册成功:{username}')
    
    else:
        if not HashUtils.verify_password(password,db_user.hashed_password):
            logger.warning(f'用户登录失败(密码错误):{username}')
            raise HTTPException(status_code=401,detail='密码错误')
        action_msg=f'欢迎回来{db_user.username}'
        logger.info(f'老用户登录成功:{username}')
    
    user_data = {'sub': db_user.username}
    access_token = create_access_token(user_data)
    refresh_token = create_refresh_token(user_data)
    
    return {
        'access_token': access_token,
        'refresh_token': refresh_token, 
        'token_type': 'bearer',
        'status': 'success',
        'action': 'login_or_register',
        'message': action_msg
    }

async def renew_access_token(refresh_token:str,db):
    """
    双令牌续期引擎 (Access Token Renewal)
    
    作用: 当前端拿来长效凭证 (Refresh Token) 时，去验证它的密码学合法性。
    只要没超期，当场给发一张全新的、寿命重新打满 2 小时的 Access Token 返回。
    """
    username=verify_refresh_token(refresh_token)
    user=await get_user_by_username(db,username)
    if user:
        new_token=create_access_token({'sub':username})
        return {'access_token':new_token,'token_type':'bearer'}
    else:
        raise HTTPException(status_code=404,detail='未找到用户')


