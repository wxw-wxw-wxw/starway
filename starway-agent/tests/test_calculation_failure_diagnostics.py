"""Actual math → executor → recorder → safe diagnostics; no paid SDK calls."""
import json
from uuid import uuid4

import pytest

from agent.dual_path.budget import RunBudget, RunBudgetLimits
from agent.dual_path.tool_executor import ReadOnlyToolExecutor, ToolDependencies
from agent.dual_path.tool_types import TrustedToolContext
from agent.dual_path.types import ToolCallIntent
from services.answer_diagnostics import AnswerDiagnostics
from services.dual_path_runtime_bridge import StepRecorder
from core.diagnostic_display import render_event


class Sink:
    def __init__(self): self.messages=[]
    def info(self,message): self.messages.append(message)


def make(monkeypatch):
    sink=Sink()
    monkeypatch.setattr('services.answer_diagnostics._LOG',sink)
    run_id=uuid4()
    diagnostics=AnswerDiagnostics(str(uuid4()),run_id)
    recorder=StepRecorder(_observer=diagnostics.record_dual_path_stage,
        _calculation_observer=diagnostics.record_calculation_failures)
    budget=RunBudget(deadline=1000,monotonic_clock=lambda:0.0,limits=RunBudgetLimits())
    context=TrustedToolContext(user_id=uuid4(),conversation_id=uuid4(),run_id=run_id,
        request_id=str(uuid4()),personalization_enabled=False,memory_search_mode='off',
        subject='math',education_stage='high',excluded_source_ids=(),excluded_ranges=(),
        authorized_course_ids=frozenset())
    executor=ReadOnlyToolExecutor(context=context,budget=budget,dependencies=ToolDependencies(),on_action=recorder.record_action)
    return executor,recorder,sink,diagnostics


@pytest.mark.asyncio
async def test_real_failure_is_logged_with_fixed_reason_and_replay_is_not_an_extra_calculation(monkeypatch):
    executor,recorder,sink,_=make(monkeypatch)
    intent=ToolCallIntent(tool_name='calculate',arguments={'tasks':[
        {'operation':'simplify','expression':'1/x','claimed_expression':'1/x','requested_domain':'real'},
        {'operation':'simplify','expression':'2*2','claimed_expression':'4','requested_domain':'real'},
    ]})
    observation=await executor.execute(intent,purpose='verification')
    assert observation.status=='error'
    rows=[json.loads(line) for line in sink.messages]
    failure=next(row for row in rows if row['event']=='calculation_failure')
    assert failure['role']=='checker' and failure['sequence']==1 and failure['replayed'] is False
    assert failure['items']==[{'index':1,'operation':'simplify','reason':'scope_unproven'}]
    assert '1/x' not in json.dumps(rows)
    assert '请求范围未能完整证明' in render_event(failure)
    assert all('items' not in step.model_dump() for step in recorder.to_protocol_steps())
    replay=await executor.execute(intent,purpose='verification')
    assert replay.replayed is True and executor.stats().real_attempts==1
    last=json.loads(sink.messages[-1])
    assert last['event']=='calculation_failure' and last['replayed'] is True


@pytest.mark.asyncio
async def test_correct_math_produces_no_failure_diagnostic(monkeypatch):
    executor,_,sink,_=make(monkeypatch)
    observation=await executor.execute(ToolCallIntent(tool_name='calculate',arguments={'tasks':[
        {'operation':'simplify','expression':'2*2','claimed_expression':'4','requested_domain':'real'},
    ]}),purpose='work')
    assert observation.status=='ok'
    assert all(json.loads(line)['event']!='calculation_failure' for line in sink.messages)


@pytest.mark.parametrize('bad',[
    ((True,'simplify','scope_unproven'),),
    ((1,'PRIVATE_OPERATION','scope_unproven'),),
    ((1,'simplify','PRIVATE_REASON'),),
    ((1,'simplify','scope_unproven'),)*17,
    ((1,'simplify','scope_unproven'),(1,'simplify','scope_unproven')),
    [{'index':1,'operation':'simplify','reason':'scope_unproven','expression':'PRIVATE'}],
])
def test_writer_rejects_unbounded_or_untrusted_shapes_without_echo(monkeypatch,bad):
    _,_,sink,diagnostics=make(monkeypatch)
    diagnostics.record_calculation_failures(role='checker',sequence=1,items=bad,replayed=False)
    assert sink.messages==[]
