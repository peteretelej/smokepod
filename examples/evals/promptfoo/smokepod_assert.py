"""Grade the artifact and suite selected by the evaluation author."""

from pathlib import Path
import sys
from threading import Event

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent))
from smokepod_eval import grade


def get_assert(output: str, context: dict) -> dict:
    passed, reason = grade(context.get("vars", {}), HERE, Event())
    return {"pass": passed, "score": float(passed), "reason": reason}
