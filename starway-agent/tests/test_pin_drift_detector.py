"""Pin 偏离检测的上下文指代、相似度和缓存行为测试。"""

from datetime import UTC, datetime, timedelta
from uuid import UUID

import pytest

from contracts.agent_runtime import AgentRuntimeRequest
from services.memory_embedding_service import MemoryEmbeddingResult
from services.pin_drift_detector import PinDriftDetector
from services.runtime_context_repository import RuntimePinnedMemory


USER_ID = UUID("22222222-2222-4222-8222-222222222222")
CONVERSATION_ID = UUID("33333333-3333-4333-8333-333333333333")
PIN_ID = UUID("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
PIN_MESSAGE_ID = UUID("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")


def runtime_request(question: str) -> AgentRuntimeRequest:
    return AgentRuntimeRequest.model_validate(
        {
            "contract_version": "1.5",
            "request_id": "pin-drift-request",
            "run_id": "11111111-1111-4111-8111-111111111111",
            "mode": "main",
            "user": {"id": str(USER_ID), "role": "student"},
            "conversation": {
                "id": str(CONVERSATION_ID),
                "subject": "physics",
                "education_stage": "high",
            },
            "message": {
                "id": "44444444-4444-4444-8444-444444444444",
                "sequence_number": 11,
                "content": question,
            },
            "context_policy": {
                "before_sequence": 11,
                "history_turn_limit": 10,
                "memory_enabled": False,
            },
            "anchor_message_id": None,
            "side_thread_id": None,
            "locale": "zh-CN",
            "deadline_at": (
                datetime.now(UTC) + timedelta(minutes=5)
            ).isoformat(),
        }
    )


def pinned_memory(
    *,
    version: int = 1,
    message_version: int = 2,
) -> RuntimePinnedMemory:
    return RuntimePinnedMemory(
        id=PIN_ID,
        conversation_id=CONVERSATION_ID,
        message_id=PIN_MESSAGE_ID,
        message_version=message_version,
        message_content="匀加速直线运动的公式推导和例题。",
        version=version,
    )


class FakeContextRepository:
    def __init__(self, pin: RuntimePinnedMemory | None):
        self.pin = pin
        self.requests = []

    async def load_pin(self, request):
        self.requests.append(request)
        return self.pin


class FakeEmbeddingService:
    def __init__(self, vectors):
        self.vectors = vectors
        self.calls = []

    async def embed_query(self, text):
        self.calls.append(text)
        return MemoryEmbeddingResult(
            vector=tuple(self.vectors[text]),
            model="text-embedding-v4",
            version="g7-v1",
            dimensions=len(self.vectors[text]),
        )


@pytest.mark.asyncio
async def test_pin_drift_detector_treats_references_as_related_without_embedding():
    repository = FakeContextRepository(pinned_memory())
    embeddings = FakeEmbeddingService({})
    detector = PinDriftDetector(repository, embeddings)

    result = await detector.assess(
        runtime_request("请详细解释第二步中这个公式的推导。")
    )

    assert result == "pin_related"
    assert repository.requests[0].message.content.startswith("请详细解释第二步")
    assert embeddings.calls == []


@pytest.mark.asyncio
async def test_pin_drift_detector_treats_semantically_related_question_as_related():
    pin_content = pinned_memory().message_content
    repository = FakeContextRepository(pinned_memory())
    embeddings = FakeEmbeddingService(
        {
            "匀加速运动的速度公式怎么推导？": (1.0, 0.0),
            pin_content: (0.9, 0.1),
        }
    )
    detector = PinDriftDetector(repository, embeddings)

    result = await detector.assess(
        runtime_request("匀加速运动的速度公式怎么推导？")
    )

    assert result == "pin_related"
    assert embeddings.calls == [
        "匀加速运动的速度公式怎么推导？",
        pin_content,
    ]


@pytest.mark.asyncio
async def test_pin_drift_detector_marks_only_low_similarity_as_drift():
    pin_content = pinned_memory().message_content
    repository = FakeContextRepository(pinned_memory())
    embeddings = FakeEmbeddingService(
        {
            "为什么加法满足交换律？": (1.0, 0.0),
            pin_content: (0.0, 1.0),
        }
    )
    detector = PinDriftDetector(repository, embeddings)

    result = await detector.assess(
        runtime_request("为什么加法满足交换律？")
    )

    assert result == "pin_drift"


@pytest.mark.asyncio
async def test_pin_drift_detector_skips_when_no_pin_exists():
    repository = FakeContextRepository(None)
    embeddings = FakeEmbeddingService({})
    detector = PinDriftDetector(repository, embeddings)

    result = await detector.assess(runtime_request("讲讲牛顿第二定律。"))

    assert result is None
    assert embeddings.calls == []


@pytest.mark.asyncio
async def test_pin_drift_detector_caches_by_pin_and_message_version():
    pin_content = pinned_memory().message_content
    repository = FakeContextRepository(pinned_memory())
    embeddings = FakeEmbeddingService(
        {
            "匀加速运动的速度公式怎么推导？": (1.0, 0.0),
            pin_content: (1.0, 0.0),
        }
    )
    detector = PinDriftDetector(repository, embeddings)
    request = runtime_request("匀加速运动的速度公式怎么推导？")

    assert await detector.assess(request) == "pin_related"
    assert await detector.assess(request) == "pin_related"
    assert embeddings.calls.count(pin_content) == 1

    repository.pin = pinned_memory(version=2)

    assert await detector.assess(request) == "pin_related"
    assert embeddings.calls.count(pin_content) == 2


def test_pin_drift_detector_rejects_invalid_threshold_and_cache_size():
    repository = FakeContextRepository(None)
    embeddings = FakeEmbeddingService({})

    with pytest.raises(ValueError):
        PinDriftDetector(
            repository,
            embeddings,
            related_similarity_threshold=1.1,
        )

    with pytest.raises(ValueError):
        PinDriftDetector(
            repository,
            embeddings,
            pin_vector_cache_size=0,
        )
