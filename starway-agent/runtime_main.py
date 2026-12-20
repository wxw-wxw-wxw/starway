"""
Starway Python Agent Runtime 正式启动入口。
"""

from core.runtime_config import (
    AgentRuntimeSettings,
)
from runtime_app import create_runtime_app
from services.runtime_dependencies import RuntimeDependencyFactory
from services.runtime_executor import (
    RuntimeWorkflowDependencies,
    RuntimeWorkflowExecutor,
)


runtime_settings = (
    AgentRuntimeSettings.from_environment()
)


def build_runtime_app(
    dependencies: RuntimeWorkflowDependencies | None = None,
):
    """用显式依赖构建 Runtime；未配置时保留安全的 501 行为。"""
    executor = (
        RuntimeWorkflowExecutor(dependencies)
        if dependencies is not None
        else None
    )
    return create_runtime_app(
        runtime_settings,
        runtime_executor=executor,
        runtime_lifecycle=dependencies,
        runtime_dependency_factory=(
            RuntimeDependencyFactory(runtime_settings)
            if dependencies is None
            else None
        ),
    )


app = build_runtime_app()
