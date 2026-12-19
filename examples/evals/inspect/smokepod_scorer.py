"""Score the artifact and suite selected by the evaluation author."""

import asyncio
from pathlib import Path
import sys
from threading import Event

from inspect_ai.scorer import CORRECT, INCORRECT, Score, Scorer, Target, accuracy, scorer, stderr
from inspect_ai.solver import TaskState

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent))
from smokepod_eval import grade


@scorer(metrics=[accuracy(), stderr()])
def smokepod_parity() -> Scorer:
    async def score(state: TaskState, target: Target) -> Score:
        metadata = state.metadata or {}
        cancel = Event()
        worker = asyncio.create_task(asyncio.to_thread(grade, metadata, HERE, cancel))
        try:
            passed, explanation = await asyncio.shield(worker)
        except asyncio.CancelledError:
            cancel.set()
            while not worker.done():
                try:
                    await asyncio.shield(worker)
                except asyncio.CancelledError:
                    continue
            raise
        candidate = metadata.get("smokepod_target")
        return Score(value=CORRECT if passed else INCORRECT,
                     answer=candidate if isinstance(candidate, str) else None,
                     explanation=explanation)

    return score
