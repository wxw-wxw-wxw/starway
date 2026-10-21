"""
=============================================================================
核心入口文件 (Main Entry Point)
职责: 负责 FastAPI 实例的创建、全局生命周期管理、中间件配置及全局路由挂载。
设计原则: 严格遵守单一职责原则，此处绝对不包含任何具体的业务逻辑或 SQL 操作。
=============================================================================
"""
from contextlib import asynccontextmanager # 用于生命周期管理
from fastapi import FastAPI# 数据库通道
from core.database import  engine, Base
from fastapi.middleware.cors import CORSMiddleware
from routers import auth,ai,memory
from fastapi import Request
from fastapi.responses import JSONResponse
from fastapi.exceptions import RequestValidationError
from starlette.exceptions import HTTPException as StarletteHTTPException
from routers import task
from core.logger import logger
# 虽然下面没有直接使用 models，
# 但导入它会加载所有 ORM 模型，
# 确保它们注册到统一的 Base.metadata 中。
import models

@asynccontextmanager#异步上下文装饰器
async def lifespan(app: FastAPI):
    """
    全局生命周期管理器 (Lifespan Context Manager)
    
    作用: 在 Uvicorn 服务器启动时和关闭时，自动执行资源的分配与回收。
    优势: 替代了旧版的 @app.on_event("startup")，这种 yield 协程写法能确保
          即使发生严重崩溃，finally 阶段（yield 之后）的资源释放逻辑也能被执行。
    """
    # 启动时：连接数据库并建表
    logger.info('系统启动：正在初始化数据库连接池与表结构')
    async with engine.begin() as conn:
        # run_sync 用于在异步引擎中执行 SQLAlchemy 的同步建表语句
        # 注意: 生产环境中通常会删掉这行，改用 Alembic 做数据库迁移脚本
        await conn.run_sync(Base.metadata.create_all)
    yield
    # 关闭时：释放连接
    logger.info('系统关闭:正坐在销毁数据库连接池...')
    await engine.dispose()
    logger.success('连接池已安全释放')

# 将 lifespan 绑定到 app
app = FastAPI(
    title='智慧学堂 Agent API',
    description='基于FastAPI + Go的AI课堂',
    version='1.0.0',
    lifespan=lifespan)

@app.get(
    "/health",
    tags=["系统状态"],
    summary="检查web服务是否正常",
)
async def health_check():
    """
    FastAPI 应用的基础存活检查接口。

    作用：
    1. 供本地开发时快速确认 Web 服务可以正常响应；
    2. 供自动化测试判断 FastAPI 应用是否加载成功；
    3. 后续部署到 Docker 或服务器时，可以作为存活探针。

    注意：
    当前接口只检查 FastAPI 进程是否存活，
    不检查 MySQL、Redis、向量数据库或大模型服务。
    """
    return {
        "status": "ok",
        "service": "smart-classroom-agent",
    }
#设定访客白名单
origins=[
    'https://localhost',
    'https://localhost:8080',
    'https://localhost:5173',
    "*"#后面要替换掉
]

#设置中间件
app.add_middleware(
    CORSMiddleware,#处理跨域问题的中间件
    allow_origins=origins,#访客白名单
    allow_credentials=True,#允许前端带跨域请求时携带Cookie,HTTP认证信息
    allow_methods=['*'],#允许的动作(GET获取,POST提交,PUT修改,DELETE删除)
    allow_headers=['*']#HTTP请求头允许的字段
)

@app.exception_handler(StarletteHTTPException)
async def http_exception_handler(request:Request,exc:StarletteHTTPException):
    """拦截业务代码中主动 raise 的 HTTPException (如密码错误、鉴权失败)"""
    return JSONResponse(
        status_code=exc.status_code,
        content={
            'code':exc.status_code,
            'message':exc.detail,
            "data":None
        }
    )

@app.exception_handler(RequestValidationError)
async def validation_exception_handler(request:Request,exc:RequestValidationError):
    """拦截 Pydantic 数据防线抛出的 422 格式校验异常 (如前端漏传了 password)"""
    err_msg=exc.errors()[0].get('msg')
    logger.warning(f'触发Pydantic数据校验拦截:{err_msg}')
    return JSONResponse(
        status_code=422,
        content={
            "code":422,
            "message":f'参数检验失败:{err_msg}',
            "data":None
        }
    ) 

@app.exception_handler(Exception)
async def global_exception_handler(request:Request,exc:Exception):
    """最高级别拦截器：兜底所有未捕获的 500 系统级崩溃 (如 MySQL 宕机、空指针异常)"""
    # 只记类型名：异常原文可能夹带请求体、SQL 或内部地址，落盘即泄露。
    # 这里不用 logger.exception：即使关掉 diagnose，回溯末行仍会带异常原文。
    logger.error(f'触发500全局系统崩溃,错误类型:{type(exc).__name__}')
    return JSONResponse(
        status_code=500,
        content={
            'code':500,
            'message':'服务器开小差了,请稍后再试',
            'data':None
        }
    )

app.include_router(auth.router)
app.include_router(ai.router)
app.include_router(task.router)
app.include_router(memory.router)