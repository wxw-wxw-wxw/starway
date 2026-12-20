"""
=============================================================================
数据防线与传输对象层 (Data Transfer Objects & Schemas)
职责: 作为系统的第一道内存防线，负责对所有进入 API 的 JSON 请求体进行极其严格的类型校验。
核心机制: 基于 Pydantic 构建，拦截脏数据、自动执行类型转换，并驱动 OpenAPI 文档的生成。
设计原则: 解决上下层互相调用造成的“循环导入死锁”，强制实现所有依赖箭头单向向下流动。
=============================================================================
"""
from pydantic import BaseModel,ConfigDict # 数据检验
from enum import Enum # 枚举类
from datetime import datetime

class SubjectEnum(str, Enum):
    """
    AI 教学接口支持的学科枚举。

    当前产品范围只支持数学和物理。
    枚举值使用稳定的机器可读字符串，
    中文展示名称由前端负责。
    """

    math = "math"
    physics = "physics"


class EducationStageEnum(str, Enum):
    """
    AI 教学接口支持的教育学段枚举。

    当前产品范围限定为小学、初中和高中，
    不再支持大学阶段角色。
    """

    primary = "primary"
    middle = "middle"
    high = "high"


class AIQuestionRequest(BaseModel):
    """
    AI 数学 / 物理问答接口请求体。

    subject 决定当前学科，
    education_stage 决定当前教学学段。
    """

    subject: SubjectEnum
    education_stage: EducationStageEnum
    question: str

class UserCreate(BaseModel):
    """
    用户注册与登录数据校验模型 (对应 /auth/register 和 /auth/login)

    作用: 确保用户传来的账密格式绝对合法，防止 SQL 注入风险前移。
    
    扩展建议:
    在真实的生产环境中，这里通常会加上正则表达式校验，例如：
    password: str = Field(..., min_length=8, description="密码必须包含至少8个字符")
    """
    username: str
    password: str

class Refresh_Token_Check(BaseModel):
    """
    刷新令牌请求体校验模型 (对应 /auth/refresh)
    
    作用: 专门用于前端静默换取新 Access Token 时，校验前端传来的 refresh_token 字段。
    """
    refresh_token:str

class MemoryPinRequest(BaseModel):
    """置顶记忆的请求体验证模型"""
    content:str

class MemoryResponse(BaseModel):
    """
    单条长期记忆的 API 响应模型。

    作用:
    1. 限制接口只返回允许暴露给前端的字段；
    2. 将 SQLAlchemy ORM 对象序列化为 JSON；
    3. 返回记忆 ID，供前端删除指定记忆。

    不返回 username，因为接口只能查询当前登录用户自己的记忆。
    """
    id: int
    content: str
    created_at: datetime | None = None

    model_config = ConfigDict(from_attributes=True)


class MemoryListResponse(BaseModel):
    """
    长期记忆列表接口的统一响应模型。

    data 中的每一项都会按照 MemoryResponse
    进行字段校验和 JSON 序列化。
    """
    status: str
    data: list[MemoryResponse]

