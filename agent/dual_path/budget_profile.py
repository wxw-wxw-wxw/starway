"""Approved demo profile; no environment reads, credentials or model calls."""
from types import MappingProxyType

DEFAULT_MAIN_RUNTIME_SECONDS = 480.0

TEXT_ROLE_BUDGETS = MappingProxyType({
    "CLASSIFIER": (8_000, 90),
    "SIMPLE_GENERATOR": (16_000, 120),
    "SOLVER": (32_000, 180),
    "CHECKER": (16_000, 120),
})


def role_budget_environment() -> dict[str, str]:
    """Explicit overrides for an isolated process or deliberate deployment.

    Preserve model identities, thinking/enable switches, vision and memory input
    settings. Normal capability validation still applies to every returned value.
    """
    result: dict[str, str] = {}
    for role, (tokens, seconds) in TEXT_ROLE_BUDGETS.items():
        prefix = f"AGENT_DUAL_PATH_{role}_"
        result[prefix + "OUTPUT_LIMIT_TOKENS"] = str(tokens)
        result[prefix + "OUTPUT_RESERVE_TOKENS"] = str(tokens)
        result[prefix + "OUTPUT_LIMIT_PARAMETER"] = "max_tokens"
        result[prefix + "TIMEOUT_SECONDS"] = str(seconds)
    return result
