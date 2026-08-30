import asyncio

import pytest

from aicost import _wire, context
from aicost.decorators import agent, workflow


def test_scope_restores_previous_baggage_even_on_error():
    with context.scope(agent_id="outer"):
        with pytest.raises(RuntimeError):
            with context.scope(agent_id="inner"):
                raise RuntimeError("boom")
        # A failed request must not mis-attribute every call after it on the
        # same worker.
        assert context.current().agent_id == "outer"


def test_labels_merge_rather_than_replace():
    with context.scope(labels={"team": "platform"}):
        with context.scope(labels={"region": "emea"}):
            labels = context.current().labels
            assert labels == {"team": "platform", "region": "emea"}


def test_attributes_omit_unset_fields():
    attrs = context.Baggage(agent_id="a").attributes()
    assert attrs == {_wire.AGENT_ID: "a"}
    # An empty string would become a real bucket in the dashboard aggregating
    # every unattributed call.
    assert _wire.WORKFLOW_ID not in attrs


def test_workflow_decorator_generates_a_run_id():
    @workflow("quarterly-report")
    def run():
        return context.current()

    baggage = run()
    assert baggage.workflow_id == "quarterly-report"
    assert baggage.run_id


def test_nested_workflow_keeps_the_outer_run_id():
    # A multi-step run has to sum back to one number.
    @workflow("inner")
    def inner():
        return context.current().run_id

    @workflow("outer")
    def outer():
        return context.current().run_id, inner()

    outer_run, inner_run = outer()
    assert outer_run == inner_run


def test_agent_decorator_on_async_function():
    @agent("async-agent")
    async def run():
        await asyncio.sleep(0)
        return context.current().agent_id

    assert asyncio.run(run()) == "async-agent"


def test_agent_decorator_on_generator_holds_scope_while_yielding():
    @agent("streamer")
    def run():
        for _ in range(3):
            yield context.current().agent_id

    assert list(run()) == ["streamer"] * 3


def test_baggage_does_not_leak_between_concurrent_tasks():
    async def scenario():
        results = []

        async def task(name):
            with context.scope(agent_id=name):
                await asyncio.sleep(0.01)
                results.append(context.current().agent_id)

        await asyncio.gather(task("a"), task("b"), task("c"))
        return sorted(results)

    assert asyncio.run(scenario()) == ["a", "b", "c"]


def test_unknown_field_is_rejected():
    with pytest.raises(TypeError):
        context.set_context(not_a_field="x")
