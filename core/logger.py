"""
=============================================================================
核心日志诊断基建 (Core Logging & Diagnostics Infrastructure)
职责: 负责全局日志系统的初始化配置，包括控制台彩色高亮输出与生产级文件落盘。
核心机制: 基于 Loguru 框架，文件按大小轮转并最多保留 7 个归档；
          控制台使用北京时间和精简排版，文件保留原始诊断消息。
=============================================================================
"""
import os
import sys
from loguru import logger
from core.diagnostic_display import DISPLAY_TIMEZONE, render_json

LOG_DIR=os.path.join(os.path.dirname(os.path.dirname(__file__)),"logs")
if not os.path.exists(LOG_DIR):
    os.makedirs(LOG_DIR)

logger.remove()


def console_format(record):
    """Readable console only; file messages and their timestamps are untouched."""
    message = record["message"]
    if message.startswith("vision_diagnostic "):
        record["extra"]["diagnostic_display"] = render_json(
            message.removeprefix("vision_diagnostic "), kind="vision",
            timestamp=record["time"].isoformat(),
        )
        return "{extra[diagnostic_display]}\n{exception}"
    record["extra"]["console_time"] = record["time"].astimezone(DISPLAY_TIMEZONE).strftime("%m-%d %H:%M:%S+08:00")
    return ("<green>{extra[console_time]}</green> | <level>{level: <7}</level> | "
            "<cyan>{name}</cyan> | <level>{message}</level>\n{exception}")

# diagnose／backtrace 必须在每个 sink 上显式关闭：
#   * diagnose=True（loguru 默认）会把抛出点栈帧的**全部局部变量**展开进日志——
#     回答正文、用户问题、内部读取地址都可能由此落盘；
#   * backtrace=True（默认）会把回溯延伸到 except 块之外，扩大同样的暴露面。
# 这两个开关只挡"栈帧局部变量"，不挡异常原文：异常文本（str(exc)）仍会随
# 消息落盘，所以调用方还必须避免 logger.exception(...) 与 f"...{exc}..."。
logger.add(
    sys.stderr,
    format=console_format,
    level='DEBUG',
    diagnose=False,
    backtrace=False
)

# 既有 app_* 文件及归档保留在磁盘，但不再注册旧 writer，避免继续
# 双写到没有字节上限的按日文件。新日志最多 7 个归档 + 1 个当前文件。
logger.add(
    os.path.join(LOG_DIR, 'runtime_app_{time:YYYY-MM-DD}.log'),
    rotation='10 MB',
    retention=7,
    format="{time:YYYY-MM-DD HH:mm:ss} | {level: <8} | {name}:{function}:{line} - {message}",
    level="INFO",
    diagnose=False,
    backtrace=False,
)
