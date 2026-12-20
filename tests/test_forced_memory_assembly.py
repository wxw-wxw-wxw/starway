"""Force search must run before classification, with the same metered executor."""
import json
from types import SimpleNamespace
from uuid import uuid4

import pytest

from agent.dual_path.runtime_factory import RuntimeDualPathAssembly
from services.runtime_context_repository import MainRuntimeContext, RuntimeContext
from services.runtime_stream_service import RuntimeWorkflowExecutionError
from tests.test_dual_path_classifier import _route_payload
from tests.test_dual_path_revision_controller import _response
from tests.test_dual_path_runtime_adapters import _base_snapshot
from tests.test_dual_path_runtime_factory import _request
from tests.test_dual_path_simple_workflow import _candidate_payload
from tests.test_memory_search_service import FakeEmbeddingService, FakeMemoryPool, _event_row


@pytest.mark.asyncio
@pytest.mark.parametrize('mode,personalization,available', [
    ('force',True,True), ('force',True,False), ('force',False,True), ('off',True,True),
])
async def test_forced_memory_precedes_real_sdk_and_is_not_silently_skipped(mode,personalization,available):
    marker = 'AUTHORIZED_MEMORY_SCOPE_SENTINEL_20261022'
    pool = FakeMemoryPool()
    row = _event_row(memory_id=uuid4(),distance=0.1,source_id=uuid4())
    row['summary'] = marker
    pool.event_rows = [row]

    class Embedding(FakeEmbeddingService):
        calls = 0
        async def embed_query(self,text):
            self.calls += 1
            return await super().embed_query(text)

    embedding = Embedding()

    class Sdk:
        def __init__(self):
            self.requests=[]
            self.chat=SimpleNamespace(completions=self)
        def with_options(self,**kwargs):
            return self
        async def create(self,**kwargs):
            self.requests.append(kwargs)
            if mode == 'force':
                assert embedding.calls == 1 and len(pool.fetch_calls) == 2
                assert marker in json.dumps(kwargs['messages'],ensure_ascii=False)
            else:
                assert embedding.calls == 0 and not pool.fetch_calls
                assert marker not in json.dumps(kwargs['messages'],ensure_ascii=False)
            payload = (_route_payload(task_type='concept_explanation',reason_codes=['standard_concept'])
                if len(self.requests)==1 else _candidate_payload(content='根据已授权学习记录解释。'))
            return _response(content=json.dumps(payload,ensure_ascii=False))

    class Repository:
        async def load(self,request):
            return RuntimeContext(main=MainRuntimeContext(history=(),personalization_enabled=personalization))

    sdk = Sdk()
    factory = RuntimeDualPathAssembly(enabled=True,snapshot=_base_snapshot(),sdk_client=sdk,
        context_repository=Repository(),database_pool=pool,
        embedding_service=embedding if available else None,memory_embedding_timeout_seconds=2,
        vision_service=None,runtime_settings=SimpleNamespace()).build_factory()
    request = _request(answer_mode='concise',memory_search_mode=mode,context_policy={
        'before_sequence':1,'history_turn_limit':5,'memory_enabled':False,
    })
    session = factory.begin(request)
    prepared = await session.prepare_context()
    session.bind_authorized_context(prepared)
    observed=[]
    try:
        if mode == 'force' and (not available or not personalization):
            with pytest.raises(RuntimeWorkflowExecutionError) as caught:
                await session.run(on_step=lambda step:None)
            assert caught.value.code == 'memory_search_unavailable'
            assert not sdk.requests and embedding.calls == 0
        else:
            try:
                result = await session.run(on_step=observed.append)
            except RuntimeWorkflowExecutionError:
                pytest.fail('force_search_failed:'+str([(getattr(step,'status',None),getattr(step,'code',None)) for step in observed])+
                    f':embedding_calls={embedding.calls}:fetches={len(pool.fetch_calls)}')
            assert type(result).__name__ == 'CheckedCandidateResult'
            assert len(sdk.requests)==2
            assert session.budget.snapshot().model_requests_started == (3 if mode=='force' else 2)
            for _, args in pool.fetch_calls:
                assert args[0] == request.user.id
                assert args[1] == request.conversation.subject
                assert args[2] == request.conversation.education_stage
    finally:
        await session.aclose('completed',1)
        await factory.close(timeout_seconds=1)
