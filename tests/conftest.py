"""
pytest 公共测试配置。

主要职责：
1. 创建完全隔离的内存 SQLite 测试数据库；
2. 用测试数据库替换 FastAPI 原来的 MySQL 依赖；
3. 在每条测试执行前创建数据表；
4. 在每条测试结束后清空数据表；
5. 提供可复用的异步 HTTP 测试客户端。
"""


# --- 测试隔离：Chroma 持久化目录不得落在仓库内（AI 图片输入任务 0A 返工）---
# 背景：services/ai_service.py 在模块导入时就用相对路径 db/chroma_math_db 构造
# langchain_chroma.Chroma；本文件的 prepare_test_database / client 夹具经 main ->
# routers.ai 触发该导入，于是跑一次测试就会写脏仓库内被跟踪的
# db/chroma_math_db/chroma.sqlite3。
# 处理：只在本测试进程内、测试模块收集之前，把 Chroma 的持久化目录改到系统临时目录；
# 不改生产代码、不关闭 RAG（Chroma 实例照常创建）、不改 Agent 工作流。
import atexit
import inspect
import pathlib
import shutil
import subprocess
import sys
import tempfile

TEST_CHROMA_DIR = pathlib.Path(tempfile.mkdtemp(prefix="starway-test-chroma-")).resolve()
SYSTEM_TEMP_DIR = pathlib.Path(tempfile.gettempdir()).resolve()

if SYSTEM_TEMP_DIR not in TEST_CHROMA_DIR.parents:
    # 隔离目录一旦跑到仓库里（或系统临时目录之外），隔离就失效了，直接让收集失败，
    # 不允许在隔离失效的情况下继续跑出“全绿”。
    raise RuntimeError("Chroma 测试隔离目录不在系统临时目录内：%s" % TEST_CHROMA_DIR)


_LATE_CLEANUP_CODE = (
    "import shutil, sys, time\n"
    "for _ in range(240):\n"
    "    try:\n"
    "        shutil.rmtree(sys.argv[1])\n"
    "        break\n"
    "    except OSError:\n"
    "        time.sleep(0.25)\n"
)


def remove_test_chroma_dir() -> None:
    """测试进程退出时清理临时 Chroma 目录。

    Windows 上本进程仍持有 sqlite 文件句柄，进程内删除会失败；此时交给一个
    脱离终端的短命子进程，等本进程退出、句柄释放后再重试删除。
    清理失败只放弃清理，绝不让清理异常覆盖测试自身的失败信息。
    """
    try:
        shutil.rmtree(TEST_CHROMA_DIR)
        return
    except OSError:
        pass

    try:
        subprocess.Popen(
            [sys.executable, "-c", _LATE_CLEANUP_CODE, str(TEST_CHROMA_DIR)],
            creationflags=getattr(subprocess, "DETACHED_PROCESS", 0),
            stdin=subprocess.DEVNULL,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            close_fds=True,
        )
    except OSError:
        pass


atexit.register(remove_test_chroma_dir)

try:
    import langchain_chroma
except ModuleNotFoundError as error:
    if error.name != "langchain_chroma":
        # 只有 langchain_chroma 本身未安装才允许跳过隔离（此时也没有任何 Chroma
        # 实例会被创建）；已安装但内部依赖缺失属于损坏的环境，必须让测试失败，
        # 不得把它伪装成测试通过。
        raise
else:
    _chroma_real_init = langchain_chroma.Chroma.__init__
    _chroma_param_names = list(inspect.signature(_chroma_real_init).parameters)
    # 兼容调用方用位置参数传 persist_directory 的写法（本签名中下标为 2，
    # Chroma.__init__ 的实参里不含 self）。
    _persist_directory_index = (
        _chroma_param_names.index("persist_directory") - 1
        if "persist_directory" in _chroma_param_names
        else None
    )

    def _chroma_init_isolated(self, *args, **kwargs):
        """把任意 Chroma 实例的持久化目录固定到测试临时目录。"""
        if _persist_directory_index is not None and len(args) > _persist_directory_index:
            # 位置参数传入：原位替换，避免再塞关键字造成“重复参数”。
            args = (
                args[:_persist_directory_index]
                + (str(TEST_CHROMA_DIR),)
                + args[_persist_directory_index + 1:]
            )
        else:
            kwargs["persist_directory"] = str(TEST_CHROMA_DIR)
        _chroma_real_init(self, *args, **kwargs)

    # 只替换 __init__，类对象、类型检查与其余 API 保持不变。
    langchain_chroma.Chroma.__init__ = _chroma_init_isolated


def pytest_report_header(config) -> str:
    """报告头部打印生效中的 Chroma 隔离目录，便于核对本轮隔离是否生效。"""
    return "Chroma 测试隔离目录: %s" % TEST_CHROMA_DIR
# --- 测试隔离结束 ---


import pytest_asyncio
from httpx import ASGITransport,AsyncClient
from sqlalchemy.ext.asyncio import AsyncSession,async_sessionmaker,create_async_engine
from sqlalchemy.pool import StaticPool



TEST_DATABASE_URL = "sqlite+aiosqlite:///:memory:"

test_engine=create_async_engine(TEST_DATABASE_URL,echo=False,poolclass=StaticPool,connect_args={"check_same_thread":False})
TestingSessionLocal = async_sessionmaker(
    bind=test_engine,
    class_=AsyncSession,
    expire_on_commit=False
)

async def override_get_db():
    """
    替代生产环境的 get_db 依赖。

    FastAPI 测试期间，所有 Router、Service 和 DAO
    都会获得测试数据库 Session，而不是开发环境的 MySQL Session。
    """
    async with TestingSessionLocal() as db:
        yield db


@pytest_asyncio.fixture
async def prepare_test_database():
    """
    为每一条旧 Web 应用测试准备数据库结构。
    """
    # 延迟导入旧应用，避免纯 Runtime 测试
    # 在收集阶段加载 MySQL、Redis 和旧路由。
    import models

    from core.database import Base, get_db
    from main import app

    app.dependency_overrides[get_db] = override_get_db

    async with test_engine.begin() as connection:
        await connection.run_sync(Base.metadata.create_all)

    yield

    async with test_engine.begin() as connection:
        await connection.run_sync(Base.metadata.drop_all)

    # 只移除 get_db 的覆盖，不影响以后可能增加的其他测试依赖。
    app.dependency_overrides.pop(get_db, None)

@pytest_asyncio.fixture
async def client(prepare_test_database):
    """
    创建旧 Web 应用的异步测试客户端。
    """
    from main import app

    transport = ASGITransport(app=app)

    async with AsyncClient(
        transport=transport,
        base_url="http://test",
    ) as test_client:
        yield test_client


async def register_and_login(
        client:AsyncClient,
        username:str,
        password:str = "TestPassword123",
)->dict[str,str]:
    """
    创建测试用户并完成登录。

    返回可直接传给 HTTP 请求的 Authorization 请求头，
    供需要登录状态的接口测试复用。

    Args:
        client: FastAPI 异步测试客户端。
        username: 测试用户名。
        password: 测试密码。

    Returns:
        dict[str, str]: 包含 Bearer Token 的请求头。
    """
    register_response = await client.post(
        "/auth/register",
        json={
            "username":username,
            "password":password,
        },
    )

    assert register_response.status_code == 200
    
    login_response = await client.post(
        "/auth/login",
        data={
            "username":username,
            "password":password,
        },
    )

    assert login_response.status_code == 200

    access_token = login_response.json()["access_token"]

    return {
        "Authorization":f"Bearer {access_token}",
    }

@pytest_asyncio.fixture
async def user_a_headers(client) -> dict[str, str]:
    """
    创建并登录测试用户 A。

    主要用于测试正常的记忆增删查操作。
    """
    return await register_and_login(
        client=client,
        username="memory_user_a",
    )


@pytest_asyncio.fixture
async def user_b_headers(client) -> dict[str, str]:
    """
    创建并登录测试用户 B。

    主要用于验证不同用户之间的数据隔离和越权保护。
    """
    return await register_and_login(
        client=client,
        username="memory_user_b",
    )