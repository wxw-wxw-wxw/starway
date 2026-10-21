"""
Go 到 Python Agent Runtime 的内部鉴权。
"""

from secrets import compare_digest
from typing import Annotated

from fastapi import (
    Header,
    HTTPException,
    status,
)

from core.runtime_config import (
    AgentRuntimeSettings,
)


AGENT_RUNTIME_TOKEN_HEADER = (
    "X-Starway-Internal-Token"
)


class InternalCredentialVerifier:
    """
    校验 Go 请求携带的内部共享密钥。

    这不是用户 JWT，也不识别 Starway 用户身份。
    """

    def __init__(
        self,
        settings: AgentRuntimeSettings,
    ):
        self._expected_secret = (
            settings.shared_secret.get_secret_value()
        )

    async def __call__(
        self,
        provided_secret: Annotated[
            str | None,
            Header(
                alias=AGENT_RUNTIME_TOKEN_HEADER,
            ),
        ] = None,
    ) -> None:
        """
        缺少或错误的密钥统一返回相同错误。
        """
        candidate = provided_secret or ""

        if not compare_digest(
            candidate,
            self._expected_secret,
        ):
            raise HTTPException(
                status_code=(
                    status.HTTP_401_UNAUTHORIZED
                ),
                detail={
                    "code": (
                        "invalid_internal_credential"
                    ),
                    "message": "内部服务认证失败",
                },
            )