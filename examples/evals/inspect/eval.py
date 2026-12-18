"""Offline Inspect task with a matching build and two deliberate differences."""

from inspect_ai import Task, task
from inspect_ai.dataset import Sample
from inspect_ai.solver import TaskState, solver
from smokepod_scorer import smokepod_parity


@solver
def no_model():
    async def solve(state: TaskState, generate) -> TaskState:
        return state

    return solve


@task
def app_parity():
    return Task(
        dataset=[
            Sample(input="grade the reference build", metadata={
                "smokepod_suite": "../demo/suite.json",
                "smokepod_target": "../demo/app.sh",
            }),
            Sample(input="grade the candidate build", metadata={
                "smokepod_suite": "../demo/suite.json",
                "smokepod_target": "../demo/app_candidate.sh",
            }),
        ],
        solver=no_model(),
        scorer=smokepod_parity(),
    )
